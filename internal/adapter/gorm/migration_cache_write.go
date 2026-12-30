package gorm

import (
	"github.com/pkg/errors"
	"gorm.io/gorm"
)

const cacheWriteMigrationID = "202612300001"

// migrateCacheWrite adds the price of the prompt tokens written to the cache
// of the provider, and their count on the usage records (#55). Both start at
// zero: no price of its own, the prompt price then applies, and no count known
// for the requests recorded before.
func migrateCacheWrite(tx *gorm.DB) error {
	for _, column := range cacheWriteColumns {
		// A fresh database has it from the first migrations, which create
		// the tables as they are now.
		if tx.Migrator().HasColumn(column.table, column.field) {
			continue
		}
		if err := tx.Migrator().AddColumn(column.table, column.field); err != nil {
			return errors.WithStack(err)
		}
	}
	return nil
}

func rollbackCacheWrite(tx *gorm.DB) error {
	for _, column := range cacheWriteColumns {
		if err := tx.Migrator().DropColumn(column.table, column.field); err != nil {
			return errors.WithStack(err)
		}
	}
	return nil
}

var cacheWriteColumns = []struct {
	table any
	field string
}{
	{&LLMModel{}, "CacheWritePromptCostPer1KTokens"},
	{&UsageRecord{}, "CacheCreationTokens"},
}
