package webui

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
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	profileComponent "github.com/xolo-gateway/xolo/internal/http/handler/webui/profile/component"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// personalGraphLinks returns the member's own personal virtual models the
// request ran, each opening its graph with the request laid over it. The
// pipelines of an organization stay folded on the personal page: they are
// opened from the organization's usage, by those who read them.
func (h *Handler) personalGraphLinks(ctx context.Context, user model.User, trace *model.UsageTrace, path string) []common.RequestGraphLink {
	var links []common.RequestGraphLink
	for _, ref := range common.TraceGraphs(trace) {
		pvm, err := h.ownPersonalModel(ctx, user, ref)
		if err != nil {
			if !errors.Is(err, port.ErrNotFound) {
				slog.WarnContext(ctx, "could not load the personal virtual model of a request", slogx.Error(err))
			}
			continue
		}
		links = append(links, common.RequestGraphLink{
			Kind:  i18n.T(ctx, "request_details.graph.personal_vm"),
			Label: pvm.Name(),
			Href:  common.BaseURLString(ctx, common.WithPath("/usage/", path, "/graph")) + "?ref=" + url.QueryEscape(ref.String()),
		})
	}
	return links
}

// ownPersonalModel returns the personal virtual model ref designates when it
// is user's, port.ErrNotFound otherwise; a store failure is returned as is.
func (h *Handler) ownPersonalModel(ctx context.Context, user model.User, ref model.PipelineGraphRef) (model.PersonalVirtualModel, error) {
	if ref.Kind != model.PipelineGraphPersonalVM || h.personalVMStore == nil {
		return nil, errors.WithStack(port.ErrNotFound)
	}
	pvm, err := h.personalVMStore.GetPersonalVirtualModelByID(ctx, model.PersonalVirtualModelID(ref.ID))
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if pvm.UserID() != user.ID() {
		return nil, errors.WithStack(port.ErrNotFound)
	}
	return pvm, nil
}

// getRequestGraph opens, read-only, a personal virtual model one of the
// member's requests ran, with the request laid over its graph. Like the
// details panel of the personal page, it answers the author of the request
// whatever team it was charged to: a team's scope governs who reads the usage
// of others, not a member's own.
func (h *Handler) getRequestGraph(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := httpCtx.User(ctx)
	if user == nil {
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
		return
	}
	record, err := h.usageStore.GetUsageRecord(ctx, model.UsageRecordID(r.PathValue("id")))
	if err != nil {
		writeGraphLookupError(ctx, w, r, err)
		return
	}
	if record.UserID() != user.ID() {
		http.NotFound(w, r)
		return
	}
	trace, err := h.usageStore.GetUsageTrace(ctx, record.ID())
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		writeGraphLookupError(ctx, w, r, err)
		return
	}
	h.servePersonalGraph(w, r, user, string(record.ID()), record.CreatedAt(), trace, false)
}

// getFailureGraph is getRequestGraph for a request the provider failed or
// the pipeline refused.
func (h *Handler) getFailureGraph(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := httpCtx.User(ctx)
	if user == nil {
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
		return
	}
	failure, err := h.usageStore.GetRequestFailure(ctx, model.RequestFailureID(r.PathValue("id")))
	if err != nil {
		writeGraphLookupError(ctx, w, r, err)
		return
	}
	if failure.UserID != user.ID() {
		http.NotFound(w, r)
		return
	}
	h.servePersonalGraph(w, r, user, string(failure.ID), failure.CreatedAt, failure.Trace, failure.ErrorClass == "rejected")
}

func writeGraphLookupError(ctx context.Context, w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, port.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	slog.ErrorContext(ctx, "could not load the request of a pipeline overlay", slogx.Error(err))
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}

func (h *Handler) servePersonalGraph(w http.ResponseWriter, r *http.Request, user model.User, id string, createdAt time.Time, trace *model.UsageTrace, rejected bool) {
	ctx := r.Context()
	ref, ok := model.ParsePipelineGraphRef(r.URL.Query().Get("ref"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	ran := false
	for _, graph := range common.TraceGraphs(trace) {
		ran = ran || graph == ref
	}
	if !ran {
		http.NotFound(w, r)
		return
	}
	pvm, err := h.ownPersonalModel(ctx, user, ref)
	if err != nil {
		writeGraphLookupError(ctx, w, r, err)
		return
	}

	overlay, err := json.Marshal(common.PipelineOverlay{
		RequestID: id,
		CreatedAt: createdAt,
		Rejected:  rejected,
		Truncated: trace != nil && trace.Truncated,
		Changed:   pvm.UpdatedAt().After(createdAt),
		Nodes:     common.BuildPipelineOverlay(trace, ref),
	})
	if err != nil {
		slog.ErrorContext(ctx, "could not encode a pipeline overlay", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	vmodel := profileComponent.PersonalModelEditorVModel{
		VM:          pvm,
		APIBase:     httpCtx.BaseURL(ctx).String(),
		Overlay:     string(overlay),
		OverlayBack: common.BaseURLString(ctx, common.WithPath("/usage")),
		AppLayoutVModel: common.AppLayoutVModel{
			User:         user,
			SelectedItem: "usage",
			FullBleed:    true,
			Breadcrumbs: []common.BreadcrumbItem{
				{Label: i18n.T(ctx, "profile.breadcrumb.personal_space"), Href: common.LocalURL(ctx, "/usage")},
				{Label: i18n.T(ctx, "request_details.graph.breadcrumb", id), Href: common.LocalURL(ctx, "/usage")},
				{Label: pvm.Name(), Href: ""},
			},
		},
	}
	templ.Handler(profileComponent.PersonalModelEditorPage(vmodel)).ServeHTTP(w, r)
}
