package org

import (
	"log/slog"
	"net/http"

	"github.com/a-h/templ"
	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	webcommon "github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
)

// getUsageRequestDetails serves the details panel of one request of the
// organization's usage log, with every span of its trace.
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
	in.Level = common.RequestDetailFull
	in.Caller = h.requestCaller(r, record.ApplicationID(), record.UserID())
	webcommon.ConvertRequestCost(ctx, h.exchangeRateService, &in, org.Currency())

	templ.Handler(common.RequestDetails(common.BuildRequestDetails(ctx, in))).ServeHTTP(w, r)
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
	in.Level = common.RequestDetailFull
	in.Caller = h.requestCaller(r, failure.ApplicationID, failure.UserID)

	templ.Handler(common.RequestDetails(common.BuildRequestDetails(ctx, in))).ServeHTTP(w, r)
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
