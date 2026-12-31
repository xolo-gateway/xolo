package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	authn "github.com/xolo-gateway/xolo/internal/http/middleware/authn"
)

// slugOrgStore resolves organizations by slug.
type slugOrgStore struct {
	port.OrgStore
	orgs []model.Organization
	err  error
}

func (s slugOrgStore) GetOrgBySlug(_ context.Context, tenant model.TenantID, slug string) (model.Organization, error) {
	if s.err != nil {
		return nil, s.err
	}
	for _, org := range s.orgs {
		if org.Slug() == slug && org.TenantID() == tenant {
			return org, nil
		}
	}
	return nil, port.ErrNotFound
}

// memberCtx is the context the proxy hooks receive for a caller in orgs,
// oldest membership first, whose identity names tokenOrg.
func memberCtx(tokenOrg model.OrgID, orgs ...model.Organization) context.Context {
	var memberships []model.Membership
	for _, org := range orgs {
		memberships = append(memberships, model.NewMembership("alice", org.ID()))
	}
	ctx := httpCtx.SetMemberships(context.Background(), memberships)
	tenant := model.NewTenant("default", "Default", "")
	tenant.SetID(testTenantID)
	ctx = httpCtx.SetTenant(ctx, tenant)
	ctx = authn.SetContextUser(ctx, &authn.User{Provider: "oidc", Subject: "alice", OrgID: string(tokenOrg)})
	attributed := tokenOrg
	if attributed == "" && len(orgs) > 0 {
		attributed = orgs[0].ID()
	}
	return context.WithValue(ctx, contextKeyOrgID, string(attributed))
}

func TestOrgScopeHook(t *testing.T) {
	first := model.NewOrganization(testTenantID, "first", "First", "")
	second := model.NewOrganization(testTenantID, "second", "Second", "")
	foreign := model.NewOrganization(testTenantID, "foreign", "Foreign", "")
	store := slugOrgStore{orgs: []model.Organization{first, second, foreign}}

	for name, tc := range map[string]struct {
		ctx   context.Context
		model string
		want  model.OrgID
	}{
		"session, first organization":   {memberCtx("", first, second), "first/gpt", first.ID()},
		"session, another organization": {memberCtx("", first, second), "second/gpt", second.ID()},
		"session, team of another one":  {memberCtx("", first, second), "second/legal/gpt", second.ID()},
		"session, not a member":         {memberCtx("", first, second), "foreign/gpt", first.ID()},
		"session, unknown organization": {memberCtx("", first, second), "nope/gpt", first.ID()},
		"session, personal model":       {memberCtx("", first, second), "~/mine", first.ID()},
		"session, unqualified name":     {memberCtx("", first, second), "second", first.ID()},
		"session, single organization":  {memberCtx("", first), "second/gpt", first.ID()},
		"token keeps its organization":  {memberCtx(first.ID(), first, second), "second/gpt", first.ID()},
	} {
		t.Run(name, func(t *testing.T) {
			req := &genaiProxy.ProxyRequest{Model: tc.model, UserID: "alice", Metadata: map[string]any{}}
			result, err := NewOrgScopeHook(store).PreRequest(tc.ctx, req)
			require.NoError(t, err)
			require.Nil(t, result)
			// Later hooks fill the metadata from the context again, before
			// and after the response: the quotas, the usage and the events
			// must all see the same organization.
			for range 2 {
				PopulateMetaFromContext(tc.ctx, req.Metadata)
				populateMetaFromContext(tc.ctx, req)
				require.Equal(t, tc.want, OrgIDFromMeta(req.Metadata))
			}
		})
	}

	t.Run("store failure", func(t *testing.T) {
		boom := errors.New("boom")
		req := &genaiProxy.ProxyRequest{Model: "second/gpt", UserID: "alice", Metadata: map[string]any{}}
		_, err := NewOrgScopeHook(slugOrgStore{err: boom}).PreRequest(memberCtx("", first, second), req)
		require.ErrorIs(t, err, boom, "a failed lookup must not charge the first organization")
	})
}

// answeringHook answers every request that reaches it.
type answeringHook struct{}

func (answeringHook) Name() string  { return "test.answering" }
func (answeringHook) Priority() int { return 1 }
func (answeringHook) PreRequest(context.Context, *genaiProxy.ProxyRequest) (*genaiProxy.HookResult, error) {
	return &genaiProxy.HookResult{Response: &genaiProxy.ProxyResponse{StatusCode: http.StatusTeapot, Body: map[string]any{}}}, nil
}

// Attributed to no organization, a request would escape its budgets: it is
// refused in the format of its route. A token names its organization itself.
func TestUnreadMembershipsRefuseTheRequest(t *testing.T) {
	user := model.NewUser(testTenantID, "oidc", "alice", "", "Alice", true)
	server := genaiProxy.NewServer(
		genaiProxy.WithAuthExtractor(XoloAuthExtractor()),
		genaiProxy.WithHook(NewOrgScopeHook(slugOrgStore{})),
		genaiProxy.WithHook(answeringHook{}),
	)
	do := func(path string, tokenOrg model.OrgID) *httptest.ResponseRecorder {
		body := `{"model":"first/gpt","max_tokens":5,"input":"hi","state":{"a":"b"},"questions":{"q":{"type":"noul","instructions":"?"}},"messages":[{"role":"user","content":"hi"}]}`
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		ctx := httpCtx.SetMembershipsError(httpCtx.SetUser(memberCtx(tokenOrg), user), errors.New("boom"))
		ctx = context.WithValue(ctx, contextKeyOrgID, nil)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req.WithContext(ctx))
		return rec
	}
	const message = "the organizations of the caller could not be read"
	for path, errorType := range map[string]string{
		"/chat/completions": "server_error",
		"/embeddings":       "server_error",
		"/messages":         "api_error",
		"/decisions":        "server_error",
	} {
		t.Run(path, func(t *testing.T) {
			rec := do(path, "")
			require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), message)
			require.Contains(t, rec.Body.String(), `"type":"`+errorType+`"`)

			require.Equal(t, http.StatusTeapot, do(path, "org-a").Code, "a token goes on to the next hooks")
		})
	}
}

// The model of a second organization, which the listing shows to a session,
// resolves once the hooks have run. Without the organization hook, the router
// answers that it does not exist.
func TestSessionReachesTheModelsOfEveryOrganization(t *testing.T) {
	w := newTeamsWorld(t)
	first := model.NewOrganization(testTenantID, "first", "First", "")
	ctx := memberCtx("", first, w.org)
	ctx = httpCtx.SetUser(ctx, w.user)
	ctx = httpCtx.SetPermissionResolver(ctx, func(_ context.Context, orgID model.OrgID) (rbac.PermissionSet, error) {
		if orgID != w.org.ID() {
			return rbac.PermissionSet{}, nil
		}
		return rbac.NewPermissionSet([]string{string(rbac.PermModelUseOrg)}, nil), nil
	})
	store := slugOrgStore{OrgStore: teamsOrgStore{w: w}, orgs: []model.Organization{first, w.org}}
	router := NewOrgModelRouter(teamsProviderStore{w: w}, store, teamsTestSecretKey)

	resolve := func(hooks ...genaiProxy.PreRequestHook) error {
		req := w.request("acme/gpt")
		req.Metadata = map[string]any{}
		for _, hook := range hooks {
			result, err := hook.PreRequest(ctx, req)
			require.NoError(t, err)
			require.Nil(t, result)
		}
		_, _, err := router.ResolveModel(ctx, req)
		return err
	}
	require.Error(t, resolve())
	require.NoError(t, resolve(NewOrgScopeHook(store), &SessionIDHook{}, w.hook()))
}
