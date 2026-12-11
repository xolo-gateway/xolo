package org

import (
	"context"
	"log/slog"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// sharedPluginNodes reports the plugin nodes several pipelines of the
// organization place, its virtual models and middlewares sharing one secret
// scope (#303). vms or mws, when nil, are listed here. The report only
// informs: a failure to list is logged and reports nothing.
func (h *Handler) sharedPluginNodes(ctx context.Context, orgID model.OrgID, vms []model.VirtualModel, mws []model.Middleware) []model.SharedPluginPlacement {
	var err error
	if vms == nil && h.virtualModelStore != nil {
		if vms, err = h.virtualModelStore.ListVirtualModels(ctx, orgID); err != nil {
			slog.ErrorContext(ctx, "could not list virtual models for the shared plugin nodes", slog.Any("error", err))
			return nil
		}
	}
	if mws == nil && h.middlewareStore != nil {
		if mws, err = h.middlewareStore.ListMiddlewares(ctx, orgID); err != nil {
			slog.ErrorContext(ctx, "could not list middlewares for the shared plugin nodes", slog.Any("error", err))
			return nil
		}
	}
	graphs := make([]model.NamedGraph, 0, len(vms)+len(mws))
	for _, vm := range vms {
		graphs = append(graphs, model.NamedGraph{Name: i18n.T(ctx, "common.shared_plugin_nodes.virtual_model", vm.Name()), Graph: vm.Graph()})
	}
	for _, mw := range mws {
		graphs = append(graphs, model.NamedGraph{Name: i18n.T(ctx, "common.shared_plugin_nodes.middleware", mw.Name()), Graph: mw.Graph()})
	}
	return model.SharedPluginPlacements(graphs)
}
