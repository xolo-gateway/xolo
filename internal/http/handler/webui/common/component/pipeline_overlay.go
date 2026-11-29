package component

import (
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// PipelineOverlay is what a request did on one graph, laid over the graph in
// the read-only editor: how long each node took, how it ended, the way the
// nodes that route went. A node of the graph absent from Nodes did not run
// for the request.
type PipelineOverlay struct {
	RequestID string    `json:"request_id"`
	CreatedAt time.Time `json:"created_at"`
	// Rejected reports a request the pipeline refused.
	Rejected bool `json:"rejected"`
	// Truncated reports a trace that reached its span limit: a node absent
	// from Nodes may have run without being recorded.
	Truncated bool `json:"truncated"`
	// Changed reports a graph modified after the request: the overlay may
	// name nodes it no longer has, and miss those added since.
	Changed bool                   `json:"changed"`
	Nodes   map[string]OverlayNode `json:"nodes"`
}

// OverlayNode is what one node did for the request.
type OverlayNode struct {
	// ForwardUs and BackwardUs are the node's own work in each pass, in
	// microseconds, summed over its runs: a nested pipeline it delegated to
	// is left out, its nodes show on their own graph. ModelUs is the time of
	// the model calls a model node opened.
	ForwardUs  int64 `json:"forward_us"`
	BackwardUs int64 `json:"backward_us"`
	ModelUs    int64 `json:"model_us,omitempty"`
	// Runs counts the forward passes of the node: a graph a request reaches
	// twice runs its nodes twice.
	Runs int `json:"runs"`
	// Status is the worst status of the node's spans.
	Status     model.TraceSpanStatus `json:"status"`
	ErrorClass string                `json:"error_class,omitempty"`
	HTTPStatus int                   `json:"http_status,omitempty"`
	// Branches are the inputs a select node passed on, "when_true" and/or
	// "when_false"; Selected whether a sample node selected the request,
	// "true" and/or "false". A node reached several times may have taken
	// both ways: each decision is kept once, in this order.
	Branches []string `json:"branches,omitempty"`
	Selected []string `json:"selected,omitempty"`
	// Slowest marks the node that took the longest, model calls included,
	// when it took a millisecond at least: below, the ranking is noise.
	Slowest bool `json:"slowest,omitempty"`
}

// BuildPipelineOverlay returns what the request whose trace is given did on
// the graph ref designates.
func BuildPipelineOverlay(trace *model.UsageTrace, ref model.PipelineGraphRef) map[string]OverlayNode {
	nodes := map[string]OverlayNode{}
	if trace == nil {
		return nodes
	}
	graph := ref.String()
	// A node's span encloses the pipeline it delegates to, a nested virtual
	// model or middleware: the nodes of that run open under it. Its own work
	// is what remains once their time is taken out.
	nested := map[int]time.Duration{}
	for _, s := range trace.Spans {
		if s.Kind == model.TraceSpanPipelineNode && s.Parent >= 0 {
			nested[s.Parent] += s.Duration
		}
	}
	// spanNode maps the index of a node span of the graph to its node.
	spanNode := map[int]string{}
	for i, s := range trace.Spans {
		if s.Kind != model.TraceSpanPipelineNode || s.Attributes[model.TraceAttributeGraph] != graph {
			continue
		}
		id := s.Attributes["node_id"]
		if id == "" {
			continue
		}
		spanNode[i] = id
		node := nodes[id]
		own := s.Duration - nested[i]
		if own < 0 {
			own = 0
		}
		switch s.Attributes["phase"] {
		case "backward":
			node.BackwardUs += own.Microseconds()
		default:
			node.ForwardUs += own.Microseconds()
			node.Runs++
		}
		if worse(s.Status, node.Status) {
			node.Status, node.ErrorClass, node.HTTPStatus = s.Status, s.ErrorClass, s.HTTPStatus
		}
		node.Branches = addDecision(node.Branches, s.Attributes["branch"], "when_true", "when_false")
		node.Selected = addDecision(node.Selected, s.Attributes["selected"], "true", "false")
		nodes[id] = node
	}
	// A model call opens under the node that resolved it.
	for _, s := range trace.Spans {
		if s.Kind != model.TraceSpanModelCall {
			continue
		}
		if id, ok := spanNode[s.Parent]; ok {
			node := nodes[id]
			node.ModelUs += s.Duration.Microseconds()
			if worse(s.Status, node.Status) {
				node.Status, node.ErrorClass, node.HTTPStatus = s.Status, s.ErrorClass, s.HTTPStatus
			}
			nodes[id] = node
		}
	}

	slowest, longest := "", int64(0)
	for id, node := range nodes {
		// Ties go to the smallest id, whatever the order of the map.
		if total := node.ForwardUs + node.BackwardUs + node.ModelUs; total > longest || (total == longest && total > 0 && id < slowest) {
			slowest, longest = id, total
		}
	}
	if slowest != "" && longest >= slowestFloorUs {
		node := nodes[slowest]
		node.Slowest = true
		nodes[slowest] = node
	}
	return nodes
}

// addDecision adds decision to decisions once, keeping the order of ways.
func addDecision(decisions []string, decision string, ways ...string) []string {
	if decision == "" {
		return decisions
	}
	for _, d := range decisions {
		if d == decision {
			return decisions
		}
	}
	decisions = append(decisions, decision)
	ordered := decisions[:0:0]
	for _, way := range ways {
		for _, d := range decisions {
			if d == way {
				ordered = append(ordered, d)
			}
		}
	}
	return ordered
}

// slowestFloorUs is the time under which no node is called the slowest.
const slowestFloorUs = 1000

// TraceGraphs returns the graphs the spans of the trace name, in the order
// they first ran.
func TraceGraphs(trace *model.UsageTrace) []model.PipelineGraphRef {
	if trace == nil {
		return nil
	}
	var refs []model.PipelineGraphRef
	seen := map[model.PipelineGraphRef]bool{}
	for _, s := range trace.Spans {
		if s.Kind != model.TraceSpanPipelineNode {
			continue
		}
		ref, ok := model.ParsePipelineGraphRef(s.Attributes[model.TraceAttributeGraph])
		if !ok || seen[ref] {
			continue
		}
		seen[ref] = true
		refs = append(refs, ref)
	}
	return refs
}

// worse reports whether status says more of a problem than than does.
func worse(status, than model.TraceSpanStatus) bool {
	return statusRank(status) > statusRank(than)
}

func statusRank(status model.TraceSpanStatus) int {
	switch status {
	case model.TraceSpanRejected:
		return 4
	case model.TraceSpanError:
		return 3
	case model.TraceSpanUnfinished, model.TraceSpanSkipped:
		return 2
	case model.TraceSpanOK:
		return 1
	default:
		return 0
	}
}
