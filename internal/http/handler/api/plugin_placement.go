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
// middlewares, but the pipeline being written: the one of ID skip in family. A
// virtual model and a middleware may share an ID, chosen by the Provisionning
// API's client: only the family under write is skipped.
func (h *Handler) orgPipelineGraphs(ctx context.Context, orgID model.OrgID, family, skip string) ([]model.NamedGraph, error) {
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
		if family != model.FamilyVirtualModel || string(vm.ID()) != skip {
			others = append(others, model.NamedGraph{Name: vm.Name(), Graph: vm.Graph()})
		}
	}
	for _, mw := range mws {
		if family != model.FamilyMiddleware || string(mw.ID()) != skip {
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

// rejectPluginNodeConflict answers 409 when graph adds to previous, the graph
// it replaces (nil for a new pipeline), a plugin node another pipeline of the
// scope places, 500 when others fails, and reports whether it did. others
// lists the other pipelines, only when graph adds a plugin node.
func rejectPluginNodeConflict(w http.ResponseWriter, graph, previous *model.PipelineGraph, others func() ([]model.NamedGraph, error)) bool {
	if len(model.AddedPluginPlacements(graph, previous)) == 0 {
		return false
	}
	list, err := others()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return true
	}
	if c := model.FindAddedPluginPlacementConflict(graph, previous, list); c != nil {
		writePluginNodeConflict(w, c)
		return true
	}
	return false
}

// ownPluginNodes gives the plugin nodes of an imported graph that another
// pipeline of the scope places IDs of their own. others is only called when
// the graph holds a plugin node.
func ownPluginNodes(graph *model.PipelineGraph, others func() ([]model.NamedGraph, error)) (*model.PipelineGraph, error) {
	if len(model.PluginPlacements(graph)) == 0 {
		return graph, nil
	}
	list, err := others()
	if err != nil {
		return nil, err
	}
	return model.ReassignConflictingPluginNodes(graph, list, newPluginNodeID), nil
}
