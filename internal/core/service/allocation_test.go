package service_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/service"
)

// The example of issue #299: an organization of 1,000 split between two
// teams of 400 keeps 200 for the spend made outside any team, which the
// out-of-team budgets of the members and the budgets of the applications
// bound to no team share.
func TestQuotaCascadeSplitReservesTeamEnvelopes(t *testing.T) {
	ctx := context.Background()
	w := newTeamWorld()
	a, b := w.team("a"), w.team("b")
	w.member("u1", "u2")
	w.set(model.QuotaScopeOrg, string(w.org.ID()), model.QuotaCascadeSplit, nil, amount(1000))
	w.set(model.QuotaScopeTeam, string(a.ID()), model.QuotaCascadeFree, nil, amount(400))
	w.set(model.QuotaScopeTeam, string(b.ID()), model.QuotaCascadeFree, nil, amount(400))

	u1 := model.OrgMemberScopeID(w.org.ID(), "u1")
	q := model.NewQuota(model.QuotaScopeOrgMember, u1, "EUR", nil, amount(150), nil)
	require.NoError(t, service.CheckQuotaCascade(ctx, w, q))
	w.set(model.QuotaScopeOrgMember, u1, model.QuotaCascadeFree, nil, amount(150))

	// An application bound to no team takes its share too.
	ci := w.app("ci", "")
	q = model.NewQuota(model.QuotaScopeApplication, string(ci.ID()), "EUR", nil, amount(60), nil)
	v := requireViolation(t, service.CheckQuotaCascade(ctx, w, q), model.QuotaCascadeSplit, "monthly")
	require.Equal(t, int64(1010), v.Got)
	require.Equal(t, model.QuotaScopeOrg, v.Parent)

	// Bound to a team, it spends inside the team envelope.
	bound := w.app("bound", a.ID())
	q = model.NewQuota(model.QuotaScopeApplication, string(bound.ID()), "EUR", nil, amount(60), nil)
	require.NoError(t, service.CheckQuotaCascade(ctx, w, q))
	w.set(model.QuotaScopeApplication, string(bound.ID()), model.QuotaCascadeFree, nil, amount(60))

	// Unbinding it moves its budget out of the team: 1,010 > 1,000.
	requireViolation(t, service.CheckApplicationBinding(ctx, w, w.org.ID(), bound.ID(), ""), model.QuotaCascadeSplit, "monthly")
	require.NoError(t, service.CheckApplicationBinding(ctx, w, w.org.ID(), bound.ID(), b.ID()))

	// A team can no longer raise its envelope into the reserved remainder.
	q = model.NewQuota(model.QuotaScopeTeam, string(a.ID()), "EUR", nil, amount(451), nil)
	requireViolation(t, service.CheckQuotaCascade(ctx, w, q), model.QuotaCascadeSplit, "monthly")

	// Lowering the organization below what it allots is refused.
	org := model.NewQuota(model.QuotaScopeOrg, string(w.org.ID()), "EUR", nil, amount(900), nil)
	org.SetCascade(model.QuotaCascadeSplit)
	requireViolation(t, service.CheckQuotaCascade(ctx, w, org), model.QuotaCascadeSplit, "monthly")
}

// Under a split cascade, a personal member budget, which covers its team
// spend too, takes no share: it is only capped by the organization budget.
func TestQuotaCascadeSplitCapsMemberBudgets(t *testing.T) {
	ctx := context.Background()
	w := newTeamWorld()
	w.member("u1")
	w.set(model.QuotaScopeOrg, string(w.org.ID()), model.QuotaCascadeSplit, nil, amount(100))

	u1 := model.OrgMemberScopeID(w.org.ID(), "u1")
	require.NoError(t, service.CheckQuotaCascade(ctx, w, model.NewQuota(model.QuotaScopeUser, u1, "EUR", nil, amount(100), nil)))
	v := requireViolation(t, service.CheckQuotaCascade(ctx, w, model.NewQuota(model.QuotaScopeUser, u1, "EUR", nil, amount(101), nil)), model.QuotaCascadeCapped, "monthly")
	require.Equal(t, model.QuotaScopeUser, v.Child)
	require.Equal(t, u1, v.ChildID)
}

// A configuration saved before the out-of-team budgets took a share stays as
// it is: a save that leaves its overrun as it was, or reduces it, goes
// through; one that makes it worse is refused.
func TestQuotaCascadeSplitFlagsWithoutFreezing(t *testing.T) {
	ctx := context.Background()
	w := newTeamWorld()
	a := w.team("a")
	ci := w.app("ci", "")
	w.set(model.QuotaScopeOrg, string(w.org.ID()), model.QuotaCascadeSplit, nil, amount(100))
	w.set(model.QuotaScopeTeam, string(a.ID()), model.QuotaCascadeFree, nil, amount(80))
	w.set(model.QuotaScopeApplication, string(ci.ID()), model.QuotaCascadeFree, nil, amount(50))

	summary, err := service.SummarizeOrgAllocation(ctx, w, w.org.ID())
	require.NoError(t, err)
	require.Len(t, summary.Violations, 1)
	require.Equal(t, int64(130), summary.Violations[0].Got)
	require.Equal(t, int64(80), summary.Teams[1])
	require.Equal(t, int64(50), summary.OutOfTeam[1])
	require.Equal(t, int64(20), *summary.Remainder[1])
	require.Nil(t, summary.Remainder[0], "no daily budget, no daily remainder")

	// Saving the organization as it is, or a team lower, goes through.
	org := model.NewQuota(model.QuotaScopeOrg, string(w.org.ID()), "EUR", nil, amount(100), nil)
	org.SetCascade(model.QuotaCascadeSplit)
	require.NoError(t, service.CheckQuotaCascade(ctx, w, org))
	require.NoError(t, service.CheckQuotaCascade(ctx, w, model.NewQuota(model.QuotaScopeTeam, string(a.ID()), "EUR", nil, amount(70), nil)))

	// Raising any share, or lowering the organization, makes it worse.
	requireViolation(t, service.CheckQuotaCascade(ctx, w, model.NewQuota(model.QuotaScopeApplication, string(ci.ID()), "EUR", nil, amount(51), nil)), model.QuotaCascadeSplit, "monthly")
	org = model.NewQuota(model.QuotaScopeOrg, string(w.org.ID()), "EUR", nil, amount(99), nil)
	org.SetCascade(model.QuotaCascadeSplit)
	requireViolation(t, service.CheckQuotaCascade(ctx, w, org), model.QuotaCascadeSplit, "monthly")

	// Switching a broken configuration to split is refused, as it always was.
	w.set(model.QuotaScopeOrg, string(w.org.ID()), model.QuotaCascadeFree, nil, amount(100))
	requireViolation(t, service.CheckQuotaCascade(ctx, w, org), model.QuotaCascadeSplit, "monthly")
}

// A member budget scoped by a bare user id, the scope before issue #299, is
// refused.
func TestQuotaCascadeRefusesBareMemberScope(t *testing.T) {
	w := newTeamWorld()
	err := service.CheckQuotaCascade(context.Background(), w, model.NewQuota(model.QuotaScopeUser, "u1", "EUR", nil, amount(1), nil))
	require.Error(t, err)
}
