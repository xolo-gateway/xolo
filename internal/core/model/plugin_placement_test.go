package model

import (
	"encoding/json"
	"slices"
	"testing"
)

func pluginNode(id, plugin string) PipelineNode {
	data, _ := json.Marshal(PluginNodeData{PluginName: plugin})
	return PipelineNode{ID: id, Type: NodeTypePlugin, Data: data}
}

func TestFindPluginPlacementConflict(t *testing.T) {
	graph := &PipelineGraph{Nodes: []PipelineNode{
		{ID: "gen", Type: NodeTypeGenerator},
		pluginNode("guard", "deviance-guard"),
	}}
	cases := []struct {
		name   string
		others []NamedGraph
		want   *PluginPlacementConflict
	}{
		{name: "no other pipeline"},
		{
			name:   "same plugin and node",
			others: []NamedGraph{{Name: "a"}, {Name: "b", Graph: &PipelineGraph{Nodes: []PipelineNode{pluginNode("guard", "deviance-guard")}}}},
			want:   &PluginPlacementConflict{PluginPlacement: PluginPlacement{Plugin: "deviance-guard", Node: "guard"}, Pipeline: "b"},
		},
		{
			// Another plugin under the same ID stores its secrets apart.
			name:   "same node of another plugin",
			others: []NamedGraph{{Name: "b", Graph: &PipelineGraph{Nodes: []PipelineNode{pluginNode("guard", "mcp-bridge")}}}},
		},
		{
			// Built-in nodes hold no secret.
			name:   "same built-in node",
			others: []NamedGraph{{Name: "b", Graph: &PipelineGraph{Nodes: []PipelineNode{{ID: "gen", Type: NodeTypeGenerator}}}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := FindPluginPlacementConflict(graph, tc.others)
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestReassignConflictingPluginNodes(t *testing.T) {
	graph := &PipelineGraph{
		Nodes: []PipelineNode{
			{ID: "gen", Type: NodeTypeGenerator},
			pluginNode("guard", "deviance-guard"),
			pluginNode("bridge", "mcp-bridge"),
			{ID: "sink", Type: NodeTypeSink},
		},
		Edges: []PipelineEdge{
			{ID: "e1", Source: "gen", Target: "guard"},
			{ID: "e2", Source: "guard", Target: "bridge"},
			{ID: "e3", Source: "bridge", Target: "sink"},
		},
	}
	others := []NamedGraph{{Name: "a", Graph: &PipelineGraph{Nodes: []PipelineNode{
		pluginNode("guard", "deviance-guard"),
		// The same ID under another plugin is no conflict.
		pluginNode("bridge", "pseudonymizer"),
	}}}}

	if got := ReassignConflictingPluginNodes(graph, nil, nil); got != graph {
		t.Fatal("without a conflict the graph must be returned as is")
	}

	got := ReassignConflictingPluginNodes(graph, others, func() string { return "fresh" })
	ids := []string{}
	for _, n := range got.Nodes {
		ids = append(ids, n.ID)
	}
	if want := []string{"gen", "fresh", "bridge", "sink"}; !slices.Equal(ids, want) {
		t.Fatalf("nodes: got %v, want %v", ids, want)
	}
	edges := [][2]string{}
	for _, e := range got.Edges {
		edges = append(edges, [2]string{e.Source, e.Target})
	}
	if want := [][2]string{{"gen", "fresh"}, {"fresh", "bridge"}, {"bridge", "sink"}}; !slices.Equal(edges, want) {
		t.Fatalf("edges: got %v, want %v", edges, want)
	}
	if FindPluginPlacementConflict(got, others) != nil {
		t.Fatal("the reassigned graph must not conflict")
	}
	// The caller's graph is left untouched.
	if graph.Nodes[1].ID != "guard" || graph.Edges[0].Target != "guard" {
		t.Fatal("the original graph was modified")
	}
}

// Only the plugin nodes a graph adds to the one it replaces are compared.
func TestFindAddedPluginPlacementConflict(t *testing.T) {
	previous := &PipelineGraph{Nodes: []PipelineNode{pluginNode("guard", "deviance-guard")}}
	graph := &PipelineGraph{Nodes: []PipelineNode{pluginNode("guard", "deviance-guard"), pluginNode("bridge", "mcp-bridge")}}
	others := []NamedGraph{{Name: "a", Graph: &PipelineGraph{Nodes: []PipelineNode{pluginNode("guard", "deviance-guard")}}}}

	if got := AddedPluginPlacements(graph, previous); !slices.Equal(got, []PluginPlacement{{Plugin: "mcp-bridge", Node: "bridge"}}) {
		t.Fatalf("added: got %v", got)
	}
	if c := FindAddedPluginPlacementConflict(graph, previous, others); c != nil {
		t.Fatalf("a conflict already held must be tolerated, got %v", c)
	}
	if c := FindAddedPluginPlacementConflict(graph, nil, others); c == nil || c.Node != "guard" {
		t.Fatalf("a new pipeline must be compared in full, got %v", c)
	}
	others = append(others, NamedGraph{Name: "b", Graph: &PipelineGraph{Nodes: []PipelineNode{pluginNode("bridge", "mcp-bridge")}}})
	if c := FindAddedPluginPlacementConflict(graph, previous, others); c == nil || c.Node != "bridge" || c.Pipeline != "b" {
		t.Fatalf("an added node must be compared, got %v", c)
	}
}

func TestSharedPluginPlacements(t *testing.T) {
	graph := func(nodes ...PipelineNode) *PipelineGraph { return &PipelineGraph{Nodes: nodes} }
	shared := SharedPluginPlacements([]NamedGraph{
		{Name: "support", Graph: graph(pluginNode("guard", "deviance-guard"), pluginNode("memory", "mcp-bridge"))},
		{Name: "legal", Graph: graph(pluginNode("guard", "deviance-guard"))},
		// A middleware bearing the name of a virtual model is another
		// pipeline all the same.
		{Name: "support", Graph: graph(pluginNode("memory", "mcp-bridge"))},
		// Another plugin under the same ID stores its secrets apart.
		{Name: "sales", Graph: graph(pluginNode("guard", "mcp-bridge"))},
		{Name: "empty"},
	})
	want := []SharedPluginPlacement{
		{PluginPlacement: PluginPlacement{Plugin: "deviance-guard", Node: "guard"}, Pipelines: []string{"legal", "support"}},
		{PluginPlacement: PluginPlacement{Plugin: "mcp-bridge", Node: "memory"}, Pipelines: []string{"support", "support"}},
	}
	if !slices.EqualFunc(shared, want, func(a, b SharedPluginPlacement) bool {
		return a.PluginPlacement == b.PluginPlacement && slices.Equal(a.Pipelines, b.Pipelines)
	}) {
		t.Fatalf("got %+v, want %+v", shared, want)
	}
	if got := SharedPluginPlacements([]NamedGraph{{Name: "a", Graph: graph(pluginNode("guard", "deviance-guard"))}}); got != nil {
		t.Fatalf("a node placed once is not shared, got %+v", got)
	}
}
