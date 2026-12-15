package setup

import (
	"context"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/adapter/cache"
	"github.com/xolo-gateway/xolo/internal/config"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

var getQuotaStoreFromConfig = createFromConfigOnce(func(ctx context.Context, conf *config.Config) (port.QuotaStore, error) {
	store, err := getGormStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	var quotaStore port.QuotaStore = store

	// The sum of the team envelopes is read on every request charged to no
	// team: it is held as long as the budget totals.
	quotaCache := conf.Storage.Database.Cache.Quota
	if quotaCache.Enabled && quotaCache.TTL > 0 {
		quotaStore = cache.NewQuotaStore(quotaStore, cache.NewMemoryCache(quotaCache.Size), quotaCache.TTL)
	}

	return quotaStore, nil
})
