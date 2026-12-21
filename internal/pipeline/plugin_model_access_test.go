package pipeline_test

import (
	"context"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/pipeline"
	"github.com/xolo-gateway/xolo/internal/pipeline/pipelinetest"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

type requestValueKey struct{}

// valueAccess grants a model only when the context it is checked on carries
// the request's value: the access of a request reads its permissions there.
type valueAccess struct{}

func (valueAccess) CanUse(ctx context.Context, name string) (bool, error) {
	return ctx.Value(requestValueKey{}) == "request" && name == "small", nil
}

// pluginAccessRun runs a graph whose plugin node records the access its calls
// to the host would be held to, on the forward and the backward pass, each
// checked on a context that carries none of the request's values, as the
// plugin's call to the host does.
func pluginAccessRun(t *testing.T, ec func(*model.PipelineGraph) pipeline.ExecutionContext) (forward, backward pipeline.ModelAccess) {
	t.Helper()
	client := &pipelinetest.PluginClient{
		PreRequestFunc: func(ctx context.Context, _ *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
			forward = pipeline.PluginModelAccess(ctx)
			return &proto.PreRequestOutput{Allowed: true}, nil
		},
		PostResponseFunc: func(ctx context.Context, _ *proto.PostResponseInput) (*proto.PostResponseOutput, error) {
			backward = pipeline.PluginModelAccess(ctx)
			return &proto.PostResponseOutput{}, nil
		},
	}
	desc := &proto.PluginDescriptor{Name: "classifier", Capabilities: []proto.PluginDescriptor_Capability{
		proto.PluginDescriptor_PRE_REQUEST, proto.PluginDescriptor_POST_RESPONSE,
	}}
	graph := pipelinetest.NewGraph().
		Generator("gen").
		Plugin("classify", "classifier").
		ModelWithProxy("mdl", "small").
		Sink("sink").
		Edge("gen", "request", "classify", "request").
		Edge("classify", "request", "mdl", "request").
		Edge("mdl", "response", "sink", "response").
		Build()
	h := pipelinetest.New(
		pipelinetest.WithPlugins(pipelinetest.NewPluginProvider().Register("classifier", desc, client)),
		pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("small", "ok")),
	)
	ctx := context.WithValue(t.Context(), requestValueKey{}, "request")
	if _, err := h.Run(ctx, graph, ec(graph)); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	return forward, backward
}

// A plugin of a personal virtual model reaches only the models the request may
// use itself, on both passes, checked with the request's values.
func TestPluginModelAccess_PersonalGraphHoldsThePluginToTheRequest(t *testing.T) {
	forward, backward := pluginAccessRun(t, func(*model.PipelineGraph) pipeline.ExecutionContext {
		ec := pipelinetest.NewExecutionContext()
		ec.Access = valueAccess{}
		return ec
	})
	for pass, access := range map[string]pipeline.ModelAccess{"forward": forward, "backward": backward} {
		if access == nil {
			t.Fatalf("%s pass: no access carried, want the request's", pass)
		}
		bare := context.Background()
		if ok, err := access.CanUse(bare, "small"); err != nil || !ok {
			t.Errorf("%s pass: CanUse(small) = %v, %v; want true, read with the request's values", pass, ok, err)
		}
		if ok, _ := access.CanUse(bare, "big"); ok {
			t.Errorf("%s pass: CanUse(big) = true, want false", pass)
		}
	}
}

// A plugin of an organization virtual model or a middleware is delegated, as
// its author configured the node and the models it calls.
func TestPluginModelAccess_DelegatingGraphHoldsThePluginToNone(t *testing.T) {
	forward, backward := pluginAccessRun(t, func(graph *model.PipelineGraph) pipeline.ExecutionContext {
		ec := pipelinetest.NewExecutionContext()
		ec.Access = valueAccess{}
		return ec.Delegating(graph)
	})
	if forward != nil || backward != nil {
		t.Errorf("access = %v, %v; want none in a delegating graph", forward, backward)
	}
}
