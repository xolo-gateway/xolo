package proxy

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/pipeline/pipelinetest"
)

// virtualModelsOnly is the context of a request on a tenant exposing only
// its virtual models.
func virtualModelsOnly(ctx context.Context) context.Context {
	return httpCtx.SetTenantSettingsResolver(ctx, func(context.Context) (model.TenantSettings, error) {
		return model.TenantSettings{VirtualModelsOnly: true}, nil
	})
}

// A tenant exposing only its virtual models takes every LLM model off the
// API, published or not, while its virtual models are still listed, called,
// and reach the LLM models (#328).
func TestVirtualModelsOnlyTakesLLMModelsOffTheAPI(t *testing.T) {
	w := newTeamsWorld(t)
	vm := model.NewVirtualModel(w.org.ID(), "front", "")
	vm.SetGraph(pipelinetest.NewGraph().Generator("in").ModelWithProxy("m", "gpt").Sink("out").
		Edge("in", "request", "m", "request").Edge("m", "response", "out", "response").Build())
	w.vms.Add(vm)
	router := NewOrgModelRouter(teamsProviderStore{w: w}, teamsOrgStore{w: w}, teamsTestSecretKey)
	ctx := virtualModelsOnly(w.orgWide())

	for _, name := range []string{"acme/gpt", "acme/mistral"} {
		_, _, err := router.ResolveModel(ctx, w.request(name))
		requireNotFound(t, err, name)
	}
	infos, err := router.ListModels(ctx)
	require.NoError(t, err)
	require.Empty(t, modelIDs(infos))

	adapterInfos, err := w.adapter().ListModels(ctx)
	require.NoError(t, err)
	require.Contains(t, modelIDs(adapterInfos), "acme/front")

	req := w.request("acme/front")
	result, err := w.adapter().PreRequest(ctx, req)
	require.NoError(t, err)
	require.Nil(t, result)
	require.Equal(t, string(w.models["gpt"].ID()), string(ModelIDFromMeta(req.Metadata)))

	// Off, each model's own publication applies again.
	_, _, err = router.ResolveModel(w.orgWide(), w.request("acme/gpt"))
	require.NoError(t, err)
}

// A personal virtual model can not reach an LLM model on such a tenant: its
// owner can not call it by its name.
func TestVirtualModelsOnlyRefusesPersonalVirtualModels(t *testing.T) {
	w := newTeamsWorld(t)
	pvm := model.NewPersonalVirtualModel(w.user.ID(), "mine", "")
	pvm.SetGraph(pipelinetest.NewGraph().Generator("in").ModelWithProxy("m", "acme/gpt").Sink("out").
		Edge("in", "request", "m", "request").Edge("m", "response", "out", "response").Build())
	w.pvms["mine"] = pvm

	result, err := w.adapter().PreRequest(virtualModelsOnly(w.orgWide()), w.request("~/mine"))
	require.NoError(t, err)
	require.Equal(t, "model_forbidden", errorCode(t, result))
}

// A middleware applying to every model does not take over a direct call to
// an LLM model on such a tenant: the router answers as for an unknown model.
func TestVirtualModelsOnlyMiddlewareLeavesLLMModelsToTheRouter(t *testing.T) {
	w := newTeamsWorld(t)
	mw := model.NewMiddleware(w.org.ID(), "audit", "")
	mw.SetEnabled(true)
	mw.SetAppliesToAll(true)
	mw.SetGraph(pipelinetest.NewGraph().Generator("in").ModelPassthrough("m").Sink("out").
		Edge("in", "request", "m", "request").Edge("m", "response", "out", "response").Build())
	router := NewOrgModelRouter(teamsProviderStore{w: w}, teamsOrgStore{w: w}, teamsTestSecretKey)
	adapter := NewPipelineHookAdapter(pipelinetest.NewPluginProvider(), w.vms, teamsPVMStore{w: w}, teamsProviderStore{w: w},
		teamsOrgStore{w: w}, teamsMiddlewareStore{mws: []model.Middleware{mw}}, router)
	ctx := virtualModelsOnly(w.orgWide())

	req := w.request("acme/mistral")
	result, err := adapter.PreRequest(ctx, req)
	require.NoError(t, err)
	require.Nil(t, result, "left to the router")
	_, _, err = router.ResolveModel(ctx, req)
	requireNotFound(t, err, "acme/mistral")
}

// A settings read that fails stops a request a middleware would handle,
// instead of letting it go on without its middlewares.
func TestVirtualModelsOnlyMiddlewareRefusesOnASettingsError(t *testing.T) {
	w := newTeamsWorld(t)
	mw := model.NewMiddleware(w.org.ID(), "audit", "")
	mw.SetEnabled(true)
	mw.SetAppliesToAll(true)
	mw.SetGraph(pipelinetest.NewGraph().Generator("in").ModelPassthrough("m").Sink("out").
		Edge("in", "request", "m", "request").Edge("m", "response", "out", "response").Build())
	router := NewOrgModelRouter(teamsProviderStore{w: w}, teamsOrgStore{w: w}, teamsTestSecretKey)
	adapter := NewPipelineHookAdapter(pipelinetest.NewPluginProvider(), w.vms, teamsPVMStore{w: w}, teamsProviderStore{w: w},
		teamsOrgStore{w: w}, teamsMiddlewareStore{mws: []model.Middleware{mw}}, router)
	ctx := httpCtx.SetTenantSettingsResolver(w.orgWide(), func(context.Context) (model.TenantSettings, error) {
		return model.TenantSettings{}, errors.New("database unavailable")
	})

	result, err := adapter.PreRequest(ctx, w.request("acme/mistral"))
	require.NoError(t, err)
	require.Equal(t, "pipeline_error", errorCode(t, result))
}
