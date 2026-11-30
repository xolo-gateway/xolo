package admin

import (
	"context"
	"log/slog"
	"net/url"
	"sort"
	"time"

	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/admin/component"
)

// healthWindow is the period of the figures of the proxy health page.
const healthWindow = 24 * time.Hour

// ProviderLister lists the providers of several organizations in one read.
type ProviderLister interface {
	ListProvidersOfOrgs(ctx context.Context, orgIDs []model.OrgID) ([]model.Provider, error)
}

// HealthSources are what the proxy health page reads (#274).
type HealthSources struct {
	Providers  ProviderLister
	Incidents  port.AlertIncidentStore
	Responses  port.ResponseCountStore
	Thresholds model.ProviderHealthThresholds
}

// SetHealth gives the console what the proxy health page reads.
func (h *Handler) SetHealth(sources HealthSources) {
	h.health = &sources
}

// platformHealth returns the health of the tenant's proxy: aggregates only,
// no organization nor provider is named (#274). Every read covers all the
// tenant's organizations at once, whatever their number. A part that cannot
// be read is left out.
func (h *Handler) platformHealth(ctx context.Context, orgIDs []model.OrgID, tenantID model.TenantID) component.PlatformHealth {
	health := component.PlatformHealth{Window: healthWindow, HealthWindow: model.DefaultProviderHealthThresholds().Window}
	if h.health == nil {
		return health
	}
	now := time.Now()
	since := now.Add(-healthWindow)
	thresholds := h.health.Thresholds
	health.HealthWindow = thresholds.Window

	// The endpoints: the providers grouped by type and host.
	providers, err := h.health.Providers.ListProvidersOfOrgs(ctx, orgIDs)
	if err != nil {
		slog.WarnContext(ctx, "could not list the providers of the tenant", slogx.Error(err))
	} else {
		health.EndpointsRead = true
	}
	endpointOf := map[string]string{}
	endpoints := map[string]*component.Endpoint{}
	orgsOf := map[string]map[model.OrgID]bool{}
	for _, p := range providers {
		if !p.Active() {
			continue
		}
		key := p.Type() + " " + endpointHost(p.BaseURL())
		endpointOf[string(p.ID())] = key
		e, ok := endpoints[key]
		if !ok {
			e = &component.Endpoint{Type: p.Type(), Host: endpointHost(p.BaseURL())}
			endpoints[key] = e
			orgsOf[key] = map[model.OrgID]bool{}
		}
		e.Providers++
		orgsOf[key][p.OrgID()] = true
	}
	read := func(from time.Time) ([]port.Performance, bool) {
		rows, err := h.usageStore.QueryPerformance(ctx, port.UsageFilter{OrgIDs: orgIDs, Since: &from}, port.PerformanceByProvider)
		if err != nil {
			slog.WarnContext(ctx, "could not read the performance of the tenant", slogx.Error(err))
			return nil, false
		}
		return rows, true
	}
	// The period's calls: the endpoints' figures and the tenant's latency,
	// whether or not a provider is still active.
	period, ok := read(since)
	health.EndpointsRead = health.EndpointsRead && ok
	health.TotalRead = ok
	for _, row := range period {
		if row.Key == "" {
			// The pipeline refusals reached no provider.
			continue
		}
		if e, ok := endpoints[endpointOf[row.Key]]; ok {
			e.Period.Add(row)
		}
		health.Total.Add(row)
	}
	// The health window's calls judge each endpoint; unread, every endpoint
	// stays unknown.
	health.HealthRead = true
	if len(endpoints) > 0 {
		recent, ok := read(now.Add(-thresholds.Window))
		health.HealthRead = ok
		for _, row := range recent {
			if e, ok := endpoints[endpointOf[row.Key]]; ok {
				e.RecentCalls += row.Requests + row.ProviderFailures
				e.RecentFailures += row.ProviderFailures
			}
		}
	}
	for key, e := range endpoints {
		e.Orgs = len(orgsOf[key])
		e.State = thresholds.StateOf(e.RecentCalls, e.RecentFailures)
		health.Endpoints = append(health.Endpoints, *e)
	}
	sort.SliceStable(health.Endpoints, func(i, j int) bool {
		a, b := health.Endpoints[i], health.Endpoints[j]
		if ra, rb := stateRank(a.State), stateRank(b.State); ra != rb {
			return ra > rb
		}
		if ca, cb := a.Period.Requests+a.Period.ProviderFailures, b.Period.Requests+b.Period.ProviderFailures; ca != cb {
			return ca > cb
		}
		return a.Type+a.Host < b.Type+b.Host
	})

	// The statuses the proxy API answered, the refusals before the proxy
	// included.
	if counts, err := h.health.Responses.QueryResponseCounts(ctx, tenantID, since); err != nil {
		slog.WarnContext(ctx, "could not read the response counts", slogx.Error(err))
	} else {
		health.StatusesRead = true
		for status, n := range counts {
			health.Statuses = append(health.Statuses, component.StatusCount{Status: status, Count: n})
			health.Responses += n
		}
		sort.Slice(health.Statuses, func(i, j int) bool { return health.Statuses[i].Status < health.Statuses[j].Status })
	}

	// The open incidents, counted.
	firing := model.IncidentStatusFiring
	if incidents, err := h.health.Incidents.ListIncidents(ctx, port.IncidentFilter{OrgIDs: orgIDs, Status: &firing}); err != nil {
		slog.WarnContext(ctx, "could not list the open incidents", slogx.Error(err))
	} else {
		health.IncidentsRead = true
		orgs := map[model.OrgID]bool{}
		for _, incident := range incidents {
			health.OpenIncidents++
			orgs[incident.OrgID()] = true
			if started := incident.StartedAt(); health.OldestIncident.IsZero() || started.Before(health.OldestIncident) {
				health.OldestIncident = started
			}
		}
		health.IncidentOrgs = len(orgs)
	}
	return health
}

// endpointHost is the host a provider calls, empty for the default endpoint
// of its type.
func endpointHost(baseURL string) string {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Host
}

func stateRank(state model.ProviderHealthState) int {
	switch state {
	case model.ProviderHealthDown:
		return 3
	case model.ProviderHealthDegraded:
		return 2
	case model.ProviderHealthOperational:
		return 1
	default:
		return 0
	}
}
