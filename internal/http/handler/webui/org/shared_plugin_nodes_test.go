package org

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

type listingVirtualModelStore struct {
	port.VirtualModelStore
	vms []model.VirtualModel
}

func (s listingVirtualModelStore) ListVirtualModels(context.Context, model.OrgID) ([]model.VirtualModel, error) {
	return s.vms, nil
}

type listingMiddlewareStore struct {
	port.MiddlewareStore
	mws []model.Middleware
}

func (s listingMiddlewareStore) ListMiddlewares(context.Context, model.OrgID) ([]model.Middleware, error) {
	return s.mws, nil
}

func pluginGraph(t *testing.T, node, plugin string) *model.PipelineGraph {
	t.Helper()
	data, err := json.Marshal(model.PluginNodeData{PluginName: plugin})
	if err != nil {
		t.Fatal(err)
	}
	return &model.PipelineGraph{Nodes: []model.PipelineNode{{ID: node, Type: model.NodeTypePlugin, Data: data}}}
}

// A virtual model and a middleware of the organization share its secret
// scope: a plugin node both place is reported, each named with its kind, from
// whichever page lists one of them.
func TestSharedPluginNodesAcrossVirtualModelsAndMiddlewares(t *testing.T) {
	org := model.NewOrganization("tenant", "acme", "Acme", "")
	vm := model.NewVirtualModel(org.ID(), "guard", "")
	vm.SetGraph(pluginGraph(t, "memory", "mcp-bridge"))
	mw := model.NewMiddleware(org.ID(), "guard", "")
	mw.SetGraph(pluginGraph(t, "memory", "mcp-bridge"))
	other := model.NewMiddleware(org.ID(), "audit", "")
	other.SetGraph(pluginGraph(t, "memory", "deviance-guard"))
	h := &Handler{
		virtualModelStore: listingVirtualModelStore{vms: []model.VirtualModel{vm}},
		middlewareStore:   listingMiddlewareStore{mws: []model.Middleware{mw, other}},
	}

	for name, shared := range map[string][]model.SharedPluginPlacement{
		"virtual models page": h.sharedPluginNodes(context.Background(), org.ID(), []model.VirtualModel{vm}, nil),
		"middlewares page":    h.sharedPluginNodes(context.Background(), org.ID(), nil, []model.Middleware{mw, other}),
	} {
		if len(shared) != 1 || shared[0].Node != "memory" || shared[0].Plugin != "mcp-bridge" {
			t.Fatalf("%s: expected the memory node of mcp-bridge, got %+v", name, shared)
		}
		if got := shared[0].Pipelines; len(got) != 2 || got[0] != "guard (middleware)" || got[1] != "guard (modèle virtuel)" {
			t.Errorf("%s: expected both pipelines named with their kind, got %q", name, got)
		}
	}
}
