package profile

import (
	"encoding/json"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// The personal virtual models of a member share the member's secret scope.
func TestSharedPersonalPluginNodes(t *testing.T) {
	graph := func(plugin string) *model.PipelineGraph {
		data, err := json.Marshal(model.PluginNodeData{PluginName: plugin})
		if err != nil {
			t.Fatal(err)
		}
		return &model.PipelineGraph{Nodes: []model.PipelineNode{{ID: "memory", Type: model.NodeTypePlugin, Data: data}}}
	}
	vm := func(name, plugin string) model.PersonalVirtualModel {
		pvm := model.NewPersonalVirtualModel("user", name, "")
		pvm.SetGraph(graph(plugin))
		return pvm
	}
	shared := sharedPersonalPluginNodes([]model.PersonalVirtualModel{
		vm("notes", "mcp-bridge"), vm("drafts", "mcp-bridge"), vm("guarded", "deviance-guard"),
	})
	if len(shared) != 1 || shared[0].Plugin != "mcp-bridge" || len(shared[0].Pipelines) != 2 ||
		shared[0].Pipelines[0] != "drafts" || shared[0].Pipelines[1] != "notes" {
		t.Fatalf("expected the memory node of mcp-bridge shared by drafts and notes, got %+v", shared)
	}
}
