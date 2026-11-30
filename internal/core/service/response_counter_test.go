package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

type responseStoreStub struct {
	added []model.ResponseCount
	fail  bool
}

func (s *responseStoreStub) AddResponseCounts(_ context.Context, counts []model.ResponseCount) error {
	if s.fail {
		return errors.New("unavailable")
	}
	s.added = append(s.added, counts...)
	return nil
}

func (s *responseStoreStub) QueryResponseCounts(context.Context, model.TenantID, time.Time) (map[int]int64, error) {
	return nil, nil
}

func (s *responseStoreStub) PurgeResponseCounts(context.Context, time.Time) error { return nil }

func TestResponseCounter(t *testing.T) {
	store := &responseStoreStub{fail: true}
	counter := NewResponseCounter(store)
	at := time.Date(2026, 11, 30, 14, 25, 0, 0, time.UTC)
	counter.now = func() time.Time { return at }

	counter.Record("t1", 200)
	counter.Record("t1", 200)
	counter.Record("t1", 401)
	counter.Record("t2", 200)
	counter.Record("", 500) // no tenant: not counted

	if err := counter.Flush(context.Background()); err == nil {
		t.Fatal("a refused flush reports no error")
	}
	// The counts the store refused are kept for the next flush.
	store.fail = false
	counter.Record("t1", 200)
	if err := counter.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := map[model.TenantID]map[int]int64{}
	for _, c := range store.added {
		if !c.Hour.Equal(at.Truncate(time.Hour)) {
			t.Errorf("hour = %v, want the start of the hour", c.Hour)
		}
		if got[c.TenantID] == nil {
			got[c.TenantID] = map[int]int64{}
		}
		got[c.TenantID][c.Status] += c.Count
	}
	if got["t1"][200] != 3 || got["t1"][401] != 1 || got["t2"][200] != 1 || len(got) != 2 {
		t.Errorf("counts = %v", got)
	}
	// Nothing left to flush.
	store.added = nil
	if err := counter.Flush(context.Background()); err != nil || len(store.added) != 0 {
		t.Errorf("a second flush added %v", store.added)
	}
}
