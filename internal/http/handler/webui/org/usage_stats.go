package org

import (
	"context"
	"log/slog"
	"time"

	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/org/component"
)

// applicationStatsPeriod is the period of the figures of the applications
// page (#269). The middlewares page reads its pipelines over
// common.PipelineStatsPeriod, as the model pages do.
const applicationStatsPeriod = 30 * 24 * time.Hour

// applicationStats returns the requests and the cost of each application of
// the organization over the last 30 days, the cost in the organization's
// currency, subscription-covered requests at their pay-as-you-go value. It
// returns nil to a viewer who does not read the organization's usage: the
// figures are its usage.
func (h *Handler) applicationStats(ctx context.Context, org model.Organization) *component.ApplicationStats {
	if !common.HasPermission(ctx, org.ID(), rbac.PermUsageRead) {
		return nil
	}
	orgID := org.ID()
	since := time.Now().Add(-applicationStatsPeriod)
	rows, err := h.usageStore.AggregateCostByDimension(ctx, port.UsageFilter{OrgID: &orgID, Since: &since}, port.UsageDimensionApplication)
	stats := &component.ApplicationStats{
		Currency: org.Currency(),
		ByApp:    map[model.ApplicationID]component.ApplicationUsage{},
	}
	if stats.Currency == "" {
		stats.Currency = model.DefaultCurrency
	}
	if err != nil {
		slog.WarnContext(ctx, "could not aggregate the usage of the applications", slogx.Error(err))
		return stats
	}
	stats.Read = true
	for _, row := range rows {
		if row.Key == "" {
			// The requests of the members.
			continue
		}
		cost := row.Cost
		if row.Currency != stats.Currency {
			converted, err := h.exchangeRateService.Convert(ctx, row.Cost, row.Currency, stats.Currency)
			if err != nil {
				slog.WarnContext(ctx, "currency conversion failed, using raw amount",
					slog.String("from", row.Currency), slog.String("to", stats.Currency), slogx.Error(err))
			} else {
				cost = converted
			}
		}
		id := model.ApplicationID(row.Key)
		usage := stats.ByApp[id]
		usage.Requests += row.Requests
		usage.Cost += cost
		stats.ByApp[id] = usage
	}
	return stats
}

// middlewareStats returns what each middleware of the organization did over
// the last 30 days: the requests that ran it and the refusals it raised.
//
// Unlike the applications' figures, they are not reserved to the readers of
// the organization's usage: they count the work of a pipeline, as the virtual
// models page does (#268), with no cost and no caller behind them — whoever
// manages the middleware needs them to tell whether it runs at all.
func (h *Handler) middlewareStats(ctx context.Context, org model.Organization, mws []model.Middleware) map[model.MiddlewareID]common.PipelineStats {
	stats := make(map[model.MiddlewareID]common.PipelineStats, len(mws))
	rows, err := h.usageStore.QueryPipelineUsage(ctx, port.PipelineUsageFilter{
		OrgID: org.ID(),
		Kind:  model.PipelineGraphMiddleware,
		Since: time.Now().Add(-common.PipelineStatsPeriod),
	})
	if err != nil {
		slog.WarnContext(ctx, "could not read the usage of the middlewares", slogx.Error(err))
		return stats
	}
	for _, mw := range mws {
		stats[mw.ID()] = common.PipelineStatsOf(rows, model.PipelineGraphRef{Kind: model.PipelineGraphMiddleware, ID: string(mw.ID())})
	}
	return stats
}
