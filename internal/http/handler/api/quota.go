package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/core/model"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

type userQuotaResolver interface {
	ResolveUserQuota(ctx context.Context, userID model.UserID, orgID model.OrgID) (*model.UserQuota, error)
	ResolveMemberOutOfTeamQuota(ctx context.Context, userID model.UserID, orgID model.OrgID) (*model.UserQuota, error)
}

type quotaSpendReader interface {
	SumQuotaCostSince(ctx context.Context, scope model.QuotaScope, scopeID string, orgID model.OrgID, since time.Time) (int64, error)
}

// WithUserQuota serves GET /api/v1/quota, the caller's own budget inside one
// of their organizations. now gives the budget windows.
func (h *Handler) WithUserQuota(quotas userQuotaResolver, spend quotaSpendReader, now func() time.Time) *Handler {
	h.userQuotas = quotas
	h.quotaSpend = spend
	h.now = now
	h.mux.HandleFunc("GET /api/v1/quota", h.handleQuota)
	return h
}

type quotaPeriod struct {
	// Budget and Remaining are null when the period is unlimited.
	Budget    *int64    `json:"budget"`
	Spent     int64     `json:"spent"`
	Remaining *int64    `json:"remaining"`
	ResetsAt  time.Time `json:"resets_at"`
}

type quotaPeriods struct {
	Daily   quotaPeriod `json:"daily"`
	Monthly quotaPeriod `json:"monthly"`
	Yearly  quotaPeriod `json:"yearly"`
}

type quotaResponse struct {
	OrganizationID string       `json:"organization_id"`
	Source         string       `json:"source"`
	Currency       string       `json:"currency"`
	Periods        quotaPeriods `json:"periods"`
	// OutOfTeam is the budget of the spend the user makes outside any team.
	OutOfTeam outOfTeamQuota `json:"out_of_team"`
}

type outOfTeamQuota struct {
	Source  string       `json:"source"`
	Periods quotaPeriods `json:"periods"`
}

// handleQuota answers with the budget of the user level, the one checked
// against the user's own counter, and the user's out-of-team budget, checked
// against the counter of its spend outside any team (issue #299). The
// organization, team and team member levels keep their own budgets and are
// not reported here.
func (h *Handler) handleQuota(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := httpCtx.User(ctx)
	if user == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if user.Provider() == model.ApplicationProvider {
		writeError(w, http.StatusForbidden, "an application has no user quota")
		return
	}

	orgID, status, msg := h.quotaOrg(r, user.ID())
	if status != http.StatusOK {
		writeError(w, status, msg)
		return
	}

	quota, err := h.userQuotas.ResolveUserQuota(ctx, user.ID(), orgID)
	if err != nil {
		slog.ErrorContext(ctx, "could not resolve user quota", slogx.Error(err))
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}

	outOfTeam, err := h.userQuotas.ResolveMemberOutOfTeamQuota(ctx, user.ID(), orgID)
	if err != nil {
		slog.ErrorContext(ctx, "could not resolve out-of-team quota", slogx.Error(err))
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}

	now := h.now()
	response := quotaResponse{OrganizationID: string(orgID), Source: string(quota.Source), Currency: quota.Currency}
	response.OutOfTeam.Source = string(outOfTeam.Source)
	for _, level := range []struct {
		target  *quotaPeriods
		quota   *model.UserQuota
		scope   model.QuotaScope
		scopeID string
	}{
		{&response.Periods, quota, model.QuotaScopeUser, string(user.ID())},
		{&response.OutOfTeam.Periods, outOfTeam, model.QuotaScopeOrgMember, model.OrgMemberScopeID(orgID, user.ID())},
	} {
		if err := h.quotaPeriods(ctx, level.target, level.quota, level.scope, level.scopeID, orgID, now); err != nil {
			slog.ErrorContext(ctx, "could not sum user quota spend", slogx.Error(err))
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
	}
	writeJSON(w, http.StatusOK, response)
}

// quotaPeriods fills the periods of one budget with the spend of its counter.
func (h *Handler) quotaPeriods(ctx context.Context, target *quotaPeriods, quota *model.UserQuota, scope model.QuotaScope, scopeID string, orgID model.OrgID, now time.Time) error {
	day, month, year := model.StartOfDay(now), model.StartOfMonth(now), model.StartOfYear(now)
	for _, p := range []struct {
		target *quotaPeriod
		budget *int64
		start  time.Time
		end    time.Time
	}{
		{&target.Daily, quota.DailyBudget, day, day.AddDate(0, 0, 1)},
		{&target.Monthly, quota.MonthlyBudget, month, month.AddDate(0, 1, 0)},
		{&target.Yearly, quota.YearlyBudget, year, year.AddDate(1, 0, 0)},
	} {
		spent, err := h.quotaSpend.SumQuotaCostSince(ctx, scope, scopeID, orgID, p.start)
		if err != nil {
			return err
		}
		*p.target = quotaPeriod{Budget: p.budget, Spent: spent, ResetsAt: p.end}
		if p.budget != nil {
			remaining := max(*p.budget-spent, 0)
			p.target.Remaining = &remaining
		}
	}
	return nil
}

// quotaOrg resolves the organization of the request: the one an API token is
// bound to, otherwise the organization parameter, otherwise the one the proxy
// charges the caller's requests to (service.RequestOrgID), their oldest
// organization. The caller must be an active member of it: anything else is
// the same 404, whether the organization exists or not.
func (h *Handler) quotaOrg(r *http.Request, userID model.UserID) (model.OrgID, int, string) {
	ctx := r.Context()
	requested := model.OrgID(r.URL.Query().Get("organization"))
	scope, err := h.resolveCallerScope(ctx)
	if err != nil {
		status, msg := scopeErrorStatus(ctx, err)
		return "", status, msg
	}
	// Only active memberships of active organizations are read: a suspended
	// organization has no budget to report.
	orgID := requested
	memberships := scope.memberships
	if scope.tokenOrg != "" {
		if requested != "" && requested != scope.tokenOrg {
			return "", http.StatusNotFound, "organization not found"
		}
		orgID = scope.tokenOrg
		// The budget is a member's: the token's organization must also be
		// one of the user's memberships.
		memberships, err = h.userMemberships(ctx, userID)
		if err != nil {
			slog.ErrorContext(ctx, "could not fetch user memberships", slogx.Error(err))
			return "", http.StatusInternalServerError, "internal server error"
		}
	}

	if orgID == "" {
		// The organization the proxy charges, read from what it reads: the
		// memberships of the context, with no store fallback. When those
		// could not be loaded, it charges none, and the caller must name one.
		orgID = scope.requestOrg(ctx)
		switch {
		case len(memberships) == 0:
			return "", http.StatusBadRequest, "no active organization membership"
		case orgID == "":
			return "", http.StatusBadRequest, "missing organization parameter"
		}
	}
	for _, m := range memberships {
		if m.OrgID() == orgID {
			return orgID, http.StatusOK, ""
		}
	}
	return "", http.StatusNotFound, "organization not found"
}
