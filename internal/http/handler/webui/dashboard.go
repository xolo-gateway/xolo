package webui

import (
	"context"
	"encoding/csv"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/a-h/templ"
	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/adapter/cache"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	"github.com/xolo-gateway/xolo/internal/estimator"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	webcommon "github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	orgcomponent "github.com/xolo-gateway/xolo/internal/http/handler/webui/org/component"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/profile/component"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

const dashboardPageSize = 20

func (h *Handler) getDashboardPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := httpCtx.User(ctx)
	memberships := httpCtx.Memberships(ctx)
	baseURL := httpCtx.BaseURL(ctx)

	// No memberships → redirect to /no-org
	if len(memberships) == 0 {
		http.Redirect(w, r, landingWithoutOrg(user, baseURL), http.StatusTemporaryRedirect)
		return
	}

	// Pagination
	page := 1
	if p := r.URL.Query().Get("page"); p != "" {
		if n, err := strconv.Atoi(p); err == nil && n > 0 {
			page = n
		}
	}
	offset := (page - 1) * dashboardPageSize

	// Time range
	rangeParam := r.URL.Query().Get("range")
	period, since := webcommon.UsageRange(rangeParam, time.Now())

	// CSV export
	if r.URL.Query().Get("format") == "csv" {
		h.serveUserUsageCSV(w, r, user.ID(), since)
		return
	}

	now := time.Now()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	yearStart := time.Date(now.Year(), 1, 1, 0, 0, 0, 0, now.Location())

	// Build per-org quota usage
	userID := user.ID()
	orgUsages := make([]component.OrgUsage, 0, len(memberships))
	for _, m := range memberships {
		quota, _, err := h.quotaService.ResolveEffectiveQuota(ctx, userID, m.OrgID())
		if err != nil {
			slog.ErrorContext(ctx, "could not resolve quota", slogx.Error(err), slog.String("orgID", string(m.OrgID())))
		}

		currency := model.DefaultCurrency
		if quota != nil {
			currency = quota.Currency
		}

		daily, err := h.sumCostConverted(ctx, userID, m.OrgID(), currency, todayStart)
		if err != nil {
			slog.ErrorContext(ctx, "could not sum daily cost", slogx.Error(err))
		}
		monthly, err := h.sumCostConverted(ctx, userID, m.OrgID(), currency, monthStart)
		if err != nil {
			slog.ErrorContext(ctx, "could not sum monthly cost", slogx.Error(err))
		}
		yearly, err := h.sumCostConverted(ctx, userID, m.OrgID(), currency, yearStart)
		if err != nil {
			slog.ErrorContext(ctx, "could not sum yearly cost", slogx.Error(err))
		}

		orgUsages = append(orgUsages, component.OrgUsage{
			Membership:  m,
			Quota:       quota,
			DailyCost:   daily,
			MonthlyCost: monthly,
			YearlyCost:  yearly,
			Currency:    currency,
		})
	}

	// Aggregate usage for the selected period (no currency filter: counts all records)
	agg, err := h.usageStore.AggregateUsage(ctx, port.UsageFilter{
		UserID: &userID,
		Since:  &since,
	})
	if err != nil {
		slog.ErrorContext(ctx, "could not aggregate usage", slogx.Error(err))
		agg = &port.UsageAggregate{}
	}

	// Compute total cost with per-currency conversion so mixed-currency records
	// (e.g. USD stored when EUR conversion failed) are properly included.
	if agg != nil && len(orgUsages) > 0 {
		// Use the first org's currency as the display currency for the total.
		displayCurrency := orgUsages[0].Currency
		var totalConverted int64
		for _, ou := range orgUsages {
			orgCur := ou.Currency
			converted, convErr := h.sumCostConverted(ctx, userID, ou.Membership.OrgID(), orgCur, since)
			if convErr != nil {
				slog.ErrorContext(ctx, "could not compute converted total", slogx.Error(convErr))
				continue
			}
			// If orgs have different currencies convert to display currency.
			if orgCur != displayCurrency {
				converted, convErr = h.exchangeRateService.Convert(ctx, converted, orgCur, displayCurrency)
				if convErr != nil {
					slog.WarnContext(ctx, "could not convert org total to display currency", slogx.Error(convErr))
				}
			}
			totalConverted += converted
		}
		agg.TotalCost = totalConverted
		agg.Currency = displayCurrency
	}

	// Paginated requests: the usage records and, between them, the requests
	// the providers failed.
	entries, err := h.usageStore.QueryRequestLog(ctx, port.UsageFilter{
		UserID: &userID,
		Since:  &since,
		Limit:  intPtr(dashboardPageSize + 1),
		Offset: intPtr(offset),
	})
	if err != nil {
		slog.ErrorContext(ctx, "could not query usage records", slogx.Error(err))
		entries = nil
	}

	hasNext := len(entries) > dashboardPageSize
	if hasNext {
		entries = entries[:dashboardPageSize]
	}
	var records []model.UsageRecord
	for _, e := range entries {
		if e.Record != nil {
			records = append(records, e.Record)
		}
	}

	// Build org name map for the table
	orgs := make(map[model.OrgID]model.Organization)
	for _, m := range memberships {
		if m.Org() != nil {
			orgs[m.OrgID()] = m.Org()
		}
	}

	// Cache key for energy totals. It names the range, not its start: since moves
	// with the clock, and a key built from it never hit the cache.
	energyCacheKey := fmt.Sprintf("dashboard:%s:%s", userID, period)

	// Filter matching the whole selected period, used by every chart aggregation.
	chartFilter := port.UsageFilter{
		UserID: &userID,
		Since:  &since,
	}

	// Build the model/provider caches for the *paginated* records only (bounded by the
	// page size, served by the provider store cache). Used for the per-row energy column.
	pageModelCache := make(map[model.LLMModelID]model.LLMModel)
	pageProviderCache := make(map[model.ProviderID]model.Provider)
	for _, rec := range records {
		mid := rec.ModelID()
		if mid == "" {
			continue
		}
		if _, ok := pageModelCache[mid]; ok {
			continue
		}
		m, err := h.providerStore.GetLLMModelByID(ctx, mid)
		if err != nil {
			continue
		}
		pageModelCache[mid] = m
		pid := m.ProviderID()
		if _, ok := pageProviderCache[pid]; !ok {
			if p, err := h.providerStore.GetProviderByID(ctx, pid); err == nil {
				pageProviderCache[pid] = p
			}
		}
	}

	// Cost charts are aggregated in SQL (GROUP BY) instead of loading every record of the
	// period into memory. Records may span several orgs, so each sub-total is converted
	// from its stored currency to *its own org's* currency, matching the previous per-record
	// behavior.
	//
	// The sub-totals include the requests covered by a subscription, at their equivalent
	// PAYG value: a user served entirely by a plan would otherwise face empty charts over
	// a list of requests. The daily chart stacks the two apart; the breakdowns add them up.
	convertPerOrg := func(rows []port.DimensionCost) map[string]int64 {
		out := make(map[string]int64, len(rows))
		for _, row := range rows {
			cost := row.Cost
			target := model.DefaultCurrency
			if org, ok := orgs[row.OrgID]; ok && org.Currency() != "" {
				target = org.Currency()
			}
			if row.Currency != target {
				if converted, convErr := h.exchangeRateService.Convert(ctx, row.Cost, row.Currency, target); convErr == nil {
					cost = converted
				}
			}
			out[row.Key] += cost
		}
		return out
	}

	costRows := h.aggregateCostRows(ctx, chartFilter, port.UsageDimensionModel, port.UsageDimensionDay, port.UsageDimensionProvider)
	perModel := convertPerOrg(costRows[port.UsageDimensionModel])

	paygDayRows, coveredDayRows := port.SplitPlanCovered(costRows[port.UsageDimensionDay])
	perDay := convertPerOrg(paygDayRows)
	coveredPerDay := convertPerOrg(coveredDayRows)

	providerRows := costRows[port.UsageDimensionProvider]
	perProvider := make(map[model.ProviderID]int64)
	for key, cost := range convertPerOrg(providerRows) {
		perProvider[model.ProviderID(key)] += cost
	}
	coveredProviders := make(map[model.ProviderID]bool)
	for _, row := range providerRows {
		if row.PlanCovered {
			coveredProviders[model.ProviderID(row.Key)] = true
		}
	}

	// Build provider name map for chart labels
	providerNames := make(map[model.ProviderID]string)
	for pid := range perProvider {
		if p, err := h.providerStore.GetProviderByID(ctx, pid); err == nil {
			providerNames[pid] = p.Name()
		} else {
			providerNames[pid] = string(pid)
		}
	}

	// Energy is non-linear per request: it is estimated from the requests grouped by
	// model and token counts, and cached for a few minutes.
	var totalEnergyWh, totalCO2GramsMid float64
	if cached, ok := cache.EnergyEstimateCache.Get(energyCacheKey); ok {
		totalEnergyWh = cached.TotalEnergyWh
		totalCO2GramsMid = cached.TotalCO2GramsMid
	} else {
		var computed bool
		totalEnergyWh, totalCO2GramsMid, computed = h.computeEnergyTotals(ctx, chartFilter)
		if computed {
			cache.EnergyEstimateCache.Add(energyCacheKey, cache.EnergyTotals{
				TotalEnergyWh:    totalEnergyWh,
				TotalCO2GramsMid: totalCO2GramsMid,
			})
		}
	}

	// Build display records with cost converted to org currency where needed
	displayRecords := make([]component.DisplayUsageRecord, 0, len(entries))
	for _, e := range entries {
		if e.Failure != nil {
			displayRecords = append(displayRecords, component.DisplayUsageRecord{Failure: e.Failure, DisplayModelName: e.Failure.ProxyModelName})
			continue
		}
		rec := e.Record
		displayModelName := rec.ProxyModelName()
		if rec.ResolvedModelName() != "" && rec.ResolvedModelName() != rec.ProxyModelName() {
			displayModelName = rec.ProxyModelName() + " → " + rec.ResolvedModelName()
		}
		dr := component.DisplayUsageRecord{
			Record:           rec,
			DisplayModelName: displayModelName,
			DisplayCost:      rec.Cost(),
			DisplayCurrency:  rec.Currency(),
		}
		if org, ok := orgs[rec.OrgID()]; ok {
			orgCurrency := org.Currency()
			if orgCurrency == "" {
				orgCurrency = model.DefaultCurrency
			}
			if orgCurrency != rec.Currency() {
				converted, convErr := h.exchangeRateService.Convert(ctx, rec.Cost(), rec.Currency(), orgCurrency)
				if convErr == nil {
					dr.DisplayCost = converted
					dr.DisplayCurrency = orgCurrency
					dr.Converted = true
				}
			}
		}
		// Energy estimation
		if m, ok := pageModelCache[rec.ModelID()]; ok && m.ActiveParams() > 0 {
			tier := estimator.TierHyperscaler
			if p, ok := pageProviderCache[m.ProviderID()]; ok {
				tier = estimator.CloudTier(p.CloudTier())
			}
			est := estimator.NewCloudEstimator(tier).EstimateFromParams(
				float64(m.ActiveParams()),
				estimator.InferenceRequest{
					InputTokens:  int(rec.PromptTokens()),
					OutputTokens: int(rec.CompletionTokens()),
				},
				m.TokensPerSecLow(),
				m.TokensPerSecHigh(),
			)
			dr.EnergyWh = est.Mid.TotalWh
			dr.EnergyLowWh = est.Low.TotalWh
			dr.EnergyHighWh = est.High.TotalWh
			dr.CO2GramsMid = est.Mid.Equivalences.CO2Grams
			dr.CO2GramsMin = est.Mid.Equivalences.CO2GramsMin
			dr.CO2GramsMax = est.Mid.Equivalences.CO2GramsMax
		}
		displayRecords = append(displayRecords, dr)
	}

	// Build subscription provider consumption for all the user's orgs, scoped to the
	// viewer's personal fair-share (usage and budgets divided by the org member count).
	var subscriptionProviders []orgcomponent.SubscriptionProviderUsage
	subscriptionUsage := service.NewPersonalSubscriptionUsage(h.providerStore, h.orgStore, h.usageStore, h.subscriptionMonitor, h.fairShare)
	for _, m := range memberships {
		for _, pu := range subscriptionUsage.Usage(ctx, m.OrgID(), user.ID()) {
			subscriptionProviders = append(subscriptionProviders, orgcomponent.SubscriptionProviderUsage{
				Provider: pu.Provider, Plan: pu.Plan, Constraints: pu.Constraints, PerUser: true,
			})
		}
	}

	costPerDay := common.StackedCostSeries(ctx, []map[string]int64{perDay, coveredPerDay}, since, time.Now(), rangeParam)

	vmodel := component.DashboardPageVModel{
		AppLayoutVModel: common.AppLayoutVModel{
			User:         user,
			SelectedItem: "usage",
			Breadcrumbs: []common.BreadcrumbItem{
				{Label: i18n.T(ctx, "nav.context.personal"), Href: common.LocalURL(ctx, "/usage")},
				{Label: i18n.T(ctx, "nav.group.usage"), Href: ""},
			},
			Context: common.ContextPersonal,
		},
		OrgUsages:             orgUsages,
		SubscriptionProviders: subscriptionProviders,
		Aggregate:             agg,
		Records:               displayRecords,
		Orgs:                  orgs,
		Range:                 rangeParam,
		Page:                  page,
		PageSize:              dashboardPageSize,
		HasNext:               hasNext,
		ChartPerDay:           costPerDay[0],
		ChartCoveredPerDay:    costPerDay[1],
		ChartSharesPerModel:   common.ChartShares(common.TopNChartDataPoints(ctx, dashChartByValue(perModel), 5)),
		ChartPerProvider:      dashChartByProvider(perProvider, providerNames),
		PlanCoveredProviders:  common.PlanCoveredLabels(coveredProviders, providerNames),
		TotalEnergyWh:         totalEnergyWh,
		TotalCO2GramsMid:      totalCO2GramsMid,
	}

	templ.Handler(component.DashboardPage(vmodel)).ServeHTTP(w, r)
}

func intPtr(n int) *int { return &n }

// aggregateCostRows fetches the cost sub-totals for each dimension in a single
// pass. On error it logs and returns nil: every chart of the page is then
// empty, but the rest of the page still renders.
func (h *Handler) aggregateCostRows(ctx context.Context, filter port.UsageFilter, dims ...port.UsageDimension) map[port.UsageDimension][]port.DimensionCost {
	rows, err := h.usageStore.AggregateCostByDimensions(ctx, filter, dims...)
	if err != nil {
		slog.WarnContext(ctx, "could not aggregate usage cost", slog.Any("dimensions", dims), slogx.Error(err))
		return nil
	}
	return rows
}

// computeEnergyTotals estimates the energy and CO₂ of the usage matching the
// filter. On error it logs and reports false: the page shows zero and the
// caller does not cache it.
func (h *Handler) computeEnergyTotals(ctx context.Context, filter port.UsageFilter) (totalEnergyWh, totalCO2GramsMid float64, ok bool) {
	totalEnergyWh, totalCO2GramsMid, err := service.EstimateUsageEnergy(ctx, h.usageStore, h.providerStore, filter)
	if err != nil {
		slog.WarnContext(ctx, "could not estimate usage energy", slogx.Error(err))
		return 0, 0, false
	}
	return totalEnergyWh, totalCO2GramsMid, true
}

func dashChartByValue(m map[string]int64) []component.ProfileChartDataPoint {
	pts := make([]component.ProfileChartDataPoint, 0, len(m))
	for label, cost := range m {
		pts = append(pts, component.ProfileChartDataPoint{Label: label, Value: float64(cost) / 1_000_000})
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].Value > pts[j].Value })
	return pts
}

func dashChartByProvider(m map[model.ProviderID]int64, names map[model.ProviderID]string) []component.ProfileChartDataPoint {
	pts := make([]component.ProfileChartDataPoint, 0, len(m))
	for pid, cost := range m {
		label := names[pid]
		if label == "" {
			label = string(pid)
		}
		pts = append(pts, component.ProfileChartDataPoint{Label: label, Value: float64(cost) / 1_000_000})
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].Value > pts[j].Value })
	return pts
}

// sumCostConverted returns the total cost for a user+org since the given time,
// converting each currency's sub-total to targetCurrency using the exchange
// rate service. Falls back to the raw amount when conversion is unavailable.
func (h *Handler) sumCostConverted(ctx context.Context, userID model.UserID, orgID model.OrgID, targetCurrency string, since time.Time) (int64, error) {
	byCurrency, err := h.usageStore.SumCostSinceByCurrency(ctx, []model.UserID{userID}, orgID, since)
	if err != nil {
		return 0, err
	}
	var total int64
	for cur, amount := range byCurrency {
		converted, convErr := h.exchangeRateService.Convert(ctx, amount, cur, targetCurrency)
		if convErr != nil {
			slog.WarnContext(ctx, "could not convert currency for display, using raw amount",
				slog.String("from", cur), slog.String("to", targetCurrency), slogx.Error(convErr))
			total += amount
		} else {
			total += converted
		}
	}
	return total, nil
}

func (h *Handler) serveUserUsageCSV(w http.ResponseWriter, r *http.Request, userID model.UserID, since time.Time) {
	ctx := r.Context()

	records, err := h.usageStore.QueryUsage(ctx, port.UsageFilter{
		UserID: &userID,
		Since:  &since,
	})
	if err != nil {
		slog.ErrorContext(ctx, "could not query usage records for CSV", slogx.Error(err))
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	memberships := httpCtx.Memberships(ctx)
	orgs := make(map[model.OrgID]model.Organization)
	for _, m := range memberships {
		if m.Org() != nil {
			orgs[m.OrgID()] = m.Org()
		}
	}

	modelCache := make(map[model.LLMModelID]model.LLMModel)
	providerCache := make(map[model.ProviderID]model.Provider)
	for _, rec := range records {
		mid := rec.ModelID()
		if mid == "" {
			continue
		}
		if _, ok := modelCache[mid]; ok {
			continue
		}
		m, err := h.providerStore.GetLLMModelByID(ctx, mid)
		if err != nil {
			continue
		}
		modelCache[mid] = m
		pid := m.ProviderID()
		if _, ok := providerCache[pid]; !ok {
			p, err := h.providerStore.GetProviderByID(ctx, pid)
			if err == nil {
				providerCache[pid] = p
			}
		}
	}

	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"usage-%s.csv\"", time.Now().Format("2006-01-02")))

	writer := csv.NewWriter(w)
	defer func() {
		writer.Flush()
		if err := writer.Error(); err != nil {
			slog.ErrorContext(ctx, "could not write usage CSV", slogx.Error(err))
		}
	}()

	if err := writer.Write([]string{
		i18n.T(ctx, "dashboard.csv.organization"),
		i18n.T(ctx, "dashboard.csv.model"),
		i18n.T(ctx, "dashboard.csv.prompt_tokens"),
		i18n.T(ctx, "dashboard.csv.completion_tokens"),
		i18n.T(ctx, "dashboard.csv.cost"),
		i18n.T(ctx, "dashboard.csv.currency"),
		i18n.T(ctx, "dashboard.csv.energy"),
		i18n.T(ctx, "dashboard.csv.co2"),
		i18n.T(ctx, "dashboard.csv.date"),
	}); err != nil {
		slog.ErrorContext(ctx, "could not write usage CSV header", slogx.Error(err))
		return
	}

	for _, rec := range records {
		orgName := string(rec.OrgID())
		if org, ok := orgs[rec.OrgID()]; ok {
			orgName = org.Name()
		}

		modelName := rec.ProxyModelName()
		if rec.ResolvedModelName() != "" && rec.ResolvedModelName() != rec.ProxyModelName() {
			modelName = rec.ProxyModelName() + " → " + rec.ResolvedModelName()
		}

		var energyWh, co2Grams float64
		if m, ok := modelCache[rec.ModelID()]; ok && m.ActiveParams() > 0 {
			tier := estimator.TierHyperscaler
			if p, ok := providerCache[m.ProviderID()]; ok {
				tier = estimator.CloudTier(p.CloudTier())
			}
			est := estimator.NewCloudEstimator(tier).EstimateFromParams(
				float64(m.ActiveParams()),
				estimator.InferenceRequest{
					InputTokens:  int(rec.PromptTokens()),
					OutputTokens: int(rec.CompletionTokens()),
				},
				m.TokensPerSecLow(),
				m.TokensPerSecHigh(),
			)
			energyWh = est.Mid.TotalWh
			co2Grams = est.Mid.Equivalences.CO2Grams
		}

		cost := float64(rec.Cost()) / 1_000_000

		if err := writer.Write([]string{
			orgName,
			modelName,
			strconv.Itoa(rec.PromptTokens()),
			strconv.Itoa(rec.CompletionTokens()),
			fmt.Sprintf("%.6f", cost),
			rec.Currency(),
			fmt.Sprintf("%.6f", energyWh),
			fmt.Sprintf("%.6f", co2Grams),
			rec.CreatedAt().Local().Format(time.RFC3339),
		}); err != nil {
			slog.ErrorContext(ctx, "could not write usage CSV row", slogx.Error(err))
			return
		}
	}
}
