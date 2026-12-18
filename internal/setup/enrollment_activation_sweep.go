package setup

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/config"
	"github.com/xolo-gateway/xolo/internal/core/service"
)

const enrollmentActivationSweepInterval = 10 * time.Minute

// startEnrollmentActivationSweepFromConfig starts the cleanup of the pending
// enrollment activations until ctx is done, even when rules can not apply:
// rows may remain from before.
var startEnrollmentActivationSweepFromConfig = createFromConfigOnce(func(ctx context.Context, conf *config.Config) (struct{}, error) {
	store, err := getGormStoreFromConfig(ctx, conf)
	if err != nil {
		return struct{}{}, errors.WithStack(err)
	}
	go service.RunEnrollmentActivationSweep(ctx, store, enrollmentActivationSweepInterval)
	return struct{}{}, nil
})
