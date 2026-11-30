package service

import (
	"context"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

type healthUsage struct {
	port.UsageStore
	rows  []port.Performance
	since time.Time
	reads int
}

func (u *healthUsage) QueryPerformance(_ context.Context, filter port.UsageFilter, by port.PerformanceDimension) ([]port.Performance, error) {
	u.reads++
	u.since = *filter.Since
	return u.rows, nil
}

type healthProviders struct {
	port.ProviderStore
	providers []model.Provider
}

func (p healthProviders) ListProviders(context.Context, model.OrgID) ([]model.Provider, error) {
	return p.providers, nil
}

func TestProviderHealthService(t *testing.T) {
	org := model.OrgID("org-1")
	up := model.NewProvider(org, "up", "openai", "", "", "EUR")
	flaky := model.NewProvider(org, "flaky", "openai", "", "", "EUR")
	quiet := model.NewProvider(org, "quiet", "openai", "", "", "EUR")
	off := model.NewProvider(org, "off", "openai", "", "", "EUR")
	off.SetActive(false)
	usage := &healthUsage{rows: []port.Performance{
		{Key: string(up.ID()), Requests: 99, ProviderFailures: 1},
		{Key: string(flaky.ID()), Requests: 8, ProviderFailures: 2},
		{Key: string(off.ID()), Requests: 0, ProviderFailures: 50},
		// Refusals reached no provider: they sit under the empty key.
		{Key: "", Refusals: 30},
	}}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	svc := NewProviderHealthService(usage, healthProviders{providers: []model.Provider{up, flaky, quiet, off}}, model.DefaultProviderHealthThresholds())
	svc.now = func() time.Time { return now }

	health, err := svc.OrgHealth(context.Background(), org)
	if err != nil {
		t.Fatal(err)
	}
	if !usage.since.Equal(now.Add(-15 * time.Minute)) {
		t.Errorf("read since %s, want the health window", usage.since)
	}
	for p, want := range map[model.ProviderID]model.ProviderHealthState{
		up.ID(): model.ProviderHealthOperational, flaky.ID(): model.ProviderHealthDegraded, quiet.ID(): model.ProviderHealthUnknown,
	} {
		if got := health[p].State; got != want {
			t.Errorf("%s = %q, want %q", p, got, want)
		}
	}
	if _, ok := health[off.ID()]; ok {
		t.Error("an inactive provider is judged")
	}
	if state, _ := svc.OrgState(context.Background(), org); state != model.ProviderHealthDegraded {
		t.Errorf("organization state = %q, want the worst of its providers", state)
	}
	if usage.reads != 1 {
		t.Errorf("reads = %d, want the health kept between two calls", usage.reads)
	}
	health[up.ID()] = ProviderHealth{State: model.ProviderHealthDown}
	if again, _ := svc.OrgHealth(context.Background(), org); again[up.ID()].State != model.ProviderHealthOperational {
		t.Error("a caller changing the map it got changed the cache")
	}
	now = now.Add(time.Minute)
	if _, err := svc.OrgHealth(context.Background(), "org-2"); err != nil {
		t.Fatal(err)
	}
	if _, kept := svc.cache[org]; kept {
		t.Error("an expired entry is kept once another organization is read")
	}
	if _, err := svc.OrgHealth(context.Background(), org); err != nil || usage.reads != 3 {
		t.Errorf("reads = %d, want the health read again once it expired", usage.reads)
	}
}
