package webui

import (
	"context"
	"encoding/csv"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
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
	for _, m := range memberships {
		subscriptionProviders = append(subscriptionProviders, h.buildDashboardSubscriptionUsage(ctx, m.OrgID(), user.ID())...)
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
	defer writer.Flush()

	writer.Write([]string{
		i18n.T(ctx, "dashboard.csv.organization"),
		i18n.T(ctx, "dashboard.csv.model"),
		i18n.T(ctx, "dashboard.csv.prompt_tokens"),
		i18n.T(ctx, "dashboard.csv.completion_tokens"),
		i18n.T(ctx, "dashboard.csv.cost"),
		i18n.T(ctx, "dashboard.csv.currency"),
		i18n.T(ctx, "dashboard.csv.energy"),
		i18n.T(ctx, "dashboard.csv.co2"),
		i18n.T(ctx, "dashboard.csv.date"),
	})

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

		writer.Write([]string{
			orgName,
			modelName,
			strconv.Itoa(rec.PromptTokens()),
			strconv.Itoa(rec.CompletionTokens()),
			fmt.Sprintf("%.6f", cost),
			rec.Currency(),
			fmt.Sprintf("%.6f", energyWh),
			fmt.Sprintf("%.6f", co2Grams),
			rec.CreatedAt().Local().Format(time.RFC3339),
		})
	}
}

// buildDashboardSubscriptionUsage builds subscription plan consumption for one org,
// scoped to a single user's personal share, and usage figures reflect only this
// user. Rolling-window budgets go through the same allocator as the enforcer, so
// the denominators shown are the ones a request is actually decided against;
// concurrency limits keep the static division by the member count. Reset
// countdowns of anchored windows are window-level and stay org-wide, those of
// a pool of keys the shown key's (see pooledDashboardUsage); the free-up hint
// of a sliding window follows the viewer's own records.
func (h *Handler) buildDashboardSubscriptionUsage(ctx context.Context, orgID model.OrgID, userID model.UserID) []orgcomponent.SubscriptionProviderUsage {
	providers, err := h.providerStore.ListProviders(ctx, orgID)
	if err != nil {
		slog.WarnContext(ctx, "could not list providers for subscription usage", slogx.Error(err))
		return nil
	}

	// Member count for fair-share division (mirrors the subscription enforcer).
	memberCount := int64(0)
	if _, count, err := h.orgStore.ListOrgMembers(ctx, orgID, port.ListOrgMembersOptions{}); err != nil {
		slog.WarnContext(ctx, "could not count org members for fair-share usage", slogx.Error(err))
	} else {
		memberCount = count
	}

	now := time.Now()
	var result []orgcomponent.SubscriptionProviderUsage

	for _, p := range providers {
		if p.BillingMode() != model.BillingModeSubscription {
			continue
		}
		if p.SubscriptionPlan() == nil {
			continue
		}
		// A provider spreading its plan over several keys is shown as the pool
		// its users share: the keys are not the users' business.
		plan := model.PooledPlan(p)
		keys := model.ProviderKeyIDs(p)

		pu := orgcomponent.SubscriptionProviderUsage{
			Provider:    p,
			Plan:        *plan,
			Constraints: make([]orgcomponent.SubscriptionConstraintUsage, 0, len(plan.Constraints)),
			PerUser:     true,
		}

		providerScope := model.PlanUsageScope{OrgID: orgID, ProviderID: p.ID()}
		var models []model.LLMModel
		if plan.HasPerModelConstraint() || plan.HasSharedConstraint() {
			if models, err = h.providerStore.ListLLMModels(ctx, orgID); err != nil {
				slog.WarnContext(ctx, "could not list models for per-model plan usage", slogx.Error(err))
			}
		}

		if len(keys) > 1 {
			pu.Constraints = h.pooledDashboardUsage(ctx, p, plan, keys, models, userID, memberCount, now)
		} else {
			for _, c := range plan.Constraints {
				pu.Constraints = append(pu.Constraints, h.constraintDashboardUsage(ctx, p, c, providerScope, keys, models, userID, memberCount, now)...)
			}
		}

		result = append(result, pu)
	}

	return result
}

// constraintDashboardUsage returns the viewer's gauges of one constraint of a
// provider's plan on a plan scope: the whole provider, or one key of a pool.
// keys are the keys the scope covers, whose cooldowns mark the gauges
// exhausted.
func (h *Handler) constraintDashboardUsage(
	ctx context.Context,
	p model.Provider,
	c model.PlanConstraint,
	scope model.PlanUsageScope,
	keys []model.ProviderKeyID,
	models []model.LLMModel,
	userID model.UserID,
	memberCount int64,
	now time.Time,
) []orgcomponent.SubscriptionConstraintUsage {
	// The keys whose window an override moves are counted in it.
	scope.KeyWindows = model.KeyWindows(p, c.Label, now)
	if c.PerModel() {
		return h.perModelDashboardUsage(ctx, c, scope, keys, models, userID, memberCount, now)
	}

	// Fall back to the static share; rolling windows below replace it with
	// the allowance the enforcer actually grants right now.
	cu := orgcomponent.SubscriptionConstraintUsage{Constraint: fairShareConstraint(c, memberCount)}

	switch c.Kind {
	case model.ConstraintRollingWindow:
		h.fillDashboardRollingWindowUsage(ctx, &cu, c, scope, models, userID, memberCount, now)
		if h.subscriptionMonitor != nil && scope.ByKey {
			// On one key of a pool, a cooldown closes the key to the viewer.
			// One read, so that a cooldown ending in between cannot leave
			// the gauge exhausted with no end.
			cu.ExhaustedUntil = h.subscriptionMonitor.ExhaustedUntil(scope.OrgID, p.ID(), keys, c.Label, "")
			cu.Exhausted = !cu.ExhaustedUntil.IsZero()
		}

	case model.ConstraintConcurrency:
		if h.subscriptionMonitor != nil {
			cu.InFlight = h.subscriptionMonitor.CurrentUserInFlight(scope.OrgID, p.ID(), userID)
			if c.MaxConcurrent != nil {
				cu.Exhausted = h.subscriptionMonitor.IsExhausted(scope.OrgID, p.ID(), keys, c.Label, "")
			}
		}
	}

	return []orgcomponent.SubscriptionConstraintUsage{cu}
}

// pooledDashboardUsage returns the viewer's gauges of a plan a provider
// spreads over several keys. The enforcer holds each user to their share of
// each key, in the key's own window, and serves them through a key where they
// have room left on every window: the gauges shown are those of the key their
// next request goes through, chosen as the enforcer chooses it
// (model.OrderPoolKeys), so that they show the consumption it is decided
// against. When no key has room, they are those of the key that frees up
// first, so that the reset shown is when the viewer gets room back, not when
// the plan's own window resets. The keys stay out of
// sight: only the figures of one of them are shown.
//
// The concurrency limits are held on the pool, as the enforcer holds them.
func (h *Handler) pooledDashboardUsage(
	ctx context.Context,
	p model.Provider,
	pooled *model.SubscriptionPlan,
	keys []model.ProviderKeyID,
	models []model.LLMModel,
	userID model.UserID,
	memberCount int64,
	now time.Time,
) []orgcomponent.SubscriptionConstraintUsage {
	// The keys' reads of one window share one read of it, as a proxied
	// request's; a key whose window an override moves reads its own.
	ctx = port.WithPlanUsageMemo(ctx, userID)

	// The key and the model of the viewer's last request: the enforcer keeps
	// them on that key, and the dashboard measures a per-model window for
	// that model. Not fatal: they are then shown the key a newcomer gets.
	last, hasLast, err := h.usageStore.LastPlanUsage(ctx, model.PlanUsageScope{OrgID: p.OrgID(), ProviderID: p.ID()}, userID)
	if err != nil {
		slog.WarnContext(ctx, "could not read the user's last provider key", slogx.Error(err))
		hasLast = false
	}
	var lastModel model.LLMModel
	if hasLast {
		for _, m := range models {
			if m.ID() == last.ModelID {
				lastModel = m
				break
			}
		}
	}

	gauges := make([]keyDashboardGauges, len(keys))
	for k, key := range keys {
		scope := model.PlanUsageScope{OrgID: p.OrgID(), ProviderID: p.ID(), ByKey: true, KeyID: key}
		kp := model.KeyPlan(p, key)
		gauges[k].constraints = make([][]orgcomponent.SubscriptionConstraintUsage, len(kp.Constraints))
		for i, c := range kp.Constraints {
			if c.Kind == model.ConstraintConcurrency {
				continue
			}
			rows := h.constraintDashboardUsage(ctx, p, c, scope, []model.ProviderKeyID{key}, models, userID, memberCount, now)
			gauges[k].constraints[i] = rows
			gauges[k].measure(rows, now)
		}
		gauges[k].keyFill = h.keyPlanFill(ctx, p, kp, key, models, lastModel, now)
	}
	shown := pickDashboardKey(gauges, keys, userID, last.Key, hasLast)

	result := make([]orgcomponent.SubscriptionConstraintUsage, 0, len(pooled.Constraints))
	for i, c := range pooled.Constraints {
		if c.Kind == model.ConstraintConcurrency {
			scope := model.PlanUsageScope{OrgID: p.OrgID(), ProviderID: p.ID()}
			result = append(result, h.constraintDashboardUsage(ctx, p, c, scope, keys, models, userID, memberCount, now)...)
			continue
		}
		result = append(result, gauges[shown].constraints[i]...)
	}
	return result
}

// keyDashboardGauges are the viewer's gauges of one key of a pool, per
// constraint of its plan, and how much room they leave the viewer.
type keyDashboardGauges struct {
	constraints [][]orgcomponent.SubscriptionConstraintUsage
	// keyFill is how much of its own plan the key consumed, all users
	// together: the enforcer ranks the keys by it.
	keyFill float64
	// closed reports that a constraint is used up or in cooldown: the key is
	// closed to the viewer until freeAt, when the last of them frees up.
	closed bool
	freeAt time.Time
	// freeUnknown reports that when one of the closing constraints frees up
	// is not known.
	freeUnknown bool
}

// measure accounts for the gauges of one constraint of the key. The gauges
// of a per-model constraint are one per model the viewer used: the enforcer
// holds a request to the gauge of its own model only, so they close the key
// once every one of them is used up, and the key frees up with the first.
// A gauge whose freeing is unknown leaves that instant to the others: the
// key frees up no later than the first known one. It is unknown only when
// none is.
func (g *keyDashboardGauges) measure(rows []orgcomponent.SubscriptionConstraintUsage, now time.Time) {
	if len(rows) == 0 {
		return
	}
	closed := true
	var freeAt time.Time
	for _, cu := range rows {
		if gaugeFill(cu) < 1 && !cu.Exhausted {
			closed = false
			continue
		}
		if free, ok := gaugeFreeAt(cu, now); ok && (freeAt.IsZero() || free.Before(freeAt)) {
			freeAt = free
		}
	}
	if !closed {
		return
	}
	g.closed = true
	if freeAt.IsZero() {
		g.freeUnknown = true
	} else if freeAt.After(g.freeAt) {
		g.freeAt = freeAt
	}
}

// keyPlanFill is how much of its own plan one key of a pool consumed, all
// users together: the fullest of its rolling windows, each read in the key's
// own window and weighed as the enforcer weighs it. A per-model window is
// measured for lastModel, the model of the viewer's last request, as the
// enforcer measures it for the requested model; it is left out when the
// viewer has none, as is a window whose usage could not be read.
func (h *Handler) keyPlanFill(ctx context.Context, p model.Provider, kp *model.SubscriptionPlan, key model.ProviderKeyID, models []model.LLMModel, lastModel model.LLMModel, now time.Time) float64 {
	fill := 0.0
	for _, c := range kp.Constraints {
		if c.Kind != model.ConstraintRollingWindow || c.Duration.Duration() <= 0 {
			continue
		}
		scope := model.PlanUsageScope{OrgID: p.OrgID(), ProviderID: p.ID(), ByKey: true, KeyID: key,
			KeyWindows: model.KeyWindows(p, c.Label, now)}
		if c.PerModel() {
			if lastModel == nil {
				continue
			}
			c = c.ForModel(lastModel.RealModel())
			scope.ModelIDs = model.UpstreamModelIDs(models, lastModel)
		}
		if c.TokenBudget == nil && c.ValueBudget == nil {
			continue
		}
		usage, err := h.dashboardPlanUsage(ctx, c, scope, models, "", c.CurrentWindowStart(now))
		if err != nil {
			slog.WarnContext(ctx, "could not sum a pooled key's plan usage", slogx.Error(err))
			continue
		}
		fill = max(fill, c.Fill(usage.Tokens, usage.Value))
	}
	return fill
}

// gaugeFill is how much of its budget a gauge used, the larger of tokens and
// value. A constraint capped at zero is full before any use, as the enforcer
// refuses every request it applies to. An unresolved per-model constraint whose
// own budget is 0 is not, while some model has a budget of its own.
func gaugeFill(cu orgcomponent.SubscriptionConstraintUsage) float64 {
	if cu.Constraint.ZeroCapped() {
		return 1
	}
	fill := 0.0
	if b := cu.Constraint.TokenBudget; b != nil {
		fill = max(fill, ratio(cu.TokensUsed, *b))
	}
	if b := cu.Constraint.ValueBudget; b != nil {
		fill = max(fill, ratio(cu.ValueUsed, *b))
	}
	return fill
}

func ratio(used, budget int64) float64 {
	if budget <= 0 {
		if used > 0 {
			return 1
		}
		return 0
	}
	return float64(used) / float64(budget)
}

// gaugeFreeAt is when a closed gauge frees up: once its share has room again,
// at the reset of a fixed window or, on a sliding window, when its oldest
// usage leaves it, and once its cooldown ends. It reports false when one of
// them is unknown, or when the gauge never frees up: a zero budget refuses
// every request in every window. The allocator grants at least 1 of any other
// budget, so a zero one here is the plan's own cap, not a used up share.
func gaugeFreeAt(cu orgcomponent.SubscriptionConstraintUsage, now time.Time) (time.Time, bool) {
	if cu.Constraint.ZeroCapped() {
		return time.Time{}, false
	}
	free := now
	if gaugeFill(cu) >= 1 {
		switch {
		case cu.Anchored && !cu.ResetAt.IsZero():
			free = cu.ResetAt
		case !cu.OldestUsage.IsZero():
			free = cu.OldestUsage.Add(cu.Constraint.Duration.Duration())
		default:
			return time.Time{}, false
		}
	}
	if cu.Exhausted {
		if cu.ExhaustedUntil.IsZero() {
			return time.Time{}, false
		}
		free = latest(free, cu.ExhaustedUntil)
	}
	return free, true
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// pickDashboardKey returns the index of the key whose gauges the viewer is
// shown: among the keys open to them, the one the enforcer sends their next
// request to (model.OrderPoolKeys), last being the key their latest request
// went through; when every key is closed to them, the one that frees up
// first, a key whose freeing is unknown last.
func pickDashboardKey(gauges []keyDashboardGauges, keys []model.ProviderKeyID, userID model.UserID, last model.ProviderKeyID, hasLast bool) int {
	open := make([]model.ProviderKeyID, 0, len(keys))
	fill := make(map[model.ProviderKeyID]float64, len(keys))
	for k, g := range gauges {
		if g.closed {
			continue
		}
		open = append(open, keys[k])
		fill[keys[k]] = g.keyFill
	}
	if len(open) > 0 {
		return slices.Index(keys, model.OrderPoolKeys(userID, open, fill, last, hasLast)[0])
	}
	shown := 0
	for k, g := range gauges {
		s := gauges[shown]
		if s.freeUnknown && !g.freeUnknown || s.freeUnknown == g.freeUnknown && g.freeAt.Before(s.freeAt) {
			shown = k
		}
	}
	return shown
}

// fillDashboardRollingWindowUsage fills the viewer's gauge of a rolling-window
// constraint on a plan scope: the whole provider, or one upstream model.
// models are the organization's, from which a shared constraint weighs each
// model consumed.
func (h *Handler) fillDashboardRollingWindowUsage(
	ctx context.Context,
	cu *orgcomponent.SubscriptionConstraintUsage,
	c model.PlanConstraint,
	scope model.PlanUsageScope,
	models []model.LLMModel,
	userID model.UserID,
	memberCount int64,
	now time.Time,
) {
	if c.Duration.Duration() <= 0 {
		return
	}
	since := c.CurrentWindowStart(now)
	cu.WindowStart = since
	cu.Anchored = c.IsAnchored()
	cu.ResetAt = c.NextResetAt(now)
	// Read the plan-wide totals once and hand them to the allocator, as the
	// proxy hot path does: this page is rendered on every visit and a weekly
	// window is the most expensive of them. Not read at all when the
	// allocation will not apply — the aggregation would be paid for nothing.
	var planUsage *service.PlanUsage
	planUsageFailed := false
	if fairShareApplies(h.fairShare, c, userID, memberCount) {
		if usage, sumErr := h.dashboardPlanUsage(ctx, c, scope, models, "", since); sumErr != nil {
			slog.WarnContext(ctx, "could not sum org plan usage", slogx.Error(sumErr))
			planUsageFailed = true
		} else {
			planUsage = usage
		}
	}
	// A shared constraint weighs each model by its own budget, which the
	// allocator's plain sum cannot: the viewer's figures are weighed here and
	// handed to it.
	var userUsage *service.PlanUsage
	if c.Shared() {
		if usage, sumErr := h.dashboardPlanUsage(ctx, c, scope, models, userID, since); sumErr != nil {
			slog.WarnContext(ctx, "could not sum user plan usage", slogx.Error(sumErr))
		} else {
			userUsage = usage
		}
	}
	// Show the same denominators the enforcer decides against, so a varying
	// allowance stays readable instead of looking arbitrary. The allocation
	// reads this user's totals on the way, so they are taken from it rather
	// than summed a second time. When the plan-wide sum already failed, the
	// allocator would only run the same aggregation against the same
	// struggling store.
	sharedFailed := c.Shared() && userUsage == nil
	if planUsageFailed || sharedFailed || !applyFairShare(ctx, h.fairShare, cu, c, scope, userID, memberCount, now, planUsage, userUsage) {
		// A shared constraint whose weighed read failed shows nothing: the
		// plain sum would show figures the constraint does not count.
		if !c.Shared() {
			if usage, sumErr := h.dashboardPlanUsage(ctx, c, scope, models, userID, since); sumErr != nil {
				slog.WarnContext(ctx, "could not sum user plan usage", slogx.Error(sumErr))
			} else {
				userUsage = usage
			}
		}
		if userUsage != nil {
			cu.TokensUsed, cu.ValueUsed = userUsage.Tokens, userUsage.Value
		}
	}
	// The free-up hint is read on the viewer's own records: the gauge counts
	// only their consumption, so another member's oldest record leaving the
	// window frees none of it.
	if oldest, oldestErr := h.usageStore.EarliestPlanUsageSince(ctx, scope, userID, since); oldestErr != nil {
		slog.WarnContext(ctx, "could not get earliest user plan usage", slogx.Error(oldestErr))
	} else {
		cu.OldestUsage = oldest
	}
}

// dashboardPlanUsage reads the consumption a constraint counts since the start
// of its window, for the whole plan or, when userID is set, for one user. A
// shared constraint reads it per model to weigh each by its own budget.
func (h *Handler) dashboardPlanUsage(ctx context.Context, c model.PlanConstraint, scope model.PlanUsageScope, models []model.LLMModel, userID model.UserID, since time.Time) (*service.PlanUsage, error) {
	if !c.Shared() {
		var (
			tokens, value int64
			err           error
		)
		if userID == "" {
			tokens, value, err = h.usageStore.SumPlanUsageSince(ctx, scope, since)
		} else {
			tokens, value, err = h.usageStore.SumUserPlanUsageSince(ctx, userID, scope, since)
		}
		if err != nil {
			return nil, err
		}
		return &service.PlanUsage{Tokens: tokens, Value: value}, nil
	}
	byModel, err := h.usageStore.SumPlanUsageByModelSince(ctx, scope, userID, since)
	if err != nil {
		return nil, err
	}
	weighed := service.WeighSharedPlanUsage(c, models, byModel)
	return &weighed, nil
}

// perModelDashboardUsage expands a per-model constraint into one gauge per
// upstream model the viewer consumed in the current window, each with the
// viewer's share of that model's budget. When the viewer used none, a single
// row says so.
func (h *Handler) perModelDashboardUsage(
	ctx context.Context,
	c model.PlanConstraint,
	providerScope model.PlanUsageScope,
	keys []model.ProviderKeyID,
	models []model.LLMModel,
	userID model.UserID,
	memberCount int64,
	now time.Time,
) []orgcomponent.SubscriptionConstraintUsage {
	idle := orgcomponent.SubscriptionConstraintUsage{Constraint: c, Anchored: c.IsAnchored(), ResetAt: c.NextResetAt(now)}
	if c.Duration.Duration() <= 0 || userID == "" {
		return []orgcomponent.SubscriptionConstraintUsage{idle}
	}

	byModel, err := h.usageStore.SumPlanUsageByModelSince(ctx, providerScope, userID, c.CurrentWindowStart(now))
	if err != nil {
		slog.WarnContext(ctx, "could not sum per-model plan usage", slogx.Error(err))
		return []orgcomponent.SubscriptionConstraintUsage{idle}
	}

	upstream := service.GroupPlanUsageByUpstreamModel(models, providerScope.ProviderID, byModel)
	if len(upstream) == 0 {
		return []orgcomponent.SubscriptionConstraintUsage{idle}
	}

	result := make([]orgcomponent.SubscriptionConstraintUsage, 0, len(upstream))
	for _, um := range upstream {
		mc := c.ForModel(um.UpstreamModel)
		cu := orgcomponent.SubscriptionConstraintUsage{Constraint: fairShareConstraint(mc, memberCount), UpstreamModel: um.UpstreamModel}
		scope := providerScope
		scope.ModelIDs = um.ModelIDs
		h.fillDashboardRollingWindowUsage(ctx, &cu, mc, scope, models, userID, memberCount, now)
		if h.subscriptionMonitor != nil {
			cu.ExhaustedUntil = h.subscriptionMonitor.ExhaustedUntil(providerScope.OrgID, providerScope.ProviderID, keys, c.Label, um.UpstreamModel)
			cu.Exhausted = !cu.ExhaustedUntil.IsZero()
		}
		result = append(result, cu)
	}
	return result
}

// fairShareApplies reports whether a per-user allocation can be computed for a
// constraint at all: there must be a budget to divide, a user to divide it for,
// and a membership to divide it between. Shared by applyFairShare and by the
// plan-wide read that feeds it, so neither runs when the other would give up.
func fairShareApplies(fairShare *service.FairShareService, c model.PlanConstraint, userID model.UserID, memberCount int64) bool {
	return fairShare != nil && memberCount > 0 && userID != "" && (c.TokenBudget != nil || c.ValueBudget != nil)
}

// applyFairShare replaces a constraint's budgets with the allowance the
// subscription enforcer grants the viewer right now, and records how each was
// produced. Any failure degrades to the static budget/members share, exactly as
// the enforcer does — a dashboard promising more than the enforcer allows is
// worse than one showing a conservative figure.
func applyFairShare(
	ctx context.Context,
	fairShare *service.FairShareService,
	cu *orgcomponent.SubscriptionConstraintUsage,
	c model.PlanConstraint,
	scope model.PlanUsageScope,
	userID model.UserID,
	memberCount int64,
	now time.Time,
	planUsage *service.PlanUsage,
	userUsage *service.PlanUsage,
) bool {
	if !fairShareApplies(fairShare, c, userID, memberCount) {
		return false
	}

	share, err := fairShare.Resolve(ctx, service.FairShareRequest{
		OrgID:       scope.OrgID,
		ProviderID:  scope.ProviderID,
		ModelIDs:    scope.ModelIDs,
		KeyWindows:  scope.KeyWindows,
		ByKey:       scope.ByKey,
		KeyID:       scope.KeyID,
		UserID:      userID,
		MemberCount: int(memberCount),
		Constraint:  c,
		Now:         now,
		PlanUsage:   planUsage,
		UserUsage:   userUsage,
	})
	if err != nil {
		slog.WarnContext(ctx, "could not resolve fair-share denominators", slogx.Error(err))
		return false
	}

	if share.TokenAllowance != nil {
		c.TokenBudget = share.TokenAllowance
	}
	if share.ValueAllowance != nil {
		c.ValueBudget = share.ValueAllowance
	}

	cu.Constraint = c
	cu.TokensUsed = share.UserTokens
	cu.ValueUsed = share.UserValue
	cu.TokenMode = share.TokenMode
	cu.ValueMode = share.ValueMode
	if share.TokenShare != nil {
		cu.TokenShare = *share.TokenShare
	}
	if share.ValueShare != nil {
		cu.ValueShare = *share.ValueShare
	}
	cu.ActiveUsers = share.ActiveUsers
	cu.MemberCount = int(memberCount)
	cu.ShareDegraded = share.CountDegraded

	return true
}

// fairShareConstraint returns a copy of the constraint whose budgets (token, value,
// concurrency) are divided by the member count, matching the per-user fair-share the
// enforcer applies. When the member count is not positive, the constraint is unchanged.
// A zero budget stays zero: it is a strict cap, not a share too small to show.
func fairShareConstraint(c model.PlanConstraint, memberCount int64) model.PlanConstraint {
	if memberCount <= 1 {
		return c
	}
	if c.TokenBudget != nil && *c.TokenBudget > 0 {
		v := max(*c.TokenBudget/memberCount, 1)
		c.TokenBudget = &v
	}
	if c.ValueBudget != nil && *c.ValueBudget > 0 {
		v := max(*c.ValueBudget/memberCount, 1)
		c.ValueBudget = &v
	}
	if c.MaxConcurrent != nil {
		v := max(*c.MaxConcurrent/int(memberCount), 1)
		c.MaxConcurrent = &v
	}
	return c
}
