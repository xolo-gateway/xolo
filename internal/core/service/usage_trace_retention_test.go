package service

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/xolo-gateway/xolo/internal/core/port"
)

// retentionStore records the limit each purge was given; the traces' fails.
type retentionStore struct {
	port.UsageStore
	limits map[string][]time.Time
}

func (s *retentionStore) purge(what string, before time.Time, err error) (int64, error) {
	s.limits[what] = append(s.limits[what], before)
	return 0, err
}

func (s *retentionStore) PurgeUsageTraces(_ context.Context, before time.Time) (int64, error) {
	return s.purge("traces", before, errors.New("boom"))
}

func (s *retentionStore) PurgeRequestFailures(_ context.Context, before time.Time) (int64, error) {
	return s.purge("failures", before, nil)
}

func (s *retentionStore) PurgeUsageRecords(_ context.Context, before time.Time) (int64, error) {
	return s.purge("records", before, nil)
}

// Every tick runs every purge of a retention, whatever the others return,
// until the context is done.
func TestUsageRetentionsRunAtEveryTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		ctx, cancel := context.WithCancel(t.Context())
		traces, records := &retentionStore{limits: map[string][]time.Time{}}, &retentionStore{limits: map[string][]time.Time{}}
		go RunUsageTraceRetention(ctx, traces, 24*time.Hour, time.Hour)
		go RunUsageRetention(ctx, records, 720*time.Hour, time.Hour)
		time.Sleep(time.Hour + time.Minute)
		cancel()
		synctest.Wait()

		day := []time.Time{start.Add(-24 * time.Hour), start.Add(-23 * time.Hour)}
		require.Equal(t, map[string][]time.Time{"traces": day, "failures": day}, traces.limits)
		require.Equal(t, map[string][]time.Time{"records": {start.Add(-720 * time.Hour), start.Add(-719 * time.Hour)}}, records.limits)
	})
}
