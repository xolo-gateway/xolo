package org

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

type listingVirtualModelStore struct {
	port.VirtualModelStore
	vms []model.VirtualModel
	err error
}

func (s listingVirtualModelStore) ListVirtualModels(context.Context, model.OrgID) ([]model.VirtualModel, error) {
	return s.vms, s.err
}

type listingMiddlewareStore struct {
	port.MiddlewareStore
	mws []model.Middleware
	err error
}

func (s listingMiddlewareStore) ListMiddlewares(context.Context, model.OrgID) ([]model.Middleware, error) {
	return s.mws, s.err
}

func pluginGraph(t *testing.T, plugin string, nodes ...string) *model.PipelineGraph {
	t.Helper()
	data, err := json.Marshal(model.PluginNodeData{PluginName: plugin})
	if err != nil {
		t.Fatal(err)
	}
	graph := &model.PipelineGraph{}
	for _, node := range nodes {
		graph.Nodes = append(graph.Nodes, model.PipelineNode{ID: node, Type: model.NodeTypePlugin, Data: data})
	}
	return graph
}

// withPermissions gives the request the permissions codes on every
// organization.
func withPermissions(codes ...rbac.Permission) context.Context {
	var list []string
	for _, c := range codes {
		list = append(list, string(c))
	}
	return httpCtx.SetPermissionResolver(context.Background(), func(context.Context, model.OrgID) (rbac.PermissionSet, error) {
		return rbac.NewPermissionSet(list, nil), nil
	})
}

// A virtual model and a middleware of the organization share its secret
// scope: a plugin node both place is reported, each named with its kind, from
// whichever page lists one of them.
func TestSharedPluginNodesAcrossVirtualModelsAndMiddlewares(t *testing.T) {
	org := model.NewOrganization("tenant", "acme", "Acme", "")
	vm := model.NewVirtualModel(org.ID(), "guard", "")
	vm.SetGraph(pluginGraph(t, "mcp-bridge", "memory"))
	mw := model.NewMiddleware(org.ID(), "guard", "")
	mw.SetGraph(pluginGraph(t, "mcp-bridge", "memory"))
	other := model.NewMiddleware(org.ID(), "audit", "")
	other.SetGraph(pluginGraph(t, "deviance-guard", "memory"))
	h := &Handler{
		virtualModelStore: listingVirtualModelStore{vms: []model.VirtualModel{vm}},
		middlewareStore:   listingMiddlewareStore{mws: []model.Middleware{mw, other}},
	}
	ctx := withPermissions(rbac.PermVirtualModelsRead, rbac.PermMiddlewaresRead)

	for name, shared := range map[string][]model.SharedPluginPlacement{
		"virtual models page": h.sharedPluginNodesWithVirtualModels(ctx, org.ID(), []model.VirtualModel{vm}),
		"middlewares page":    h.sharedPluginNodesWithMiddlewares(ctx, org.ID(), []model.Middleware{mw, other}),
	} {
		if len(shared) != 1 || shared[0].Node != "memory" || shared[0].Plugin != "mcp-bridge" {
			t.Fatalf("%s: expected the memory node of mcp-bridge, got %+v", name, shared)
		}
		if got := shared[0].Pipelines; len(got) != 2 || got[0] != "guard (middleware)" || got[1] != "guard (modèle virtuel)" {
			t.Errorf("%s: expected both pipelines named with their kind, got %q", name, got)
		}
	}

	// A member who may read the virtual models only learns that a
	// middleware shares the node, not which.
	shared := h.sharedPluginNodesWithVirtualModels(withPermissions(rbac.PermVirtualModelsRead), org.ID(), []model.VirtualModel{vm})
	if len(shared) != 1 || shared[0].Pipelines[0] != "guard (modèle virtuel)" || shared[0].Pipelines[1] != "un middleware" {
		t.Errorf("expected the middleware named by its kind alone, got %+v", shared)
	}

	// A conflict between middlewares only is left out for that member: they
	// could act on none of them.
	second := model.NewMiddleware(org.ID(), "audit-2", "")
	second.SetGraph(pluginGraph(t, "deviance-guard", "memory"))
	h.middlewareStore = listingMiddlewareStore{mws: []model.Middleware{other, second}}
	if shared := h.sharedPluginNodesWithVirtualModels(withPermissions(rbac.PermVirtualModelsRead), org.ID(), nil); len(shared) != 0 {
		t.Errorf("expected no conflict the member can act on, got %+v", shared)
	}
	if shared := h.sharedPluginNodesWithVirtualModels(ctx, org.ID(), nil); len(shared) != 1 {
		t.Errorf("expected the conflict reported to a member who may read the middlewares, got %+v", shared)
	}

	// The hidden pipelines of a kind are counted in one entry.
	auditVM := model.NewVirtualModel(org.ID(), "auditor", "")
	auditVM.SetGraph(pluginGraph(t, "deviance-guard", "memory"))
	shared = h.sharedPluginNodesWithVirtualModels(withPermissions(rbac.PermVirtualModelsRead), org.ID(), []model.VirtualModel{auditVM})
	if len(shared) != 1 || len(shared[0].Pipelines) != 2 || shared[0].Pipelines[0] != "auditor (modèle virtuel)" || shared[0].Pipelines[1] != "2 middlewares" {
		t.Errorf("expected the two hidden middlewares counted, got %+v", shared)
	}
}

// The family the page did not list failing to list, the report still covers
// the family in hand.
func TestSharedPluginNodesWhenTheOtherFamilyFails(t *testing.T) {
	org := model.NewOrganization("tenant", "acme", "Acme", "")
	support := model.NewVirtualModel(org.ID(), "support", "")
	support.SetGraph(pluginGraph(t, "mcp-bridge", "memory"))
	legal := model.NewVirtualModel(org.ID(), "legal", "")
	legal.SetGraph(pluginGraph(t, "mcp-bridge", "memory"))
	h := &Handler{middlewareStore: listingMiddlewareStore{err: errors.New("database unreachable")}}

	shared := h.sharedPluginNodesWithVirtualModels(withPermissions(rbac.PermVirtualModelsRead), org.ID(), []model.VirtualModel{support, legal})
	if len(shared) != 1 || len(shared[0].Pipelines) != 2 {
		t.Fatalf("expected the node the two virtual models share, got %+v", shared)
	}
}
