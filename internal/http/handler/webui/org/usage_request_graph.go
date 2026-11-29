package org

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/a-h/templ"
	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/org/component"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// overlaidRequest is what a request lays over the graphs it ran.
type overlaidRequest struct {
	id        string
	createdAt time.Time
	trace     *model.UsageTrace
	rejected  bool
	// path is the request's path under the organization's usage,
	// "requests/<id>" or "failures/<id>".
	path string
}

// requestGraphLinks returns the pipelines of the organization the request
// ran that the viewer may open: a virtual model with virtual-models:read, a
// middleware with middlewares:read. A personal virtual model is its author's
// to open, from their personal page.
func (h *Handler) requestGraphLinks(ctx context.Context, org model.Organization, req overlaidRequest) []common.RequestGraphLink {
	var links []common.RequestGraphLink
	for _, ref := range common.TraceGraphs(req.trace) {
		name, ok := h.requestGraphName(ctx, org, ref)
		if !ok {
			continue
		}
		links = append(links, common.RequestGraphLink{
			Kind:  graphKindLabel(ctx, ref.Kind),
			Label: name,
			Href:  common.BaseURLString(ctx, common.WithPath("/orgs/", org.Slug(), "/usage/", req.path, "/graph")) + "?ref=" + url.QueryEscape(ref.String()),
		})
	}
	return links
}

// requestGraphName names the graph ref designates when the viewer may open
// it in the organization.
func (h *Handler) requestGraphName(ctx context.Context, org model.Organization, ref model.PipelineGraphRef) (string, bool) {
	entity, ok := h.requestGraphEntity(ctx, org, ref)
	if !ok {
		return "", false
	}
	return entity.name, true
}

// graphEntity is a pipeline-bearing entity of the organization, as the
// read-only editor opens it.
type graphEntity struct {
	id, name    string
	contextType string
	updatedAt   time.Time
	navItem     string
	navLabel    string
	listHref    string
}

func (h *Handler) requestGraphEntity(ctx context.Context, org model.Organization, ref model.PipelineGraphRef) (graphEntity, bool) {
	switch ref.Kind {
	case model.PipelineGraphVirtualModel:
		if !common.HasPermission(ctx, org.ID(), rbac.PermVirtualModelsRead) {
			return graphEntity{}, false
		}
		vm, err := h.virtualModelStore.GetVirtualModelByID(ctx, model.VirtualModelID(ref.ID))
		if err != nil || vm.OrgID() != org.ID() {
			if err != nil && !errors.Is(err, port.ErrNotFound) {
				slog.WarnContext(ctx, "could not load the virtual model of a request", slogx.Error(err))
			}
			return graphEntity{}, false
		}
		return graphEntity{
			id: string(vm.ID()), name: vm.Name(), updatedAt: vm.UpdatedAt(),
			navItem: "org-" + org.Slug() + "-virtual-models", navLabel: i18n.T(ctx, "org.nav.virtual_models"),
			listHref: "/orgs/" + org.Slug() + "/admin/virtual-models",
		}, true
	case model.PipelineGraphMiddleware:
		if !common.HasPermission(ctx, org.ID(), rbac.PermMiddlewaresRead) {
			return graphEntity{}, false
		}
		mw, err := h.middlewareStore.GetMiddlewareByID(ctx, model.MiddlewareID(ref.ID))
		if err != nil || mw.OrgID() != org.ID() {
			if err != nil && !errors.Is(err, port.ErrNotFound) {
				slog.WarnContext(ctx, "could not load the middleware of a request", slogx.Error(err))
			}
			return graphEntity{}, false
		}
		return graphEntity{
			id: string(mw.ID()), name: mw.Name(), contextType: "middleware", updatedAt: mw.UpdatedAt(),
			navItem: "org-" + org.Slug() + "-middlewares", navLabel: i18n.T(ctx, "org.nav.middlewares"),
			listHref: "/orgs/" + org.Slug() + "/admin/middlewares",
		}, true
	default:
		return graphEntity{}, false
	}
}

// graphKindLabel names what holds a graph.
func graphKindLabel(ctx context.Context, kind model.PipelineGraphKind) string {
	switch kind {
	case model.PipelineGraphMiddleware:
		return i18n.T(ctx, "request_details.graph.middleware")
	case model.PipelineGraphPersonalVM:
		return i18n.T(ctx, "request_details.graph.personal_vm")
	default:
		return i18n.T(ctx, "request_details.graph.virtual_model")
	}
}

// getUsageRequestGraph opens, read-only, a pipeline a request of the
// organization ran, with the request's timings laid over its graph. It
// answers the viewers of the full details of the request only (see
// requestDetailLevel), who may also read the pipeline.
func (h *Handler) getUsageRequestGraph(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	org, ok := h.overlayOrg(w, r)
	if !ok {
		return
	}
	scope, ok := h.usageScope(w, r, org)
	if !ok {
		return
	}
	record, err := h.usageStore.GetUsageRecord(ctx, model.UsageRecordID(r.PathValue("id")))
	if err != nil {
		writeOverlayLookupError(ctx, w, r, err)
		return
	}
	if record.OrgID() != org.ID() || !scope.covers(record.TeamID()) {
		http.NotFound(w, r)
		return
	}
	if level, _ := h.requestDetailLevel(r, org, record.UserID()); level != common.RequestDetailFull {
		http.NotFound(w, r)
		return
	}
	trace, err := h.usageStore.GetUsageTrace(ctx, record.ID())
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		writeOverlayLookupError(ctx, w, r, err)
		return
	}
	h.serveRequestGraph(w, r, org, overlaidRequest{
		id: string(record.ID()), createdAt: record.CreatedAt(), trace: trace, path: "requests/" + string(record.ID()),
	})
}

// getUsageFailureGraph is getUsageRequestGraph for a request the provider
// failed or the pipeline refused.
func (h *Handler) getUsageFailureGraph(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	org, ok := h.overlayOrg(w, r)
	if !ok {
		return
	}
	scope, ok := h.usageScope(w, r, org)
	if !ok {
		return
	}
	failure, err := h.usageStore.GetRequestFailure(ctx, model.RequestFailureID(r.PathValue("id")))
	if err != nil {
		writeOverlayLookupError(ctx, w, r, err)
		return
	}
	if failure.OrgID != org.ID() || !scope.covers(failure.TeamID) {
		http.NotFound(w, r)
		return
	}
	if level, _ := h.requestDetailLevel(r, org, failure.UserID); level != common.RequestDetailFull {
		http.NotFound(w, r)
		return
	}
	h.serveRequestGraph(w, r, org, overlaidRequest{
		id: string(failure.ID), createdAt: failure.CreatedAt, trace: failure.Trace,
		rejected: failure.ErrorClass == "rejected", path: "failures/" + string(failure.ID),
	})
}

func (h *Handler) overlayOrg(w http.ResponseWriter, r *http.Request) (model.Organization, bool) {
	org, err := h.orgFromSlug(r.Context(), r.PathValue("orgSlug"))
	if err != nil {
		http.NotFound(w, r)
		return nil, false
	}
	return org, true
}

func writeOverlayLookupError(ctx context.Context, w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, port.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	slog.ErrorContext(ctx, "could not load the request of a pipeline overlay", slogx.Error(err))
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}

// serveRequestGraph renders the read-only editor on the graph the ref query
// parameter designates, one the request ran, with the request laid over it.
func (h *Handler) serveRequestGraph(w http.ResponseWriter, r *http.Request, org model.Organization, req overlaidRequest) {
	ctx := r.Context()
	ref, ok := model.ParsePipelineGraphRef(r.URL.Query().Get("ref"))
	if !ok || !ranGraph(req.trace, ref) {
		http.NotFound(w, r)
		return
	}
	entity, ok := h.requestGraphEntity(ctx, org, ref)
	if !ok {
		http.NotFound(w, r)
		return
	}

	overlay, err := json.Marshal(common.PipelineOverlay{
		RequestID: req.id,
		CreatedAt: req.createdAt,
		Rejected:  req.rejected,
		Changed:   entity.updatedAt.After(req.createdAt),
		Nodes:     common.BuildPipelineOverlay(req.trace, ref),
	})
	if err != nil {
		slog.ErrorContext(ctx, "could not encode a pipeline overlay", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	usageHref := "/orgs/" + org.Slug() + "/usage"
	vmodel := component.PipelineEditorVModel{
		OrgSlug:     org.Slug(),
		EntityID:    entity.id,
		EntityName:  entity.name,
		APIBase:     httpCtx.BaseURL(ctx).String(),
		ContextType: entity.contextType,
		Readonly:    true,
		Overlay:     string(overlay),
		OverlayBack: common.BaseURLString(ctx, common.WithPath(usageHref)),
		AppLayoutVModel: common.AppLayoutVModel{
			User:         httpCtx.User(ctx),
			SelectedItem: "org-" + org.Slug() + "-usage",
			Context:      common.ContextOrg,
			ContextName:  org.Name(),
			ContextSlug:  org.Slug(),
			ContextOrgID: org.ID(),
			FullBleed:    true,
			Breadcrumbs: []common.BreadcrumbItem{
				{Label: org.Name(), Href: usageHref},
				{Label: i18n.T(ctx, "request_details.graph.breadcrumb", req.id), Href: usageHref},
				{Label: entity.name, Href: ""},
			},
		},
	}
	templ.Handler(component.PipelineEditorPage(vmodel)).ServeHTTP(w, r)
}

// ranGraph reports whether the trace holds a node of the graph ref
// designates: a request opens only the graphs it ran.
func ranGraph(trace *model.UsageTrace, ref model.PipelineGraphRef) bool {
	for _, ran := range common.TraceGraphs(trace) {
		if ran == ref {
			return true
		}
	}
	return false
}
