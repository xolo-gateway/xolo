package gorm

import (
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

const modelPublicationMigrationID = "202612200001"

// migrateModelPublication adds the publication of the LLM models and the
// organization virtual models on the API (#329). The column holds the
// opposite, unpublished, so that every model stored before it stays
// published without a write: the freeze triggers would refuse one on a scope
// whose deletion is recorded. Their projections gain the field, published
// again here.
func migrateModelPublication(tx *gorm.DB) error {
	if err := tx.AutoMigrate(&LLMModel{}, &VirtualModel{}); err != nil {
		return errors.WithStack(err)
	}
	before := map[mutationKey][]byte{}
	var keys []mutationKey
	for _, kind := range []string{"llm_model", "virtual_model"} {
		var ids []string
		if err := tx.Table(resourceTables[kind]).Order("id").Pluck("id", &ids).Error; err != nil {
			return errors.WithStack(err)
		}
		for _, id := range ids {
			key := mutationKey{kind, id}
			raw, err := mutationSnapshot(tx, key)
			if err != nil {
				return errors.WithStack(err)
			}
			before[key] = raw
			keys = append(keys, key)
		}
	}
	return publishProjections(tx.Statement.Context, tx, nil, before, keys)
}

// rollbackModelPublication drops the columns and leaves the projections as
// they are: the down migration goes with a downgrade to the previous
// release, whose representation fields omit published, and the next write
// of each row republishes it without the field. Republishing here would
// publish representations that release does not describe.
func rollbackModelPublication(tx *gorm.DB) error {
	if err := tx.Migrator().DropColumn(&LLMModel{}, "unpublished"); err != nil {
		return errors.WithStack(err)
	}
	return errors.WithStack(tx.Migrator().DropColumn(&VirtualModel{}, "unpublished"))
}
