package gorm_test

import (
	"strings"
	"testing"
	"time"

	"github.com/rs/xid"
	"github.com/stretchr/testify/require"
	gormpkg "gorm.io/gorm"

	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// The retention removes the old records of every organization, over more than
// one batch, but those of a frozen scope. The sums the pages and the budgets
// read do not move, and can no longer be rebuilt.
func TestPurgeUsageRecords(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		base := newSeededStore(t, db)
		first, second, frozen := newOwnershipFixture(t, base), newOwnershipFixture(t, base), newOwnershipFixture(t, base)
		store := lifecycleStore(t, db)

		const backlog = 1001 // one more than a batch
		old := make([]*xologorm.UsageRecord, 0, backlog)
		for i := range backlog {
			old = append(old, &xologorm.UsageRecord{
				ID: xid.New().String(), CreatedAt: localNoon(100).Add(time.Duration(i) * time.Second), UserID: string(first.user), OrgID: string(first.org),
				ProviderID: "p1", ModelID: "m-gpt", ProxyModelName: "gpt", TotalTokens: 30, Cost: 10, Currency: "EUR", Status: "ok",
			})
		}
		require.NoError(t, db.CreateInBatches(old, 200).Error)
		limit := localNoon(90)
		pastUsage(t, db, limit.Add(-time.Second), string(second.user), string(second.org), "gpt", 10, true)
		pastUsage(t, db, limit, string(second.user), string(second.org), "gpt", 10, true)
		pastUsage(t, db, localNoon(2), string(first.user), string(first.org), "gpt", 10, false)
		pastUsage(t, db, localNoon(100), string(frozen.user), string(frozen.org), "gpt", 10, false)
		rebuilds := []func(*gormpkg.DB) error{xologorm.RebuildUsageDaily, xologorm.RebuildPlanUsage, xologorm.RebuildQuotaUsage}
		for _, rebuild := range rebuilds {
			require.NoError(t, rebuild(db))
		}
		_, err := store.FreezeResource(ctx, orgScope(testTenantID), string(frozen.org), model.MatchCondition{})
		require.NoError(t, err)

		since := localMidnight(200)
		sums := func() []any {
			total, err := store.AggregateUsage(ctx, port.UsageFilter{OrgID: &first.org, Since: &since})
			require.NoError(t, err)
			budget, err := store.SumQuotaCostSince(ctx, model.QuotaScopeOrg, string(first.org), first.org, since)
			require.NoError(t, err)
			tokens, _, err := store.SumPlanUsageSince(ctx, model.PlanUsageScope{OrgID: second.org, ProviderID: "p1"}, since)
			require.NoError(t, err)
			return []any{total.TotalRequests, total.TotalCost, total.TotalTokens, budget, tokens}
		}
		before := sums()
		require.Equal(t, int64(backlog+1), before[0])

		purged, err := store.PurgeUsageRecords(ctx, limit)
		require.NoError(t, err)
		require.EqualValues(t, backlog+1, purged)
		for org, want := range map[model.OrgID]int64{first.org: 1, second.org: 1, frozen.org: 1} {
			require.Equal(t, want, countRows(t, db, "usage_records", "org_id = ?", string(org)))
		}
		require.Equal(t, before, sums())

		purged, err = store.PurgeUsageRecords(ctx, limit)
		require.NoError(t, err)
		require.Zero(t, purged)

		for _, rebuild := range rebuilds {
			err := rebuild(db)
			require.Error(t, err)
			require.True(t, strings.Contains(err.Error(), "purged"), err)
		}
		require.Equal(t, before, sums(), "a refused rebuild changes nothing")
	})
}
