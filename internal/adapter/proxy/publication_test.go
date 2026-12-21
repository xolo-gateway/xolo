package proxy

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/pipeline/pipelinetest"
)

// unpublish takes a model of the world off the API.
func (w *teamsWorld) unpublish(name string) {
	w.models[name].(*model.BaseLLMModel).SetPublished(false)
}

// orgWide is a caller who can use every model of the organization.
func (w *teamsWorld) orgWide() context.Context {
	ctx := w.ctx([]string{string(rbac.PermModelUseOrg), string(rbac.PermModelUseVirtual), string(rbac.PermPersonalVMCreate)}, nil, nil)
	return context.WithValue(ctx, contextKeyOrgID, string(w.org.ID()))
}

func requireNotFound(t *testing.T, err error, name string) {
	t.Helper()
	var apiErr *genaiProxy.APIError
	require.ErrorAs(t, err, &apiErr, name)
	require.Equal(t, http.StatusNotFound, apiErr.StatusCode, name)
	require.Equal(t, "model_not_found", apiErr.Code, name)
}

func modelIDs(infos []genaiProxy.ModelInfo) []string {
	ids := make([]string, 0, len(infos))
	for _, info := range infos {
		ids = append(ids, info.ID)
	}
	return ids
}

// An LLM model off the API is neither listed nor callable by its name, even
// by a caller who may use every model: the answer is the one for an unknown
// model (#329).
func TestUnpublishedLLMModelIsOffTheAPI(t *testing.T) {
	w := newTeamsWorld(t)
	w.unpublish("gpt")
	router := NewOrgModelRouter(teamsProviderStore{w: w}, teamsOrgStore{w: w}, teamsTestSecretKey)
	ctx := w.orgWide()

	_, _, err := router.ResolveModel(ctx, w.request("acme/gpt"))
	requireNotFound(t, err, "acme/gpt")
	_, _, err = router.ResolveModel(ctx, w.request("acme/mistral"))
	require.NoError(t, err, "a published model is still served")

	infos, err := router.ListModels(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"acme/mistral"}, modelIDs(infos))
}

// An organization virtual model still reaches an LLM model off the API, and
// another virtual model off the API.
func TestVirtualModelReachesUnpublishedModels(t *testing.T) {
	w := newTeamsWorld(t)
	w.unpublish("gpt")
	inner := model.NewVirtualModel(w.org.ID(), "inner", "")
	inner.SetPublished(false)
	inner.SetGraph(pipelinetest.NewGraph().Generator("in").ModelWithProxy("m", "gpt").Sink("out").
		Edge("in", "request", "m", "request").Edge("m", "response", "out", "response").Build())
	w.vms.Add(inner)
	front := model.NewVirtualModel(w.org.ID(), "front", "")
	front.SetGraph(pipelinetest.NewGraph().Generator("in").ModelWithProxy("m", "inner").Sink("out").
		Edge("in", "request", "m", "request").Edge("m", "response", "out", "response").Build())
	w.vms.Add(front)
	ctx := w.orgWide()

	req := w.request("acme/front")
	result, err := w.adapter().PreRequest(ctx, req)
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, string(w.models["gpt"].ID()), string(ModelIDFromMeta(req.Metadata)))
}

// A virtual model off the API is neither listed nor callable by its name:
// the pipeline leaves it to the router, which knows no model of that name.
func TestUnpublishedVirtualModelIsOffTheAPI(t *testing.T) {
	w := newTeamsWorld(t)
	for _, name := range []string{"hidden", "shown"} {
		vm := model.NewVirtualModel(w.org.ID(), name, "")
		vm.SetPublished(name == "shown")
		vm.SetGraph(pipelinetest.NewGraph().Generator("in").ModelWithProxy("m", "gpt").Sink("out").
			Edge("in", "request", "m", "request").Edge("m", "response", "out", "response").Build())
		w.vms.Add(vm)
	}
	router := NewOrgModelRouter(teamsProviderStore{w: w}, teamsOrgStore{w: w}, teamsTestSecretKey)
	ctx := w.orgWide()

	req := w.request("acme/hidden")
	result, err := w.adapter().PreRequest(ctx, req)
	require.NoError(t, err)
	require.Nil(t, result, "left to the router")
	_, _, err = router.ResolveModel(ctx, req)
	requireNotFound(t, err, "acme/hidden")

	infos, err := w.adapter().ListModels(ctx)
	require.NoError(t, err)
	require.Contains(t, modelIDs(infos), "acme/shown")
	require.NotContains(t, modelIDs(infos), "acme/hidden")
}

// A personal virtual model reaches what its owner can call by name: a model
// off the API is refused, as are the names a node picks at run time.
func TestPersonalVirtualModelCannotReachUnpublishedModels(t *testing.T) {
	w := newTeamsWorld(t)
	w.unpublish("gpt")
	pvm := model.NewPersonalVirtualModel(w.user.ID(), "mine", "")
	pvm.SetGraph(pipelinetest.NewGraph().Generator("in").ModelWithProxy("m", "acme/gpt").Sink("out").
		Edge("in", "request", "m", "request").Edge("m", "response", "out", "response").Build())
	w.pvms["mine"] = pvm

	result, err := w.adapter().PreRequest(w.orgWide(), w.request("~/mine"))
	require.NoError(t, err)
	require.Equal(t, "model_forbidden", errorCode(t, result))
}

// A middleware applying to a model off the API does not take over a direct
// call to it: the router answers as for an unknown model.
func TestMiddlewareLeavesUnpublishedModelsToTheRouter(t *testing.T) {
	w := newTeamsWorld(t)
	w.unpublish("gpt")
	hidden := model.NewVirtualModel(w.org.ID(), "hidden", "")
	hidden.SetPublished(false)
	hidden.SetGraph(pipelinetest.NewGraph().Generator("in").ModelWithProxy("m", "mistral").Sink("out").
		Edge("in", "request", "m", "request").Edge("m", "response", "out", "response").Build())
	w.vms.Add(hidden)
	mw := model.NewMiddleware(w.org.ID(), "audit", "")
	mw.SetEnabled(true)
	mw.SetAppliesToAll(true)
	mw.SetGraph(pipelinetest.NewGraph().Generator("in").ModelPassthrough("m").Sink("out").
		Edge("in", "request", "m", "request").Edge("m", "response", "out", "response").Build())
	router := NewOrgModelRouter(teamsProviderStore{w: w}, teamsOrgStore{w: w}, teamsTestSecretKey)
	adapter := NewPipelineHookAdapter(pipelinetest.NewPluginProvider(), w.vms, teamsPVMStore{w: w}, teamsProviderStore{w: w},
		teamsOrgStore{w: w}, teamsMiddlewareStore{mws: []model.Middleware{mw}}, router)
	ctx := w.orgWide()

	for _, name := range []string{"acme/gpt", "acme/hidden"} {
		req := w.request(name)
		result, err := adapter.PreRequest(ctx, req)
		require.NoError(t, err, name)
		require.Nil(t, result, "%s: left to the router", name)
		_, _, err = router.ResolveModel(ctx, req)
		requireNotFound(t, err, name)
	}
}
