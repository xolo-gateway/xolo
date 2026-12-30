package gorm_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	gormpkg "gorm.io/gorm"
)

// TestCacheWriteColumns keeps the price of the cache writes of a model, which
// follows its prompt price until it has one, and their count on a usage
// record (#55).
func TestCacheWriteColumns(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := newSeededStore(t, db)
		org := model.NewOrganization(testTenantID, "acme", "Acme", "")
		require.NoError(t, store.CreateOrg(ctx, org))
		provider := model.NewProvider(org.ID(), "Anthropic", "anthropic", "", "x", "USD")
		require.NoError(t, store.CreateProvider(ctx, provider))
		stored := func(id model.LLMModelID) xologorm.LLMModel {
			t.Helper()
			var row xologorm.LLMModel
			require.NoError(t, db.First(&row, "id = ?", string(id)).Error)
			return row
		}

		priced := model.NewLLMModel(provider.ID(), org.ID(), "priced", "claude", "", 3000, 15000)
		priced.SetCacheWritePromptCostPer1KTokens(3750)
		require.NoError(t, store.CreateLLMModel(ctx, priced))
		got, err := store.GetLLMModelByID(ctx, priced.ID())
		require.NoError(t, err)
		require.EqualValues(t, 3750, got.CacheWritePromptCostPer1KTokens())

		// The fallback is not stored: it would outlive the prompt price.
		plain := model.NewLLMModel(provider.ID(), org.ID(), "plain", "claude", "", 3000, 15000)
		require.NoError(t, store.CreateLLMModel(ctx, plain))
		require.Zero(t, stored(plain.ID()).CacheWritePromptCostPer1KTokens)
		require.NoError(t, db.Model(&xologorm.LLMModel{}).Where("id = ?", string(plain.ID())).Update("prompt_cost_per1_k_tokens", 4000).Error)
		got, err = store.GetLLMModelByID(ctx, plain.ID())
		require.NoError(t, err)
		require.EqualValues(t, 4000, got.CacheWritePromptCostPer1KTokens())

		record := model.NewUsageRecord("", "", org.ID(), "", provider.ID(), priced.ID(), "priced", "", 1000, 100, 10, 1, "USD", model.CostSourceComputed, "")
		record.SetCacheCreationTokens(200)
		require.NoError(t, store.RecordUsage(ctx, record))
		var row xologorm.UsageRecord
		require.NoError(t, db.First(&row, "id = ?", string(record.ID())).Error)
		require.Equal(t, 200, row.CacheCreationTokens)
	})
}
