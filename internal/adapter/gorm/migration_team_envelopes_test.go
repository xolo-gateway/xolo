package gorm_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	gormpkg "gorm.io/gorm"
)

// TestSumTeamBudgets adds up the envelopes of the teams of one organization,
// period by period, leaving out the teams without budget for a period and
// the teams of other organizations.
func TestSumTeamBudgets(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		ctx := context.Background()
		f := newTeamFixture(t, store)
		other := model.NewOrganization(testTenantID, "other", "Other", "")
		require.NoError(t, store.CreateOrg(ctx, other))
		a, b, c := addTeam(t, store, f.org.ID(), "a"), addTeam(t, store, f.org.ID(), "b"), addTeam(t, store, other.ID(), "c")

		empty, err := store.SumTeamBudgets(ctx, f.org.ID())
		require.NoError(t, err)
		require.Equal(t, model.Budgets{}, empty)

		set := func(team model.TeamID, daily, monthly *int64) {
			require.NoError(t, store.SetQuota(ctx, model.NewQuota(model.QuotaScopeTeam, string(team), "EUR", daily, monthly, nil)))
		}
		set(a, nil, ptrTo(int64(400)))
		set(b, ptrTo(int64(10)), ptrTo(int64(300)))
		set(c, ptrTo(int64(99)), ptrTo(int64(999)))

		got, err := store.SumTeamBudgets(ctx, f.org.ID())
		require.NoError(t, err)
		require.Equal(t, int64(10), *got.Daily)
		require.Equal(t, int64(700), *got.Monthly)
		require.Nil(t, got.Yearly)
	})
}

func addTeam(t *testing.T, store *xologorm.Store, org model.OrgID, slug string) model.TeamID {
	t.Helper()
	team := model.NewTeam(org, slug, slug, "")
	require.NoError(t, store.CreateTeam(context.Background(), team))
	return team.ID()
}

// TestMigrateTeamEnvelopes keys the member budgets by organization, copying a
// budget into every organization of its member, and fills the out-of-team
// counters from the usage history (issue #299).
func TestMigrateTeamEnvelopes(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := context.Background()
		store := xologorm.NewStore(db)
		require.NoError(t, store.Migrate(ctx))
		f := newTeamFixture(t, store)
		other := model.NewOrganization(testTenantID, "other", "Other", "")
		require.NoError(t, store.CreateOrg(ctx, other))
		require.NoError(t, store.AddMember(ctx, model.NewMembership(f.user.ID(), other.ID())))
		loner := model.NewUser(testTenantID, "oidc", "loner", "loner@acme.test", "Loner", true, model.PlatformRoleUser)
		require.NoError(t, store.SaveUser(ctx, loner))
		team := addTeam(t, store, f.org.ID(), "legal")

		// Budgets and spend as an earlier version left them: a member budget
		// keyed by the user alone, no out-of-team counter.
		require.NoError(t, db.Create(&xologorm.Quota{ID: "legacy", Scope: "user", ScopeID: string(f.user.ID()), Currency: "EUR", MonthlyBudget: ptrTo(int64(500)), Cascade: "free"}).Error)
		require.NoError(t, db.Create(&xologorm.Quota{ID: "orphan", Scope: "user", ScopeID: string(loner.ID()), Currency: "EUR", MonthlyBudget: ptrTo(int64(1)), Cascade: "free"}).Error)
		now := time.Now()
		for _, r := range []*xologorm.UsageRecord{
			{ID: "r1", CreatedAt: now, UserID: string(f.user.ID()), OrgID: string(f.org.ID()), ProviderID: "p", ModelID: "m", Cost: 100, Currency: "EUR"},
			{ID: "r2", CreatedAt: now, UserID: string(f.user.ID()), OrgID: string(f.org.ID()), TeamID: string(team), ProviderID: "p", ModelID: "m", Cost: 250, Currency: "EUR"},
			{ID: "r3", CreatedAt: now, ApplicationID: "app-1", UserID: "shadow", OrgID: string(f.org.ID()), ProviderID: "p", ModelID: "m", Cost: 30, Currency: "EUR"},
		} {
			require.NoError(t, db.Create(r).Error)
		}
		require.NoError(t, db.Exec("DELETE FROM migrations WHERE id = ?", "202612140001").Error)
		require.NoError(t, xologorm.NewStore(db).Migrate(ctx))

		first, err := store.GetQuota(ctx, model.QuotaScopeUser, model.OrgMemberScopeID(f.org.ID(), f.user.ID()))
		require.NoError(t, err)
		require.Equal(t, model.QuotaID("legacy"), first.ID(), "the first membership keeps the key")
		copied, err := store.GetQuota(ctx, model.QuotaScopeUser, model.OrgMemberScopeID(other.ID(), f.user.ID()))
		require.NoError(t, err)
		require.NotEqual(t, model.QuotaID("legacy"), copied.ID())
		require.Equal(t, int64(500), *copied.MonthlyBudget())
		var orphans int64
		require.NoError(t, db.Model(&xologorm.Quota{}).Where("id = ?", "orphan").Count(&orphans).Error)
		require.Zero(t, orphans, "a budget of a member of no organization applied nowhere")

		since := model.StartOfDay(now)
		for _, c := range []struct {
			scope model.QuotaScope
			id    string
			want  int64
		}{
			{model.QuotaScopeOrgUnteamed, string(f.org.ID()), 130},
			{model.QuotaScopeOrgMember, model.OrgMemberScopeID(f.org.ID(), f.user.ID()), 100},
		} {
			got, err := store.SumQuotaCostSince(ctx, c.scope, c.id, f.org.ID(), since)
			require.NoError(t, err)
			require.Equal(t, c.want, got, c.scope)
		}
	})
}
