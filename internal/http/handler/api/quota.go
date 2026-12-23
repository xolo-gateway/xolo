package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

type userQuotaResolver interface {
	ResolveUserQuota(ctx context.Context, userID model.UserID, orgID model.OrgID) (*model.UserQuota, error)
	ResolveMemberOutOfTeamQuota(ctx context.Context, userID model.UserID, orgID model.OrgID) (*model.UserQuota, error)
	ResolveTeamUserQuotas(ctx context.Context, teamID model.TeamID, userID model.UserID) (model.Quota, *model.UserQuota, error)
}

type quotaSpendReader interface {
	SumQuotaCostSince(ctx context.Context, scope model.QuotaScope, scopeID string, orgID model.OrgID, since time.Time) (int64, error)
}

// WithUserQuota serves GET /api/v1/quota, the caller's own budgets inside
// one of their organizations, and GET /api/v1/me/usage, the same for each of
// them. now gives the budget windows.
func (h *Handler) WithUserQuota(quotas userQuotaResolver, spend quotaSpendReader, now func() time.Time) *Handler {
	h.userQuotas = quotas
	h.quotaSpend = spend
	h.now = now
	h.handle("GET /api/v1/quota", h.handleQuota)
	h.handle("GET /api/v1/me/usage", h.handleMyUsage)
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
	OrganizationID   string       `json:"organization_id"`
	OrganizationSlug string       `json:"organization_slug"`
	OrganizationName string       `json:"organization_name"`
	Source           string       `json:"source"`
	Currency         string       `json:"currency"`
	Periods          quotaPeriods `json:"periods"`
	// OutOfTeam is the budget of the spend the user makes outside any team.
	OutOfTeam outOfTeamQuota `json:"out_of_team"`
	// Teams are the budgets of the teams the user is an active member of, or
	// of the one team their token is bound to.
	Teams []teamQuota `json:"teams"`
	// Subscriptions are the user's shares of the subscription plans of the
	// organization's providers.
	Subscriptions []subscriptionQuota `json:"subscriptions"`
}

type outOfTeamQuota struct {
	Source  string       `json:"source"`
	Periods quotaPeriods `json:"periods"`
}

// teamQuota is the budget of a team, checked against the team's counter,
// and the user's budget inside it, checked against their counter in the team.
type teamQuota struct {
	TeamID   string       `json:"team_id"`
	TeamSlug string       `json:"team_slug"`
	TeamName string       `json:"team_name"`
	Team     quotaPeriods `json:"team"`
	// Member is the user's budget in the team: their own one ("personal")
	// when set, else their equal share of the team budget ("shared") when the
	// team shares it equally, else none.
	Member       quotaPeriods `json:"member"`
	MemberSource string       `json:"member_source"`
}

type usageResponse struct {
	Organizations []quotaResponse `json:"organizations"`
}

// handleQuota answers with the budgets of the caller in one organization:
// the user level, the one checked against the user's own counter, the
// user's out-of-team budget, checked against the counter of their spend
// outside any team (issue #299), the team and team member levels of their
// teams, and their subscription shares. The organization level is not
// reported: it is the organization's, not the user's.
func (h *Handler) handleQuota(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := h.quotaUser(w, r)
	if !ok {
		return
	}

	orgID, status, msg := h.quotaOrg(r, user.ID())
	if status != http.StatusOK {
		writeError(w, status, msg)
		return
	}
	membership, err := h.quotaMembership(ctx, user.ID(), orgID)
	if err != nil {
		slog.ErrorContext(ctx, "could not fetch user memberships", slogx.Error(err))
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	response, err := h.orgUsage(ctx, user.ID(), membership, h.tokenTeam(ctx))
	if err != nil {
		slog.ErrorContext(ctx, "could not resolve user quota", slogx.Error(err))
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, response)
}

// handleMyUsage answers with the budgets of the caller, as handleQuota
// gives them, in each of their active organizations: only the one their
// token is bound to, if it is.
func (h *Handler) handleMyUsage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := h.quotaUser(w, r)
	if !ok {
		return
	}
	scope, err := h.resolveCallerScope(ctx)
	if err != nil {
		writeScopeError(ctx, w, err)
		return
	}
	memberships := scope.memberships
	if scope.tokenOrg != "" {
		// The budgets are a member's: the token's organization must also be
		// one of the user's memberships.
		all, err := h.userMemberships(ctx, user.ID())
		if err != nil {
			slog.ErrorContext(ctx, "could not fetch user memberships", slogx.Error(err))
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		memberships = nil
		for _, m := range all {
			if m.OrgID() == scope.tokenOrg {
				memberships = append(memberships, m)
			}
		}
	}

	response := usageResponse{Organizations: make([]quotaResponse, 0, len(memberships))}
	team := h.tokenTeam(ctx)
	for _, m := range memberships {
		usage, err := h.orgUsage(ctx, user.ID(), m, team)
		if err != nil {
			slog.ErrorContext(ctx, "could not resolve user quota", slogx.Error(err), slog.String("organization", string(m.OrgID())))
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		response.Organizations = append(response.Organizations, usage)
	}
	writeJSON(w, http.StatusOK, response)
}

// quotaUser returns the caller, a user: an application has no user quota.
func (h *Handler) quotaUser(w http.ResponseWriter, r *http.Request) (model.User, bool) {
	user := httpCtx.User(r.Context())
	if user == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return nil, false
	}
	if user.Provider() == model.ApplicationProvider {
		writeError(w, http.StatusForbidden, "an application has no user quota")
		return nil, false
	}
	return user, true
}

// quotaMembership returns the user's membership of orgID, which quotaOrg
// checked.
func (h *Handler) quotaMembership(ctx context.Context, userID model.UserID, orgID model.OrgID) (model.Membership, error) {
	memberships, err := h.userMemberships(ctx, userID)
	if err != nil {
		return nil, err
	}
	for _, m := range memberships {
		if m.OrgID() == orgID {
			return m, nil
		}
	}
	return nil, errors.Errorf("no membership of organization %s", orgID)
}

// orgUsage reads the budgets of userID in the organization of membership.
// team, when set, is the one team the caller's token is bound to: the
// others are left out.
func (h *Handler) orgUsage(ctx context.Context, userID model.UserID, membership model.Membership, team model.TeamID) (quotaResponse, error) {
	orgID := membership.OrgID()
	org := membership.Org()
	if org == nil {
		var err error
		if org, err = h.orgStore.GetOrgByID(ctx, orgID); err != nil {
			return quotaResponse{}, errors.Wrap(err, "could not get organization")
		}
	}

	quota, err := h.userQuotas.ResolveUserQuota(ctx, userID, orgID)
	if err != nil {
		return quotaResponse{}, errors.Wrap(err, "could not resolve user quota")
	}
	outOfTeam, err := h.userQuotas.ResolveMemberOutOfTeamQuota(ctx, userID, orgID)
	if err != nil {
		return quotaResponse{}, errors.Wrap(err, "could not resolve out-of-team quota")
	}

	now := h.now()
	response := quotaResponse{
		OrganizationID: string(orgID), OrganizationSlug: org.Slug(), OrganizationName: org.Name(),
		Source: string(quota.Source), Currency: quota.Currency,
		Teams: []teamQuota{}, Subscriptions: []subscriptionQuota{},
	}
	response.OutOfTeam.Source = string(outOfTeam.Source)
	levels := []struct {
		target  *quotaPeriods
		budgets [3]*int64
		scope   model.QuotaScope
		scopeID string
	}{
		{&response.Periods, userBudgets(quota), model.QuotaScopeUser, string(userID)},
		{&response.OutOfTeam.Periods, userBudgets(outOfTeam), model.QuotaScopeOrgMember, model.OrgMemberScopeID(orgID, userID)},
	}
	for _, level := range levels {
		if err := h.quotaPeriods(ctx, level.target, level.budgets, level.scope, level.scopeID, orgID, now); err != nil {
			return quotaResponse{}, errors.Wrap(err, "could not sum user quota spend")
		}
	}

	if response.Teams, err = h.teamQuotas(ctx, userID, membership, team, now); err != nil {
		return quotaResponse{}, err
	}
	response.Subscriptions = h.subscriptionQuotas(ctx, orgID, userID)
	return response, nil
}

func userBudgets(q *model.UserQuota) [3]*int64 {
	return [3]*int64{q.DailyBudget, q.MonthlyBudget, q.YearlyBudget}
}

// teamQuotas reads the team and team member budgets of the user's active
// team memberships in the organization of membership, or of team alone when
// it is set. Without a team store, there are none.
func (h *Handler) teamQuotas(ctx context.Context, userID model.UserID, membership model.Membership, team model.TeamID, now time.Time) ([]teamQuota, error) {
	quotas := []teamQuota{}
	if h.teamStore == nil {
		return quotas, nil
	}
	teamMembers, err := h.teamStore.ListMembershipTeams(ctx, membership.ID())
	if err != nil {
		return nil, errors.Wrap(err, "could not list the user's teams")
	}
	orgID := membership.OrgID()
	for _, tm := range teamMembers {
		// A suspended member receives nothing through the team.
		if tm.Status() != model.StatusActive || (team != "" && tm.TeamID() != team) {
			continue
		}
		t, err := h.teamStore.GetTeamByID(ctx, tm.TeamID())
		if err != nil {
			return nil, errors.Wrapf(err, "could not get team %s", tm.TeamID())
		}
		teamBudget, memberBudget, err := h.userQuotas.ResolveTeamUserQuotas(ctx, t.ID(), userID)
		if err != nil {
			return nil, errors.Wrapf(err, "could not resolve the budgets of team %s", t.ID())
		}
		q := teamQuota{TeamID: string(t.ID()), TeamSlug: t.Slug(), TeamName: t.Name(), MemberSource: string(model.UserQuotaNone)}
		var teamBudgets, memberBudgets [3]*int64
		if teamBudget != nil {
			teamBudgets = [3]*int64{teamBudget.DailyBudget(), teamBudget.MonthlyBudget(), teamBudget.YearlyBudget()}
		}
		if memberBudget != nil {
			memberBudgets = userBudgets(memberBudget)
			q.MemberSource = string(memberBudget.Source)
		}
		if err := h.quotaPeriods(ctx, &q.Team, teamBudgets, model.QuotaScopeTeam, string(t.ID()), orgID, now); err != nil {
			return nil, errors.Wrap(err, "could not sum team spend")
		}
		if err := h.quotaPeriods(ctx, &q.Member, memberBudgets, model.QuotaScopeTeamMember, model.TeamMemberScopeID(t.ID(), userID), orgID, now); err != nil {
			return nil, errors.Wrap(err, "could not sum team member spend")
		}
		quotas = append(quotas, q)
	}
	return quotas, nil
}

// quotaPeriods fills the periods of one budget, daily, monthly and yearly,
// with the spend of its counter.
func (h *Handler) quotaPeriods(ctx context.Context, target *quotaPeriods, budgets [3]*int64, scope model.QuotaScope, scopeID string, orgID model.OrgID, now time.Time) error {
	day, month, year := model.StartOfDay(now), model.StartOfMonth(now), model.StartOfYear(now)
	for i, p := range []struct {
		target *quotaPeriod
		start  time.Time
		end    time.Time
	}{
		{&target.Daily, day, day.AddDate(0, 0, 1)},
		{&target.Monthly, month, month.AddDate(0, 1, 0)},
		{&target.Yearly, year, year.AddDate(1, 0, 0)},
	} {
		spent, err := h.quotaSpend.SumQuotaCostSince(ctx, scope, scopeID, orgID, p.start)
		if err != nil {
			return err
		}
		budget := budgets[i]
		*p.target = quotaPeriod{Budget: budget, Spent: spent, ResetsAt: p.end}
		if budget != nil {
			remaining := max(*budget-spent, 0)
			p.target.Remaining = &remaining
		}
	}
	return nil
}

// tokenTeam is the team the caller's token is bound to, empty when none.
func (h *Handler) tokenTeam(ctx context.Context) model.TeamID {
	scope, err := h.resolveCallerScope(ctx)
	if err != nil {
		return ""
	}
	return scope.team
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
