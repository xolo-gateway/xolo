package service

import (
	"context"
	"maps"
	"sync"
	"time"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// providerHealthTTL is how long the health of an organization's providers is
// kept before it is read again: the topbar shows it on every page.
const providerHealthTTL = 30 * time.Second

// ProviderHealth is how a provider has been doing over the health window.
type ProviderHealth struct {
	State model.ProviderHealthState
	// Calls counts the calls made to the provider over the window, Failures
	// those it failed.
	Calls    int64
	Failures int64
}

// ProviderHealthService judges the health of the providers of an
// organization from the calls the gateway made to them (#266).
type ProviderHealthService struct {
	usage      port.UsageStore
	providers  port.ProviderStore
	thresholds model.ProviderHealthThresholds
	now        func() time.Time

	mu    sync.Mutex
	cache map[model.OrgID]providerHealthEntry
}

type providerHealthEntry struct {
	at     time.Time
	health map[model.ProviderID]ProviderHealth
}

// NewProviderHealthService returns a service judging with thresholds.
func NewProviderHealthService(usage port.UsageStore, providers port.ProviderStore, thresholds model.ProviderHealthThresholds) *ProviderHealthService {
	return &ProviderHealthService{
		usage: usage, providers: providers, thresholds: thresholds, now: time.Now,
		cache: map[model.OrgID]providerHealthEntry{},
	}
}

// Thresholds returns the thresholds the service judges with.
func (s *ProviderHealthService) Thresholds() model.ProviderHealthThresholds { return s.thresholds }

// OrgHealth returns the health of every active provider of the organization.
// A provider without enough recent calls is unknown. The result is kept a
// few seconds; the map returned is a copy, the caller's to change.
func (s *ProviderHealthService) OrgHealth(ctx context.Context, orgID model.OrgID) (map[model.ProviderID]ProviderHealth, error) {
	now := s.now()
	s.mu.Lock()
	if entry, ok := s.cache[orgID]; ok && now.Sub(entry.at) < providerHealthTTL {
		s.mu.Unlock()
		return maps.Clone(entry.health), nil
	}
	s.mu.Unlock()

	providers, err := s.providers.ListProviders(ctx, orgID)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	since := now.Add(-s.thresholds.Window)
	rows, err := s.usage.QueryPerformance(ctx, port.UsageFilter{OrgID: &orgID, Since: &since}, port.PerformanceByProvider)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	byProvider := make(map[model.ProviderID]port.Performance, len(rows))
	for _, row := range rows {
		byProvider[model.ProviderID(row.Key)] = row
	}

	health := make(map[model.ProviderID]ProviderHealth, len(providers))
	for _, p := range providers {
		if !p.Active() {
			continue
		}
		perf := byProvider[p.ID()]
		calls := perf.Requests + perf.ProviderFailures
		health[p.ID()] = ProviderHealth{
			State:    s.thresholds.StateOf(calls, perf.ProviderFailures),
			Calls:    calls,
			Failures: perf.ProviderFailures,
		}
	}

	s.mu.Lock()
	// The entries of the organizations nobody looked at since they expired
	// go: the cache holds the organizations seen over the last TTL only.
	for id, entry := range s.cache {
		if now.Sub(entry.at) >= providerHealthTTL {
			delete(s.cache, id)
		}
	}
	s.cache[orgID] = providerHealthEntry{at: now, health: health}
	s.mu.Unlock()
	return maps.Clone(health), nil
}

// OrgState returns the worst health of the organization's active providers,
// unknown when none can be judged.
func (s *ProviderHealthService) OrgState(ctx context.Context, orgID model.OrgID) (model.ProviderHealthState, error) {
	health, err := s.OrgHealth(ctx, orgID)
	if err != nil {
		return model.ProviderHealthUnknown, err
	}
	states := make([]model.ProviderHealthState, 0, len(health))
	for _, h := range health {
		states = append(states, h.State)
	}
	return model.WorstProviderHealth(states...), nil
}
