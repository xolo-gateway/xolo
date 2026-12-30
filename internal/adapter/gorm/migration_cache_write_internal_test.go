package gorm

import (
	"testing"

	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/stretchr/testify/require"
	gormpkg "gorm.io/gorm"
)

// TestCacheWriteMigration adds the columns to a database an older server left
// without them, and runs again without a change.
func TestCacheWriteMigration(t *testing.T) {
	db, err := gormpkg.Open(gormlite.Open(":memory:"), &gormpkg.Config{})
	require.NoError(t, err)
	require.NoError(t, MigrateDatabase(t.Context(), db, nil))
	require.NoError(t, rollbackCacheWrite(db))
	require.False(t, db.Migrator().HasColumn(&LLMModel{}, "cache_write_prompt_cost_per1_k_tokens"))
	require.False(t, db.Migrator().HasColumn(&UsageRecord{}, "cache_creation_tokens"))
	require.NoError(t, db.Exec("INSERT INTO usage_records (id, org_id, provider_id, model_id, proxy_model_name, prompt_tokens) VALUES ('old', 'o', 'p', 'm', 'm', 5)").Error)

	for range 2 {
		require.NoError(t, migrateCacheWrite(db))
	}
	require.True(t, db.Migrator().HasColumn(&LLMModel{}, "cache_write_prompt_cost_per1_k_tokens"))
	var row UsageRecord
	require.NoError(t, db.First(&row, "id = 'old'").Error)
	require.Equal(t, 5, row.PromptTokens)
	require.Zero(t, row.CacheCreationTokens)
}
