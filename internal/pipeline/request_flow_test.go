package pipeline_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/pipeline"
	"github.com/xolo-gateway/xolo/internal/pipeline/pipelinetest"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

const (
	flowRaw       = `[{"role":"user","content":"Jean"}]`
	flowRewritten = `[{"role":"user","content":"ANON"}]`
	flowBody      = `{"messages":` + flowRaw + `,"temperature":0.7}`
)

type flowEdge struct{ source, sourcePort, target, targetPort string }

// flowRun is what the probe nodes read and what the model would receive.
type flowRun struct {
	messages map[string]string
	bodies   map[string]string
	final    string
	err      error
}

// runFlow runs a graph of a generator, a "rewriter" replacing the messages
// with flowRewritten, two probes recording what they read, "guard" and
// "second", and a model, wired by edges in the given order.
func runFlow(t *testing.T, ec pipeline.ExecutionContext, edges ...flowEdge) flowRun {
	t.Helper()
	run := flowRun{messages: map[string]string{}, bodies: map[string]string{}}
	probe := &pipelinetest.PluginClient{PreRequestFunc: func(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
		run.messages[in.GetCtx().GetNodeId()] = pluginsdk.PreRequestMessages(in)
		run.bodies[in.GetCtx().GetNodeId()] = in.GetModel()
		return &proto.PreRequestOutput{Allowed: true}, nil
	}}
	plugins := pipelinetest.NewPluginProvider().
		Register("rewriter", pipelinetest.PreRequestDescriptor("rewriter"), pipelinetest.ModifiedMessages(flowRewritten)).
		Register("probe", pipelinetest.PreRequestDescriptor("probe"), probe)

	b := pipelinetest.NewGraph().Generator("gen")
	added := map[string]bool{}
	for _, e := range edges {
		for _, id := range []string{e.source, e.target} {
			if added[id] {
				continue
			}
			added[id] = true
			switch id {
			case "rewriter":
				b = b.Plugin(id, "rewriter")
			case "guard", "second":
				b = b.Plugin(id, "probe")
			}
		}
	}
	b = b.ModelWithProxy("mdl", "org/m").Sink("sink")
	for _, e := range edges {
		b = b.Edge(e.source, e.sourcePort, e.target, e.targetPort)
	}
	graph := b.Edge("mdl", "response", "sink", "response").Build()

	h := pipelinetest.New(
		pipelinetest.WithPlugins(plugins),
		pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/m", "ok")),
	)
	exec, err := h.Engine().RunForward(context.Background(), graph, ec)
	run.err = err
	if exec != nil {
		run.final = exec.FinalMessagesJSON
	}
	return run
}

func flowEC() pipeline.ExecutionContext {
	return pipelinetest.NewExecutionContext(
		pipelinetest.WithBodyJSON(flowBody),
		pipelinetest.WithMessagesJSON(flowRaw),
	)
}

func request(source, target string) flowEdge {
	return flowEdge{source, "request", target, "request"}
}

// A node reads the request its edge brings, whatever the order in which the
// edges were drawn (#73).
func TestRequestFlow_SideNodeReadsItsEdge(t *testing.T) {
	for name, edges := range map[string][]flowEdge{
		"guard edge first":    {request("gen", "guard"), request("gen", "rewriter"), request("rewriter", "mdl")},
		"rewriter edge first": {request("gen", "rewriter"), request("rewriter", "mdl"), request("gen", "guard")},
	} {
		t.Run(name, func(t *testing.T) {
			run := runFlow(t, flowEC(), edges...)
			if run.err != nil {
				t.Fatal(run.err)
			}
			if got := run.messages["guard"]; got != flowRaw {
				t.Errorf("guard messages = %s, want the original ones", got)
			}
			if got := run.bodies["guard"]; got != flowBody {
				t.Errorf("guard body = %s, want the original one", got)
			}
			if run.final != flowRewritten {
				t.Errorf("model messages = %s, want the rewritten ones", run.final)
			}
		})
	}
}

// Two edges bringing a request to the same input are refused, whatever the
// order in which they were drawn: the node would read the last one.
func TestRequestFlow_RefusesTwoEdgesIntoOneInput(t *testing.T) {
	for name, edges := range map[string][]flowEdge{
		"generator edge first": {request("gen", "guard"), request("rewriter", "guard"), request("gen", "rewriter"), request("rewriter", "mdl")},
		"rewriter edge first":  {request("gen", "rewriter"), request("rewriter", "guard"), request("gen", "guard"), request("rewriter", "mdl")},
	} {
		t.Run(name, func(t *testing.T) {
			run := runFlow(t, flowEC(), edges...)
			if run.err == nil || !strings.Contains(run.err.Error(), "node guard receives a request on its request input") {
				t.Fatalf("err = %v, want the two edges into guard refused", run.err)
			}
			if len(run.messages) != 0 {
				t.Errorf("nodes ran: %v, want none", run.messages)
			}
		})
	}
}

// When the two edges come from one node, the refusal names their source ports,
// so that the operator knows which one to remove.
func TestRequestFlow_RefusalNamesTheSourcePorts(t *testing.T) {
	run := runFlow(t, flowEC(),
		request("gen", "rewriter"),
		request("rewriter", "guard"),
		flowEdge{"rewriter", "messages_json", "guard", "request"},
		request("rewriter", "mdl"))
	if run.err == nil || !strings.Contains(run.err.Error(), "from both rewriter.request and rewriter.messages_json") {
		t.Fatalf("err = %v, want the two source ports of rewriter named", run.err)
	}
}

// Downstream of a rewrite, through a node that rewrites nothing too, neither
// the messages nor the body hold the original text.
func TestRequestFlow_DownstreamOfRewrite(t *testing.T) {
	run := runFlow(t, flowEC(),
		request("gen", "rewriter"), request("rewriter", "guard"), request("guard", "second"), request("second", "mdl"))
	if run.err != nil {
		t.Fatal(run.err)
	}
	for _, id := range []string{"guard", "second"} {
		if got := run.messages[id]; got != flowRewritten {
			t.Errorf("%s messages = %s, want the rewritten ones", id, got)
		}
		if got := run.bodies[id]; strings.Contains(got, "Jean") || !strings.Contains(got, `"temperature":0.7`) {
			t.Errorf("%s body = %s, want the rewritten messages and the other fields", id, got)
		}
	}
	if run.final != flowRewritten {
		t.Errorf("model messages = %s, want the rewritten ones", run.final)
	}
}

// On the Messages route the host folds the top-level system prompt into the
// messages: a side node reads it there, and a rewritten body no longer holds
// the field, which would carry the original prompt.
func TestRequestFlow_MessagesRouteSystemPrompt(t *testing.T) {
	folded := `[{"role":"system","content":"secret"},{"role":"user","content":"Jean"}]`
	ec := pipelinetest.NewExecutionContext(
		pipelinetest.WithBodyJSON(`{"system":"secret","messages":`+flowRaw+`}`),
		pipelinetest.WithMessagesJSON(folded),
	)
	run := runFlow(t, ec,
		request("gen", "rewriter"), request("rewriter", "second"), request("second", "mdl"), request("gen", "guard"))
	if run.err != nil {
		t.Fatal(run.err)
	}
	if got := run.messages["guard"]; got != folded {
		t.Errorf("guard messages = %s, want %s", got, folded)
	}
	if got := run.bodies["second"]; strings.Contains(got, "secret") {
		t.Errorf("body downstream of the rewrite = %s, still holds the system prompt", got)
	}
}

// A rewrite that does not reach the model is refused: the model would
// otherwise receive, silently, what a pseudonymizer exists to hide.
func TestRequestFlow_RefusesRewriteOffTheModelPath(t *testing.T) {
	for name, edges := range map[string][]flowEdge{
		"dead end":            {request("gen", "rewriter"), request("gen", "mdl")},
		"feeds a side node":   {request("gen", "rewriter"), request("rewriter", "guard"), request("gen", "mdl")},
		"model not connected": {request("gen", "rewriter"), {"rewriter", "other", "mdl", "model_name"}},
	} {
		t.Run(name, func(t *testing.T) {
			run := runFlow(t, flowEC(), edges...)
			if run.err == nil {
				t.Fatalf("graph accepted, the model would receive %s", run.final)
			}
			if !strings.Contains(run.err.Error(), "rewriter") {
				t.Errorf("error does not name the node to rewire: %v", run.err)
			}
		})
	}
}

// Ports declared in a node's configuration, as script-processor does, carry
// the request under any name.
func TestRequestFlow_ConfiguredPortNames(t *testing.T) {
	var got string
	plugins := pipelinetest.NewPluginProvider().
		Register("rewriter", pipelinetest.PreRequestDescriptor("rewriter"), pipelinetest.ModifiedMessages(flowRewritten)).
		Register("probe", pipelinetest.PreRequestDescriptor("probe"), &pipelinetest.PluginClient{
			PreRequestFunc: func(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
				inputs, err := pluginsdk.PreRequestInputs(in)
				if err != nil {
					return nil, err
				}
				got, _ = inputs["incoming"].(string)
				return &proto.PreRequestOutput{Allowed: true}, nil
			},
		})
	graph := pipelinetest.NewGraph().
		Generator("gen").
		Plugin("rewriter", "rewriter").
		Plugin("probe", "probe").
		ModelWithProxy("mdl", "org/m").
		Sink("sink").
		Edge("gen", "request", "rewriter", "source").
		Edge("rewriter", "filtered", "probe", "incoming").
		Edge("probe", "out", "mdl", "request").
		Edge("mdl", "response", "sink", "response").
		Build()
	ports := func(in, out string) []byte {
		return []byte(`{"pluginName":"` + map[string]string{"source": "rewriter", "incoming": "probe"}[in] +
			`","config":{"inputs":[{"name":"` + in + `","portType":"request"}],"outputs":[{"name":"` + out + `","portType":"request"}]}}`)
	}
	for i := range graph.Nodes {
		switch graph.Nodes[i].ID {
		case "rewriter":
			graph.Nodes[i].Data = ports("source", "filtered")
		case "probe":
			graph.Nodes[i].Data = ports("incoming", "out")
		}
	}
	h := pipelinetest.New(pipelinetest.WithPlugins(plugins),
		pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/m", "ok")))
	exec, err := h.Engine().RunForward(context.Background(), graph, flowEC())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "ANON") || strings.Contains(got, "Jean") {
		t.Errorf("incoming port = %s, want the rewritten body", got)
	}
	if exec.FinalMessagesJSON != flowRewritten {
		t.Errorf("model messages = %s, want the rewritten ones", exec.FinalMessagesJSON)
	}
}

// A nested pipeline starts from the request entering its model node, and the
// model receives what the nested pipeline made of it.
func TestRequestFlow_NestedPipeline(t *testing.T) {
	var messages, body string
	plugins := pipelinetest.NewPluginProvider().
		Register("rewriter", pipelinetest.PreRequestDescriptor("rewriter"), pipelinetest.ModifiedMessages(flowRewritten)).
		Register("probe", pipelinetest.PreRequestDescriptor("probe"), &pipelinetest.PluginClient{
			PreRequestFunc: func(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
				messages, body = pluginsdk.PreRequestMessages(in), in.GetModel()
				return &proto.PreRequestOutput{Allowed: true}, nil
			},
		})
	inner := pipelinetest.NewGraph().Generator("gen").Plugin("probe", "probe").ModelWithProxy("mdl", "org/m").Sink("sink").
		Edge("gen", "request", "probe", "request").
		Edge("gen", "request", "mdl", "request").
		Edge("mdl", "response", "sink", "response").Build()
	vm := model.NewVirtualModel("test-org", "inner", "")
	vm.SetGraph(inner)
	outer := pipelinetest.NewGraph().Generator("gen").Plugin("rewriter", "rewriter").ModelWithProxy("mdl", "test-org/inner").Sink("sink").
		Edge("gen", "request", "rewriter", "request").
		Edge("rewriter", "request", "mdl", "request").
		Edge("mdl", "response", "sink", "response").Build()
	h := pipelinetest.New(pipelinetest.WithPlugins(plugins),
		pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/m", "ok")),
		pipelinetest.WithVirtualModelStore(pipelinetest.NewVirtualModelStore(vm)))
	exec, err := h.Engine().RunForward(context.Background(), outer, flowEC())
	if err != nil {
		t.Fatal(err)
	}
	if messages != flowRewritten || strings.Contains(body, "Jean") {
		t.Errorf("nested node read messages %s and body %s, want the rewritten ones", messages, body)
	}
	if exec.FinalMessagesJSON != flowRewritten {
		t.Errorf("model messages = %s, want the rewritten ones", exec.FinalMessagesJSON)
	}
}

// An llm-classifier beside the pseudonymizer sends the original text to its
// own model: the graph runs, with a warning, since that model may be local.
func TestRequestFlow_WarnsRawClassifier(t *testing.T) {
	for source, warned := range map[string]bool{"gen": true, "pseudo": false} {
		t.Run(source, func(t *testing.T) {
			logs := captureLogs(t)
			graph := pipelinetest.NewGraph().Generator("gen").
				Plugin("pseudo", "pseudonymizer").Plugin("cls", "llm-classifier").
				ModelWithProxy("mdl", "org/m").Sink("sink").
				Edge("gen", "request", "pseudo", "request").
				Edge(source, "request", "cls", "request").
				Edge("pseudo", "request", "mdl", "request").
				Edge("mdl", "response", "sink", "response").Build()
			h := pipelinetest.New(
				pipelinetest.WithPlugins(pipelinetest.NewPluginProvider().
					Register("pseudonymizer", pipelinetest.PreRequestDescriptor("pseudonymizer"), pipelinetest.ModifiedMessages(flowRewritten)).
					Register("llm-classifier", pipelinetest.PreRequestDescriptor("llm-classifier"), &pipelinetest.PluginClient{
						PreRequestFunc: func(context.Context, *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
							return &proto.PreRequestOutput{Allowed: true}, nil
						},
					})),
				pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/m", "ok")))
			if _, err := h.Engine().RunForward(context.Background(), graph, flowEC()); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(logs.String(), "node=cls"); got != warned {
				t.Errorf("warned = %v, want %v; logs: %s", got, warned, logs.String())
			}
		})
	}
}

// A plugin emitting a rewritten body alone rewrites the messages too: what the
// port carries is what the model receives.
func TestRequestFlow_EmittedBodyAlone(t *testing.T) {
	folded := `[{"role":"system","content":"secret"},{"role":"user","content":"Jean"}]`
	for name, tc := range map[string]struct {
		body, messages, emitted, want string
		offPath, refused              bool
	}{
		"rewritten":                        {flowBody, flowRaw, `{"messages":` + flowRewritten + `}`, flowRewritten, false, false},
		"rewritten off the model path":     {flowBody, flowRaw, `{"messages":` + flowRewritten + `}`, "", true, true},
		"same messages off the model path": {flowBody, flowRaw, `{"messages": [ {"content":"Jean","role":"user"} ]}`, flowRaw, true, false},
		"not a request body":               {flowBody, flowRaw, `hello`, flowRaw, false, false},
		"system prompt of the Messages route": {
			`{"system":"secret","messages":` + flowRaw + `}`, folded,
			`{"system":"hidden","messages":` + flowRewritten + `}`,
			`[{"content":"hidden","role":"system"},{"role":"user","content":"ANON"}]`, false, false,
		},
		"system prompt the request did not have": {
			flowBody, flowRaw, `{"system":"policy","messages":` + flowRaw + `}`,
			`[{"content":"policy","role":"system"},{"role":"user","content":"Jean"}]`, false, false,
		},
		"system prompt the request did not have, off the model path": {
			flowBody, flowRaw, `{"system":"policy","messages":` + flowRaw + `}`, "", true, true,
		},
		// The chat completions route has no such field: the host never made it
		// a message, and a node leaving it alone does not either.
		"system field the host did not fold": {
			`{"system":"stray","messages":` + flowRaw + `}`, flowRaw,
			`{"system":"stray","temperature":1,"messages":` + flowRaw + `}`, flowRaw, true, false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			source := "emitter"
			if tc.offPath {
				source = "gen"
			}
			graph := pipelinetest.NewGraph().Generator("gen").Plugin("emitter", "emitter").
				ModelWithProxy("mdl", "org/m").Sink("sink").
				Edge("gen", "request", "emitter", "request").
				Edge(source, "request", "mdl", "request").
				Edge("mdl", "response", "sink", "response").Build()
			h := pipelinetest.New(
				pipelinetest.WithPlugins(pipelinetest.NewPluginProvider().Register("emitter", pipelinetest.PreRequestDescriptor("emitter"),
					pipelinetest.JSONPreRequest(func(map[string]any) map[string]any { return map[string]any{"request": tc.emitted} }))),
				pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/m", "ok")))
			exec, err := h.Engine().RunForward(context.Background(), graph, pipelinetest.NewExecutionContext(
				pipelinetest.WithBodyJSON(tc.body), pipelinetest.WithMessagesJSON(tc.messages)))
			if refused := err != nil; refused != tc.refused {
				t.Fatalf("refused = %v, want %v (%v)", refused, tc.refused, err)
			}
			if err == nil && exec.FinalMessagesJSON != tc.want {
				t.Errorf("model messages = %s, want %s", exec.FinalMessagesJSON, tc.want)
			}
		})
	}
}

// The messages a plugin returns win over those of the body it emits beside
// them: the next node must not find the original text in that body.
func TestRequestFlow_EmittedBodyHoldsTheReturnedMessages(t *testing.T) {
	var body, messages string
	plugins := pipelinetest.NewPluginProvider().
		Register("emitter", pipelinetest.PreRequestDescriptor("emitter"), pipelinetest.JSONPreRequest(func(map[string]any) map[string]any {
			return map[string]any{
				"request":       `{"system":"Jean","temperature":0.1,"messages":` + flowRaw + `}`,
				"messages_json": flowRewritten,
			}
		})).
		Register("probe", pipelinetest.PreRequestDescriptor("probe"), &pipelinetest.PluginClient{
			PreRequestFunc: func(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
				body, messages = in.GetModel(), pluginsdk.PreRequestMessages(in)
				return &proto.PreRequestOutput{Allowed: true}, nil
			},
		})
	graph := pipelinetest.NewGraph().Generator("gen").Plugin("emitter", "emitter").Plugin("probe", "probe").
		ModelWithProxy("mdl", "org/m").Sink("sink").
		Edge("gen", "request", "emitter", "request").
		Edge("emitter", "request", "probe", "request").
		Edge("probe", "request", "mdl", "request").
		Edge("mdl", "response", "sink", "response").Build()
	h := pipelinetest.New(pipelinetest.WithPlugins(plugins),
		pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/m", "ok")))
	exec, err := h.Engine().RunForward(context.Background(), graph, flowEC())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "Jean") || !strings.Contains(body, "ANON") || !strings.Contains(body, `"temperature":0.1`) {
		t.Errorf("next node body = %s, want the returned messages and the other emitted fields", body)
	}
	if messages != flowRewritten {
		t.Errorf("next node messages = %s, want the returned ones", messages)
	}
	if exec.FinalMessagesJSON != flowRewritten {
		t.Errorf("model messages = %s, want the returned ones", exec.FinalMessagesJSON)
	}
}

// An edge from the messages output of a node carries the messages, whatever
// the name of the input it feeds.
func TestRequestFlow_MessagesEdgeIntoAnotherPort(t *testing.T) {
	var got any
	plugins := pipelinetest.NewPluginProvider().
		Register("rewriter", pipelinetest.PreRequestDescriptor("rewriter"), pipelinetest.ModifiedMessages(flowRewritten)).
		Register("probe", pipelinetest.PreRequestDescriptor("probe"), &pipelinetest.PluginClient{
			PreRequestFunc: func(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
				inputs, err := pluginsdk.PreRequestInputs(in)
				if err != nil {
					return nil, err
				}
				got = inputs["msgs"]
				return &proto.PreRequestOutput{Allowed: true}, nil
			},
		})
	graph := pipelinetest.NewGraph().Generator("gen").Plugin("rewriter", "rewriter").Plugin("probe", "probe").
		ModelWithProxy("mdl", "org/m").Sink("sink").
		Edge("gen", "request", "rewriter", "request").
		Edge("rewriter", "request", "probe", "request").
		Edge("rewriter", "messages_json", "probe", "msgs").
		Edge("probe", "request", "mdl", "request").
		Edge("mdl", "response", "sink", "response").Build()
	h := pipelinetest.New(pipelinetest.WithPlugins(plugins),
		pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/m", "ok")))
	exec, err := h.Engine().RunForward(context.Background(), graph, flowEC())
	if err != nil {
		t.Fatal(err)
	}
	if got != flowRewritten {
		t.Errorf("msgs input = %v, want the rewritten messages", got)
	}
	if exec.FinalMessagesJSON != flowRewritten {
		t.Errorf("model messages = %s, want the rewritten ones", exec.FinalMessagesJSON)
	}
}

// A node works on the request its request port receives, never on the one of
// a node feeding it messages alone, whatever the name of either port.
func TestRequestFlow_RequestPortWinsOverAMessagesEdge(t *testing.T) {
	for _, port := range []string{"a_msgs", "z_msgs"} {
		t.Run(port, func(t *testing.T) {
			read := ""
			plugins := pipelinetest.NewPluginProvider().
				Register("rewriter", pipelinetest.PreRequestDescriptor("rewriter"), pipelinetest.ModifiedMessages(flowRewritten)).
				Register("other", pipelinetest.PreRequestDescriptor("other"), pipelinetest.ModifiedMessages(`[{"role":"user","content":"OTHER"}]`)).
				Register("probe", pipelinetest.PreRequestDescriptor("probe"), &pipelinetest.PluginClient{
					PreRequestFunc: func(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
						read = pluginsdk.PreRequestMessages(in)
						return &proto.PreRequestOutput{Allowed: true}, nil
					},
				})
			graph := pipelinetest.NewGraph().Generator("gen").Plugin("rewriter", "rewriter").Plugin("other", "other").Plugin("probe", "probe").
				ModelWithProxy("mdl", "org/m").Sink("sink").
				Edge("gen", "request", "rewriter", "request").
				Edge("gen", "request", "other", "request").
				Edge("other", "messages_json", "probe", port).
				Edge("rewriter", "request", "probe", "req").
				Edge("probe", "request", "mdl", "request").
				Edge("mdl", "response", "sink", "response").Build()
			for i := range graph.Nodes {
				if graph.Nodes[i].ID == "probe" {
					graph.Nodes[i].Data = []byte(`{"pluginName":"probe","config":{"inputs":[{"name":"req","portType":"request"}]}}`)
				}
			}
			h := pipelinetest.New(pipelinetest.WithPlugins(plugins),
				pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/m", "ok")))
			_, err := h.Engine().RunForward(context.Background(), graph, flowEC())
			if read != flowRewritten {
				t.Errorf("probe messages = %s, want those of its request port", read)
			}
			// The other node rewrote messages that never reach the model.
			if err == nil || !strings.Contains(err.Error(), "node other rewrites") {
				t.Errorf("err = %v, want the other node refused", err)
			}
		})
	}
}

// A node works on the messages of its request, not on those a messages_json
// input brings beside it: they never went through the pseudonymizer of its
// request path, which would otherwise let them reach the model.
func TestRequestFlow_MessagesInputDoesNotReplaceTheRequest(t *testing.T) {
	read := ""
	plugins := pipelinetest.NewPluginProvider().
		Register("rewriter", pipelinetest.PreRequestDescriptor("rewriter"), pipelinetest.ModifiedMessages(flowRewritten)).
		Register("passthrough", pipelinetest.PreRequestDescriptor("passthrough"), &pipelinetest.PluginClient{
			PreRequestFunc: func(context.Context, *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
				return &proto.PreRequestOutput{Allowed: true}, nil
			},
		}).
		Register("appender", pipelinetest.PreRequestDescriptor("appender"), &pipelinetest.PluginClient{
			PreRequestFunc: func(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
				read = pluginsdk.PreRequestMessages(in)
				return &proto.PreRequestOutput{Allowed: true, ModifiedMessagesJson: strings.TrimSuffix(read, "]") + `,{"role":"user","content":"added"}]`}, nil
			},
		})
	graph := pipelinetest.NewGraph().Generator("gen").
		Plugin("rewriter", "rewriter").Plugin("passthrough", "passthrough").Plugin("appender", "appender").
		ModelWithProxy("mdl", "org/m").Sink("sink").
		Edge("gen", "request", "rewriter", "request").
		Edge("gen", "request", "passthrough", "request").
		Edge("rewriter", "request", "appender", "request").
		Edge("passthrough", "messages_json", "appender", "messages_json").
		Edge("appender", "request", "mdl", "request").
		Edge("mdl", "response", "sink", "response").Build()
	h := pipelinetest.New(pipelinetest.WithPlugins(plugins),
		pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/m", "ok")))
	exec, err := h.Engine().RunForward(context.Background(), graph, flowEC())
	if err != nil {
		t.Fatal(err)
	}
	if read != flowRewritten {
		t.Errorf("appender messages = %s, want those of its request", read)
	}
	if strings.Contains(exec.FinalMessagesJSON, "Jean") || !strings.Contains(exec.FinalMessagesJSON, "added") {
		t.Errorf("model messages = %s, want the rewritten ones and the addition", exec.FinalMessagesJSON)
	}
}

// A node returning the messages a messages_json input brings rewrites the
// messages of its request: it is followed, not ignored.
func TestRequestFlow_ReturningAMessagesInputIsARewrite(t *testing.T) {
	plugins := pipelinetest.NewPluginProvider().
		Register("rewriter", pipelinetest.PreRequestDescriptor("rewriter"), pipelinetest.ModifiedMessages(flowRewritten)).
		Register("passthrough", pipelinetest.PreRequestDescriptor("passthrough"), &pipelinetest.PluginClient{
			PreRequestFunc: func(context.Context, *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
				return &proto.PreRequestOutput{Allowed: true}, nil
			},
		}).
		Register("copier", pipelinetest.PreRequestDescriptor("copier"), &pipelinetest.PluginClient{
			PreRequestFunc: func(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
				inputs, err := pluginsdk.PreRequestInputs(in)
				if err != nil {
					return nil, err
				}
				copied, _ := inputs["messages_json"].(string)
				return &proto.PreRequestOutput{Allowed: true, ModifiedMessagesJson: copied}, nil
			},
		})
	graph := pipelinetest.NewGraph().Generator("gen").
		Plugin("rewriter", "rewriter").Plugin("passthrough", "passthrough").Plugin("copier", "copier").
		ModelWithProxy("mdl", "org/m").Sink("sink").
		Edge("gen", "request", "rewriter", "request").
		Edge("gen", "request", "passthrough", "request").
		Edge("rewriter", "request", "copier", "request").
		Edge("passthrough", "messages_json", "copier", "messages_json").
		Edge("copier", "request", "mdl", "request").
		Edge("mdl", "response", "sink", "response").Build()
	h := pipelinetest.New(pipelinetest.WithPlugins(plugins),
		pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/m", "ok")))
	exec, err := h.Engine().RunForward(context.Background(), graph, flowEC())
	if err != nil {
		t.Fatal(err)
	}
	if exec.FinalMessagesJSON != flowRaw {
		t.Errorf("model messages = %s, want those the node returned", exec.FinalMessagesJSON)
	}
}

// A node of a nested pipeline may add a system prompt to a request its parent
// rewrote, which no longer holds one as a field.
func TestRequestFlow_EmittedSystemPromptInNestedPipeline(t *testing.T) {
	exec, err := runNested(t, pipelinetest.ModifiedMessages(flowRewritten), pipelinetest.JSONPreRequest(func(map[string]any) map[string]any {
		return map[string]any{"request": `{"system":"policy","messages":` + flowRewritten + `}`}
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"content":"policy","role":"system"},{"role":"user","content":"ANON"}]`
	if exec.FinalMessagesJSON != want {
		t.Errorf("model messages = %s, want %s", exec.FinalMessagesJSON, want)
	}
}

// Resolving a virtual model whose pipeline changes nothing rewrites nothing.
func TestRequestFlow_NestedPipelinePassingThrough(t *testing.T) {
	same := pipelinetest.ModifiedMessages(flowRaw)
	exec, err := runNested(t, same, same)
	if err != nil {
		t.Fatal(err)
	}
	if exec.FinalMessagesJSON != flowRaw {
		t.Errorf("model messages = %s, want the original ones", exec.FinalMessagesJSON)
	}
}

// runNested runs a virtual model holding the node "inner", called from a graph
// holding the node "outer" before its model.
func runNested(t *testing.T, outer, inner *pipelinetest.PluginClient) (*pipeline.ForwardExecution, error) {
	t.Helper()
	graph := func(plugin, proxyName string) *model.PipelineGraph {
		return pipelinetest.NewGraph().Generator("gen").Plugin(plugin, plugin).ModelWithProxy("mdl", proxyName).Sink("sink").
			Edge("gen", "request", plugin, "request").
			Edge(plugin, "request", "mdl", "request").
			Edge("mdl", "response", "sink", "response").Build()
	}
	vm := model.NewVirtualModel("test-org", "vm", "")
	vm.SetGraph(graph("inner", "org/m"))
	h := pipelinetest.New(
		pipelinetest.WithPlugins(pipelinetest.NewPluginProvider().
			Register("outer", pipelinetest.PreRequestDescriptor("outer"), outer).
			Register("inner", pipelinetest.PreRequestDescriptor("inner"), inner)),
		pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/m", "ok")),
		pipelinetest.WithVirtualModelStore(pipelinetest.NewVirtualModelStore(vm)))
	return h.Engine().RunForward(context.Background(), graph("outer", "test-org/vm"), flowEC())
}

// A node returning the messages it received rewrites nothing, wherever it
// stands. A pseudonymizer does so when it finds nothing to mask: the request
// goes through, and a warning says that the next one may not.
func TestRequestFlow_SameMessagesOffTheModelPath(t *testing.T) {
	for name, tc := range map[string]struct {
		plugin, messages string
		warned           bool
	}{
		"identical":           {"script-processor", flowRaw, false},
		"other serialization": {"script-processor", `[ {"content":"Jean", "role":"user"} ]`, false},
		"pseudonymizer":       {"pseudonymizer", flowRaw, true},
	} {
		t.Run(name, func(t *testing.T) {
			for _, onPath := range []bool{false, true} {
				logs := captureLogs(t)
				source := "gen"
				if onPath {
					source = "node"
				}
				graph := pipelinetest.NewGraph().Generator("gen").Plugin("node", tc.plugin).
					ModelWithProxy("mdl", "org/m").Sink("sink").
					Edge("gen", "request", "node", "request").
					Edge(source, "request", "mdl", "request").
					Edge("mdl", "response", "sink", "response").Build()
				h := pipelinetest.New(
					pipelinetest.WithPlugins(pipelinetest.NewPluginProvider().
						Register(tc.plugin, pipelinetest.PreRequestDescriptor(tc.plugin), pipelinetest.ModifiedMessages(tc.messages))),
					pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/m", "ok")))
				exec, err := h.Engine().RunForward(context.Background(), graph, flowEC())
				if err != nil {
					t.Fatalf("on path %v: %v", onPath, err)
				}
				want := flowRaw
				if onPath {
					want = tc.messages
				}
				if exec.FinalMessagesJSON != want {
					t.Errorf("on path %v: model messages = %s, want %s", onPath, exec.FinalMessagesJSON, want)
				}
				if got, want := strings.Contains(logs.String(), "node=node"), tc.warned && !onPath; got != want {
					t.Errorf("on path %v: warned = %v, want %v; logs: %s", onPath, got, want, logs.String())
				}
			}
		})
	}
}

// The warnings follow the edge a node takes its request from: an edge bringing
// the pseudonymized messages beside the original request does not count.
func TestRequestFlow_WarningsFollowTheRequestEdge(t *testing.T) {
	passthrough := &pipelinetest.PluginClient{
		PreRequestFunc: func(context.Context, *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
			return &proto.PreRequestOutput{Allowed: true}, nil
		},
	}
	for name, tc := range map[string]struct {
		pseudo  proto.XoloPluginClient
		target  string
		warning string
	}{
		"classifier":    {pipelinetest.ModifiedMessages(flowRewritten), "cls", "node=cls"},
		"pseudonymizer": {passthrough, "mdl", "node=pseudo"},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			b := pipelinetest.NewGraph().Generator("gen").
				Plugin("pseudo", "pseudonymizer").Plugin("cls", "llm-classifier").
				ModelWithProxy("mdl", "org/m").Sink("sink").
				Edge("gen", "request", "pseudo", "request").
				Edge("gen", "request", "cls", "request").
				Edge("pseudo", "messages_json", tc.target, "msgs")
			if tc.target == "cls" {
				b = b.Edge("pseudo", "request", "mdl", "request")
			} else {
				b = b.Edge("gen", "request", "mdl", "request")
			}
			graph := b.Edge("mdl", "response", "sink", "response").Build()
			h := pipelinetest.New(
				pipelinetest.WithPlugins(pipelinetest.NewPluginProvider().
					Register("pseudonymizer", pipelinetest.PreRequestDescriptor("pseudonymizer"), tc.pseudo).
					Register("llm-classifier", pipelinetest.PreRequestDescriptor("llm-classifier"), passthrough)),
				pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/m", "ok")))
			if _, err := h.Engine().RunForward(context.Background(), graph, flowEC()); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(logs.String(), tc.warning) {
				t.Errorf("no warning for %s; logs: %s", tc.warning, logs.String())
			}
		})
	}
}

// captureLogs redirects the default logger for the duration of the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logs
}
