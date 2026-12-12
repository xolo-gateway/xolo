package org

import (
	"context"
	"log/slog"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// The virtual models and middlewares of an organization share one secret
// scope: the report of the plugin nodes they share (#303) covers both, from
// either page. The page lists one family; the report lists the other. A
// failure to list it is logged and the report covers the family in hand: it
// only informs.

// sharedPluginNodesWithVirtualModels reports the shared plugin nodes for the
// virtual models page, which listed vms.
func (h *Handler) sharedPluginNodesWithVirtualModels(ctx context.Context, orgID model.OrgID, vms []model.VirtualModel) []model.SharedPluginPlacement {
	var mws []model.Middleware
	if h.middlewareStore != nil {
		var err error
		if mws, err = h.middlewareStore.ListMiddlewares(ctx, orgID); err != nil {
			slog.ErrorContext(ctx, "could not list middlewares for the shared plugin nodes", slog.Any("error", err))
		}
	}
	return sharedPluginNodes(ctx, orgID, vms, mws)
}

// sharedPluginNodesWithMiddlewares reports the shared plugin nodes for the
// middlewares page, which listed mws.
func (h *Handler) sharedPluginNodesWithMiddlewares(ctx context.Context, orgID model.OrgID, mws []model.Middleware) []model.SharedPluginPlacement {
	var vms []model.VirtualModel
	if h.virtualModelStore != nil {
		var err error
		if vms, err = h.virtualModelStore.ListVirtualModels(ctx, orgID); err != nil {
			slog.ErrorContext(ctx, "could not list virtual models for the shared plugin nodes", slog.Any("error", err))
		}
	}
	return sharedPluginNodes(ctx, orgID, vms, mws)
}

// sharedPluginNodes reports the plugin nodes the pipelines of the
// organization share. Each pipeline is named with its kind; one of a kind the
// member may not read is named by its kind alone, so that the report tells of
// the conflict without disclosing what the member's role keeps from them.
func sharedPluginNodes(ctx context.Context, orgID model.OrgID, vms []model.VirtualModel, mws []model.Middleware) []model.SharedPluginPlacement {
	readVMs := common.HasPermission(ctx, orgID, rbac.PermVirtualModelsRead)
	readMWs := common.HasPermission(ctx, orgID, rbac.PermMiddlewaresRead)
	hiddenVM := i18n.T(ctx, "common.shared_plugin_nodes.hidden_virtual_model")
	hiddenMW := i18n.T(ctx, "common.shared_plugin_nodes.hidden_middleware")
	graphs := make([]model.NamedGraph, 0, len(vms)+len(mws))
	for _, vm := range vms {
		name := hiddenVM
		if readVMs {
			name = i18n.T(ctx, "common.shared_plugin_nodes.virtual_model", vm.Name())
		}
		graphs = append(graphs, model.NamedGraph{Name: name, Graph: vm.Graph()})
	}
	for _, mw := range mws {
		name := hiddenMW
		if readMWs {
			name = i18n.T(ctx, "common.shared_plugin_nodes.middleware", mw.Name())
		}
		graphs = append(graphs, model.NamedGraph{Name: name, Graph: mw.Graph()})
	}
	// A conflict between pipelines the member may read none of is left out:
	// they can neither tell them apart nor follow the procedure the report
	// gives. In the others, the hidden pipelines of a kind are counted in one
	// entry, which tells whether the conflict is resolved as they decrease.
	var shared []model.SharedPluginPlacement
	for _, s := range model.SharedPluginPlacements(graphs) {
		var names []string
		hidden := map[string]int{}
		for _, name := range s.Pipelines {
			if name == hiddenVM || name == hiddenMW {
				hidden[name]++
				continue
			}
			names = append(names, name)
		}
		if len(names) == 0 {
			continue
		}
		for _, kind := range []struct{ label, plural string }{
			{hiddenVM, "common.shared_plugin_nodes.hidden_virtual_models"},
			{hiddenMW, "common.shared_plugin_nodes.hidden_middlewares"},
		} {
			switch n := hidden[kind.label]; {
			case n == 1:
				names = append(names, kind.label)
			case n > 1:
				names = append(names, i18n.T(ctx, kind.plural, n))
			}
		}
		s.Pipelines = names
		shared = append(shared, s)
	}
	return shared
}
