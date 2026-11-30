package org

import (
	"context"
	"log/slog"
	"sort"
	"time"

	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/org/component"
)

// usagePerformance returns the performance of the requests the usage page
// shows (#267): its figures over the period, their trend and their breakdown
// by model and by provider. A figure that cannot be read is left out rather
// than failing the page.
func (h *Handler) usagePerformance(ctx context.Context, org model.Organization, filter port.UsageFilter, since time.Time, rangeParam string) component.UsagePerformance {
	var perf component.UsagePerformance
	read := func(by port.PerformanceDimension) ([]port.Performance, bool) {
		rows, err := h.usageStore.QueryPerformance(ctx, filter, by)
		if err != nil {
			slog.WarnContext(ctx, "could not read the performance of the usage", slog.String("by", string(by)), slogx.Error(err))
			return nil, false
		}
		return rows, true
	}

	totals, ok := read(port.PerformanceTotal)
	perf.TotalRead = ok
	for _, row := range totals {
		perf.Total.Add(row)
	}
	perDay, seriesRead := read(port.PerformanceByDay)
	byModel, byModelRead := read(port.PerformanceByModel)
	byProvider, byProviderRead := read(port.PerformanceByProvider)
	perf.SeriesRead, perf.ByModelRead, perf.ByProviderRead = seriesRead, byModelRead, byProviderRead
	perf.Series = common.BuildPerformanceSeries(ctx, perDay, since, time.Now(), rangeParam)

	// A name that cannot be read leaves its row under its id.
	modelNames := map[string]string{}
	if models, err := h.providerStore.ListLLMModels(ctx, org.ID()); err != nil {
		slog.WarnContext(ctx, "could not name the models of the performance breakdown", slogx.Error(err))
	} else {
		for _, m := range models {
			modelNames[string(m.ID())] = m.ProxyName()
		}
	}
	providerNames := map[string]string{}
	if providers, err := h.providerStore.ListProviders(ctx, org.ID()); err != nil {
		slog.WarnContext(ctx, "could not name the providers of the performance breakdown", slogx.Error(err))
	} else {
		for _, p := range providers {
			providerNames[string(p.ID())] = p.Name()
		}
	}
	perf.ByModel = performanceRows(byModel, modelNames)
	perf.ByProvider = performanceRows(byProvider, providerNames)
	return perf
}

// performanceRows names the rows of a breakdown and orders them by calls,
// the busiest first. The refusals, which reached no model nor provider, are
// left out: the KPI band counts them.
func performanceRows(rows []port.Performance, names map[string]string) []component.PerformanceRow {
	out := make([]component.PerformanceRow, 0, len(rows))
	for _, row := range rows {
		if row.Key == "" || row.Requests+row.ProviderFailures == 0 {
			continue
		}
		name, ok := names[row.Key]
		if !ok {
			// A model or provider deleted since.
			name = row.Key
		}
		out = append(out, component.PerformanceRow{Name: name, Performance: row})
	}
	sort.SliceStable(out, func(i, j int) bool {
		ci, cj := out[i].Requests+out[i].ProviderFailures, out[j].Requests+out[j].ProviderFailures
		if ci != cj {
			return ci > cj
		}
		return out[i].Name < out[j].Name
	})
	return out
}
