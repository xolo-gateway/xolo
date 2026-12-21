package cache

import (
	"context"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

type countingTenantSettings struct {
	settings map[model.TenantID]model.TenantSettings
	reads    int
}

func (s *countingTenantSettings) GetTenantSettings(_ context.Context, id model.TenantID) (model.TenantSettings, error) {
	s.reads++
	return s.settings[id], nil
}

func (s *countingTenantSettings) SaveTenantSettings(_ context.Context, id model.TenantID, settings model.TenantSettings) error {
	s.settings[id] = settings
	return nil
}

// The settings are read once, then from the cache, until a save drops them.
func TestTenantSettingsStore_CachesUntilSaved(t *testing.T) {
	backend := &countingTenantSettings{settings: map[model.TenantID]model.TenantSettings{}}
	store := NewTenantSettingsStore(backend, 10, time.Hour)
	ctx := t.Context()

	for range 3 {
		settings, err := store.GetTenantSettings(ctx, "t1")
		if err != nil || settings.VirtualModelsOnly {
			t.Fatalf("settings = %+v, %v; want the defaults", settings, err)
		}
	}
	if backend.reads != 1 {
		t.Fatalf("backend reads = %d, want 1", backend.reads)
	}

	if err := store.SaveTenantSettings(ctx, "t1", model.TenantSettings{VirtualModelsOnly: true}); err != nil {
		t.Fatal(err)
	}
	settings, err := store.GetTenantSettings(ctx, "t1")
	if err != nil || !settings.VirtualModelsOnly {
		t.Fatalf("settings = %+v, %v; want the saved ones", settings, err)
	}
	if backend.reads != 2 {
		t.Fatalf("backend reads = %d, want 2: the save drops the entry", backend.reads)
	}
}
