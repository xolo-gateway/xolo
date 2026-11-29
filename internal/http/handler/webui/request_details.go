package webui

import (
	"log/slog"
	"net/http"

	"github.com/a-h/templ"
	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	webcommon "github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
)

// getRequestDetails serves the details panel of one of the member's own
// requests, on their personal usage page. A request of someone else answers
// the same 404 as one that does not exist: the identifier is global.
func (h *Handler) getRequestDetails(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := httpCtx.User(ctx)
	if user == nil {
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
		return
	}

	record, err := h.usageStore.GetUsageRecord(ctx, model.UsageRecordID(r.PathValue("id")))
	switch {
	case errors.Is(err, port.ErrNotFound):
		http.NotFound(w, r)
		return
	case err != nil:
		slog.ErrorContext(ctx, "could not load usage record", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	if record.UserID() != user.ID() {
		http.NotFound(w, r)
		return
	}

	in, err := webcommon.RequestDetailsInput(ctx, h.usageStore, h.providerStore, record)
	if err != nil {
		slog.ErrorContext(ctx, "could not load request details", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	in.Level = common.RequestDetailMember
	in.OwnRequest = true
	// The member's log shows a cost in the currency of its organization.
	for _, m := range httpCtx.Memberships(ctx) {
		if m.OrgID() == record.OrgID() && m.Org() != nil {
			webcommon.ConvertRequestCost(ctx, h.exchangeRateService, &in, m.Org().Currency())
		}
	}

	vm := common.BuildRequestDetails(ctx, in)
	vm.Graphs = h.personalGraphLinks(ctx, user, in.Trace, "requests/"+string(record.ID()))
	templ.Handler(common.RequestDetails(vm)).ServeHTTP(w, r)
}

// getFailureDetails serves the details panel of one of the member's own
// requests the provider failed, on their personal usage page, under the same
// rules as getRequestDetails.
func (h *Handler) getFailureDetails(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := httpCtx.User(ctx)
	if user == nil {
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
		return
	}

	failure, err := h.usageStore.GetRequestFailure(ctx, model.RequestFailureID(r.PathValue("id")))
	switch {
	case errors.Is(err, port.ErrNotFound):
		http.NotFound(w, r)
		return
	case err != nil:
		slog.ErrorContext(ctx, "could not load request failure", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	if failure.UserID != user.ID() {
		http.NotFound(w, r)
		return
	}

	in := webcommon.RequestFailureDetailsInput(ctx, h.providerStore, failure)
	in.Level = common.RequestDetailMember
	in.OwnRequest = true

	vm := common.BuildRequestDetails(ctx, in)
	vm.Graphs = h.personalGraphLinks(ctx, user, failure.Trace, "failures/"+string(failure.ID))
	templ.Handler(common.RequestDetails(vm)).ServeHTTP(w, r)
}
