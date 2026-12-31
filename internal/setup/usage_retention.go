package setup

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/config"
	"github.com/xolo-gateway/xolo/internal/core/service"
)

const usageRetentionInterval = time.Hour

// startUsageRetentionFromConfig starts the retention of the usage records
// until ctx is done, unless they are kept forever.
var startUsageRetentionFromConfig = createFromConfigOnce(func(ctx context.Context, conf *config.Config) (struct{}, error) {
	retention := conf.Usage.Retention
	if retention == 0 {
		return struct{}{}, nil
	}
	store, err := getUsageStoreFromConfig(ctx, conf)
	if err != nil {
		return struct{}{}, errors.WithStack(err)
	}
	go service.RunUsageRetention(ctx, store, retention, usageRetentionInterval)
	return struct{}{}, nil
})
