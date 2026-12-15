package cache

import (
	"context"
	"log/slog"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// QuotaStore caches the sum of the team envelopes of an organization, read
// on every request charged to no team once the organization reserves them
// (issue #299). Team budgets change rarely, and are written from the web UI,
// the provisioning API and deletions alike: rather than tracking each of those
// writers, the sum is simply held for ttl, the lag already accepted for the
// budget totals between replicas.
//
// Every other method is delegated untouched.
type QuotaStore struct {
	port.QuotaStore

	cache port.Cache
	ttl   time.Duration
}

// NewQuotaStore wraps backend, caching the team envelope sums for ttl.
func NewQuotaStore(backend port.QuotaStore, cache port.Cache, ttl time.Duration) *QuotaStore {
	return &QuotaStore{QuotaStore: backend, cache: cache, ttl: ttl}
}

// noBudget stands for a period no team has a budget for: a sum is never
// negative.
const noBudget = -1

var envelopePeriods = [3]string{"daily", "monthly", "yearly"}

func envelopeCacheKey(orgID model.OrgID, period string) string {
	return "quota:envelopes:" + string(orgID) + ":" + period
}

// SumTeamBudgets implements port.QuotaStore.
func (s *QuotaStore) SumTeamBudgets(ctx context.Context, orgID model.OrgID) (model.Budgets, error) {
	var cached [3]*int64
	hit := true
	for i, period := range envelopePeriods {
		v, ok, err := s.cache.GetInt64(ctx, envelopeCacheKey(orgID, period))
		if err != nil || !ok {
			hit = false
			break
		}
		if v != noBudget {
			cached[i] = &v
		}
	}
	if hit {
		return model.Budgets{Daily: cached[0], Monthly: cached[1], Yearly: cached[2]}, nil
	}

	budgets, err := s.QuotaStore.SumTeamBudgets(ctx, orgID)
	if err != nil {
		return budgets, err
	}
	for i, v := range []*int64{budgets.Daily, budgets.Monthly, budgets.Yearly} {
		value := int64(noBudget)
		if v != nil {
			value = *v
		}
		if err := s.cache.SetInt64(ctx, envelopeCacheKey(orgID, envelopePeriods[i]), value, s.ttl); err != nil {
			slog.WarnContext(ctx, "could not cache team envelopes", slog.Any("error", err))
		}
	}
	return budgets, nil
}

var _ port.QuotaStore = (*QuotaStore)(nil)
