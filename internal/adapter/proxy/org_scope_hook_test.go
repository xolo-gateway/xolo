package proxy

import (
	"context"
	"errors"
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
