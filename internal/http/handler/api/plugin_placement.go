package api

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
)

// The secrets of a plugin node are stored per scope, plugin and node ID: an
// organization's virtual models and middlewares share the organization's
// scope, a member's personal virtual models share the member's. Two pipelines
// of one scope holding a plugin node of the same plugin and ID would share its
// secrets, and removing the node from either would delete them for the other.
// Every write of a graph checks it, as the Provisionning API does
// (service.ProvisioningService.checkPipeline); an import gives the conflicting
// nodes new IDs instead.

// pluginNodeConflictResponse is the 409 answered to a graph whose plugin node
// another pipeline of the same scope already places. The editor words it in
// the page language from its fields.
type pluginNodeConflictResponse struct {
	Error struct {
		Type     string `json:"type"`
		Message  string `json:"message"`
		Node     string `json:"node"`
		Plugin   string `json:"plugin"`
		Pipeline string `json:"pipeline"`
	} `json:"error"`
}

func writePluginNodeConflict(w http.ResponseWriter, c *model.PluginPlacementConflict) {
	var resp pluginNodeConflictResponse
	resp.Error.Type = "plugin_node_conflict"
	resp.Error.Message = c.Error()
	resp.Error.Node, resp.Error.Plugin, resp.Error.Pipeline = c.Node, c.Plugin, c.Pipeline
	writeJSON(w, http.StatusConflict, resp)
}

// newPluginNodeID is the ID given to an imported plugin node whose ID another
// pipeline of the scope already places.
func newPluginNodeID() string {
	return "node-" + uuid.NewString()
}

// orgPipelineGraphs lists the graphs of the organization's virtual models and
// middlewares, but the one of ID skip, the pipeline being written.
func (h *Handler) orgPipelineGraphs(ctx context.Context, orgID model.OrgID, skip string) ([]model.NamedGraph, error) {
	vms, err := h.virtualModelStore.ListVirtualModels(ctx, orgID)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	var mws []model.Middleware
	if h.middlewareStore != nil {
		if mws, err = h.middlewareStore.ListMiddlewares(ctx, orgID); err != nil {
			return nil, errors.WithStack(err)
		}
	}
	others := make([]model.NamedGraph, 0, len(vms)+len(mws))
	for _, vm := range vms {
		if string(vm.ID()) != skip {
			others = append(others, model.NamedGraph{Name: vm.Name(), Graph: vm.Graph()})
		}
	}
	for _, mw := range mws {
		if string(mw.ID()) != skip {
			others = append(others, model.NamedGraph{Name: mw.Name(), Graph: mw.Graph()})
		}
	}
	return others, nil
}

// personalPipelineGraphs lists the graphs of the member's personal virtual
// models, but the one of ID skip, the pipeline being written.
func (h *Handler) personalPipelineGraphs(ctx context.Context, userID model.UserID, skip string) ([]model.NamedGraph, error) {
	vms, err := h.personalVMStore.ListPersonalVirtualModels(ctx, userID)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	others := make([]model.NamedGraph, 0, len(vms))
	for _, vm := range vms {
		if string(vm.ID()) != skip {
			others = append(others, model.NamedGraph{Name: vm.Name(), Graph: vm.Graph()})
		}
	}
	return others, nil
}

// rejectPluginNodeConflict answers 409 when graph places a plugin node one of
// others already places, 500 when others could not be listed, and reports
// whether it did.
func rejectPluginNodeConflict(w http.ResponseWriter, graph *model.PipelineGraph, others []model.NamedGraph, err error) bool {
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return true
	}
	if c := model.FindPluginPlacementConflict(graph, others); c != nil {
		writePluginNodeConflict(w, c)
		return true
	}
	return false
}
