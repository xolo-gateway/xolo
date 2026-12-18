package gorm

import (
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

const throughputCheckMigrationID = "202612180001"

// migrateThroughputCheck asks the operator to check the models saved with a
// single throughput (#345). The model form used to store "Min throughput" in
// tokens_per_sec_low and "Max throughput" in tokens_per_sec_high, the reverse
// of what the estimator reads (#336). A pair is put in order when read, but a
// lone value cannot be: nothing tells which bound the operator meant, so it
// now shows under the other label.
//
// The models of a scope whose deletion is recorded are left to its purge: the
// freeze triggers refuse their writes, and would stop the startup.
func migrateThroughputCheck(tx *gorm.DB) error {
	if err := tx.AutoMigrate(&LLMModel{}); err != nil {
		return errors.WithStack(err)
	}
	query := tx.Model(&LLMModel{}).
		Where("(tokens_per_sec_low > 0) <> (tokens_per_sec_high > 0)")
	if tx.Migrator().HasTable("resource_deletions") {
		query = query.Where(notFrozen("llm_models", "llm_models"))
	}
	return errors.WithStack(query.Update("throughput_check", 1).Error)
}
