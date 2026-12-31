package pipelinecheck

import (
	"slices"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

func TestRoutes(t *testing.T) {
	number, boolean, text := model.PortTypeNumber, model.PortTypeBoolean, model.PortTypeString
	types := append(slices.Clone(testTypes),
		NodeType{Type: model.NodeTypeSelect,
			InputPorts:  []Port{{Name: "condition", Type: boolean, Required: true}, {Name: "when_true", Type: text, Required: true}, {Name: "when_false", Type: text, Required: true}},
			OutputPorts: []Port{{Name: "value", Type: text}}},
		NodeType{Type: model.NodeTypeMath,
			InputPorts:  []Port{{Name: "a", Type: number}, {Name: "b", Type: number}, {Name: "c", Type: number}, {Name: "d", Type: number}},
			OutputPorts: []Port{{Name: "result", Type: number}}},
		NodeType{Type: model.NodeTypePlugin, PluginName: "scores", OutputPorts: []Port{{Name: "complexity", Type: number}, {Name: "budget", Type: number}}},
	)
	type nodes = []model.PipelineNode
	type edges = [][4]string

	// choose picks big or small by the condition from.
	choose := func(from, port string, more nodes, links edges) *model.PipelineGraph {
		return graph(append(nodes{
			node("s", model.NodeTypePlugin, `{"pluginName":"scores"}`),
			node("hard", model.NodeTypeCompare, `{"op":"gte","threshold":0.6}`),
			node("spent", model.NodeTypeCompare, `{"op":"gt","threshold":0.8}`),
			node("big", model.NodeTypeModelRef, `{"proxyName":"big"}`),
			node("small", model.NodeTypeModelRef, `{"proxyName":"small"}`),
			node("sel", model.NodeTypeSelect, ""),
		}, more...), append(edges{
			{"s", "complexity", "hard", "value"},
			{"s", "budget", "spent", "value"},
			{from, port, "sel", "condition"},
			{"big", "model_name", "sel", "when_true"},
			{"small", "model_name", "sel", "when_false"},
			{"sel", "value", "llm", "model_name"},
		}, links...)...)
	}
	combined := func(op string) *model.PipelineGraph {
		return choose("both", "result", nodes{node("both", model.NodeTypeMath, `{"op":"`+op+`"}`)},
			edges{{"hard", "result", "both", "a"}, {"spent", "result", "both", "b"}})
	}
	guard := node("guard", model.NodeTypePlugin, `{"pluginName":"guard"}`)
	guardFed := [4]string{"gen", "request", "guard", "request"}

	for name, tc := range map[string]struct {
		graph *model.PipelineGraph
		want  []string
	}{
		"no condition": {graph(nil), nil},
		"does not run": {&model.PipelineGraph{}, nil},
		"one condition": {choose("hard", "result", nil, nil), []string{
			"s.complexity gte 0.6: true -> llm calls big",
			"s.complexity gte 0.6: false -> llm calls small",
		}},
		"or": {combined("max"), []string{
			"s.complexity gte 0.6: true; s.budget gt 0.8: true -> llm calls big",
			"s.complexity gte 0.6: true; s.budget gt 0.8: false -> llm calls big",
			"s.complexity gte 0.6: false; s.budget gt 0.8: true -> llm calls big",
			"s.complexity gte 0.6: false; s.budget gt 0.8: false -> llm calls small",
		}},
		"and": {combined("product"), []string{
			"s.complexity gte 0.6: true; s.budget gt 0.8: true -> llm calls big",
			"s.complexity gte 0.6: true; s.budget gt 0.8: false -> llm calls small",
			"s.complexity gte 0.6: false; s.budget gt 0.8: true -> llm calls small",
			"s.complexity gte 0.6: false; s.budget gt 0.8: false -> llm calls small",
		}},
		"not": {choose("not", "result", nodes{node("not", model.NodeTypeCompare, `{"op":"lt","threshold":1}`)}, edges{{"hard", "result", "not", "value"}}), []string{
			"s.complexity gte 0.6: true -> llm calls small",
			"s.complexity gte 0.6: false -> llm calls big",
		}},
		"a number as a condition": {choose("s", "budget", nil, nil), []string{
			"s.budget is not 0: true -> llm calls big",
			"s.budget is not 0: false -> llm calls small",
		}},
		"text, block and output of a plugin": {graph(nodes{guard,
			node("is", model.NodeTypeCompare, `{"op":"ne","expected":"code"}`),
			node("no", model.NodeTypeBlock, ""),
			node("alt", model.NodeTypeSelect, ""),
			node("v", model.NodeTypeValue, `{"portType":"string","value":"other"}`),
		}, guardFed, [4]string{"guard", "suspicious", "no", "condition"}, [4]string{"guard", "category", "is", "text"},
			[4]string{"is", "result", "alt", "condition"}, [4]string{"v", "value", "alt", "when_true"}, [4]string{"guard", "category", "alt", "when_false"},
			[4]string{"alt", "value", "llm", "model_name"}), []string{
			"guard.suspicious: true -> blocked by no",
			`guard.suspicious: false; guard.category is not "code": true -> llm calls other`,
			`guard.suspicious: false; guard.category is not "code": false -> llm calls guard.category`,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, route := range Routes(tc.graph, types) {
				got = append(got, route.String())
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("Routes() =\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}
