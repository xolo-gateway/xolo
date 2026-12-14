package service

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// orgAllocation is the organization budget and the budgets set below it, as
// its cascade constrains them (issue #299):
//
//   - capped: every team budget is at most the organization one;
//   - split: the team envelopes, the out-of-team budgets of the members and
//     the budgets of the applications bound to no team add up to at most the
//     organization budget, and every member budget is at most it;
//   - free: nothing.
//
// Each rule is checked period by period, and only on the periods where the
// organization has a budget. A child without budget for a period takes no
// share: it is bounded at run time.
type orgAllocation struct {
	org        model.Quota
	teams      map[string]model.Quota
	orgMembers map[string]model.Quota
	users      map[string]model.Quota
	apps       map[string]allocatedApp
}

// allocatedApp is the budget of an application, nil when none, and whether
// the application is bound to a team, which takes it out of the allocation.
type allocatedApp struct {
	quota model.Quota
	bound bool
}

// loadOrgAllocation reads the allocation of the organization, in one read
// per kind of budget.
func loadOrgAllocation(ctx context.Context, store QuotaCascadeReader, orgID model.OrgID) (*orgAllocation, error) {
	a := &orgAllocation{
		teams:      map[string]model.Quota{},
		orgMembers: map[string]model.Quota{},
		users:      map[string]model.Quota{},
		apps:       map[string]allocatedApp{},
	}
	var err error
	if a.org, err = getOptionalQuota(ctx, store, model.QuotaScopeOrg, string(orgID)); err != nil {
		return nil, err
	}

	teams, err := store.ListOrgTeams(ctx, orgID)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	teamIDs := make([]string, 0, len(teams))
	for _, t := range teams {
		teamIDs = append(teamIDs, string(t.ID()))
	}
	if err := listInto(ctx, store, model.QuotaScopeTeam, teamIDs, a.teams); err != nil {
		return nil, err
	}

	members, _, err := store.ListOrgMembers(ctx, orgID, port.ListOrgMembersOptions{})
	if err != nil {
		return nil, errors.WithStack(err)
	}
	memberIDs := make([]string, 0, len(members))
	for _, m := range members {
		memberIDs = append(memberIDs, model.OrgMemberScopeID(orgID, m.UserID()))
	}
	if err := listInto(ctx, store, model.QuotaScopeOrgMember, memberIDs, a.orgMembers); err != nil {
		return nil, err
	}
	if err := listInto(ctx, store, model.QuotaScopeUser, memberIDs, a.users); err != nil {
		return nil, err
	}

	apps, err := store.QueryApplications(ctx, orgID)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	appIDs := make([]string, 0, len(apps))
	for _, app := range apps {
		appIDs = append(appIDs, string(app.ID()))
		a.apps[string(app.ID())] = allocatedApp{bound: app.TeamID() != ""}
	}
	appQuotas := map[string]model.Quota{}
	if err := listInto(ctx, store, model.QuotaScopeApplication, appIDs, appQuotas); err != nil {
		return nil, err
	}
	for id, q := range appQuotas {
		app := a.apps[id]
		app.quota = q
		a.apps[id] = app
	}
	return a, nil
}

func listInto(ctx context.Context, store QuotaCascadeReader, scope model.QuotaScope, ids []string, into map[string]model.Quota) error {
	quotas, err := store.ListQuotas(ctx, scope, ids)
	if err != nil {
		return errors.WithStack(err)
	}
	for _, q := range quotas {
		into[q.ScopeID()] = q
	}
	return nil
}

func (a *orgAllocation) clone() *orgAllocation {
	return &orgAllocation{
		org:        a.org,
		teams:      maps.Clone(a.teams),
		orgMembers: maps.Clone(a.orgMembers),
		users:      maps.Clone(a.users),
		apps:       maps.Clone(a.apps),
	}
}

// withQuota returns the allocation once quota is saved.
func (a *orgAllocation) withQuota(quota model.Quota) *orgAllocation {
	next := a.clone()
	id := quota.ScopeID()
	switch quota.Scope() {
	case model.QuotaScopeOrg:
		next.org = quota
	case model.QuotaScopeTeam:
		next.teams[id] = quota
	case model.QuotaScopeOrgMember:
		next.orgMembers[id] = quota
	case model.QuotaScopeUser:
		next.users[id] = quota
	case model.QuotaScopeApplication:
		app := next.apps[id]
		app.quota = quota
		next.apps[id] = app
	}
	return next
}

// withBinding returns the allocation once the application is bound to a team,
// or to none.
func (a *orgAllocation) withBinding(appID model.ApplicationID, bound bool) *orgAllocation {
	next := a.clone()
	app := next.apps[string(appID)]
	app.bound = bound
	next.apps[string(appID)] = app
	return next
}

// allocationExcess is by how much one rule of the allocation is broken.
type allocationExcess struct {
	excess    int64
	violation CascadeViolation
}

// excesses returns the broken rules of the allocation, keyed by rule.
func (a *orgAllocation) excesses() map[string]allocationExcess {
	out := map[string]allocationExcess{}
	if a.org == nil {
		return out
	}
	mode := a.org.Cascade()
	for i, period := range cascadePeriods {
		limit := period.budget(a.org)
		if limit == nil {
			continue
		}
		// The keys sort by period first, in the order of the periods.
		prefix := string(rune('0'+i)) + ":"
		capped := func(scope model.QuotaScope, quotas map[string]model.Quota) {
			for id, q := range quotas {
				budget := period.budget(q)
				if budget == nil || *budget <= *limit {
					continue
				}
				out[prefix+string(scope)+":"+id] = allocationExcess{*budget - *limit, CascadeViolation{
					Mode: model.QuotaCascadeCapped, Period: period.name, Parent: model.QuotaScopeOrg,
					Child: scope, ChildID: id, Limit: *limit, Got: *budget,
				}}
			}
		}
		switch mode {
		case model.QuotaCascadeCapped:
			capped(model.QuotaScopeTeam, a.teams)
		case model.QuotaCascadeSplit:
			var total int64
			for _, q := range a.shares() {
				if budget := period.budget(q); budget != nil {
					total += *budget
				}
			}
			if total > *limit {
				out[prefix+"split"] = allocationExcess{total - *limit, CascadeViolation{
					Mode: model.QuotaCascadeSplit, Period: period.name, Parent: model.QuotaScopeOrg, Limit: *limit, Got: total,
				}}
			}
			capped(model.QuotaScopeUser, a.users)
		}
	}
	return out
}

// shares returns the budgets that take a share of the organization budget
// under a split cascade.
func (a *orgAllocation) shares() []model.Quota {
	shares := make([]model.Quota, 0, len(a.teams)+len(a.orgMembers)+len(a.apps))
	for _, q := range a.teams {
		shares = append(shares, q)
	}
	for _, q := range a.orgMembers {
		shares = append(shares, q)
	}
	for _, app := range a.apps {
		if !app.bound && app.quota != nil {
			shares = append(shares, app.quota)
		}
	}
	return shares
}

// checkAllocationChange refuses a change that breaks a rule of the allocation
// further than it already was. A change that leaves a broken rule as it was,
// or brings it closer to hold, goes through: a configuration that predates a
// rule is flagged, not frozen.
func checkAllocationChange(before, after *orgAllocation) error {
	was, is := before.excesses(), after.excesses()
	for _, key := range sortedExcessKeys(is) {
		if e := is[key]; e.excess > was[key].excess {
			violation := e.violation
			return errors.WithStack(&violation)
		}
	}
	return nil
}

func sortedExcessKeys(excesses map[string]allocationExcess) []string {
	keys := slices.Collect(maps.Keys(excesses))
	slices.SortFunc(keys, strings.Compare)
	return keys
}

// AllocationSummary describes how the budget of an organization is allotted,
// period by period, in the order daily, monthly, yearly. A period without
// organization budget is zero everywhere.
type AllocationSummary struct {
	// Budget is the organization budget of each period, nil when none.
	Budget [3]*int64
	// Teams adds up the team envelopes, OutOfTeam the out-of-team budgets of
	// the members and the budgets of the applications bound to no team.
	Teams, OutOfTeam [3]int64
	// Remainder is what the team envelopes leave of the budget, the one the
	// spend made outside any team is checked against; nil when none is
	// checked.
	Remainder [3]*int64
	// Violations lists the rules the allocation breaks as it stands.
	Violations []*CascadeViolation
}

// SummarizeOrgAllocation reads the allocation of the organization budget, for
// its budget page.
func SummarizeOrgAllocation(ctx context.Context, store QuotaCascadeReader, orgID model.OrgID) (*AllocationSummary, error) {
	a, err := loadOrgAllocation(ctx, store, orgID)
	if err != nil {
		return nil, err
	}
	summary := &AllocationSummary{}
	if a.org == nil {
		return summary, nil
	}
	teams := slices.Collect(maps.Values(a.teams))
	var envelopes model.Budgets
	for i, period := range cascadePeriods {
		summary.Budget[i] = period.budget(a.org)
		var teamTotal, outTotal int64
		var anyTeam bool
		for _, q := range teams {
			if b := period.budget(q); b != nil {
				teamTotal += *b
				anyTeam = true
			}
		}
		for _, q := range a.shares() {
			if q.Scope() == model.QuotaScopeTeam {
				continue
			}
			if b := period.budget(q); b != nil {
				outTotal += *b
			}
		}
		summary.Teams[i], summary.OutOfTeam[i] = teamTotal, outTotal
		if anyTeam {
			total := teamTotal
			switch i {
			case 0:
				envelopes.Daily = &total
			case 1:
				envelopes.Monthly = &total
			case 2:
				envelopes.Yearly = &total
			}
		}
	}
	if reservesTeamEnvelopes(a.org) {
		remainder := model.OutOfTeamRemainder(a.org, envelopes)
		summary.Remainder = [3]*int64{remainder.DailyBudget, remainder.MonthlyBudget, remainder.YearlyBudget}
	}
	excesses := a.excesses()
	for _, key := range sortedExcessKeys(excesses) {
		v := excesses[key].violation
		summary.Violations = append(summary.Violations, &v)
	}
	return summary, nil
}
