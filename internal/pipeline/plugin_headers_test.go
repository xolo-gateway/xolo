package pipeline_test

import (
	"context"
	"testing"

	"github.com/xolo-gateway/xolo/internal/pipeline/pipelinetest"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// TestPipeline_PluginReceivesHeadersJSON asserts that a plugin node reads the
// allowed request headers of its execution context in its RequestContext.
func TestPipeline_PluginReceivesHeadersJSON(t *testing.T) {
	const headers = `{"X-Xolo-Project":"xolo-gateway/xolo"}`

	var captured string
	capturePlugin := &pipelinetest.PluginClient{
		PreRequestFunc: func(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
			captured = in.GetCtx().GetHeadersJson()
			return &proto.PreRequestOutput{Allowed: true}, nil
		},
	}
	plugins := pipelinetest.NewPluginProvider().
		Register("capture", pipelinetest.PreRequestDescriptor("capture"), capturePlugin)

	graph := pipelinetest.NewGraph().
		Generator("gen").
		Plugin("capture", "capture").
		ModelWithProxy("mdl", "org/gpt4").
		Sink("sink").
		Edge("gen", "request", "capture", "request").
		Edge("capture", "request", "mdl", "request").
		Edge("mdl", "response", "sink", "response").
		Build()

	h := pipelinetest.New(
		pipelinetest.WithPlugins(plugins),
		pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/gpt4", "ok")),
	)
	ec := pipelinetest.NewExecutionContext(pipelinetest.WithBodyJSON(`{"model":"m","messages":[]}`))
	ec.HeadersJSON = headers

	if _, err := h.Run(context.Background(), graph, ec); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if captured != headers {
		t.Fatalf("RequestContext.HeadersJson = %q, want %q", captured, headers)
	}
}
