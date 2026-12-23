package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/pipeline"
	"github.com/xolo-gateway/xolo/internal/pipeline/pipelinetest"
	"github.com/xolo-gateway/xolo/internal/plugin"
)

// A plugin of a personal virtual model calling a model through the host is
// held to the access of the request it serves: a model off the API is refused,
// as when the request names it.
func TestCompleteHoldsThePluginToTheRequestsAccess(t *testing.T) {
	w := newTeamsWorld(t)
	w.unpublish("mistral")
	access := newRequestModelAccess(w.org, "", "", teamsOrgStore{w: w}, teamsProviderStore{w: w}, w.vms)
	req := plugin.ModelCompletionRequest{
		OrgID:     w.org.ID(),
		UserID:    w.user.ID(),
		ProxyName: "mistral",
		Messages:  []plugin.ChatMessage{{Role: "user", Content: "Classify this."}},
	}

	req.Access = access
	_, err := w.adapter().Complete(w.orgWide(), req)
	var denied *pipeline.ModelAccessError
	require.ErrorAs(t, err, &denied)

	// Without access to hold it to, a plugin of a delegating graph reaches
	// the model: the call only fails upstream, the world having none.
	req.Access = nil
	_, err = w.adapter().Complete(w.orgWide(), req)
	require.Error(t, err)
	require.NotErrorAs(t, err, &denied)
}

// The models handed to the plugins of a personal virtual model leave out those
// off the API; a delegating graph still hands its static references.
func TestPluginModelListsLeaveOutTheModelsOffTheAPI(t *testing.T) {
	w := newTeamsWorld(t)
	w.unpublish("mistral")
	a := w.adapter()
	access := newRequestModelAccess(w.org, "", "", teamsOrgStore{w: w}, teamsProviderStore{w: w}, w.vms)

	personal := a.withProtoLists(w.orgWide(), pipeline.ExecutionContext{Access: access}, w.org.ID())
	require.Equal(t, []string{"gpt"}, protoModelNames(personal))

	graph := pipelinetest.NewGraph().Generator("in").ModelWithProxy("m", "mistral").Sink("out").
		Edge("in", "request", "m", "request").Edge("m", "response", "out", "response").Build()
	delegating := a.withProtoLists(w.orgWide(), pipeline.ExecutionContext{Access: access, OrgSlug: w.org.Slug()}.Delegating(graph), w.org.ID())
	require.ElementsMatch(t, []string{"gpt", "mistral"}, protoModelNames(delegating))
}

func protoModelNames(ec pipeline.ExecutionContext) []string {
	names := make([]string, 0, len(ec.ProtoModels))
	for _, m := range ec.ProtoModels {
		names = append(names, m.ProxyName)
	}
	return names
}

// tenantOrgStore holds a second organization, "beta", found by its slug only
// within a tenant, as the gorm store filters on tenant_id.
type tenantOrgStore struct {
	teamsOrgStore
	beta model.Organization
}

func (s tenantOrgStore) GetOrgBySlug(ctx context.Context, tenantID model.TenantID, slug string) (model.Organization, error) {
	if slug == s.beta.Slug() && tenantID != "" {
		return s.beta, nil
	}
	return s.teamsOrgStore.GetOrgBySlug(ctx, tenantID, slug)
}

// betaModelStore serves the models of both organizations: beta holds a model
// "qwen" and acme a same-named one.
type betaModelStore struct {
	teamsProviderStore
	beta      model.Organization
	betaModel model.LLMModel
}

func (s betaModelStore) GetLLMModelByProxyName(ctx context.Context, orgID model.OrgID, name string) (model.LLMModel, error) {
	if orgID == s.beta.ID() && name == s.betaModel.ProxyName() {
		return s.betaModel, nil
	}
	return s.teamsProviderStore.GetLLMModelByProxyName(ctx, orgID, name)
}

// ResolveNamedModel, which serves the model_fallback admission, reads a name
// exactly as ResolveRealModel does: a bare name is local to the requesting
// org, a qualified one resolves in the org it names when the user belongs to
// it, and a name of another org the user does not belong to resolves to no
// model (never to the requester's same-named model).
func TestResolveNamedModel_ReadsNamesLikeResolveRealModel(t *testing.T) {
	w := newTeamsWorld(t)
	beta := model.NewOrganization(testTenantID, "beta", "Beta", "")
	betaModel := model.NewLLMModel(w.provider.ID(), beta.ID(), "qwen", "qwen-real", "", 0, 0)
	orgs := tenantOrgStore{teamsOrgStore: teamsOrgStore{w: w}, beta: beta}
	store := betaModelStore{teamsProviderStore: teamsProviderStore{w: w}, beta: beta, betaModel: betaModel}
	router := NewOrgModelRouter(store, orgs, teamsTestSecretKey)
	ctx := httpCtx.SetUser(context.Background(), w.user)
	ctx = httpCtx.SetTenant(ctx, model.NewTenant("default", "Default", ""))

	// A bare name is a model of the requesting organization.
	m, err := router.ResolveNamedModel(ctx, w.org.ID(), "gpt")
	require.NoError(t, err)
	require.Equal(t, w.models["gpt"].ID(), m.ID())

	// A qualified name of the requesting organization reads the same.
	m, err = router.ResolveNamedModel(ctx, w.org.ID(), "acme/mistral")
	require.NoError(t, err)
	require.Equal(t, w.models["mistral"].ID(), m.ID())

	// A qualified name of an organization the user does not belong to resolves
	// to no model, even when that organization holds a model of the name.
	_, err = router.ResolveNamedModel(ctx, w.org.ID(), "beta/qwen")
	require.Error(t, err)

	// Once the user is a member of beta, the qualified name resolves there.
	memberships := memberOrgStore{tenantOrgStore: orgs, orgs: []model.OrgID{w.org.ID(), beta.ID()}}
	router = NewOrgModelRouter(store, memberships, teamsTestSecretKey)
	m, err = router.ResolveNamedModel(ctx, w.org.ID(), "beta/qwen")
	require.NoError(t, err)
	require.Equal(t, betaModel.ID(), m.ID())

	// An unknown org segment is a local name holding a slash: read in the
	// requesting org, then dropped.
	m, err = router.ResolveNamedModel(ctx, w.org.ID(), "nosuchorg/gpt")
	require.NoError(t, err)
	require.Equal(t, w.models["gpt"].ID(), m.ID())
}

// memberOrgStore returns the given memberships, the user belonging to each
// listed org.
type memberOrgStore struct {
	tenantOrgStore
	orgs []model.OrgID
}

func (s memberOrgStore) GetUserMemberships(_ context.Context, _ model.UserID) ([]model.Membership, error) {
	memberships := make([]model.Membership, 0, len(s.orgs))
	for _, orgID := range s.orgs {
		memberships = append(memberships, model.NewMembership(s.w.user.ID(), orgID))
	}
	return memberships, nil
}

// GetUserMemberships: the world's user is a member of its organization only.
func (s tenantOrgStore) GetUserMemberships(context.Context, model.UserID) ([]model.Membership, error) {
	return []model.Membership{model.NewMembership(s.w.user.ID(), s.w.org.ID())}, nil
}

// The plugin's call to the host comes on a context without the request's
// tenant. A name of another organization the access check let through, as
// that organization holds no such model, must resolve there too, never as
// the request's own model of the same local name, withheld from the request.
func TestCompleteResolvesANameAsTheAccessCheckReadIt(t *testing.T) {
	w := newTeamsWorld(t)
	w.unpublish("mistral")
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		calls++
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write([]byte(`{"id":"c","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(upstream.Close)
	provider := model.NewProvider(w.org.ID(), "openai", "openai", upstream.URL, w.provider.APIKey(), "USD")
	provider.SetID(w.provider.ID())
	w.provider = provider

	orgs := tenantOrgStore{teamsOrgStore: teamsOrgStore{w: w}, beta: model.NewOrganization(testTenantID, "beta", "Beta", "")}
	router := NewOrgModelRouter(teamsProviderStore{w: w}, orgs, teamsTestSecretKey)
	adapter := NewPipelineHookAdapter(pipelinetest.NewPluginProvider(), w.vms, teamsPVMStore{w: w}, teamsProviderStore{w: w}, orgs, nil, router)
	access := pipeline.BindModelAccess(w.orgWide(), newRequestModelAccess(w.org, "", "", orgs, teamsProviderStore{w: w}, w.vms))

	_, err := adapter.Complete(context.Background(), plugin.ModelCompletionRequest{
		OrgID:     w.org.ID(),
		UserID:    w.user.ID(),
		ProxyName: "beta/mistral",
		Access:    access,
		Messages:  []plugin.ChatMessage{{Role: "user", Content: "Classify this."}},
	})
	require.Error(t, err)
	require.Zero(t, calls, "the request's own mistral, off the API, was reached")
}

// When the permissions of the request can not be resolved, the plugins are
// offered only what needs none: the static references of a delegating graph.
func TestPluginModelListsKeepTheDelegatedModelsWhenPermissionsFail(t *testing.T) {
	w := newTeamsWorld(t)
	w.unpublish("mistral")
	a := w.adapter()
	access := newRequestModelAccess(w.org, "", "", teamsOrgStore{w: w}, teamsProviderStore{w: w}, w.vms)
	ctx := httpCtx.SetPermissionResolver(w.orgWide(), func(context.Context, model.OrgID) (rbac.PermissionSet, error) {
		return rbac.PermissionSet{}, errors.New("store down")
	})

	personal := a.withProtoLists(ctx, pipeline.ExecutionContext{Access: access}, w.org.ID())
	require.Empty(t, protoModelNames(personal))

	graph := pipelinetest.NewGraph().Generator("in").ModelWithProxy("m", "mistral").Sink("out").
		Edge("in", "request", "m", "request").Edge("m", "response", "out", "response").Build()
	delegating := a.withProtoLists(ctx, pipeline.ExecutionContext{Access: access, OrgSlug: w.org.Slug()}.Delegating(graph), w.org.ID())
	require.Equal(t, []string{"mistral"}, protoModelNames(delegating))
}

// failingMembershipStore fails GetUserMemberships, as a store that cannot
// answer would.
type failingMembershipStore struct {
	tenantOrgStore
	err error
}

func (s failingMembershipStore) GetUserMemberships(context.Context, model.UserID) ([]model.Membership, error) {
	return nil, s.err
}

// A store failure answering the membership check must propagate as the
// technical error it is, never be told to the client as "not available", while
// a denial of membership stays a model refusal.
func TestResolveNamedModel_TellsAMembershipStoreFailureFromADenial(t *testing.T) {
	w := newTeamsWorld(t)
	beta := model.NewOrganization(testTenantID, "beta", "Beta", "")
	betaModel := model.NewLLMModel(w.provider.ID(), beta.ID(), "qwen", "qwen-real", "", 0, 0)
	orgs := tenantOrgStore{teamsOrgStore: teamsOrgStore{w: w}, beta: beta}
	store := betaModelStore{teamsProviderStore: teamsProviderStore{w: w}, beta: beta, betaModel: betaModel}
	ctx := httpCtx.SetUser(context.Background(), w.user)
	ctx = httpCtx.SetTenant(ctx, model.NewTenant("default", "Default", ""))

	storeErr := errors.New("database is down")
	router := NewOrgModelRouter(store, failingMembershipStore{tenantOrgStore: orgs, err: storeErr}, teamsTestSecretKey)
	_, err := router.ResolveNamedModel(ctx, w.org.ID(), "beta/qwen")
	require.Error(t, err)
	require.ErrorIs(t, err, storeErr, "the store failure must propagate")
	require.NotErrorIs(t, err, model.ErrModelNotAvailable, "a store failure is not a model refusal")

	// Without membership in beta, the same name is a refusal of the model.
	router = NewOrgModelRouter(store, orgs, teamsTestSecretKey)
	_, err = router.ResolveNamedModel(ctx, w.org.ID(), "beta/qwen")
	require.ErrorIs(t, err, model.ErrModelNotAvailable)
}

// A context without an authenticated user is a propagation failure, not a
// denial of membership: it must not be reported as a model refusal.
func TestResolveNamedModel_MissingUserIsNotAModelRefusal(t *testing.T) {
	w := newTeamsWorld(t)
	beta := model.NewOrganization(testTenantID, "beta", "Beta", "")
	betaModel := model.NewLLMModel(w.provider.ID(), beta.ID(), "qwen", "qwen-real", "", 0, 0)
	orgs := tenantOrgStore{teamsOrgStore: teamsOrgStore{w: w}, beta: beta}
	store := betaModelStore{teamsProviderStore: teamsProviderStore{w: w}, beta: beta, betaModel: betaModel}
	router := NewOrgModelRouter(store, orgs, teamsTestSecretKey)
	ctx := httpCtx.SetTenant(context.Background(), model.NewTenant("default", "Default", ""))

	_, err := router.ResolveNamedModel(ctx, w.org.ID(), "beta/qwen")
	require.Error(t, err)
	require.NotErrorIs(t, err, model.ErrModelNotAvailable, "a missing user is not a model refusal")
}
