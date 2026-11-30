package admin

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// performanceStub answers QueryPerformance, failing the read of the health
// window (a period under an hour) or the one of the 24 h period on demand.
type performanceStub struct {
	port.UsageStore
	failRecent, failPeriod bool
}

func (s *performanceStub) QueryPerformance(_ context.Context, filter port.UsageFilter, _ port.PerformanceDimension) ([]port.Performance, error) {
	recent := time.Since(*filter.Since) < time.Hour
	if (recent && s.failRecent) || (!recent && s.failPeriod) {
		return nil, errors.New("unavailable")
	}
	var latency model.LatencyHistogram
	latency.Observe(time.Second)
	return []port.Performance{{Key: "p1", Requests: 10, Latency: latency}}, nil
}

type providersStub struct{}

func (providersStub) ListProvidersOfOrgs(context.Context, []model.OrgID) ([]model.Provider, error) {
	p := model.NewProvider("org-1", "p", "openai", "https://api.example.test", "", "EUR")
	p.SetID("p1")
	return []model.Provider{p}, nil
}

type responsesStub struct{ port.ResponseCountStore }

func (responsesStub) QueryResponseCounts(context.Context, model.TenantID, time.Time) (map[int]int64, error) {
	return map[int]int64{200: 1}, nil
}

type incidentsStub struct{ port.AlertIncidentStore }

func (incidentsStub) ListIncidents(context.Context, port.IncidentFilter) ([]model.AlertIncident, error) {
	return nil, nil
}

// A failed read leaves its part unread without hiding the others.
func TestPlatformHealthReadFailures(t *testing.T) {
	for name, c := range map[string]struct {
		stub                                 performanceStub
		endpointsRead, totalRead, healthRead bool
	}{
		"all read":            {performanceStub{}, true, true, true},
		"health window fails": {performanceStub{failRecent: true}, true, true, false},
		"24 h period fails":   {performanceStub{failPeriod: true}, false, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			stub := c.stub
			h := &Handler{usageStore: &stub}
			h.SetHealth(HealthSources{
				Providers: providersStub{}, Responses: responsesStub{}, Incidents: incidentsStub{},
				Thresholds: model.DefaultProviderHealthThresholds(),
			})
			health := h.platformHealth(context.Background(), []model.OrgID{"org-1"}, "t1")
			if health.EndpointsRead != c.endpointsRead || health.TotalRead != c.totalRead || health.HealthRead != c.healthRead {
				t.Errorf("read: endpoints %v, total %v, health %v", health.EndpointsRead, health.TotalRead, health.HealthRead)
			}
			if !health.StatusesRead || !health.IncidentsRead {
				t.Error("a failed performance read hid the statuses or the incidents")
			}
			if len(health.Endpoints) != 1 {
				t.Fatalf("endpoints = %v", health.Endpoints)
			}
			if !c.healthRead && health.Endpoints[0].State != model.ProviderHealthUnknown {
				t.Errorf("state = %q, want unknown when the health window is unread", health.Endpoints[0].State)
			}
		})
	}
}
