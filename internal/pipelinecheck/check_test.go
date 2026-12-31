package pipelinecheck

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

var testTypes = []NodeType{
	{Type: model.NodeTypeGenerator, OutputPorts: []Port{{Name: "request", Type: model.PortTypeRequest}}},
	{Type: model.NodeTypeSink, InputPorts: []Port{{Name: "response", Type: model.PortTypeResponse, Required: true}}},
	{Type: model.NodeTypeModel,
		InputPorts:  []Port{{Name: "request", Type: model.PortTypeRequest, Required: true}, {Name: "model_name", Type: model.PortTypeString}},
		OutputPorts: []Port{{Name: "response", Type: model.PortTypeResponse}}},
	{Type: model.NodeTypeModelFallback,
		InputPorts:  []Port{{Name: "request", Type: model.PortTypeRequest, Required: true}, {Name: "model_name", Type: model.PortTypeString}},
		OutputPorts: []Port{{Name: "response", Type: model.PortTypeResponse}}},
	{Type: model.NodeTypeModelRef, OutputPorts: []Port{{Name: "model_name", Type: model.PortTypeString}}},
	{Type: model.NodeTypeValue, OutputPorts: []Port{{Name: "value", Type: model.PortTypeString}}},
	{Type: model.NodeTypeCompare,
		InputPorts:  []Port{{Name: "value", Type: model.PortTypeNumber}, {Name: "threshold", Type: model.PortTypeNumber}, {Name: "text", Type: model.PortTypeString}},
		OutputPorts: []Port{{Name: "result", Type: model.PortTypeBoolean}}},
	{Type: model.NodeTypeDateRange, OutputPorts: []Port{{Name: "active", Type: model.PortTypeBoolean}}},
	{Type: model.NodeTypeBlock, InputPorts: []Port{{Name: "condition", Type: model.PortTypeBoolean, Required: true}}},
	{Type: model.NodeTypeTrace, InputPorts: []Port{{Name: "condition", Type: model.PortTypeBoolean}}},
	{Type: model.NodeTypePlugin, PluginName: "script-processor"},
	{Type: model.NodeTypePlugin, PluginName: "tuned", ConfigSchema: `{"required":["mode"],"properties":{
		"mode":{"type":"string","enum":["a","b"]},"level":{"type":"number"},"count":{"type":"integer"},"on":{"type":"boolean"},"list":{"type":"array"}}}`},
	{Type: model.NodeTypePlugin, PluginName: "dummy-model",
		InputPorts:  []Port{{Name: "request", Type: model.PortTypeRequest, Required: true}},
		OutputPorts: []Port{{Name: "response", Type: model.PortTypeResponse}}},
	{Type: model.NodeTypePlugin, PluginName: "guard",
		InputPorts:  []Port{{Name: "request", Type: model.PortTypeRequest, Required: true}},
		OutputPorts: []Port{{Name: "request", Type: model.PortTypeRequest}, {Name: "suspicious", Type: model.PortTypeBoolean}, {Name: "category", Type: model.PortTypeString}}},
}

func node(id string, kind model.PipelineNodeType, data string) model.PipelineNode {
	n := model.PipelineNode{ID: id, Type: kind}
	if data != "" {
		n.Data = json.RawMessage(data)
	}
	return n
}

// graph is a pipeline that runs, plus the given nodes and edges, each edge
// being its source, source port, target and target port.
func graph(nodes []model.PipelineNode, edges ...[4]string) *model.PipelineGraph {
	g := &model.PipelineGraph{Nodes: append([]model.PipelineNode{
		node("gen", model.NodeTypeGenerator, ""),
		node("llm", model.NodeTypeModel, `{"proxyName":"m"}`),
		node("sink", model.NodeTypeSink, ""),
	}, nodes...)}
	for _, e := range append([][4]string{{"gen", "request", "llm", "request"}, {"llm", "response", "sink", "response"}}, edges...) {
		g.Edges = append(g.Edges, model.PipelineEdge{ID: e[0] + e[1] + e[2] + e[3], Source: e[0], SourcePort: e[1], Target: e[2], TargetPort: e[3]})
	}
	return g
}

func TestCheck(t *testing.T) {
	type nodes = []model.PipelineNode
	guard := node("guard", model.NodeTypePlugin, `{"pluginName":"guard"}`)
	guardFed := [4]string{"gen", "request", "guard", "request"}
	compare := func(data string) model.PipelineNode { return node("cmp", model.NodeTypeCompare, data) }

	for name, tc := range map[string]struct {
		graph *model.PipelineGraph
		want  []string
	}{
		"runs":      {graph(nil), nil},
		"no graph":  {nil, []string{"the graph is empty"}},
		"malformed": {graph(nil, [4]string{"gen", "request", "ghost", "x"}), []string{`edge "genrequestghostx" designates no node "ghost": invalid`}},
		"nothing in it": {&model.PipelineGraph{}, []string{
			"the graph has no generator node, where the request enters",
			"the graph has no sink node, where the response leaves",
			"the graph has no model, model_fallback or answering plugin node, so nothing answers the request",
		}},
		"plugin that answers": {&model.PipelineGraph{
			Nodes: nodes{node("gen", model.NodeTypeGenerator, ""), node("dummy", model.NodeTypePlugin, `{"pluginName":"dummy-model"}`), node("sink", model.NodeTypeSink, "")},
			Edges: []model.PipelineEdge{
				{ID: "a", Source: "gen", SourcePort: "request", Target: "dummy", TargetPort: "request"},
				{ID: "b", Source: "dummy", SourcePort: "response", Target: "sink", TargetPort: "response"},
			}}, nil},
		"declared response output": {&model.PipelineGraph{
			Nodes: nodes{node("gen", model.NodeTypeGenerator, ""), node("s", model.NodeTypePlugin, `{"pluginName":"script-processor","config":{"inputs":[{"name":"r","portType":"request"}],"outputs":[{"name":"a","portType":"response"}]}}`), node("sink", model.NodeTypeSink, "")},
			Edges: []model.PipelineEdge{
				{ID: "a", Source: "gen", SourcePort: "request", Target: "s", TargetPort: "r"},
				{ID: "b", Source: "s", SourcePort: "a", Target: "sink", TargetPort: "response"},
			}}, []string{"the graph has no model, model_fallback or answering plugin node, so nothing answers the request"}},
		"plugin settings": {graph(nodes{
			node("good", model.NodeTypePlugin, `{"pluginName":"tuned","config":{"mode":"a","level":1.5,"count":2,"on":true,"list":[],"extra":null}}`),
			node("bad", model.NodeTypePlugin, `{"pluginName":"tuned","config":{"mode":"c","level":"1","count":2.5}}`),
			node("none", model.NodeTypePlugin, `{"pluginName":"tuned"}`),
		}), []string{
			`warning: good: unknown setting "extra"; it has count, level, list, mode, on`,
			`warning: bad: the setting "count" must be of type integer`,
			`warning: bad: the setting "level" must be of type number`,
			`warning: bad: the setting "mode" must be one of a b`,
			`warning: none: the setting "mode" is required`,
		}},
		"plugin settings beside config": {graph(nodes{
			node("misplaced", model.NodeTypePlugin, `{"pluginName":"tuned","mode":"a","level":1,"config":{"mode":"b"}}`),
			node("no schema", model.NodeTypePlugin, `{"pluginName":"script-processor","script":"x"}`),
			node("other case", model.NodeTypePlugin, `{"PluginName":"tuned","Config":{"mode":"a"}}`),
		}), []string{
			`warning: misplaced: "level" is ignored beside "config": settings go inside it`,
			`warning: misplaced: "mode" is ignored beside "config": settings go inside it`,
			`warning: no schema: "script" is ignored beside "config": settings go inside it`,
		}},
		"unknown plugin": {graph(nodes{node("p", model.NodeTypePlugin, `{"pluginName":"nope"}`)}, [4]string{"gen", "request", "p", "request"}),
			[]string{`p: plugin "nope" is not available`}},
		"required input": {graph(nodes{guard}), []string{"guard.request: required input, nothing feeds it"}},
		"unknown ports": {graph(nodes{guard}, guardFed, [4]string{"guard", "risk", "llm", "model"}), []string{
			"guard.risk: no such output port; it has request, suspicious, category",
			"llm.model: no such input port; it has request, model_name",
		}},
		"mismatched types": {graph(nodes{guard}, guardFed, [4]string{"guard", "suspicious", "llm", "model_name"}),
			[]string{"llm.model_name: expects a string, but guard.suspicious is a boolean"}},
		"boolean read as a number": {graph(nodes{guard, compare("")}, guardFed, [4]string{"guard", "suspicious", "cmp", "value"}), nil},
		"number read as a boolean": {graph(nodes{node("v", model.NodeTypeValue, `{"portType":"number","value":"1"}`), node("stop", model.NodeTypeBlock, "")}, [4]string{"v", "value", "stop", "condition"}), nil},
		"two sources": {graph(nodes{guard}, guardFed, [4]string{"guard", "request", "llm", "request"}),
			[]string{"llm.request: is fed by both gen.request and guard.request; keep one"}},
		"cycle": {graph(nodes{guard, node("guard2", model.NodeTypePlugin, `{"pluginName":"guard"}`)},
			[4]string{"guard", "request", "guard2", "request"}, [4]string{"guard2", "request", "guard", "request"}),
			[]string{"the graph has a cycle: guard -> guard2 -> guard"}},
		"block before the model": {graph(nodes{guard, node("stop", model.NodeTypeBlock, "")}, guardFed, [4]string{"guard", "suspicious", "stop", "condition"}), nil},
		"block after the model": {graph(nodes{node("s", model.NodeTypePlugin, `{"pluginName":"script-processor","config":{"inputs":[{"name":"r","portType":"response"}],"outputs":[{"name":"bad","portType":"boolean"}]}}`), node("stop", model.NodeTypeBlock, "")},
			[4]string{"llm", "response", "s", "r"}, [4]string{"s", "bad", "stop", "condition"}),
			[]string{"stop: depends on the output of a model and would never run; feed its condition from nodes before the model"}},
		"unnamed models": {graph(nodes{node("m", model.NodeTypeModel, "{}"), node("ref", model.NodeTypeModelRef, ""), node("fb", model.NodeTypeModelFallback, `{"models":[""]}`)},
			[4]string{"gen", "request", "m", "request"}, [4]string{"gen", "request", "fb", "request"}), []string{
			"m: names no model: set proxyName or feed its model_name port",
			"ref: names no model: set proxyName",
			"fb: names no model: list some in models or feed its model_name port",
		}},
		"passthrough model":   {graph(nodes{node("m", model.NodeTypeModel, `{"passthrough":true}`)}, [4]string{"gen", "request", "m", "request"}), nil},
		"date range":          {graph(nodes{node("on", model.NodeTypeDateRange, `{"ranges":[{"start":"2027-01-01"}]}`), node("stop", model.NodeTypeBlock, "")}, [4]string{"on", "active", "stop", "condition"}), nil},
		"date range unset":    {graph(nodes{node("on", model.NodeTypeDateRange, "")}), []string{"on: has no period"}},
		"date range reversed": {graph(nodes{node("on", model.NodeTypeDateRange, `{"ranges":[{"start":"2027-02-01","end":"2027-01-01"}]}`)}), []string{"on: period 1: ends before it starts"}},
		"compare unfed":       {graph(nodes{compare("")}), []string{"cmp: neither value nor text is connected"}},
		"compare text": {graph(nodes{guard, compare(`{"op":"gt"}`)}, guardFed, [4]string{"guard", "category", "cmp", "text"}), []string{
			"cmp: text is connected, but expected is empty",
			`cmp: operator "gt" does not apply to text; use eq or ne`,
		}},
		"compare operator": {graph(nodes{guard, compare(`{"op":">"}`)}, guardFed, [4]string{"guard", "suspicious", "cmp", "value"}),
			[]string{`cmp: unknown operator ">"; use one of gt, gte, lt, lte, eq, ne`}},
		"compare both": {graph(nodes{guard, compare(`{"op":"eq","expected":"a"}`)}, guardFed, [4]string{"guard", "category", "cmp", "text"}, [4]string{"guard", "suspicious", "cmp", "value"}),
			[]string{"cmp: value and text are both connected; keep one"}},
		"settings of another shape": {graph(nodes{guard, compare(`{"threshold":"high"}`)}, guardFed, [4]string{"guard", "suspicious", "cmp", "value"}),
			[]string{"cmp: invalid settings: json: cannot unmarshal string into Go struct field CompareNodeData.threshold of type float64"}},
		"value emits its type": {graph(nodes{node("v", model.NodeTypeValue, `{"portType":"number","value":"1"}`)}, [4]string{"v", "value", "llm", "model_name"}),
			[]string{"llm.model_name: expects a string, but v.value is a number"}},
		"trace declares ports": {graph(nodes{guard, node("t", model.NodeTypeTrace, `{"inputs":[{"name":"c"},{"name":"s","portType":"boolean"}]}`)}, guardFed,
			[4]string{"guard", "category", "t", "c"}, [4]string{"guard", "suspicious", "t", "s"}, [4]string{"guard", "suspicious", "t", "condition"}), nil},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, p := range Check(tc.graph, testTypes) {
				got = append(got, p.String())
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("problems:\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}
