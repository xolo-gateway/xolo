package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// RunUsageTraceRetention purges the request traces and the request failures
// older than retention at every interval, until ctx is done.
func RunUsageTraceRetention(ctx context.Context, store port.UsageStore, retention, interval time.Duration) {
	runRetention(ctx, retention, interval,
		retentionPurge{"usage traces", store.PurgeUsageTraces},
		retentionPurge{"request failures", store.PurgeRequestFailures})
}

// RunUsageRetention purges the usage records older than retention at every
// interval, until ctx is done.
func RunUsageRetention(ctx context.Context, store port.UsageStore, retention, interval time.Duration) {
	runRetention(ctx, retention, interval, retentionPurge{"usage records", store.PurgeUsageRecords})
}

type retentionPurge struct {
	what string
	run  func(ctx context.Context, before time.Time) (int64, error)
}

// runRetention runs the purges at every interval, until ctx is done. Failures
// are logged and retried at the next tick: retention never stops the server.
// Every instance sharing the database may run it; each pass deletes what is
// due, so concurrent passes only find less to delete.
func runRetention(ctx context.Context, retention, interval time.Duration, purges ...retentionPurge) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		before := time.Now().Add(-retention)
		for _, purge := range purges {
			purged, err := purge.run(ctx, before)
			if err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, purge.what+" retention failed", slog.Any("error", errors.WithStack(err)))
			}
			if purged > 0 {
				slog.InfoContext(ctx, purge.what+" purged", slog.Int64("count", purged), slog.Duration("retention", retention))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
