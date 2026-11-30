package component

import (
	"context"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	commonComp "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

type ProxyHealthPageVModel struct {
	AppLayoutVModel commonComp.AppLayoutVModel
	Health          PlatformHealth
}

// PlatformHealth is the health of a tenant's proxy over Window (#274):
// aggregates only, no organization nor provider named. Each part says whether
// it could be read.
type PlatformHealth struct {
	Window time.Duration
	// HealthWindow is the period the health of an endpoint is judged on;
	// HealthRead reports whether its calls could be read; unread, every
	// endpoint is unknown.
	HealthWindow time.Duration
	HealthRead   bool

	EndpointsRead bool
	Endpoints     []Endpoint
	// Total is the performance of every provider call over Window, read
	// when TotalRead.
	Total     port.Performance
	TotalRead bool

	StatusesRead bool
	Statuses     []StatusCount
	Responses    int64

	IncidentsRead  bool
	OpenIncidents  int
	IncidentOrgs   int
	OldestIncident time.Time
}

// Endpoint is an upstream endpoint: the active providers of one type calling
// one host, across the tenant's organizations.
type Endpoint struct {
	Type string
	// Host is empty for the default endpoint of the type.
	Host      string
	Providers int
	Orgs      int
	// State is judged on the calls of the health window.
	State          model.ProviderHealthState
	RecentCalls    int64
	RecentFailures int64
	// Period is the performance over the page's window.
	Period port.Performance
}

// StatusCount is how many responses the proxy API answered with a status.
type StatusCount struct {
	Status int
	Count  int64
}

// ErrorResponses counts the responses of status 400 and above.
func (h PlatformHealth) ErrorResponses() int64 {
	var n int64
	for _, s := range h.Statuses {
		if s.Status >= 400 {
			n += s.Count
		}
	}
	return n
}

// statusLabels name the statuses the gateway answers.
var statusLabels = map[int]string{
	200: "admin.health.status.200",
	400: "admin.health.status.400",
	401: "admin.health.status.401",
	402: "admin.health.status.402",
	403: "admin.health.status.403",
	404: "admin.health.status.404",
	413: "admin.health.status.413",
	429: "admin.health.status.429",
	499: "admin.health.status.499",
	500: "admin.health.status.500",
	502: "admin.health.status.502",
	503: "admin.health.status.503",
	504: "admin.health.status.504",
}

// statusLabel names a status: what refused the request, for the statuses the
// gateway answers.
func statusLabel(ctx context.Context, status int) string {
	if key, ok := statusLabels[status]; ok {
		return i18n.T(ctx, key)
	}
	return i18n.T(ctx, "admin.health.status.other")
}

// statusTone colors a status by its class.
func statusTone(status int) commonComp.Tone {
	switch {
	case status >= 500:
		return commonComp.ToneNegative
	case status >= 400:
		return commonComp.ToneWarning
	default:
		return commonComp.TonePositive
	}
}

func shareOf(n, total int64) float64 {
	if total == 0 {
		return 0
	}
	return float64(n) / float64(total)
}

func healthTone(state model.ProviderHealthState) commonComp.Tone {
	switch state {
	case model.ProviderHealthOperational:
		return commonComp.TonePositive
	case model.ProviderHealthDegraded:
		return commonComp.ToneWarning
	case model.ProviderHealthDown:
		return commonComp.ToneNegative
	default:
		return commonComp.ToneNeutral
	}
}

func healthLabel(ctx context.Context, state model.ProviderHealthState) string {
	switch state {
	case model.ProviderHealthOperational:
		return i18n.T(ctx, "org.models.providers.health.operational")
	case model.ProviderHealthDegraded:
		return i18n.T(ctx, "org.models.providers.health.degraded")
	case model.ProviderHealthDown:
		return i18n.T(ctx, "org.models.providers.health.down")
	default:
		return i18n.T(ctx, "org.models.providers.health.unknown")
	}
}

func percent(ctx context.Context, share float64) string {
	return i18n.T(ctx, "admin.health.percent", commonComp.FormatDecimal(ctx, share*100, 1))
}
