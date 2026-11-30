package gorm

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const responseHourlyTable = "response_hourly"

// responseHourLayout keys an hour, in UTC.
const responseHourLayout = "2006-01-02T15"

// ResponseHourly counts the statuses the proxy API answered for a tenant
// over an hour (#274).
type ResponseHourly struct {
	TenantID string `gorm:"primaryKey"`
	Hour     string `gorm:"primaryKey;index"`
	Status   int    `gorm:"primaryKey;autoIncrement:false"`
	// Responses is the count: COUNT is a keyword of SQL.
	Responses int64 `gorm:"not null;default:0"`
}

func (ResponseHourly) TableName() string { return responseHourlyTable }

// AddResponseCounts implements port.ResponseCountStore. Each count is one
// additive upsert, so the replicas add up; the tenants being deleted are
// skipped, their scope frozen.
func (s *Store) AddResponseCounts(ctx context.Context, counts []model.ResponseCount) error {
	if len(counts) == 0 {
		return nil
	}
	return s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		tenants := map[string]bool{}
		for _, c := range counts {
			tenants[string(c.TenantID)] = true
		}
		ids := make([]string, 0, len(tenants))
		for id := range tenants {
			ids = append(ids, id)
		}
		var frozen []string
		if err := db.Model(&ResourceDeletion{}).
			Where("family = ? AND NOT purging AND resource_id IN ?", string(model.FamilyTenant), ids).
			Pluck("resource_id", &frozen).Error; err != nil {
			return errors.WithStack(err)
		}
		skip := map[string]bool{}
		for _, id := range frozen {
			skip[id] = true
		}
		for _, c := range counts {
			if skip[string(c.TenantID)] || c.Count == 0 {
				continue
			}
			row := &ResponseHourly{TenantID: string(c.TenantID), Hour: c.Hour.UTC().Format(responseHourLayout), Status: c.Status, Responses: c.Count}
			err := db.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "tenant_id"}, {Name: "hour"}, {Name: "status"}},
				DoUpdates: clause.Assignments(map[string]any{"responses": gorm.Expr(responseHourlyTable+".responses + ?", c.Count)}),
			}).Create(row).Error
			if err != nil {
				return errors.WithStack(err)
			}
		}
		return nil
	})
}

// QueryResponseCounts implements port.ResponseCountStore.
func (s *Store) QueryResponseCounts(ctx context.Context, tenantID model.TenantID, since time.Time) (map[int]int64, error) {
	var rows []struct {
		Status int
		Count  int64
	}
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		rows = nil
		return errors.WithStack(db.Model(&ResponseHourly{}).
			Select("status, COALESCE(SUM(responses), 0) as count").
			Where("tenant_id = ? AND hour >= ?", string(tenantID), since.UTC().Format(responseHourLayout)).
			Group("status").Scan(&rows).Error)
	})
	if err != nil {
		return nil, err
	}
	counts := make(map[int]int64, len(rows))
	for _, r := range rows {
		counts[r.Status] = r.Count
	}
	return counts, nil
}

// PurgeResponseCounts implements port.ResponseCountStore.
func (s *Store) PurgeResponseCounts(ctx context.Context, before time.Time) error {
	return s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		// A frozen tenant's rows are its deletion's to purge: the guards
		// would refuse the whole statement.
		return errors.WithStack(db.Where("hour < ?", before.UTC().Format(responseHourLayout)).
			Where(notFrozen(responseHourlyTable, responseHourlyTable)).
			Delete(&ResponseHourly{}).Error)
	})
}

var _ port.ResponseCountStore = &Store{}
