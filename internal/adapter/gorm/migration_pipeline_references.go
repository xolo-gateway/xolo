package gorm

import (
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"gorm.io/gorm"
)

// migratePipelineReferences removes the rows that still designate a deleted
// virtual model or middleware, which their deletion left in place before
// #164: team grants, team attachments and middleware targets. The settings
// of the teams and the middlewares it changes are published, as any other
// write, so that their projections and ETags follow.
func migratePipelineReferences(tx *gorm.DB) error {
	for _, table := range []string{"team_model_grants", "team_middlewares", "virtual_models", "middlewares"} {
		if !tx.Migrator().HasTable(table) {
			return nil
		}
	}
	before := map[mutationKey][]byte{}
	var keys []mutationKey
	remember := func(kind, id string) error {
		key := mutationKey{kind, id}
		if _, seen := before[key]; seen {
			return nil
		}
		raw, err := mutationSnapshot(tx, key)
		if err != nil {
			return err
		}
		before[key] = raw
		keys = append(keys, key)
		return nil
	}

	// The rows of a scope whose deletion is recorded are left to its purge:
	// the freeze triggers refuse their writes, and would stop the startup.
	frozen := tx.Migrator().HasTable("resource_deletions")
	outsideFrozen := func(query *gorm.DB, table string) *gorm.DB {
		if frozen {
			return query.Where(notFrozen(table, table))
		}
		return query
	}
	grants := func() *gorm.DB {
		return outsideFrozen(tx.Model(&TeamModelGrant{}).Where("model_kind = ? AND model_id NOT IN (?)", rbac.ModelKindVirtual, tx.Model(&VirtualModel{}).Select("id")), "team_model_grants")
	}
	attachments := func() *gorm.DB {
		return outsideFrozen(tx.Model(&TeamMiddleware{}).Where("middleware_id NOT IN (?)", tx.Model(&Middleware{}).Select("id")), "team_middlewares")
	}
	var teams, attached []string
	if err := grants().Distinct("team_id").Order("team_id").Pluck("team_id", &teams).Error; err != nil {
		return errors.WithStack(err)
	}
	if err := attachments().Distinct("team_id").Order("team_id").Pluck("team_id", &attached).Error; err != nil {
		return errors.WithStack(err)
	}
	for _, team := range append(teams, attached...) {
		if err := remember("team_settings", team); err != nil {
			return err
		}
	}

	var existing []string
	if err := tx.Model(&VirtualModel{}).Pluck("id", &existing).Error; err != nil {
		return errors.WithStack(err)
	}
	exists := make(map[string]bool, len(existing))
	for _, id := range existing {
		exists[id] = true
	}
	middlewares, err := middlewaresTargeting(outsideFrozen(tx.Model(&Middleware{}).Where("targets_json LIKE ?", "%"+rbac.ModelKindVirtual+"%"), "middlewares"), func(id string) bool { return !exists[id] })
	if err != nil {
		return err
	}
	for _, mw := range middlewares {
		if err := remember("middleware", mw.id); err != nil {
			return err
		}
	}

	if err := grants().Delete(&TeamModelGrant{}).Error; err != nil {
		return errors.WithStack(err)
	}
	if err := attachments().Delete(&TeamMiddleware{}).Error; err != nil {
		return errors.WithStack(err)
	}
	for _, mw := range middlewares {
		if err := setMiddlewareTargets(tx, mw); err != nil {
			return err
		}
	}
	return publishProjections(tx.Statement.Context, tx, nil, before, keys)
}
