package cache

import (
	"context"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

type envelopeBackend struct {
	port.QuotaStore
	sums  map[model.OrgID]model.Budgets
	reads int
}

func (b *envelopeBackend) SumTeamBudgets(_ context.Context, orgID model.OrgID) (model.Budgets, error) {
	b.reads++
	return b.sums[orgID], nil
}

// The team envelope sum is read once per organization and per TTL, a period
// without budget staying unlimited once cached.
func TestQuotaStoreCachesTeamEnvelopes(t *testing.T) {
	ctx := context.Background()
	monthly := int64(800)
	backend := &envelopeBackend{sums: map[model.OrgID]model.Budgets{"org-a": {Monthly: &monthly}}}
	store := NewQuotaStore(backend, NewMemoryCache(16), time.Hour)

	for range 3 {
		got, err := store.SumTeamBudgets(ctx, "org-a")
		if err != nil {
			t.Fatal(err)
		}
		if got.Daily != nil || got.Yearly != nil || got.Monthly == nil || *got.Monthly != 800 {
			t.Fatalf("sum = %+v, want a monthly 800 only", got)
		}
	}
	if backend.reads != 1 {
		t.Errorf("backend read %d times, want once", backend.reads)
	}

	if got, _ := store.SumTeamBudgets(ctx, "org-b"); got != (model.Budgets{}) {
		t.Errorf("an organization without team budget: %+v", got)
	}
	if backend.reads != 2 {
		t.Errorf("each organization has its own entry: %d reads", backend.reads)
	}

	expiring := NewQuotaStore(backend, NewMemoryCache(16), time.Nanosecond)
	_, _ = expiring.SumTeamBudgets(ctx, "org-a")
	time.Sleep(time.Millisecond)
	_, _ = expiring.SumTeamBudgets(ctx, "org-a")
	if backend.reads != 4 {
		t.Errorf("an expired sum is read again: %d reads", backend.reads)
	}
}
