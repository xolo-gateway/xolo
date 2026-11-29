package model

import "strings"

// PipelineGraphKind is the kind of entity a pipeline graph belongs to.
type PipelineGraphKind string

const (
	PipelineGraphVirtualModel PipelineGraphKind = "virtual_model"
	PipelineGraphMiddleware   PipelineGraphKind = "middleware"
	PipelineGraphPersonalVM   PipelineGraphKind = "personal_vm"
)

// TraceAttributeGraph is the attribute of a node span naming the graph the
// node belongs to, a PipelineGraphRef.
const TraceAttributeGraph = "graph"

// PipelineGraphRef designates the graph a pipeline ran: the virtual model,
// middleware or personal virtual model holding it.
type PipelineGraphRef struct {
	Kind PipelineGraphKind
	ID   string
}

// IsZero reports a reference to no graph.
func (r PipelineGraphRef) IsZero() bool { return r.Kind == "" || r.ID == "" }

// String renders the reference as "<kind>:<id>", empty for no graph.
func (r PipelineGraphRef) String() string {
	if r.IsZero() {
		return ""
	}
	return string(r.Kind) + ":" + r.ID
}

// ParsePipelineGraphRef reads a reference rendered by String.
func ParsePipelineGraphRef(s string) (PipelineGraphRef, bool) {
	kind, id, ok := strings.Cut(s, ":")
	if !ok || id == "" {
		return PipelineGraphRef{}, false
	}
	switch k := PipelineGraphKind(kind); k {
	case PipelineGraphVirtualModel, PipelineGraphMiddleware, PipelineGraphPersonalVM:
		return PipelineGraphRef{Kind: k, ID: id}, true
	}
	return PipelineGraphRef{}, false
}
