package cache

import (
	"context"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// TenantSettingsStore is an LRU cache in front of a port.TenantSettingsStore.
// The settings are read on every model listing and every direct call to a
// model, and written once in a while from the platform console.
type TenantSettingsStore struct {
	backend port.TenantSettingsStore
	cache   *MultiIndexCache[*cacheableTenantSettings]
}

type cacheableTenantSettings struct {
	tenantID model.TenantID
	settings model.TenantSettings
}

// CacheKeys implements [Cacheable].
func (s *cacheableTenantSettings) CacheKeys() []string {
	return []string{string(s.tenantID)}
}

func NewTenantSettingsStore(backend port.TenantSettingsStore, size int, ttl time.Duration) *TenantSettingsStore {
	return &TenantSettingsStore{
		backend: backend,
		cache:   NewMultiIndexCache[*cacheableTenantSettings](size, ttl),
	}
}

// ShareInvalidations makes every change of the settings reach the other
// instances sharing the database, through coherence.
func (s *TenantSettingsStore) ShareInvalidations(coherence *Coherence) {
	share(coherence, "tenant_settings", s.cache)
}

// GetTenantSettings implements [port.TenantSettingsStore].
func (s *TenantSettingsStore) GetTenantSettings(ctx context.Context, tenantID model.TenantID) (model.TenantSettings, error) {
	// Captured before the read: an invalidation landing while it runs keeps
	// its result out of the cache.
	generation := s.cache.Generation()
	if cached, exists := s.cache.Get(string(tenantID)); exists {
		return cached.settings, nil
	}
	settings, err := s.backend.GetTenantSettings(ctx, tenantID)
	if err != nil {
		return model.TenantSettings{}, err
	}
	s.cache.AddIfGeneration(&cacheableTenantSettings{tenantID: tenantID, settings: settings}, generation)
	return settings, nil
}

// SaveTenantSettings implements [port.TenantSettingsStore].
func (s *TenantSettingsStore) SaveTenantSettings(ctx context.Context, tenantID model.TenantID, settings model.TenantSettings) error {
	defer s.cache.Remove(string(tenantID))
	return s.backend.SaveTenantSettings(ctx, tenantID, settings)
}

var _ port.TenantSettingsStore = &TenantSettingsStore{}
