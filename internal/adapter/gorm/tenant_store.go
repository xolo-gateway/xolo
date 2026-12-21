package gorm

import (
	"context"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// CreateTenant implements port.TenantStore.
func (s *Store) CreateTenant(ctx context.Context, tenant model.Tenant) error {
	if _, err := model.ParseTenantID(string(tenant.ID())); err != nil {
		return port.ErrInvalid
	}
	return s.recorded(ctx, tracking("tenant", string(tenant.ID())), func(ctx context.Context, db *gorm.DB) error {
		if err := db.Create(fromTenant(tenant)).Error; err != nil {
			if isUniqueViolation(err, "tenants", "slug") {
				return errors.Wrapf(port.ErrAlreadyExists, "slug %q is already used by another tenant", tenant.Slug())
			}
			return errors.WithStack(err)
		}
		return nil
	})
}

// GetTenantByID implements port.TenantStore.
func (s *Store) GetTenantByID(ctx context.Context, id model.TenantID) (model.Tenant, error) {
	var tenant Tenant
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		if err := db.First(&tenant, "id = ?", string(id)).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.WithStack(port.ErrNotFound)
			}
			return errors.WithStack(err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &wrappedTenant{&tenant}, nil
}

// GetTenantBySlug implements port.TenantStore.
func (s *Store) GetTenantBySlug(ctx context.Context, slug string) (model.Tenant, error) {
	var tenant Tenant
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		if err := db.First(&tenant, "slug = ?", slug).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.WithStack(port.ErrNotFound)
			}
			return errors.WithStack(err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &wrappedTenant{&tenant}, nil
}

// ListTenants implements port.TenantStore.
func (s *Store) ListTenants(ctx context.Context, opts port.ListTenantsOptions) ([]model.Tenant, int64, error) {
	var tenants []*Tenant
	var total int64

	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		query := db.Model(&Tenant{})

		if err := query.Count(&total).Error; err != nil {
			return errors.WithStack(err)
		}

		if opts.Limit != nil {
			query = query.Limit(*opts.Limit)
		}
		if opts.Page != nil && opts.Limit != nil {
			query = query.Offset(*opts.Page * *opts.Limit)
		}

		return errors.WithStack(query.Order("name ASC").Find(&tenants).Error)
	})
	if err != nil {
		return nil, 0, err
	}

	result := make([]model.Tenant, 0, len(tenants))
	for _, t := range tenants {
		result = append(result, &wrappedTenant{t})
	}
	return result, total, nil
}

// SaveTenant implements port.TenantStore.
func (s *Store) SaveTenant(ctx context.Context, tenant model.Tenant) error {
	if _, err := model.ParseTenantID(string(tenant.ID())); err != nil {
		return port.ErrInvalid
	}
	return s.recorded(ctx, tracking("tenant", string(tenant.ID())), func(ctx context.Context, db *gorm.DB) error {
		if err := db.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "id"}},
			UpdateAll: true,
		}).Create(fromTenant(tenant)).Error; err != nil {
			if isUniqueViolation(err, "tenants", "slug") {
				return errors.Wrapf(port.ErrAlreadyExists, "slug %q is already used by another tenant", tenant.Slug())
			}
			return errors.WithStack(err)
		}
		return nil
	})
}

// DeleteTenant implements port.TenantStore. It replays the organization cascade
// for every organization the tenant owns, then removes the tenant users and the
// rows keyed on them: users are tenant-scoped, so nothing outside this tenant
// can reference them.
func (s *Store) DeleteTenant(ctx context.Context, id model.TenantID) error {
	return s.recorded(ctx, trackingTree("tenant", string(id)), func(ctx context.Context, db *gorm.DB) error {
		var exists Tenant
		if err := db.Select("id").First(&exists, "id = ?", string(id)).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.WithStack(port.ErrNotFound)
			}
			return errors.WithStack(err)
		}

		var orgIDs []string
		if err := db.Model(&Organization{}).Where("tenant_id = ?", string(id)).Pluck("id", &orgIDs).Error; err != nil {
			return errors.WithStack(err)
		}
		for _, orgID := range orgIDs {
			if err := deleteOrgWithin(db, model.OrgID(orgID)); err != nil {
				return err
			}
		}

		// Materialized rather than kept as a subquery: the users are deleted
		// below, which would empty the subquery before the statements that
		// depend on it have run.
		var userIDs []string
		if err := db.Model(&User{}).Where("tenant_id = ?", string(id)).Pluck("id", &userIDs).Error; err != nil {
			return errors.WithStack(err)
		}

		if _, err := deleteUsersWithin(db, userIDs); err != nil {
			return err
		}

		if err := db.Delete(&Domain{}, "tenant_id = ?", string(id)).Error; err != nil {
			return errors.WithStack(err)
		}

		if err := db.Delete(&TenantSettings{}, "tenant_id = ?", string(id)).Error; err != nil {
			return errors.WithStack(err)
		}

		// Subscriptions have no projection: their authority is checked here,
		// the other families of the cascade when they are published.
		var subscriptions int64
		if err := db.Model(&WebhookSubscription{}).Where("tenant_id = ?", string(id)).Count(&subscriptions).Error; err != nil {
			return errors.WithStack(err)
		}
		if subscriptions > 0 {
			if err := s.checkOwnership(ctx, model.FamilySubscription); err != nil {
				return err
			}
		}

		if err := db.Delete(&WebhookDelivery{}, "tenant_id = ?", string(id)).Error; err != nil {
			return errors.WithStack(err)
		}
		if err := db.Delete(&WebhookSubscription{}, "tenant_id = ?", string(id)).Error; err != nil {
			return errors.WithStack(err)
		}

		return errors.WithStack(db.Delete(&Tenant{}, "id = ?", string(id)).Error)
	})
}
