package component

import (
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

func TestBuildPipelineOverlay(t *testing.T) {
	vm := model.PipelineGraphRef{Kind: model.PipelineGraphVirtualModel, ID: "vm-1"}
	other := model.PipelineGraphRef{Kind: model.PipelineGraphMiddleware, ID: "mw-1"}
	node := func(id, typ, phase string, ref model.PipelineGraphRef, d time.Duration, status model.TraceSpanStatus, extra map[string]string) model.TraceSpan {
		attrs := map[string]string{"node_id": id, "node_type": typ, "phase": phase, model.TraceAttributeGraph: ref.String()}
		for k, v := range extra {
			attrs[k] = v
		}
		return model.TraceSpan{Kind: model.TraceSpanPipelineNode, Name: typ, Parent: -1, Duration: d, Status: status, Attributes: attrs}
	}
	trace := &model.UsageTrace{Spans: []model.TraceSpan{
		node("route", "select", "forward", vm, 2*time.Millisecond, model.TraceSpanOK, map[string]string{"branch": "when_false"}),
		node("roll", "sample", "forward", vm, time.Millisecond, model.TraceSpanOK, map[string]string{"selected": "false"}),
		node("llm", "model", "forward", vm, time.Millisecond, model.TraceSpanOK, nil),
		{Kind: model.TraceSpanModelCall, Name: "org/gpt", Parent: 2, Duration: 900 * time.Millisecond, Status: model.TraceSpanOK},
		node("llm", "model", "backward", vm, 3*time.Millisecond, model.TraceSpanOK, nil),
		node("guard", "plugin", "forward", other, time.Second, model.TraceSpanOK, nil),
	}}

	nodes := BuildPipelineOverlay(trace, vm)
	if len(nodes) != 3 {
		t.Fatalf("nodes = %v, want those of the virtual model only", nodes)
	}
	if got := nodes["route"].Branch; got != "when_false" {
		t.Errorf("branch = %q", got)
	}
	if got := nodes["roll"].Selected; got != "false" {
		t.Errorf("selected = %q", got)
	}
	llm := nodes["llm"]
	if llm.ForwardUs != 1000 || llm.BackwardUs != 3000 || llm.ModelUs != 900_000 || llm.Runs != 1 {
		t.Errorf("model node = %+v", llm)
	}
	if !llm.Slowest || nodes["route"].Slowest {
		t.Error("the model node, its call included, is the slowest")
	}

	quick := &model.UsageTrace{Spans: []model.TraceSpan{
		node("a", "value", "forward", vm, 20*time.Microsecond, model.TraceSpanOK, nil),
		node("b", "value", "forward", vm, 90*time.Microsecond, model.TraceSpanOK, nil),
	}}
	for id, n := range BuildPipelineOverlay(quick, vm) {
		if n.Slowest {
			t.Errorf("%s is called the slowest under a millisecond", id)
		}
	}

	rejected := &model.UsageTrace{Spans: []model.TraceSpan{
		node("policy", "block", "forward", vm, time.Millisecond, model.TraceSpanRejected, nil),
	}}
	if got := BuildPipelineOverlay(rejected, vm)["policy"].Status; got != model.TraceSpanRejected {
		t.Errorf("block status = %q", got)
	}

	refs := TraceGraphs(trace)
	if len(refs) != 2 || refs[0] != vm || refs[1] != other {
		t.Errorf("graphs = %v, want the virtual model then the middleware", refs)
	}
}
