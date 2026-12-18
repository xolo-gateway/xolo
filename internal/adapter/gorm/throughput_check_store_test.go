package gorm_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	gormpkg "gorm.io/gorm"
)

// throughputModel creates a model of provider with the stored throughputs
// low and high, as the model form wrote them.
func throughputModel(t *testing.T, store *xologorm.Store, provider model.Provider, name string, low, high float64) *model.BaseLLMModel {
	t.Helper()
	m := model.NewLLMModel(provider.ID(), provider.OrgID(), name, name, "", 0, 0)
	m.SetTokensPerSecLow(low)
	m.SetTokensPerSecHigh(high)
	require.NoError(t, store.CreateLLMModel(t.Context(), m))
	return m
}

// TestThroughputCheckMigration marks the models saved with a single
// throughput, whose meaning changed with #336, and only them.
func TestThroughputCheckMigration(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := newSeededStore(t, db)
		fixture := newOwnershipFixture(t, store)
		provider := model.NewProvider(fixture.org, "Mistral", "mistral", "https://api.mistral.ai/v1", "encrypted-key", "EUR")
		require.NoError(t, store.CreateProvider(ctx, provider))

		loneLow := throughputModel(t, store, provider, "lone-low", 60, 0)
		loneHigh := throughputModel(t, store, provider, "lone-high", 0, 30)
		throughputModel(t, store, provider, "both", 100, 30)
		throughputModel(t, store, provider, "none", 0, 0)

		require.NoError(t, db.Transaction(func(tx *gormpkg.DB) error { return xologorm.MigrateThroughputCheck(tx) }))

		checks, err := store.ListThroughputChecks(ctx, fixture.org)
		require.NoError(t, err)
		require.ElementsMatch(t, []model.LLMModelID{loneLow.ID(), loneHigh.ID()}, checks)
		other := newOwnershipFixture(t, store)
		checks, err = store.ListThroughputChecks(ctx, other.org)
		require.NoError(t, err)
		require.Empty(t, checks, "the list is the organization's")
	})
}

// TestThroughputCheckMigrationFrozen leaves the models of an organization
// whose deletion is recorded to its purge: the freeze triggers would refuse
// their mark, and stop the startup.
func TestThroughputCheckMigrationFrozen(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := lifecycleStore(t, db)
		fixture := newOwnershipFixture(t, store)
		provider := model.NewProvider(fixture.org, "Mistral", "mistral", "https://api.mistral.ai/v1", "encrypted-key", "EUR")
		require.NoError(t, store.CreateProvider(ctx, provider))
		throughputModel(t, store, provider, "lone-low", 60, 0)
		_, err := store.FreezeResource(ctx, orgScope(testTenantID), string(fixture.org), model.MatchCondition{})
		require.NoError(t, err)

		require.NoError(t, db.Transaction(func(tx *gormpkg.DB) error { return xologorm.MigrateThroughputCheck(tx) }))
		checks, err := store.ListThroughputChecks(ctx, fixture.org)
		require.NoError(t, err)
		require.Empty(t, checks, "a frozen scope is left to its purge")
	})
}

// TestThroughputCheckClears takes a model off the list when the operator
// confirms it, or when its throughputs are written again, and keeps it when
// a save leaves them as they were.
func TestThroughputCheckClears(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := newSeededStore(t, db)
		fixture := newOwnershipFixture(t, store)
		provider := model.NewProvider(fixture.org, "Mistral", "mistral", "https://api.mistral.ai/v1", "encrypted-key", "EUR")
		require.NoError(t, store.CreateProvider(ctx, provider))
		confirmed := throughputModel(t, store, provider, "confirmed", 60, 0)
		untouched := throughputModel(t, store, provider, "untouched", 60, 0)
		rewritten := throughputModel(t, store, provider, "rewritten", 0, 30)
		require.NoError(t, db.Transaction(func(tx *gormpkg.DB) error { return xologorm.MigrateThroughputCheck(tx) }))

		require.NoError(t, store.ClearThroughputCheck(ctx, confirmed.ID()))
		require.NoError(t, store.ClearThroughputCheck(ctx, confirmed.ID()), "clearing twice does nothing")
		require.NoError(t, store.ClearThroughputCheck(ctx, "missing"), "clearing a missing model does nothing")

		// Disabling a model saves it with the throughputs it holds.
		untouched.SetEnabled(false)
		require.NoError(t, store.SaveLLMModel(ctx, untouched))
		// The catalog or a bundle writes a throughput in its current meaning.
		rewritten.SetTokensPerSecLow(90)
		require.NoError(t, store.SaveLLMModel(ctx, rewritten))

		checks, err := store.ListThroughputChecks(ctx, fixture.org)
		require.NoError(t, err)
		require.Equal(t, []model.LLMModelID{untouched.ID()}, checks)

		// Saving the model keeps its mark, which is no part of the
		// configuration, and reading it leaves the mark out.
		got, err := store.GetLLMModelByID(ctx, untouched.ID())
		require.NoError(t, err)
		require.False(t, got.Enabled())
	})
}
