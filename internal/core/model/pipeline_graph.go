package model

import "encoding/json"

// PortType identifies the type of a pipeline node port.
type PortType string

const (
	PortTypeRequest  PortType = "request"
	PortTypeResponse PortType = "response"
	PortTypeNumber   PortType = "number"
	PortTypeString   PortType = "string"
	PortTypeBoolean  PortType = "boolean"
)

// PortDescriptor describes a named, typed input or output port on a pipeline node.
type PortDescriptor struct {
	Name     string   `json:"name"`
	Type     PortType `json:"type"`
	Required bool     `json:"required,omitempty"`
}

// PipelineNodeType identifies the kind of node in a pipeline graph.
type PipelineNodeType string

const (
	// Built-in node types (no gRPC binary).
	NodeTypeGenerator PipelineNodeType = "generator" // source: outputs request
	NodeTypeSink      PipelineNodeType = "sink"       // sink: inputs response
	NodeTypeModel     PipelineNodeType = "model"      // calls a real LLM
	NodeTypeValue     PipelineNodeType = "value"      // static value emitter
	NodeTypeModelRef  PipelineNodeType = "model_ref"  // emits the name of a model chosen from the catalog

	// Built-in logic and utility nodes (no gRPC binary).
	NodeTypeCompare       PipelineNodeType = "compare"        // number vs threshold -> boolean
	NodeTypeSelect        PipelineNodeType = "select"         // boolean ? string : string
	NodeTypeMath          PipelineNodeType = "math"           // combines numbers
	NodeTypeSample        PipelineNodeType = "sample"         // percentage split -> boolean
	NodeTypeContext       PipelineNodeType = "context"        // exposes request context (user, org, time)
	NodeTypeDateRange     PipelineNodeType = "date_range"     // current day in one of the periods -> boolean
	NodeTypeTrace         PipelineNodeType = "trace"          // records connected values as an event
	NodeTypeNote          PipelineNodeType = "note"           // free text, editor only
	NodeTypeModelFallback PipelineNodeType = "model_fallback" // ordered list of models, next on failure
	NodeTypeBlock         PipelineNodeType = "block"          // boolean -> rejects the request

	// gRPC plugin node.
	NodeTypePlugin PipelineNodeType = "plugin"
)

// Known tells whether t is a node type the engine runs.
func (t PipelineNodeType) Known() bool {
	switch t {
	case NodeTypeGenerator, NodeTypeSink, NodeTypeModel, NodeTypeValue, NodeTypeModelRef,
		NodeTypeCompare, NodeTypeSelect, NodeTypeMath, NodeTypeSample, NodeTypeContext,
		NodeTypeDateRange, NodeTypeTrace, NodeTypeNote, NodeTypeModelFallback, NodeTypeBlock, NodeTypePlugin:
		return true
	}
	return false
}

// PipelineGraph is the dataflow graph stored inside a VirtualModel.
type PipelineGraph struct {
	Nodes []PipelineNode `json:"nodes"`
	Edges []PipelineEdge `json:"edges"`
}

// NodeIDs returns the ID of every node in the graph.
func (g *PipelineGraph) NodeIDs() []string {
	if g == nil {
		return nil
	}
	ids := make([]string, len(g.Nodes))
	for i, n := range g.Nodes {
		ids[i] = n.ID
	}
	return ids
}

// PipelineNode is a single node in a pipeline graph.
type PipelineNode struct {
	ID       string           `json:"id"`
	Type     PipelineNodeType `json:"type"`
	Position NodePosition     `json:"position"`
	// Data holds the node-type-specific configuration (JSON).
	Data json.RawMessage `json:"data,omitempty"`
}

// NodePosition is the visual position in the React Flow canvas.
type NodePosition struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// PipelineEdge connects a source output port to a target input port.
type PipelineEdge struct {
	ID         string `json:"id"`
	Source     string `json:"source"`
	SourcePort string `json:"sourcePort"`
	Target     string `json:"target"`
	TargetPort string `json:"targetPort"`
}

// PluginNodeData is the Data payload for NodeTypePlugin.
type PluginNodeData struct {
	PluginName string          `json:"pluginName"`
	Config     json.RawMessage `json:"config,omitempty"`
}

// ModelNodeData is the Data payload for NodeTypeModel.
// ProxyName is the static model proxy name used when the model_name input port
// is not connected. If the port is connected, the runtime value takes precedence.
//
// Passthrough marks the node as resolving the model that was actually requested
// by the caller (ExecutionContext.TargetModelName) instead of a fixed proxy name.
// It is used by Middleware pipelines, which wrap arbitrary target models
// dynamically. When Passthrough is true, ProxyName is ignored.
type ModelNodeData struct {
	ProxyName   string `json:"proxyName,omitempty"`
	Passthrough bool   `json:"passthrough,omitempty"`
}

// ValueNodeData is the Data payload for NodeTypeValue.
type ValueNodeData struct {
	// PortType determines the output port type and how Value is interpreted.
	PortType string `json:"portType"` // "string" | "number" | "boolean"
	// Value is the raw string representation of the value (parsed at runtime).
	Value string `json:"value"`
}


// ModelRefNodeData is the Data payload for NodeTypeModelRef.
// The node emits ProxyName, chosen in the editor among the models and virtual
// models the organisation exposes, on its "model_name" string output port. It
// spares the user from typing a model name and lets the editor show a picker
// wherever a pipeline needs one: a model node, a router, a classifier.
type ModelRefNodeData struct {
	ProxyName string `json:"proxyName"`
}

// CompareNodeData is the Data payload for NodeTypeCompare.
// The node compares a number on its value port to a threshold, or, when its
// text port is connected instead, a string to Expected (eq and ne only).
type CompareNodeData struct {
	// Op is one of gt, gte, lt, lte, eq, ne.
	Op string `json:"op"`
	// Threshold is used when the threshold port is not connected.
	Threshold float64 `json:"threshold"`
	// Expected is the string the text port is compared to.
	Expected string `json:"expected,omitempty"`
}

// MathNodeData is the Data payload for NodeTypeMath.
type MathNodeData struct {
	// Op is one of sum, avg, min, max, product, weighted.
	Op string `json:"op"`
	// Weights apply to inputs a, b, c, d for the weighted op.
	Weights []float64 `json:"weights,omitempty"`
}

// SampleNodeData is the Data payload for NodeTypeSample.
type SampleNodeData struct {
	// Percent of requests selected, 0 to 100.
	Percent float64 `json:"percent"`
	// Key decides what the split is stable on: random, user or token.
	Key string `json:"key"`
	// Salt changes the assignment without changing the percentage.
	Salt string `json:"salt,omitempty"`
}

// ContextNodeData is the Data payload for NodeTypeContext.
type ContextNodeData struct {
	// Timezone (IANA) used for hour and weekday; defaults to UTC.
	Timezone string `json:"timezone,omitempty"`
}

// TraceConditionPort is the fixed, optional boolean input of a trace node:
// connected, the node records its event only when the value is true, so a
// trace can stand for a fact worth an alert instead of one event per request.
// It is never recorded as an attribute. Writing a graph whose trace declares
// an input of the same name is refused (see service.ValidatePipelineNode); a
// stored graph that declares one keeps recording it as a value.
const TraceConditionPort = "condition"

// TraceNodeData is the Data payload for NodeTypeTrace.
// Inputs declares the ports the node offers; each connected value is recorded
// under its port name. The list is free so a trace can capture exactly the
// values a pipeline author wants to see, whatever their number and type.
// TraceConditionPort comes on top of them.
type TraceNodeData struct {
	Label    string          `json:"label,omitempty"`
	Severity string          `json:"severity,omitempty"`
	Inputs   []TraceInputDef `json:"inputs,omitempty"`
}

// TraceInputDef names one input port of a trace node.
type TraceInputDef struct {
	Name     string `json:"name"`
	PortType string `json:"portType"`
}

// NoteNodeData is the Data payload for NodeTypeNote.
type NoteNodeData struct {
	Text string `json:"text"`
}

// BlockNodeData is the Data payload for NodeTypeBlock.
// The node rejects the request when its condition port is true, so a policy
// composed from several signals (compare, math, plugin scores) reads on the
// canvas instead of being buried in one plugin's threshold.
type BlockNodeData struct {
	Label string `json:"label,omitempty"`
	// Message is returned to the caller with the 403.
	Message string `json:"message,omitempty"`
}

// ModelFallbackNodeData is the Data payload for NodeTypeModelFallback.
type ModelFallbackNodeData struct {
	// Models are tried in order; the next one is called when the previous fails.
	Models []string `json:"models"`
}

// StaticModelRefs returns the model names a graph references in the
// configuration of its nodes: model, model_ref and model_fallback. Names
// reaching a model_name port at run time are not static references.
func StaticModelRefs(graph *PipelineGraph) []string {
	if graph == nil {
		return nil
	}
	var refs []string
	for _, node := range graph.Nodes {
		if node.Data == nil {
			continue
		}
		switch node.Type {
		case NodeTypeModel, NodeTypeModelRef:
			var d ModelNodeData
			if err := json.Unmarshal(node.Data, &d); err == nil && d.ProxyName != "" && !d.Passthrough {
				refs = append(refs, d.ProxyName)
			}
		case NodeTypeModelFallback:
			var d ModelFallbackNodeData
			if err := json.Unmarshal(node.Data, &d); err == nil {
				for _, m := range d.Models {
					if m != "" {
						refs = append(refs, m)
					}
				}
			}
		}
	}
	return refs
}
