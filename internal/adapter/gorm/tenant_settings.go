package gorm

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"gorm.io/gorm"
)

// TenantSettings stores the settings of a tenant, one row per tenant that
// saved any. A tenant without a row has the default settings.
type TenantSettings struct {
	TenantID          string `gorm:"primaryKey;autoIncrement:false"`
	VirtualModelsOnly int    `gorm:"not null;default:0"`
	UpdatedAt         time.Time
}

// GetTenantSettings implements port.TenantSettingsStore.
func (s *Store) GetTenantSettings(ctx context.Context, tenantID model.TenantID) (model.TenantSettings, error) {
	var row TenantSettings
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Limit(1).Find(&row, "tenant_id = ?", string(tenantID)).Error)
	})
	if err != nil {
		return model.TenantSettings{}, err
	}
	return model.TenantSettings{VirtualModelsOnly: row.VirtualModelsOnly != 0}, nil
}

// SaveTenantSettings implements port.TenantSettingsStore.
func (s *Store) SaveTenantSettings(ctx context.Context, tenantID model.TenantID, settings model.TenantSettings) error {
	return s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Save(&TenantSettings{
			TenantID:          string(tenantID),
			VirtualModelsOnly: boolToInt(settings.VirtualModelsOnly),
			UpdatedAt:         time.Now(),
		}).Error)
	})
}

var _ port.TenantSettingsStore = &Store{}
