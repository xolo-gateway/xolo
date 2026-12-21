package port

import (
	"context"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// TenantSettingsStore persists the settings of a tenant. They are local to
// the web UI: neither projected nor written by the Provisionning API.
type TenantSettingsStore interface {
	// GetTenantSettings returns the settings of the tenant, their zero value
	// when none were saved.
	GetTenantSettings(ctx context.Context, tenantID model.TenantID) (model.TenantSettings, error)
	SaveTenantSettings(ctx context.Context, tenantID model.TenantID, settings model.TenantSettings) error
}
