package pipelinecheck

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// maxRoutes bounds the table: past it, nobody reads it.
const maxRoutes = 32

// Route tells where a request goes when the conditions of the graph have
// given values.
type Route struct {
	Conditions []string `json:"conditions"`
	Outcome    string   `json:"outcome"`
}

func (r Route) String() string {
	return strings.Join(r.Conditions, "; ") + " -> " + r.Outcome
}

// Routes follows the graph for each combination of its conditions, down to the
// models it calls or the node that blocks. Check tells whether a graph runs;
// this tells what it does, which an inverted condition changes without making
// the graph invalid. A comparison of what is only known at run time takes both
// values, whether or not another one excludes it. It returns nothing for a
// graph without a condition, one that does not run, or one with too many
// routes.
func Routes(graph *model.PipelineGraph, types []NodeType) []Route {
	if slices.ContainsFunc(Check(graph, types), func(p Problem) bool { return !p.Warning }) {
		return nil
	}
	t := &tracer{checker: newChecker(graph, types)}
	if !t.follow(nil, map[string]bool{}) || len(t.routes) < 2 {
		return nil
	}
	return t.routes
}

// unknown is a value only known at run time, named by where it comes from.
type unknown string

// condition is a true or false only known at run time.
type condition struct{ key, label string }

type tracer struct {
	*checker
	routes []Route
}

// follow adds the routes that agree with the conditions already set, splitting
// on the first one the outcome still depends on. It reports false past
// maxRoutes.
func (t *tracer) follow(path []string, set map[string]bool) bool {
	outcome, pending := t.outcome(set)
	if pending == nil {
		t.routes = append(t.routes, Route{Conditions: path, Outcome: outcome})
		return len(t.routes) <= maxRoutes
	}
	for _, value := range []bool{true, false} {
		next := maps.Clone(set)
		next[pending.key] = value
		step := fmt.Sprintf("%s: %t", pending.label, value)
		if !t.follow(append(slices.Clone(path), step), next) {
			return false
		}
	}
	return true
}

func (t *tracer) outcome(set map[string]bool) (string, *condition) {
	for _, node := range t.graph.Nodes {
		if node.Type != model.NodeTypeBlock {
			continue
		}
		blocked, pending := t.truth(node.ID, "condition", set)
		if pending != nil {
			return "", pending
		}
		if blocked {
			return "blocked by " + node.ID, nil
		}
	}
	var calls []string
	for _, node := range t.graph.Nodes {
		if !t.answers(node) {
			continue
		}
		name, pending := t.called(node, set)
		if pending != nil {
			return "", pending
		}
		calls = append(calls, node.ID+" calls "+name)
	}
	return strings.Join(calls, ", "), nil
}

// called names the model a node calls, or those it tries in turn.
func (t *tracer) called(node model.PipelineNode, set map[string]bool) (string, *condition) {
	var names []string
	if t.fed(node.ID, "model_name") {
		value, pending := t.input(node.ID, "model_name", set)
		if pending != nil {
			return "", pending
		}
		if value != "" {
			names = append(names, fmt.Sprint(value))
		}
	}
	switch node.Type {
	case model.NodeTypeModel:
		var data model.ModelNodeData
		_ = json.Unmarshal(node.Data, &data)
		switch {
		case len(names) > 0:
		case data.Passthrough:
			names = append(names, "the requested model")
		default:
			names = append(names, data.ProxyName)
		}
	case model.NodeTypeModelFallback:
		var data model.ModelFallbackNodeData
		_ = json.Unmarshal(node.Data, &data)
		names = append(names, data.Models...)
	default:
		if len(names) == 0 {
			names = append(names, "a model of its own")
		}
	}
	return strings.Join(names, ", then "), nil
}

// input returns the value reaching an input port, nil when nothing feeds it.
func (t *tracer) input(node, port string, set map[string]bool) (any, *condition) {
	edges := t.feeds[portKey{node, port}]
	if len(edges) == 0 {
		return nil, nil
	}
	return t.output(edges[0].Source, edges[0].SourcePort, set)
}

// truth reads an input port as the engine reads a condition.
func (t *tracer) truth(node, port string, set map[string]bool) (bool, *condition) {
	value, pending := t.input(node, port, set)
	if pending != nil {
		return false, pending
	}
	if from, ok := value.(unknown); ok {
		return decide(set, condition{string(from), string(from) + " is not 0"})
	}
	number, _ := asNumber(value)
	return number != 0, nil
}

func decide(set map[string]bool, c condition) (bool, *condition) {
	value, ok := set[c.key]
	if !ok {
		return false, &c
	}
	return value, nil
}

// output evaluates an output port by the rules of the executors
// (internal/pipeline).
func (t *tracer) output(id, port string, set map[string]bool) (any, *condition) {
	node := t.nodes[id]
	switch node.Type {
	case model.NodeTypeModelRef:
		var data model.ModelRefNodeData
		_ = json.Unmarshal(node.Data, &data)
		return data.ProxyName, nil
	case model.NodeTypeValue:
		var data model.ValueNodeData
		_ = json.Unmarshal(node.Data, &data)
		switch model.PortType(data.PortType) {
		case model.PortTypeNumber:
			number, _ := strconv.ParseFloat(data.Value, 64)
			return number, nil
		case model.PortTypeBoolean:
			truth, _ := strconv.ParseBool(data.Value)
			return truth, nil
		}
		return data.Value, nil
	case model.NodeTypeSelect:
		truth, pending := t.truth(id, "condition", set)
		if pending != nil {
			return nil, pending
		}
		if truth {
			return t.input(id, "when_true", set)
		}
		return t.input(id, "when_false", set)
	case model.NodeTypeMath:
		return t.math(node, set)
	case model.NodeTypeCompare:
		return t.compare(node, set)
	}
	from := id + "." + port
	if p, _ := findPort(t.ports[id].outputs, port); p.Type == model.PortTypeBoolean {
		return orPending(decide(set, condition{from, from}))
	}
	return unknown(from), nil
}

func orPending(value bool, pending *condition) (any, *condition) { return value, pending }

func (t *tracer) math(node model.PipelineNode, set map[string]bool) (any, *condition) {
	data := model.MathNodeData{Op: "sum"}
	_ = json.Unmarshal(node.Data, &data)
	var values []float64
	var weighted, weights float64
	missing := false
	for i, port := range []string{"a", "b", "c", "d"} {
		if !t.fed(node.ID, port) {
			continue
		}
		value, pending := t.input(node.ID, port, set)
		if pending != nil {
			return nil, pending
		}
		number, ok := asNumber(value)
		if !ok {
			missing = true
			continue
		}
		weight := 1.0
		if i < len(data.Weights) {
			weight = data.Weights[i]
		}
		values = append(values, number)
		weighted += number * weight
		weights += weight
	}
	if missing || len(values) == 0 {
		return unknown(node.ID + ".result"), nil
	}
	sum, product := 0.0, 1.0
	for _, value := range values {
		sum += value
		product *= value
	}
	switch data.Op {
	case "sum", "":
		return sum, nil
	case "avg":
		return sum / float64(len(values)), nil
	case "min":
		return slices.Min(values), nil
	case "max":
		return slices.Max(values), nil
	case "product":
		return product, nil
	case "weighted":
		if weights != 0 {
			return weighted / weights, nil
		}
		return weighted, nil
	}
	return unknown(node.ID + ".result"), nil
}

// textOps names the comparisons of a text in words: "ne: true" is easily read
// the wrong way round.
var textOps = map[string]string{"eq": "is", "ne": "is not"}

func (t *tracer) compare(node model.PipelineNode, set map[string]bool) (any, *condition) {
	var data model.CompareNodeData
	_ = json.Unmarshal(node.Data, &data)
	if t.fed(node.ID, "text") {
		if data.Op == "" {
			data.Op = "eq"
		}
		value, pending := t.input(node.ID, "text", set)
		if pending != nil {
			return nil, pending
		}
		text, ok := value.(string)
		if !ok {
			return orPending(decide(set, condition{node.ID, fmt.Sprintf("%v %s %q", value, textOps[data.Op], data.Expected)}))
		}
		equal := strings.EqualFold(strings.TrimSpace(text), strings.TrimSpace(data.Expected))
		return equal == (data.Op == "eq"), nil
	}

	if data.Op == "" {
		data.Op = "gt"
	}
	value, pending := t.input(node.ID, "value", set)
	if pending != nil {
		return nil, pending
	}
	var threshold any = data.Threshold
	if t.fed(node.ID, "threshold") {
		if threshold, pending = t.input(node.ID, "threshold", set); pending != nil {
			return nil, pending
		}
	}
	a, aKnown := asNumber(value)
	b, bKnown := asNumber(threshold)
	if !aKnown || !bKnown {
		return orPending(decide(set, condition{node.ID, fmt.Sprintf("%v %s %v", value, data.Op, threshold)}))
	}
	switch data.Op {
	case "gte":
		return a >= b, nil
	case "lt":
		return a < b, nil
	case "lte":
		return a <= b, nil
	case "eq":
		return a == b, nil
	case "ne":
		return a != b, nil
	}
	return a > b, nil
}

func asNumber(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, !math.IsNaN(v)
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}
