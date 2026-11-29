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

	// A model node delegating to a nested virtual model: its span encloses
	// the nested run, which is not its own work.
	nestedRef := model.PipelineGraphRef{Kind: model.PipelineGraphVirtualModel, ID: "vm-2"}
	outer := node("llm", "model", "forward", vm, 50*time.Millisecond, model.TraceSpanOK, nil)
	inner := node("slow", "plugin", "forward", nestedRef, 45*time.Millisecond, model.TraceSpanOK, nil)
	inner.Parent = 0
	delegating := &model.UsageTrace{Spans: []model.TraceSpan{outer, inner}}
	if got := BuildPipelineOverlay(delegating, vm)["llm"].ForwardUs; got != 5000 {
		t.Errorf("own work of the delegating node = %d µs, want 5000", got)
	}
	if !BuildPipelineOverlay(delegating, nestedRef)["slow"].Slowest {
		t.Error("the nested node that spent the time is not the slowest of its graph")
	}

	// A graph reached twice runs its nodes twice; a model call whose parent
	// is not a node of the graph (a truncated trace) is ignored.
	twice := &model.UsageTrace{Spans: []model.TraceSpan{
		node("llm", "model", "forward", vm, 2*time.Millisecond, model.TraceSpanOK, nil),
		node("llm", "model", "forward", vm, 3*time.Millisecond, model.TraceSpanOK, nil),
		{Kind: model.TraceSpanModelCall, Name: "org/gpt", Parent: 42, Duration: time.Second, Status: model.TraceSpanError},
	}}
	again := BuildPipelineOverlay(twice, vm)["llm"]
	if again.Runs != 2 || again.ForwardUs != 5000 || again.ModelUs != 0 || again.Status != model.TraceSpanOK {
		t.Errorf("node reached twice = %+v", again)
	}

	refs := TraceGraphs(trace)
	if len(refs) != 2 || refs[0] != vm || refs[1] != other {
		t.Errorf("graphs = %v, want the virtual model then the middleware", refs)
	}
}
