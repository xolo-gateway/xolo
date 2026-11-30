package org

import (
	"context"
	"log/slog"
	"time"

	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/org/component"
)

// providerStatsPeriod is the period of the figures of the providers page.
const providerStatsPeriod = 30 * 24 * time.Hour

// SetProviderHealth gives the handler the service judging the health of the
// providers, which the providers page shows.
func (h *Handler) SetProviderHealth(health *service.ProviderHealthService) {
	h.providerHealth = health
}

// providerStats returns, for each provider of the organization, its health
// and its figures over the last 30 days: cost in the organization's currency,
// p95 provider latency and error rate. A figure that cannot be read is left
// out rather than failing the page.
func (h *Handler) providerStats(ctx context.Context, org model.Organization) (map[model.ProviderID]component.ProviderStats, string) {
	stats := map[model.ProviderID]component.ProviderStats{}
	at := func(id model.ProviderID) component.ProviderStats { return stats[id] }

	orgID := org.ID()
	currency := org.Currency()
	if currency == "" {
		currency = model.DefaultCurrency
	}
	since := time.Now().Add(-providerStatsPeriod)
	filter := port.UsageFilter{OrgID: &orgID, Since: &since}

	for _, row := range h.aggregateCostRows(ctx, filter, port.UsageDimensionProvider)[port.UsageDimensionProvider] {
		id := model.ProviderID(row.Key)
		cost := row.Cost
		if row.Currency != currency {
			converted, err := h.exchangeRateService.Convert(ctx, row.Cost, row.Currency, currency)
			if err != nil {
				slog.WarnContext(ctx, "currency conversion failed, using raw amount",
					slog.String("from", row.Currency), slog.String("to", currency), slogx.Error(err))
			} else {
				cost = converted
			}
		}
		s := at(id)
		s.Cost += cost
		s.HasCost = true
		stats[id] = s
	}

	perf, err := h.usageStore.QueryPerformance(ctx, filter, port.PerformanceByProvider)
	if err != nil {
		slog.WarnContext(ctx, "could not read the performance of the providers", slogx.Error(err))
	}
	for _, row := range perf {
		if row.Key == "" {
			// The refusals of the pipelines reached no provider.
			continue
		}
		id := model.ProviderID(row.Key)
		s := at(id)
		if p95, ok := row.Latency.Quantile(0.95); ok {
			s.P95 = &p95
		}
		if rate, ok := row.ErrorRate(); ok {
			s.ErrorRate = &rate
		}
		stats[id] = s
	}

	if h.providerHealth != nil {
		health, err := h.providerHealth.OrgHealth(ctx, orgID)
		if err != nil {
			slog.WarnContext(ctx, "could not judge the health of the providers", slogx.Error(err))
		}
		for id, ph := range health {
			s := at(id)
			s.Health, s.Calls, s.Failures, s.HasHealth = ph.State, ph.Calls, ph.Failures, true
			stats[id] = s
		}
	}
	return stats, currency
}
