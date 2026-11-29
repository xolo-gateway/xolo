package org

import (
	"log/slog"
	"net/http"

	"github.com/a-h/templ"
	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	webcommon "github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
)

// getUsageRequestDetails serves the details panel of one request of the
// organization's usage log. Its readers of the providers see every span of
// its trace (see requestDetailLevel), the others what its author sees.
//
// It answers whoever may read the log: usage:read on the organization reads
// every request, usage:read held on teams only the requests attributed to
// those teams (see usageScope). A request of another organization, or of a
// team the viewer cannot read, answers the same 404 as one that does not
// exist.
func (h *Handler) getUsageRequestDetails(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	org, err := h.orgFromSlug(ctx, r.PathValue("orgSlug"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	scope, ok := h.usageScope(w, r, org)
	if !ok {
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
	if record.OrgID() != org.ID() || !scope.covers(record.TeamID()) {
		http.NotFound(w, r)
		return
	}

	in, err := webcommon.RequestDetailsInput(ctx, h.usageStore, h.providerStore, record)
	if err != nil {
		slog.ErrorContext(ctx, "could not load request details", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	in.Level, in.OwnRequest = h.requestDetailLevel(r, org, record.UserID())
	in.Caller = h.requestCaller(r, record.ApplicationID(), record.UserID())
	webcommon.ConvertRequestCost(ctx, h.exchangeRateService, &in, org.Currency())

	vm := common.BuildRequestDetails(ctx, in)
	if in.Level == common.RequestDetailFull {
		vm.Graphs = h.requestGraphLinks(ctx, org, overlaidRequest{trace: in.Trace, path: "requests/" + string(record.ID())})
	}
	templ.Handler(common.RequestDetails(vm)).ServeHTTP(w, r)
}

// getUsageFailureDetails serves the details panel of one request of the
// organization's usage log the provider failed, under the same rules as
// getUsageRequestDetails.
func (h *Handler) getUsageFailureDetails(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	org, err := h.orgFromSlug(ctx, r.PathValue("orgSlug"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	scope, ok := h.usageScope(w, r, org)
	if !ok {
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
	if failure.OrgID != org.ID() || !scope.covers(failure.TeamID) {
		http.NotFound(w, r)
		return
	}

	in := webcommon.RequestFailureDetailsInput(ctx, h.providerStore, failure)
	in.Level, in.OwnRequest = h.requestDetailLevel(r, org, failure.UserID)
	in.Caller = h.requestCaller(r, failure.ApplicationID, failure.UserID)

	vm := common.BuildRequestDetails(ctx, in)
	if in.Level == common.RequestDetailFull {
		vm.Graphs = h.requestGraphLinks(ctx, org, overlaidRequest{trace: failure.Trace, path: "failures/" + string(failure.ID)})
	}
	templ.Handler(common.RequestDetails(vm)).ServeHTTP(w, r)
}

// requestDetailLevel returns how much of a request of the organization the
// viewer sees, and whether they made it. The API keys of the providers, the
// attempts on them and the pipelines of the organization are shown to whoever
// reads its providers (providers:read on the organization: its owners and
// administrators); usage:read alone, which the member role holds, shows what
// the author of the request sees.
func (h *Handler) requestDetailLevel(r *http.Request, org model.Organization, author model.UserID) (common.RequestDetailLevel, bool) {
	ctx := r.Context()
	own := false
	if user := httpCtx.User(ctx); user != nil {
		own = user.ID() == author
	}
	perms, err := httpCtx.ResolvePermissions(ctx, org.ID())
	if err != nil {
		slog.WarnContext(ctx, "could not resolve permissions, showing the restricted request details", slogx.Error(err))
		return common.RequestDetailMember, own
	}
	if perms.Has(rbac.PermProvidersRead) {
		return common.RequestDetailFull, own
	}
	return common.RequestDetailMember, own
}

// covers reports whether the viewer may read a request of the organization
// attributed to teamID: any of them with usage:read on the organization,
// those of their teams otherwise.
func (s usageScope) covers(teamID model.TeamID) bool {
	if !s.teamOnly {
		return true
	}
	for _, team := range s.teams {
		if team.ID() == teamID {
			return true
		}
	}
	return false
}

// requestCaller names who made a request: the application, or the member.
func (h *Handler) requestCaller(r *http.Request, appID model.ApplicationID, userID model.UserID) string {
	ctx := r.Context()
	if appID != "" {
		if app, err := h.applicationStore.GetApplication(ctx, appID); err == nil {
			return app.Name()
		}
		return string(appID)
	}
	if user, err := h.userStore.GetUserByID(ctx, userID); err == nil {
		return user.DisplayName()
	}
	return string(userID)
}
