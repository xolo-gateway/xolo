package service

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// ResponseCounter counts the statuses the proxy API answers, per tenant and
// hour (#274), the refusals before the proxy included. It counts in memory —
// the request path never waits on the database — and adds the counts to the
// store every flush interval, and once more when it stops.
type ResponseCounter struct {
	store     port.ResponseCountStore
	retention time.Duration
	now       func() time.Time

	mu     sync.Mutex
	counts map[responseKey]int64
}

type responseKey struct {
	tenant model.TenantID
	hour   time.Time
	status int
}

// ResponseCountRetention is how long the hourly counts are kept.
const ResponseCountRetention = 30 * 24 * time.Hour

// NewResponseCounter returns a counter adding its counts to store.
func NewResponseCounter(store port.ResponseCountStore) *ResponseCounter {
	return &ResponseCounter{store: store, retention: ResponseCountRetention, now: time.Now, counts: map[responseKey]int64{}}
}

// Record counts one response of a tenant.
func (c *ResponseCounter) Record(tenant model.TenantID, status int) {
	if tenant == "" {
		return
	}
	key := responseKey{tenant: tenant, hour: c.now().UTC().Truncate(time.Hour), status: status}
	c.mu.Lock()
	c.counts[key]++
	c.mu.Unlock()
}

// Flush adds the counts recorded since the last flush to the store. Counts
// the store refused are kept for the next flush.
func (c *ResponseCounter) Flush(ctx context.Context) error {
	c.mu.Lock()
	pending := c.counts
	c.counts = map[responseKey]int64{}
	c.mu.Unlock()
	if len(pending) == 0 {
		return nil
	}
	counts := make([]model.ResponseCount, 0, len(pending))
	for k, n := range pending {
		counts = append(counts, model.ResponseCount{TenantID: k.tenant, Hour: k.hour, Status: k.status, Count: n})
	}
	if err := c.store.AddResponseCounts(ctx, counts); err != nil {
		c.mu.Lock()
		for k, n := range pending {
			c.counts[k] += n
		}
		c.mu.Unlock()
		return err
	}
	return nil
}

// Run flushes every interval and purges the hours past the retention every
// hour, until ctx ends; it then flushes a last time.
func (c *ResponseCounter) Run(ctx context.Context, interval time.Duration) {
	flush := time.NewTicker(interval)
	defer flush.Stop()
	purge := time.NewTicker(time.Hour)
	defer purge.Stop()
	for {
		select {
		case <-ctx.Done():
			final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			if err := c.Flush(final); err != nil {
				slog.WarnContext(final, "could not save the last response counts", slog.Any("error", err))
			}
			cancel()
			return
		case <-flush.C:
			if err := c.Flush(ctx); err != nil {
				slog.WarnContext(ctx, "could not save the response counts, kept for the next flush", slog.Any("error", err))
			}
		case <-purge.C:
			if err := c.store.PurgeResponseCounts(ctx, c.now().Add(-c.retention)); err != nil {
				slog.WarnContext(ctx, "could not purge the old response counts", slog.Any("error", err))
			}
		}
	}
}
