package gorm

import (
	"context"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"gorm.io/gorm"
)

// ListThroughputChecks implements port.ThroughputCheckStore.
func (s *Store) ListThroughputChecks(ctx context.Context, orgID model.OrgID) ([]model.LLMModelID, error) {
	var ids []string
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Model(&LLMModel{}).
			Where("org_id = ? AND throughput_check <> 0", string(orgID)).
			Order("id ASC").Pluck("id", &ids).Error)
	})
	if err != nil {
		return nil, err
	}
	checks := make([]model.LLMModelID, 0, len(ids))
	for _, id := range ids {
		checks = append(checks, model.LLMModelID(id))
	}
	return checks, nil
}

// ClearThroughputCheck implements port.ThroughputCheckStore. Like the catalog
// origin, the mark is no part of the model's configuration, nor of its
// projection: it is written alone.
func (s *Store) ClearThroughputCheck(ctx context.Context, id model.LLMModelID) error {
	return s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Model(&LLMModel{}).
			Where("id = ? AND throughput_check <> 0", string(id)).
			Update("throughput_check", 0).Error)
	})
}

var _ port.ThroughputCheckStore = &Store{}
