package service

import (
	"context"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// OrgProvider is a narrow interface used by QuotaService.
// It is satisfied by port.OrgStore (and any fake with just these two methods).
type OrgProvider interface {
	GetOrgByID(ctx context.Context, id model.OrgID) (model.Organization, error)
	ListOrgMembers(ctx context.Context, orgID model.OrgID, opts port.ListOrgMembersOptions) ([]model.Membership, int64, error)
}

// TeamProvider is a narrow interface used by QuotaService to resolve team
// budgets. It is satisfied by port.TeamStore.
type TeamProvider interface {
	GetTeamByID(ctx context.Context, id model.TeamID) (model.Team, error)
	ListTeamMembers(ctx context.Context, id model.TeamID) ([]model.TeamMember, error)
}

type QuotaService struct {
	quotaStore port.QuotaStore
	orgStore   OrgProvider
	teamStore  TeamProvider
}

type QuotaServiceOption func(*QuotaService)

// WithQuotaTeams lets the service resolve team budgets. Without it, a request
// attributed to a team fails rather than skipping the team budgets.
func WithQuotaTeams(teams TeamProvider) QuotaServiceOption {
	return func(s *QuotaService) { s.teamStore = teams }
}

func NewQuotaService(quotaStore port.QuotaStore, orgStore OrgProvider, opts ...QuotaServiceOption) *QuotaService {
	s := &QuotaService{quotaStore: quotaStore, orgStore: orgStore}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// ResolveTeamQuotas returns the budgets of the team levels of a request
// attributed to teamID: the team budget itself, nil when none is set, and the
// member budget of userID inside the team. The member budget is the member's
// own one when set; otherwise, when the team shares its budget equally, the
// member's share of it; otherwise nil. An empty userID (an application bound
// to the team) has no member budget.
//
// Each level is checked against its own counter: these budgets are not merged
// with the user and organization ones, which keep their own checks.
func (s *QuotaService) ResolveTeamQuotas(ctx context.Context, teamID model.TeamID, userID model.UserID) (model.Quota, *model.EffectiveQuota, error) {
	teamQuota, member, err := s.ResolveTeamUserQuotas(ctx, teamID, userID)
	if err != nil || member == nil || member.Source == model.UserQuotaNone {
		return teamQuota, nil, err
	}
	return teamQuota, &model.EffectiveQuota{
		Currency:      member.Currency,
		DailyBudget:   member.DailyBudget,
		MonthlyBudget: member.MonthlyBudget,
		YearlyBudget:  member.YearlyBudget,
	}, nil
}

// ResolveTeamUserQuotas is ResolveTeamQuotas, the member budget telling where
// it comes from: UserQuotaPersonal for the member's own budget,
// UserQuotaShared for their equal share of the team's, UserQuotaNone when no
// member budget applies. It is nil for an empty userID.
func (s *QuotaService) ResolveTeamUserQuotas(ctx context.Context, teamID model.TeamID, userID model.UserID) (model.Quota, *model.UserQuota, error) {
	if s.teamStore == nil {
		return nil, nil, errors.New("quota service: team budgets requested without a team store")
	}
	teamQuota, err := s.optionalQuota(ctx, model.QuotaScopeTeam, string(teamID))
	if err != nil {
		return nil, nil, err
	}
	if userID == "" {
		return teamQuota, nil, nil
	}
	none := &model.UserQuota{Source: model.UserQuotaNone}
	memberQuota, err := s.optionalQuota(ctx, model.QuotaScopeTeamMember, model.TeamMemberScopeID(teamID, userID))
	if err != nil {
		return nil, nil, err
	}
	if memberQuota != nil {
		return teamQuota, &model.UserQuota{
			Source:        model.UserQuotaPersonal,
			Currency:      memberQuota.Currency(),
			DailyBudget:   memberQuota.DailyBudget(),
			MonthlyBudget: memberQuota.MonthlyBudget(),
			YearlyBudget:  memberQuota.YearlyBudget(),
		}, nil
	}
	if teamQuota == nil {
		return nil, none, nil
	}
	team, err := s.teamStore.GetTeamByID(ctx, teamID)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}
	if !team.ShareQuotaEqually() {
		return teamQuota, none, nil
	}
	members, err := s.teamStore.ListTeamMembers(ctx, teamID)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}
	// Suspended members receive nothing through the team: no share either.
	var n int64
	for _, member := range members {
		if member.Status() == model.StatusActive {
			n++
		}
	}
	if n == 0 {
		// A request charged to a team without members (a member removed since
		// its token was minted) has no share: the undivided envelope bounds it.
		return teamQuota, none, nil
	}
	return teamQuota, &model.UserQuota{
		Source:        model.UserQuotaShared,
		Currency:      teamQuota.Currency(),
		DailyBudget:   divPtr(teamQuota.DailyBudget(), n),
		MonthlyBudget: divPtr(teamQuota.MonthlyBudget(), n),
		YearlyBudget:  divPtr(teamQuota.YearlyBudget(), n),
	}, nil
}

func (s *QuotaService) optionalQuota(ctx context.Context, scope model.QuotaScope, scopeID string) (model.Quota, error) {
	q, err := s.quotaStore.GetQuota(ctx, scope, scopeID)
	if errors.Is(err, port.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return q, nil
}

func (s *QuotaService) ResolveEffectiveQuota(
	ctx context.Context,
	userID model.UserID,
	orgID model.OrgID,
) (*model.EffectiveQuota, model.Quota, error) {
	userQuota, err := s.quotaStore.GetQuota(ctx, model.QuotaScopeUser, model.OrgMemberScopeID(orgID, userID))
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return nil, nil, errors.WithStack(err)
	}
	if errors.Is(err, port.ErrNotFound) {
		userQuota = nil
	}

	orgQuota, err := s.quotaStore.GetQuota(ctx, model.QuotaScopeOrg, string(orgID))
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return nil, nil, errors.WithStack(err)
	}
	if errors.Is(err, port.ErrNotFound) {
		orgQuota = nil
	}

	org, err := s.orgStore.GetOrgByID(ctx, orgID)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	effective := &model.EffectiveQuota{}

	userHasPersonalQuota := hasBudget(userQuota)

	// Currency: org quota > user quota > default.
	switch {
	case orgQuota != nil:
		effective.Currency = orgQuota.Currency()
	case userHasPersonalQuota:
		effective.Currency = userQuota.Currency()
	default:
		effective.Currency = model.DefaultCurrency
	}

	// Sharing: distribute org quota equally only when user has no personal
	// quota. Under a split cascade the share is the one of the out-of-team
	// remainder, checked by ResolveOutOfTeamQuotas instead.
	if !userHasPersonalQuota && org.ShareQuotaEqually() && orgQuota != nil && !reservesTeamEnvelopes(orgQuota) {
		members, _, err := s.orgStore.ListOrgMembers(ctx, orgID, port.ListOrgMembersOptions{})
		if err != nil {
			return nil, nil, errors.WithStack(err)
		}
		n := int64(len(members))
		if n > 0 {
			// Synthesise a per-user quota by integer division (floor truncation).
			effective.DailyBudget = divPtr(orgQuota.DailyBudget(), n)
			effective.MonthlyBudget = divPtr(orgQuota.MonthlyBudget(), n)
			effective.YearlyBudget = divPtr(orgQuota.YearlyBudget(), n)
			// The synthesized per-user budget is only the member's share; the
			// global org cap must remain enforceable, so the raw org quota is
			// still returned for the enforcer's org-wide block (issue #82).
			return effective, orgQuota, nil
		}
		// n == 0: unlimited (theoretically impossible if requester is a member).
		return effective, orgQuota, nil
	}

	// Default: min-merge of user and org quotas.
	effective.DailyBudget = minPtrSvc(ptrOf(userQuota, func(q model.Quota) *int64 { return q.DailyBudget() }),
		ptrOf(orgQuota, func(q model.Quota) *int64 { return q.DailyBudget() }))
	effective.MonthlyBudget = minPtrSvc(ptrOf(userQuota, func(q model.Quota) *int64 { return q.MonthlyBudget() }),
		ptrOf(orgQuota, func(q model.Quota) *int64 { return q.MonthlyBudget() }))
	effective.YearlyBudget = minPtrSvc(ptrOf(userQuota, func(q model.Quota) *int64 { return q.YearlyBudget() }),
		ptrOf(orgQuota, func(q model.Quota) *int64 { return q.YearlyBudget() }))

	// Return the raw org quota as the second value so the budget enforcer can
	// reuse the lookup we just did instead of hitting the store again on the
	// hot path. nil carries the same meaning as a GetQuota that returned
	// port.ErrNotFound (issue #82).
	return effective, orgQuota, nil
}

// hasBudget reports whether q sets at least one budget: a quota record with
// all-nil budgets is treated as no quota.
func hasBudget(q model.Quota) bool {
	return q != nil && (q.DailyBudget() != nil || q.MonthlyBudget() != nil || q.YearlyBudget() != nil)
}

// ResolveUserQuota returns the budget of userID alone inside orgID, the one
// its own counter is checked against: the user's personal quota when set;
// otherwise, when the organization shares its budget equally, the user's
// share of it; otherwise no budget. Unlike ResolveEffectiveQuota, the result
// is never capped by the organization budget, which has its own counter.
func (s *QuotaService) ResolveUserQuota(ctx context.Context, userID model.UserID, orgID model.OrgID) (*model.UserQuota, error) {
	userQuota, err := s.optionalQuota(ctx, model.QuotaScopeUser, model.OrgMemberScopeID(orgID, userID))
	if err != nil {
		return nil, err
	}
	if hasBudget(userQuota) {
		return &model.UserQuota{
			Source:        model.UserQuotaPersonal,
			Currency:      userQuota.Currency(),
			DailyBudget:   userQuota.DailyBudget(),
			MonthlyBudget: userQuota.MonthlyBudget(),
			YearlyBudget:  userQuota.YearlyBudget(),
		}, nil
	}

	orgQuota, err := s.optionalQuota(ctx, model.QuotaScopeOrg, string(orgID))
	if err != nil {
		return nil, err
	}
	none := &model.UserQuota{Source: model.UserQuotaNone, Currency: model.DefaultCurrency}
	if orgQuota == nil {
		return none, nil
	}
	none.Currency = orgQuota.Currency()
	if reservesTeamEnvelopes(orgQuota) {
		// The share is the one of the out-of-team remainder.
		return none, nil
	}

	org, err := s.orgStore.GetOrgByID(ctx, orgID)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if !org.ShareQuotaEqually() {
		return none, nil
	}
	members, _, err := s.orgStore.ListOrgMembers(ctx, orgID, port.ListOrgMembersOptions{})
	if err != nil {
		return nil, errors.WithStack(err)
	}
	n := int64(len(members))
	if n == 0 {
		return none, nil
	}
	return &model.UserQuota{
		Source:        model.UserQuotaShared,
		Currency:      orgQuota.Currency(),
		DailyBudget:   divPtr(orgQuota.DailyBudget(), n),
		MonthlyBudget: divPtr(orgQuota.MonthlyBudget(), n),
		YearlyBudget:  divPtr(orgQuota.YearlyBudget(), n),
	}, nil
}

// ResolveMemberOutOfTeamQuota returns the out-of-team budget of userID inside
// orgID, the one its out-of-team counter is checked against (issue #299): its
// own out-of-team budget when set; otherwise, when the organization reserves
// the team envelopes and shares its budget equally, its share of the
// remainder; otherwise no budget.
func (s *QuotaService) ResolveMemberOutOfTeamQuota(ctx context.Context, userID model.UserID, orgID model.OrgID) (*model.UserQuota, error) {
	orgQuota, err := s.optionalQuota(ctx, model.QuotaScopeOrg, string(orgID))
	if err != nil {
		return nil, err
	}
	_, member, err := s.ResolveOutOfTeamQuotas(ctx, orgQuota, orgID, userID)
	if err != nil {
		return nil, err
	}
	currency := model.DefaultCurrency
	if orgQuota != nil {
		currency = orgQuota.Currency()
	}
	if member == nil {
		return &model.UserQuota{Source: model.UserQuotaNone, Currency: currency}, nil
	}
	source := model.UserQuotaShared
	if own, err := s.optionalQuota(ctx, model.QuotaScopeOrgMember, model.OrgMemberScopeID(orgID, userID)); err != nil {
		return nil, err
	} else if hasBudget(own) {
		source = model.UserQuotaPersonal
	}
	return &model.UserQuota{
		Source:        source,
		Currency:      member.Currency,
		DailyBudget:   member.DailyBudget,
		MonthlyBudget: member.MonthlyBudget,
		YearlyBudget:  member.YearlyBudget,
	}, nil
}

// reservesTeamEnvelopes reports whether the organization budget reserves the
// envelopes of its teams: the spend made outside any team is then bounded by
// what they leave of it (issue #299).
func reservesTeamEnvelopes(orgQuota model.Quota) bool {
	return hasBudget(orgQuota) && orgQuota.Cascade() == model.QuotaCascadeSplit
}

// ResolveOutOfTeamQuotas returns the budgets a request charged to no team is
// checked against besides the others (issue #299): the out-of-team remainder
// of the organization, nil unless its budget reserves the team envelopes; and
// the out-of-team budget of userID, nil for an application (empty userID).
//
// The member budget is the member's own out-of-team budget when set;
// otherwise, when the organization reserves the team envelopes and shares its
// budget equally, the member's share of the remainder; otherwise nil.
//
// orgQuota is the organization budget the other resolvers returned, nil when
// none: the remainder never costs a second read of it. The envelopes are read
// from the team budgets, never computed from the team spend.
func (s *QuotaService) ResolveOutOfTeamQuotas(ctx context.Context, orgQuota model.Quota, orgID model.OrgID, userID model.UserID) (remainder, member *model.EffectiveQuota, err error) {
	if reservesTeamEnvelopes(orgQuota) {
		envelopes, err := s.quotaStore.SumTeamBudgets(ctx, orgID)
		if err != nil {
			return nil, nil, errors.WithStack(err)
		}
		remainder = model.OutOfTeamRemainder(orgQuota, envelopes)
	}
	if userID == "" {
		return remainder, nil, nil
	}
	own, err := s.optionalQuota(ctx, model.QuotaScopeOrgMember, model.OrgMemberScopeID(orgID, userID))
	if err != nil {
		return nil, nil, err
	}
	if hasBudget(own) {
		return remainder, &model.EffectiveQuota{
			Currency:      own.Currency(),
			DailyBudget:   own.DailyBudget(),
			MonthlyBudget: own.MonthlyBudget(),
			YearlyBudget:  own.YearlyBudget(),
		}, nil
	}
	if remainder == nil {
		return nil, nil, nil
	}
	share, err := s.shareOf(ctx, orgID, remainder)
	return remainder, share, err
}

// shareOf returns the equal share of budget of each member of the
// organization, nil when it does not share its budget or has no member.
func (s *QuotaService) shareOf(ctx context.Context, orgID model.OrgID, budget *model.EffectiveQuota) (*model.EffectiveQuota, error) {
	org, err := s.orgStore.GetOrgByID(ctx, orgID)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if !org.ShareQuotaEqually() {
		return nil, nil
	}
	members, _, err := s.orgStore.ListOrgMembers(ctx, orgID, port.ListOrgMembersOptions{})
	if err != nil {
		return nil, errors.WithStack(err)
	}
	n := int64(len(members))
	if n == 0 {
		return nil, nil
	}
	return &model.EffectiveQuota{
		Currency:      budget.Currency,
		DailyBudget:   divPtr(budget.DailyBudget, n),
		MonthlyBudget: divPtr(budget.MonthlyBudget, n),
		YearlyBudget:  divPtr(budget.YearlyBudget, n),
	}, nil
}

func divPtr(v *int64, n int64) *int64 {
	if v == nil {
		return nil
	}
	r := *v / n
	return &r
}

// ResolveEffectiveQuotaForApplication merges the application and org quotas at
// each period, taking the minimum of the two non-nil values. Currency is taken
// from the org quota first so the same defaults ResolveEffectiveQuota uses
// apply here.
//
// There is no "sharing" branch on this path: an application has no membership
// to share an org budget across, and an operator who set a budget on the
// application means the whole of it, not a slice.
//
// The result is fed to the enforcer's application-scope check, which runs
// against the QuotaScopeApplication counter. The shadow user's user-scope
// check is not run at all on the application path: the enforcer skips it
// (see XoloQuotaEnforcer.PreRequest) because the counter is never fed for an
// application record (see quotaUsageRows). The application budget is the only
// budget the enforcer ever checks for a request carrying an ApplicationID
// (issue #64).
func (s *QuotaService) ResolveEffectiveQuotaForApplication(
	ctx context.Context,
	appID model.ApplicationID,
	orgID model.OrgID,
) (*model.EffectiveQuota, model.Quota, error) {
	appQuota, err := s.quotaStore.GetQuota(ctx, model.QuotaScopeApplication, string(appID))
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return nil, nil, errors.WithStack(err)
	}
	if errors.Is(err, port.ErrNotFound) {
		appQuota = nil
	}

	orgQuota, err := s.quotaStore.GetQuota(ctx, model.QuotaScopeOrg, string(orgID))
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		return nil, nil, errors.WithStack(err)
	}
	if errors.Is(err, port.ErrNotFound) {
		orgQuota = nil
	}

	effective := &model.EffectiveQuota{}
	// Currency precedence: org quota first, then app quota, then default.
	// Both quota writers freeze budget amounts in the org's currency at
	// SetQuota time (the handler does the conversion), so even if an operator
	// somehow wrote a QuotaScopeApplication row in a different currency, its
	// microcent amounts are still in org currency by the time we min-merge
	// them. Picking the org currency here keeps the merged EffectiveQuota
	// internally consistent: every *int64 it returns is denominated in the
	// same currency.
	switch {
	case orgQuota != nil:
		effective.Currency = orgQuota.Currency()
	case appQuota != nil:
		effective.Currency = appQuota.Currency()
	default:
		effective.Currency = model.DefaultCurrency
	}

	effective.DailyBudget = minPtrSvc(
		ptrOf(appQuota, func(q model.Quota) *int64 { return q.DailyBudget() }),
		ptrOf(orgQuota, func(q model.Quota) *int64 { return q.DailyBudget() }),
	)
	effective.MonthlyBudget = minPtrSvc(
		ptrOf(appQuota, func(q model.Quota) *int64 { return q.MonthlyBudget() }),
		ptrOf(orgQuota, func(q model.Quota) *int64 { return q.MonthlyBudget() }),
	)
	effective.YearlyBudget = minPtrSvc(
		ptrOf(appQuota, func(q model.Quota) *int64 { return q.YearlyBudget() }),
		ptrOf(orgQuota, func(q model.Quota) *int64 { return q.YearlyBudget() }),
	)

	// Return the raw org quota as the second value so the budget enforcer can
	// reuse the lookup we just did instead of hitting the store again on the
	// hot path. nil carries the same meaning as a GetQuota that returned
	// port.ErrNotFound. Without it the enforcer would silently turn the org
	// cap off for application traffic the day a future resolver forgets the
	// field — see the regression Bornholm flagged on issue #82.
	return effective, orgQuota, nil
}

func ptrOf(q model.Quota, f func(model.Quota) *int64) *int64 {
	if q == nil {
		return nil
	}
	return f(q)
}

func minPtrSvc(a, b *int64) *int64 {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if *a < *b {
		return a
	}
	return b
}
