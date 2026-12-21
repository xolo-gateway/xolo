package setup

import (
	"context"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/adapter/cache"
	"github.com/xolo-gateway/xolo/internal/config"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// tenantSettingsCacheSize bounds the cached tenants: one entry each.
const tenantSettingsCacheSize = 1024

var getTenantSettingsStoreFromConfig = createFromConfigOnce(func(ctx context.Context, conf *config.Config) (port.TenantSettingsStore, error) {
	store, err := getGormStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	// The settings are read on the hot path of the proxy, like the models
	// they govern: they follow the cache settings of the provider store.
	if !conf.Storage.Database.Cache.Providers.Enabled {
		return store, nil
	}
	cached := cache.NewTenantSettingsStore(store, tenantSettingsCacheSize, conf.Storage.Database.Cache.Providers.TTL)
	coherence, err := getCacheCoherenceFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	cached.ShareInvalidations(coherence)
	return cached, nil
})
