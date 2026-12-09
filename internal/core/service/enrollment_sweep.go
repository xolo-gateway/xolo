package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// RunEnrollmentActivationSweep forgets, at every interval until ctx is done,
// the accounts no rule may activate any more: a sign-in whose rule failed
// leaves one behind when the person never comes back. Failures are logged and
// retried at the next tick. Every replica may run it.
func RunEnrollmentActivationSweep(ctx context.Context, store port.EnrollmentStore, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		purged, err := store.PurgeEnrollmentActivationsPending(ctx, time.Now().Add(-enrollmentActivationWindow))
		switch {
		case err != nil && ctx.Err() == nil:
			slog.ErrorContext(ctx, "enrollment activation sweep failed", slog.Any("error", errors.WithStack(err)))
		case purged > 0:
			slog.InfoContext(ctx, "pending enrollment activations purged", slog.Int64("count", purged))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
