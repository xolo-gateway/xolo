package gorm_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	gormpkg "gorm.io/gorm"

	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// A request counts once, in the day it was created in, whatever the time zone
// of the server: SQLite compares times as text, and with the server in UTC the
// first second of a day sorted before its midnight (#413).
func TestUsage_FirstSecondOfADay(t *testing.T) {
	newYork, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	paris, err := time.LoadLocation("Europe/Paris")
	require.NoError(t, err)

	for _, zone := range []*time.Location{time.UTC, paris, newYork} {
		t.Run(zone.String(), func(t *testing.T) {
			previous := time.Local
			time.Local = zone
			t.Cleanup(func() { time.Local = previous })

			eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
				ctx := context.Background()
				store := newStoreOn(t, db)
				migrateSchema(t, store)

				// Around two midnights: the one opening today, and the one
				// closing the partial first day of a period.
				for _, days := range []int{0, 2} {
					midnight := localMidnight(days)
					pastUsage(t, db, midnight.Add(-500*time.Millisecond), "u1", "org-1", "gpt", 1, false)
					pastUsage(t, db, midnight, "u1", "org-1", "gpt", 10, false)
					pastUsage(t, db, midnight.Add(500*time.Millisecond), "u1", "org-1", "gpt", 100, false)
				}
				require.NoError(t, xologorm.RebuildUsageDaily(db))

				orgID := model.OrgID("org-1")
				for name, tc := range map[string]struct {
					since time.Time
					want  int64
				}{
					"since midnight":                  {localMidnight(0), 110},
					"since midnight in UTC":           {localMidnight(0).UTC(), 110},
					"since the noon before two days":  {localNoon(3), 222},
					"since the midnight two days ago": {localMidnight(2), 221},
				} {
					byCurrency, err := store.SumCostSinceByCurrency(ctx, []model.UserID{"u1"}, orgID, tc.since)
					require.NoError(t, err, name)
					require.Equal(t, tc.want, byCurrency["EUR"], name)

					total, err := store.SumCostSince(ctx, "u1", orgID, tc.since)
					require.NoError(t, err, name)
					require.Equal(t, tc.want, total, name)
				}

				// The end of a period is included, and nothing after it.
				until := localMidnight(0)
				agg, err := store.AggregateUsage(ctx, port.UsageFilter{OrgID: &orgID, Until: &until})
				require.NoError(t, err)
				require.Equal(t, int64(5), agg.TotalRequests)
			})
		})
	}
}
