package pipeline_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/bornholm/genai/llm"
	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/pipeline"
	"github.com/xolo-gateway/xolo/internal/pipeline/pipelinetest"
)

// spansOf returns the spans of kind, in the order they were opened.
func spansOf(tracer *pipelinetest.Tracer, kind model.TraceSpanKind) []model.TraceSpan {
	var spans []model.TraceSpan
	for _, span := range tracer.Spans() {
		if span.Kind == kind {
			spans = append(spans, span)
		}
	}
	return spans
}

func TestStartSpan_WithoutTracerRecordsNothing(t *testing.T) {
	ctx := context.Background()
	got, span := pipeline.StartSpan(ctx, model.TraceSpanPipelineNode, "n", nil)
	if got != ctx || span != nil || span.Index() != -1 || pipeline.SpanParent(ctx) != -1 {
		t.Fatal("a context without tracer is left untouched and its span is nil")
	}
	span.End(errors.New("ignored"))
	span.EndWith(model.TraceSpanSkipped, "ignored")
}

func TestStartSpan_NestsUnderTheCurrentSpan(t *testing.T) {
	tracer := pipelinetest.NewTracer()
	ctx := pipeline.WithTracer(context.Background(), tracer)

	outerCtx, outer := pipeline.StartSpan(ctx, model.TraceSpanModelCall, "outer", nil)
	_, inner := pipeline.StartSpan(outerCtx, model.TraceSpanModelCandidate, "inner", nil)
	_, sibling := pipeline.StartSpan(ctx, model.TraceSpanModelCall, "sibling", nil)
	inner.End(nil)
	outer.End(nil)
	sibling.End(nil)

	spans := tracer.Spans()
	if spans[0].Parent != -1 || spans[1].Parent != outer.Index() || spans[2].Parent != -1 {
		t.Errorf("parents = %d, %d, %d; want -1, %d, -1", spans[0].Parent, spans[1].Parent, spans[2].Parent, outer.Index())
	}
	if pipeline.SpanParent(outerCtx) != outer.Index() {
		t.Errorf("SpanParent = %d, want %d", pipeline.SpanParent(outerCtx), outer.Index())
	}
}

// netTimeout is a network error saying it is a timeout, optionally carrying
// the HTTP error a provider answered.
type netTimeout struct{ http *llm.HTTPError }

func (netTimeout) Error() string { return "i/o timeout" }
func (netTimeout) Timeout() bool { return true }
func (e netTimeout) Unwrap() error {
	if e.http == nil {
		return nil
	}
	return e.http
}

func TestClassifyError(t *testing.T) {
	for name, c := range map[string]struct {
		err    error
		status int
		class  string
	}{
		"http":         {&llm.HTTPError{StatusCode: http.StatusBadGateway}, http.StatusBadGateway, "http_502"},
		"wrapped http": {errors.Join(errors.New("context"), &llm.HTTPError{StatusCode: 429}), 429, "http_429"},
		"deadline":     {context.DeadlineExceeded, 0, "timeout"},
		// The gateway's own timeout reaches the client as a 504 the provider
		// never sent.
		"gateway timeout": {fmt.Errorf("%w: %w", pipeline.ErrUpstreamTimeout, &llm.HTTPError{StatusCode: http.StatusGatewayTimeout}), 0, "timeout"},
		"network timeout": {netTimeout{}, 0, "timeout"},
		// A status the provider answered wins over an error that only says
		// it is a timeout.
		"timeout with a provider status":  {netTimeout{&llm.HTTPError{StatusCode: http.StatusBadGateway}}, http.StatusBadGateway, "http_502"},
		"truncated":                       {pipeline.ErrStreamTruncated, 0, "truncated"},
		"canceled with a provider status": {errors.Join(context.Canceled, &llm.HTTPError{StatusCode: http.StatusBadGateway}), http.StatusBadGateway, "http_502"},
		"canceled":                        {context.Canceled, 0, "canceled"},
		"rejected":                        {&pipeline.RejectionError{Reason: "no"}, 0, "rejected"},
		"access":                          {&pipeline.ModelAccessError{Name: "org/secret"}, 0, "access"},
		"refused":                         {&pipeline.ModelRefusalError{NodeID: "fb", Response: &genaiProxy.ProxyResponse{StatusCode: http.StatusTooManyRequests}}, http.StatusTooManyRequests, "rejected"},
		"refused without response":        {&pipeline.ModelRefusalError{NodeID: "fb"}, 0, "rejected"},
		"other":                           {errors.New("connection refused to 10.0.0.1"), 0, "error"},
	} {
		t.Run(name, func(t *testing.T) {
			status, class := pipeline.ClassifyError(c.err)
			if status != c.status || class != c.class {
				t.Errorf("ClassifyError = %d, %q; want %d, %q", status, class, c.status, c.class)
			}
		})
	}
}

func blockGraph(condition string) *model.PipelineGraph {
	return pipelinetest.NewGraph().
		Generator("gen").
		Value("flag", "boolean", condition).
		Block("policy", "Hors périmètre (test).").
		ModelWithProxy("mdl", "org/gpt4").
		Sink("sink").
		Edge("flag", "value", "policy", "condition").
		Edge("gen", "request", "mdl", "request").
		Edge("mdl", "response", "sink", "response").
		Build()
}

// TestTrace_ForwardAndBackwardNodes asserts that every node that ran gets a
// span per pass, that the forward execution designates the span of the node
// that resolved the model, and that the spans carry no configuration.
func TestTrace_ForwardAndBackwardNodes(t *testing.T) {
	tracer := pipelinetest.NewTracer()
	ctx := pipeline.WithTracer(context.Background(), tracer)
	h := pipelinetest.New(pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/gpt4", "réponse")))

	result, err := h.Run(ctx, blockGraph("false"), pipelinetest.NewExecutionContext())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	forward := map[string]model.TraceSpan{}
	backward := map[string]model.TraceSpan{}
	for i, span := range tracer.Spans() {
		if span.Kind != model.TraceSpanPipelineNode {
			continue
		}
		if tracer.Open(i) {
			t.Errorf("span %d (%s) left open", i, span.Attributes["node_id"])
		}
		if span.Status != model.TraceSpanOK {
			t.Errorf("node %s %s: status %q", span.Attributes["node_id"], span.Attributes["phase"], span.Status)
		}
		if len(span.Attributes) != 3 {
			t.Errorf("node %s carries %v, want node_id, node_type and phase only", span.Attributes["node_id"], span.Attributes)
		}
		switch span.Attributes["phase"] {
		case "forward":
			forward[span.Attributes["node_id"]] = span
		case "backward":
			backward[span.Attributes["node_id"]] = span
		}
	}
	for _, id := range []string{"gen", "flag", "policy", "mdl"} {
		if _, ok := forward[id]; !ok {
			t.Errorf("no forward span for node %s", id)
		}
		if _, ok := backward[id]; !ok {
			t.Errorf("no backward span for node %s", id)
		}
	}
	if _, ok := forward["sink"]; ok {
		t.Error("the sink, which the forward pass never reaches, has a span")
	}
	if span := forward["mdl"]; span.Name != string(model.NodeTypeModel) || span.Attributes["node_type"] != string(model.NodeTypeModel) {
		t.Errorf("model node span = %+v", span)
	}

	modelSpan := tracer.Spans()[result.Forward.ModelSpan]
	if modelSpan.Attributes["node_id"] != "mdl" || modelSpan.Attributes["phase"] != "forward" {
		t.Errorf("ModelSpan designates %+v, want the forward span of mdl", modelSpan)
	}
}

func TestTrace_RejectingNode(t *testing.T) {
	tracer := pipelinetest.NewTracer()
	ctx := pipeline.WithTracer(context.Background(), tracer)
	h := pipelinetest.New(pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/gpt4", "réponse")))

	result, err := h.Run(ctx, blockGraph("true"), pipelinetest.NewExecutionContext())
	if err != nil || !result.Rejected {
		t.Fatalf("Run: %v, rejected %v", err, result != nil && result.Rejected)
	}
	for _, span := range spansOf(tracer, model.TraceSpanPipelineNode) {
		if span.Attributes["node_id"] == "policy" {
			if span.Status != model.TraceSpanRejected || span.ErrorClass != "rejected" {
				t.Errorf("policy span = %+v, want rejected", span)
			}
			return
		}
	}
	t.Error("no span for the rejecting node")
}

// failingLLM fails every completion with a provider error.
type failingLLM struct{ *pipelinetest.LLMClient }

func (failingLLM) ChatCompletion(context.Context, ...llm.ChatCompletionOptionFunc) (llm.ChatCompletionResponse, error) {
	return nil, &llm.HTTPError{StatusCode: http.StatusServiceUnavailable}
}

func TestTrace_FallbackCandidates(t *testing.T) {
	tracer := pipelinetest.NewTracer()
	ctx := pipeline.WithTracer(context.Background(), tracer)
	resolver := pipelinetest.NewModelResolver().
		WithModel("org/down", failingLLM{pipelinetest.NewLLMClient("")}).
		WithResponse("org/up", "réponse")
	h := pipelinetest.New(pipelinetest.WithModelResolver(resolver))
	graph := pipelinetest.NewGraph().
		Generator("gen").
		ModelFallback("fb", "org/down", "org/up").
		Sink("sink").
		Edge("gen", "request", "fb", "request").
		Edge("fb", "response", "sink", "response").
		Build()

	if _, err := h.Run(ctx, graph, pipelinetest.NewExecutionContext()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	candidates := spansOf(tracer, model.TraceSpanModelCandidate)
	if len(candidates) != 2 {
		t.Fatalf("candidate spans = %+v, want two", candidates)
	}
	if candidates[0].Name != "org/down" || candidates[0].Status != model.TraceSpanError ||
		candidates[0].HTTPStatus != http.StatusServiceUnavailable || candidates[0].ErrorClass != "http_503" {
		t.Errorf("first candidate = %+v", candidates[0])
	}
	if candidates[1].Name != "org/up" || candidates[1].Status != model.TraceSpanOK {
		t.Errorf("second candidate = %+v", candidates[1])
	}
}

func TestTrace_ToolLoop(t *testing.T) {
	for _, stream := range []bool{false, true} {
		name := "completion"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			tracer := pipelinetest.NewTracer()
			ctx := pipeline.WithTracer(context.Background(), tracer)
			inner := &scriptedClient{responses: []*scriptedResponse{
				{toolCalls: []llm.ToolCall{llm.NewToolCall("call-1", "search", `{"q":"xolo"}`)}},
				{content: "final answer"},
			}}
			c := pipeline.NewToolLoopClient(inner, []llm.Tool{newEchoTool("search")}, 0, 0, nil)

			messages := llm.WithMessages(llm.NewMessage(llm.RoleUser, "hi"))
			if stream {
				chunks, err := c.ChatCompletionStream(ctx, messages)
				if err != nil {
					t.Fatalf("ChatCompletionStream: %v", err)
				}
				for range chunks {
				}
			} else if _, err := c.ChatCompletion(ctx, messages); err != nil {
				t.Fatalf("ChatCompletion: %v", err)
			}

			turns := spansOf(tracer, model.TraceSpanModelTurn)
			tools := spansOf(tracer, model.TraceSpanToolCall)
			if len(turns) != 2 || turns[0].Name != "1" || turns[1].Name != "2" {
				t.Errorf("turns = %+v, want rounds 1 and 2", turns)
			}
			if len(tools) != 1 || tools[0].Name != "search" || tools[0].Status != model.TraceSpanOK {
				t.Errorf("tools = %+v, want search", tools)
			}
		})
	}
}

// TestTrace_BackwardOutOfTime asserts that the nodes a backward pass skips are
// kept in the trace, marked so, with the cause of the skip.
func TestTrace_BackwardOutOfTime(t *testing.T) {
	expired := func(parent context.Context) (context.Context, context.CancelFunc) {
		return context.WithDeadline(parent, time.Now().Add(-time.Second))
	}
	for name, c := range map[string]struct {
		end   func(context.Context) (context.Context, context.CancelFunc)
		class string
	}{
		"deadline": {expired, "timeout"},
		"canceled": {func(parent context.Context) (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(parent)
			cancel()
			return ctx, cancel
		}, "canceled"},
	} {
		t.Run(name, func(t *testing.T) {
			tracer := pipelinetest.NewTracer()
			ctx, cancel := c.end(pipeline.WithTracer(context.Background(), tracer))
			defer cancel()
			engine := pipeline.NewEngine(pipeline.NewRegistry())
			exec := &pipeline.ForwardExecution{ExecutedNodes: []pipeline.ExecutedNode{
				{Node: model.PipelineNode{ID: "first", Type: model.NodeTypePlugin}},
				{Node: model.PipelineNode{ID: "second", Type: model.NodeTypePlugin}},
			}}

			if _, err := engine.RunBackward(ctx, exec, "texte", nil, false); err != nil {
				t.Fatalf("RunBackward: %v", err)
			}

			spans := spansOf(tracer, model.TraceSpanPipelineNode)
			if len(spans) != 2 {
				t.Fatalf("spans = %+v, want one per skipped node", spans)
			}
			for _, span := range spans {
				if span.Status != model.TraceSpanSkipped || span.ErrorClass != c.class || span.Attributes["phase"] != "backward" {
					t.Errorf("span = %+v, want a skipped backward node, class %q", span, c.class)
				}
			}
		})
	}
}

// TestTrace_FailingTool asserts that a tool whose run failed is recorded as a
// failure, though the model only reads about it in the tool's result.
func TestTrace_FailingTool(t *testing.T) {
	tracer := pipelinetest.NewTracer()
	ctx := pipeline.WithTracer(context.Background(), tracer)
	inner := &scriptedClient{responses: []*scriptedResponse{
		{toolCalls: []llm.ToolCall{llm.NewToolCall("call-1", "search", `{}`)}},
		{content: "final answer"},
	}}
	c := pipeline.NewToolLoopClient(inner, []llm.Tool{newFailingTool("search", &llm.HTTPError{StatusCode: http.StatusTooManyRequests})}, 0, 0, nil)

	if _, err := c.ChatCompletion(ctx, llm.WithMessages(llm.NewMessage(llm.RoleUser, "hi"))); err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}

	tools := spansOf(tracer, model.TraceSpanToolCall)
	if len(tools) != 1 || tools[0].Status != model.TraceSpanError || tools[0].ErrorClass != "http_429" {
		t.Errorf("tool spans = %+v, want the failed search", tools)
	}
}

// TestTrace_NestedPipelineDesignatesTheInnerModelNode asserts that the call to
// the model opens under the node of the innermost pipeline that resolved it,
// whose client answers, and that the nested nodes sit under the outer model
// node that ran them.
func TestTrace_NestedPipelineDesignatesTheInnerModelNode(t *testing.T) {
	tracer := pipelinetest.NewTracer()
	ctx := pipeline.WithTracer(context.Background(), tracer)
	inner := model.NewVirtualModel("test-org", "inner", "inner vm")
	inner.SetGraph(pipelinetest.NewGraph().
		Generator("gen").
		ModelFallback("fb", "org/up").
		Sink("sink").
		Edge("gen", "request", "fb", "request").
		Edge("fb", "response", "sink", "response").
		Build())
	h := pipelinetest.New(
		pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/up", "réponse")),
		pipelinetest.WithVirtualModelStore(pipelinetest.NewVirtualModelStore(inner)),
	)
	outer := pipelinetest.NewGraph().
		Generator("gen").
		ModelWithProxy("mdl", "test-org/inner").
		Sink("sink").
		Edge("gen", "request", "mdl", "request").
		Edge("mdl", "response", "sink", "response").
		Build()

	exec, err := h.Engine().RunForward(ctx, outer, pipelinetest.NewExecutionContext())
	if err != nil {
		t.Fatalf("RunForward: %v", err)
	}

	spans := tracer.Spans()
	designated := spans[exec.ModelSpan]
	if designated.Attributes["node_id"] != "fb" {
		t.Fatalf("the call opens under %+v, want the inner fallback node", designated)
	}
	if parent := spans[designated.Parent]; parent.Attributes["node_id"] != "mdl" {
		t.Errorf("the inner fallback node sits under %+v, want the outer model node", parent)
	}
}

// TestTrace_NodesNameTheirGraphAndRoutingDecisions asserts that the span of
// every node names the graph it belongs to, in both passes, and that the
// nodes that route say which way they went.
func TestTrace_NodesNameTheirGraphAndRoutingDecisions(t *testing.T) {
	tracer := pipelinetest.NewTracer()
	ctx := pipeline.WithTracer(context.Background(), tracer)
	h := pipelinetest.New(pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/gpt4", "réponse")))

	graph := pipelinetest.NewGraph().
		Generator("gen").
		Node("rollout", model.NodeTypeSample, model.SampleNodeData{Percent: 100, Key: "user"}).
		Value("yes", "boolean", "false").
		Value("no", "boolean", "true").
		Node("route", model.NodeTypeSelect, map[string]string{}).
		Block("policy", "Hors périmètre (test).").
		ModelWithProxy("mdl", "org/gpt4").
		Sink("sink").
		Edge("rollout", "selected", "route", "condition").
		Edge("yes", "value", "route", "when_true").
		Edge("no", "value", "route", "when_false").
		Edge("route", "value", "policy", "condition").
		Edge("gen", "request", "mdl", "request").
		Edge("mdl", "response", "sink", "response").
		Build()
	ref := model.PipelineGraphRef{Kind: model.PipelineGraphVirtualModel, ID: "vm-1"}
	ec := pipelinetest.NewExecutionContext()
	ec.UserID = "user-1"
	ec.Graph = ref

	if _, err := h.Run(ctx, graph, ec); err != nil {
		t.Fatalf("Run: %v", err)
	}

	byNode := map[string]model.TraceSpan{}
	for _, span := range spansOf(tracer, model.TraceSpanPipelineNode) {
		if got := span.Attributes[model.TraceAttributeGraph]; got != ref.String() {
			t.Errorf("node %s %s names graph %q, want %q", span.Attributes["node_id"], span.Attributes["phase"], got, ref)
		}
		if span.Attributes["phase"] == "forward" {
			byNode[span.Attributes["node_id"]] = span
		}
	}
	if got := byNode["rollout"].Attributes["selected"]; got != "true" {
		t.Errorf("sample selected = %q, want true", got)
	}
	if got := byNode["route"].Attributes["branch"]; got != "when_true" {
		t.Errorf("select branch = %q, want when_true", got)
	}
	if byNode["policy"].Status != model.TraceSpanOK {
		t.Errorf("the block that did not trigger ended %q", byNode["policy"].Status)
	}
}

func TestPipelineGraphRef_RoundTrip(t *testing.T) {
	ref := model.PipelineGraphRef{Kind: model.PipelineGraphMiddleware, ID: "mw:1"}
	got, ok := model.ParsePipelineGraphRef(ref.String())
	if !ok || got != ref {
		t.Errorf("ParsePipelineGraphRef(%q) = %+v, %v", ref, got, ok)
	}
	for _, bad := range []string{"", "virtual_model", "virtual_model:", "unknown:1"} {
		if _, ok := model.ParsePipelineGraphRef(bad); ok {
			t.Errorf("ParsePipelineGraphRef(%q) accepted", bad)
		}
	}
}
