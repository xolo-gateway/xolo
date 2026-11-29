package gorm

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/stretchr/testify/require"
	gormpkg "gorm.io/gorm"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// TestPerformanceRollupsMigrationUpgrade rolls the migration back on a base
// holding usage, failures and traces, then applies it again: the latency of
// the existing days is filled from their records, the energy they kept is
// left as it was, and the failures and pipelines are counted from the
// history.
func TestPerformanceRollupsMigrationUpgrade(t *testing.T) {
	db, err := gormpkg.Open(gormlite.Open("file:"+filepath.Join(t.TempDir(), "rollups.sqlite")), &gormpkg.Config{})
	require.NoError(t, err)
	require.NoError(t, NewStore(db).Migrate(context.Background()))

	var migration func(*gormpkg.DB) error
	for _, m := range schemaMigrations(nil) {
		if m.ID == performanceRollupsMigrationID {
			require.NoError(t, m.Rollback(db))
			migration = m.Migrate
		}
	}
	require.NotNil(t, migration)
	require.False(t, db.Migrator().HasTable(&FailureDaily{}))

	at := time.Now().Add(-48 * time.Hour)
	upstream := (1200 * time.Millisecond).Microseconds()
	record := &UsageRecord{ID: "usg-1", CreatedAt: at, UserID: "u1", OrgID: "org-1", ProviderID: "p1", ModelID: "m1",
		ProxyModelName: "router", ResolvedModelName: "org/gpt", PromptTokens: 10, CompletionTokens: 20, TotalTokens: 30,
		Cost: 5, Currency: "EUR", Status: "ok", UpstreamUs: &upstream}
	require.NoError(t, db.Create(record).Error)
	// The day as it stood before the migration, with the energy the request
	// was estimated to use when it was recorded.
	require.NoError(t, db.Exec(`INSERT INTO usage_daily (org_id, day, user_id, application_id, team_id, provider_id, model_id, model_name, currency, plan_covered,
		requests, cost, prompt_tokens, cached_tokens, completion_tokens, total_tokens, energy_wh, co2_grams)
		VALUES ('org-1', ?, 'u1', '', '', 'p1', 'm1', 'org/gpt', 'EUR', 0, 1, 5, 10, 0, 20, 30, 0.42, 0.1)`, usageDay(at)).Error)
	spans, err := encodeSpans([]model.TraceSpan{{Kind: model.TraceSpanPipelineNode, Parent: -1, Duration: 10 * time.Millisecond,
		Status: model.TraceSpanOK, Attributes: map[string]string{"phase": "forward", model.TraceAttributeGraph: "virtual_model:vm-1"}}})
	require.NoError(t, err)
	require.NoError(t, db.Create(&UsageTrace{UsageRecordID: "usg-1", OrgID: "org-1", UserID: "u1", CreatedAt: at, Spans: spans}).Error)
	require.NoError(t, db.Create(&RequestFailure{ID: "fail-1", CreatedAt: at, UserID: "u1", OrgID: "org-1", ProviderID: "p1",
		ModelID: "m1", ProxyModelName: "router", ErrorClass: "http_503"}).Error)

	require.NoError(t, migration(db))

	var day UsageDaily
	require.NoError(t, db.Where("org_id = ? AND model_id = ?", "org-1", "m1").First(&day).Error)
	h := day.Latency.histogram()
	require.Equal(t, int64(1), h[model.LatencyBucket(1200*time.Millisecond)], "the latency of the day is filled from its record")
	require.Equal(t, 0.42, day.EnergyWh, "the energy kept as the request was recorded is left as it was")

	var failures []FailureDaily
	require.NoError(t, db.Find(&failures).Error)
	require.Len(t, failures, 1)
	require.Equal(t, int64(1), failures[0].Failures)
	require.Equal(t, failureKindProvider, failures[0].Kind)

	var pipelines []PipelineDaily
	require.NoError(t, db.Find(&pipelines).Error)
	require.Len(t, pipelines, 1)
	require.Equal(t, "vm-1", pipelines[0].GraphID)
	require.Equal(t, int64(1), pipelines[0].Runs)
}
