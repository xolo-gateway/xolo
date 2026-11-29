package gorm_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	gormpkg "gorm.io/gorm"
)

// TestPerformanceRollupsMigrationUpgrade rolls the migration back on a base
// holding usage, failures and traces, then applies it again: the latency of
// the existing days is filled from their records, the energy they kept is
// left as it was, and the failures and pipelines are counted from the
// history.
func TestPerformanceRollupsMigrationUpgrade(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		migrateSchema(t, newStoreOn(t, db))
		require.NoError(t, xologorm.RollbackPerformanceRollups(db))
		require.False(t, db.Migrator().HasTable("failure_daily"))

		at := localNoon(2)
		id := pastTimedUsage(t, db, at, "u1", "org-up", "", "p1", 0, 1200*time.Millisecond, 20)
		// The day as it stood before the migration, with the energy the
		// request was estimated to use when it was recorded.
		require.NoError(t, db.Exec(`INSERT INTO usage_daily (org_id, day, user_id, application_id, team_id, provider_id, model_id, model_name, currency, plan_covered,
			requests, cost, prompt_tokens, cached_tokens, completion_tokens, total_tokens, energy_wh, co2_grams)
			VALUES ('org-up', ?, 'u1', '', '', 'p1', 'm-p1', 'org/p1', 'EUR', 0, 1, 5, 10, 0, 20, 30, 0.42, 0.1)`, at.Format("2006-01-02")).Error)
		pastTrace(t, db, id, "org-up", "u1", at, pipelineTrace(false))
		pastFailure(t, db, at, "u1", "org-up", "p1", "http_503", nil)

		require.NoError(t, xologorm.MigratePerformanceRollups(db))

		var day struct {
			EnergyWh float64
			Bucket   int64
		}
		bucket := model.LatencyBucket(1200 * time.Millisecond)
		require.NoError(t, db.Raw("SELECT energy_wh, latency_b"+twoDigits(bucket)+" as bucket FROM usage_daily WHERE org_id = 'org-up'").Scan(&day).Error)
		require.Equal(t, int64(1), day.Bucket, "the latency of the day is filled from its record")
		require.Equal(t, 0.42, day.EnergyWh, "the energy kept as the request was recorded is left as it was")

		var failures, runs int64
		require.NoError(t, db.Raw("SELECT COALESCE(SUM(failures), 0) FROM failure_daily WHERE org_id = 'org-up' AND kind = 'provider'").Scan(&failures).Error)
		require.NoError(t, db.Raw("SELECT COALESCE(SUM(runs), 0) FROM pipeline_daily WHERE org_id = 'org-up' AND graph_id = 'vm-1'").Scan(&runs).Error)
		require.Equal(t, int64(1), failures)
		require.Equal(t, int64(1), runs)
	})
}

// TestRebuildKeepsTheCountsTheSourcesNoLongerCover asserts that a rebuild
// recounts the failures and pipelines only for the days their sources, purged
// on the traces retention, still cover.
func TestRebuildKeepsTheCountsTheSourcesNoLongerCover(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		migrateSchema(t, newStoreOn(t, db))
		old, partial, recent := localNoon(60), localNoon(30), localNoon(2)
		// Counts of days whose failures and traces were purged since, and of a
		// day the purge cut through.
		for _, day := range []time.Time{old, partial} {
			require.NoError(t, db.Exec(`INSERT INTO failure_daily (org_id, day, user_id, application_id, team_id, provider_id, model_id, model_name, kind, failures)
				VALUES ('org-r', ?, 'u1', '', '', 'p1', 'm-p1', 'router', 'provider', 7)`, day.Format("2006-01-02")).Error)
			require.NoError(t, db.Exec(`INSERT INTO pipeline_daily (org_id, day, user_id, team_id, graph_kind, graph_id, runs, refusals)
				VALUES ('org-r', ?, 'u1', '', 'virtual_model', 'vm-1', 9, 0)`, day.Format("2006-01-02")).Error)
		}
		// What the purge left of the cut day, and a recent day.
		pastFailure(t, db, partial, "u1", "org-r", "p1", "http_502", pipelineTrace(false))
		pastFailure(t, db, recent, "u1", "org-r", "p1", "http_502", pipelineTrace(false))
		// On the cut day, an organization whose counts are new, and one whose
		// stored count is below its recount.
		pastFailure(t, db, partial, "u1", "org-new", "p1", "http_502", nil)
		require.NoError(t, db.Exec(`INSERT INTO failure_daily (org_id, day, user_id, application_id, team_id, provider_id, model_id, model_name, kind, failures)
			VALUES ('org-low', ?, 'u1', '', '', 'p1', 'm-p1', 'router', 'provider', 1)`, partial.Format("2006-01-02")).Error)
		pastFailure(t, db, partial.Add(time.Minute), "u1", "org-low", "p1", "http_502", nil)
		pastFailure(t, db, partial.Add(2*time.Minute), "u1", "org-low", "p1", "http_502", nil)

		require.NoError(t, xologorm.RebuildUsageDaily(db))

		count := func(table, column string, at time.Time) int64 {
			var n int64
			// The trace runs a middleware and the virtual model it wraps:
			// the pipeline counts are read for the virtual model.
			graph := ""
			if table == "pipeline_daily" {
				graph = " AND graph_id = 'vm-1'"
			}
			require.NoError(t, db.Raw("SELECT COALESCE(SUM("+column+"), 0) FROM "+table+" WHERE org_id = 'org-r' AND day = ?"+graph, at.Format("2006-01-02")).Scan(&n).Error)
			return n
		}
		require.Equal(t, int64(7), count("failure_daily", "failures", old), "a day the sources no longer cover keeps its count")
		require.Equal(t, int64(7), count("failure_daily", "failures", partial), "the day the purge cut through keeps its count")
		require.Equal(t, int64(1), count("failure_daily", "failures", recent))
		require.Equal(t, int64(9), count("pipeline_daily", "runs", old))
		require.Equal(t, int64(9), count("pipeline_daily", "runs", partial))
		require.Equal(t, int64(1), count("pipeline_daily", "runs", recent))

		org := func(id string) int64 {
			var n int64
			require.NoError(t, db.Raw("SELECT COALESCE(SUM(failures), 0) FROM failure_daily WHERE org_id = ? AND day = ?", id, partial.Format("2006-01-02")).Scan(&n).Error)
			return n
		}
		require.Equal(t, int64(1), org("org-new"), "an organization new on the cut day gets its count")
		require.Equal(t, int64(2), org("org-low"), "a stored count below the recount is repaired")

		// A stored pipeline row of the cut day keeps the refusals of the
		// traces the purge removed, even when the recount has more runs.
		require.NoError(t, db.Exec(`INSERT INTO pipeline_daily (org_id, day, user_id, team_id, graph_kind, graph_id, runs, refusals)
			VALUES ('org-low', ?, 'u1', '', 'virtual_model', 'vm-1', 1, 1)`, partial.Format("2006-01-02")).Error)
		pastFailure(t, db, partial.Add(3*time.Minute), "u1", "org-low", "p1", "http_502", pipelineTrace(false))
		pastFailure(t, db, partial.Add(4*time.Minute), "u1", "org-low", "p1", "http_502", pipelineTrace(false))
		require.NoError(t, xologorm.RebuildUsageDaily(db))
		var merged struct{ Runs, Refusals int64 }
		require.NoError(t, db.Raw("SELECT runs, refusals FROM pipeline_daily WHERE org_id = 'org-low' AND graph_id = 'vm-1' AND day = ?", partial.Format("2006-01-02")).Scan(&merged).Error)
		require.Equal(t, int64(2), merged.Runs, "the recount has more runs")
		require.Equal(t, int64(1), merged.Refusals, "the stored refusal of a purged trace is kept")
	})
}

func twoDigits(n int) string {
	return string([]byte{byte('0' + n/10), byte('0' + n%10)})
}
