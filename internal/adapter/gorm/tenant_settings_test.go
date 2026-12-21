package gorm_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
)

// TestTenantSettings stores the settings of each tenant apart, defaults to
// the zero value, and removes them with their tenant (#328).
func TestTenantSettings(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		ctx := t.Context()
		acme := provisionedTenant(t, store)
		other := provisionedTenant(t, store)

		settings, err := store.GetTenantSettings(ctx, acme.ID())
		require.NoError(t, err)
		require.Equal(t, model.TenantSettings{}, settings)

		require.NoError(t, store.SaveTenantSettings(ctx, acme.ID(), model.TenantSettings{VirtualModelsOnly: true}))
		settings, err = store.GetTenantSettings(ctx, acme.ID())
		require.NoError(t, err)
		require.True(t, settings.VirtualModelsOnly)
		settings, err = store.GetTenantSettings(ctx, other.ID())
		require.NoError(t, err)
		require.False(t, settings.VirtualModelsOnly, "another tenant keeps the defaults")

		require.NoError(t, store.SaveTenantSettings(ctx, acme.ID(), model.TenantSettings{}))
		settings, err = store.GetTenantSettings(ctx, acme.ID())
		require.NoError(t, err)
		require.False(t, settings.VirtualModelsOnly)

		require.NoError(t, store.SaveTenantSettings(ctx, acme.ID(), model.TenantSettings{VirtualModelsOnly: true}))
		require.NoError(t, store.DeleteTenant(ctx, acme.ID()))
		settings, err = store.GetTenantSettings(ctx, acme.ID())
		require.NoError(t, err)
		require.Equal(t, model.TenantSettings{}, settings, "removed with the tenant")
	})
}
