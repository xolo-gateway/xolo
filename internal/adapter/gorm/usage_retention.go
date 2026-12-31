package gorm

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"gorm.io/gorm"
)

// PurgeUsageRecords implements port.UsageStore. Like PurgeUsageTraces, it
// leaves the records of a frozen scope to the lifecycle purge and deletes in
// batches of their own.
//
// It goes through the organizations one by one so that idx_usage_org_created
// bounds each batch: no index leads on created_at alone, and a pass with
// nothing due would otherwise read the whole table. Every record belongs to
// one: the proxy records no request without an organization, and DeleteOrg
// removes its records.
func (s *Store) PurgeUsageRecords(ctx context.Context, before time.Time) (int64, error) {
	var orgIDs []string
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Model(&Organization{}).Pluck("id", &orgIDs).Error)
	})
	if err != nil {
		return 0, err
	}
	var purged int64
	for _, orgID := range orgIDs {
		for {
			if err := ctx.Err(); err != nil {
				return purged, err
			}
			var removed int64
			err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
				batch := db.Model(&UsageRecord{}).Select("id").
					Where("org_id = ? AND created_at < ?", orgID, startBound(db, before)).
					Where(notFrozen("usage_records", "usage_records")).
					Limit(purgeBatchSize)
				result := db.Where("id IN (?)", batch).Delete(&UsageRecord{})
				removed = result.RowsAffected
				return errors.WithStack(result.Error)
			})
			if err != nil {
				return purged, err
			}
			purged += removed
			if removed < purgeBatchSize {
				break
			}
		}
	}
	return purged, nil
}

// errUsageHistoryPurged refuses to rebuild sums from records that no longer
// hold everything they counted.
var errUsageHistoryPurged = errors.New("the usage records were purged: rebuilding the sums from them would lose the purged history")

// assertUsageHistoryComplete fails when an organization has fewer usage
// records than usage_daily counted requests: the retention removed some, and
// the rebuilds, which empty their table first, would lose their usage. A
// migration recomputing a sum from the records must call it too.
func assertUsageHistoryComplete(tx *gorm.DB) error {
	var orgIDs []string
	err := tx.Raw(`
		SELECT d.org_id
		  FROM (SELECT org_id, SUM(requests) AS requests FROM ` + usageDailyTable + ` GROUP BY org_id) d
		  LEFT JOIN (SELECT org_id, COUNT(*) AS records FROM usage_records GROUP BY org_id) r ON r.org_id = d.org_id
		 WHERE d.requests > COALESCE(r.records, 0)
		 LIMIT 1`).Scan(&orgIDs).Error
	if err != nil {
		return errors.WithStack(err)
	}
	if len(orgIDs) > 0 {
		return errors.WithStack(errUsageHistoryPurged)
	}
	return nil
}
