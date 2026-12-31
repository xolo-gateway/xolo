package port

import (
	"context"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

type UsageStore interface {
	// RecordUsage writes a usage record, with the trace it carries when it
	// implements model.UsageTraceCarrier and carries one.
	RecordUsage(ctx context.Context, record model.UsageRecord) error
	// GetUsageRecord returns one usage record, ErrNotFound when there is none.
	// The caller asserts the organization and the user it belongs to: the
	// identifier is global.
	GetUsageRecord(ctx context.Context, id model.UsageRecordID) (model.UsageRecord, error)
	// GetUsageTrace returns the trace kept beside a usage record, ErrNotFound
	// when the request kept none or its trace was purged.
	GetUsageTrace(ctx context.Context, id model.UsageRecordID) (*model.UsageTrace, error)
	// PurgeUsageTraces removes the traces of the requests recorded before the
	// given time, and returns how many it removed. The usage records stay:
	// the traces have a retention of their own, shorter than the history the
	// costs are read from.
	PurgeUsageTraces(ctx context.Context, before time.Time) (int64, error)
	// PurgeUsageRecords removes the usage records created before the given
	// time, and returns how many it removed. Every sum kept beside them stays:
	// the budget counters, the daily and the plan sums.
	PurgeUsageRecords(ctx context.Context, before time.Time) (int64, error)
	// RecordRequestFailure writes a call the provider failed before
	// answering. It feeds no counter: a failure is neither usage nor cost.
	RecordRequestFailure(ctx context.Context, failure *model.RequestFailure) error
	// GetRequestFailure returns one request failure, ErrNotFound when there is
	// none. The caller asserts the organization and the user it belongs to.
	GetRequestFailure(ctx context.Context, id model.RequestFailureID) (*model.RequestFailure, error)
	// QueryRequestFailures returns the failures matching filter, the most
	// recent first.
	QueryRequestFailures(ctx context.Context, filter RequestFailureFilter) ([]*model.RequestFailure, error)
	// QueryPerformance returns the performance of the requests matching
	// filter, grouped by dimension: their volume, the failures of their
	// providers and the refusals of their pipelines, the histogram of their
	// provider latency and their streaming throughput. It reads the daily
	// sums for the whole days of the period, as AggregateCostByDimension. A
	// filter on the currency or the subscription coverage counts no failure,
	// a failure having neither.
	QueryPerformance(ctx context.Context, filter UsageFilter, by PerformanceDimension) ([]Performance, error)
	// QueryPipelineUsage returns, per pipeline, the requests that ran it, the
	// refusals its nodes raised and the histogram of the time its own nodes
	// added, over the whole days from the day of filter.Since.
	QueryPipelineUsage(ctx context.Context, filter PipelineUsageFilter) ([]PipelineUsage, error)
	// QueryRequestLog returns the requests matching filter, the most recent
	// first: the usage records and, with them, the requests the provider
	// failed, paginated together. A filter on the currency or on the
	// subscription coverage keeps the usage records only, a failure having
	// neither.
	QueryRequestLog(ctx context.Context, filter UsageFilter) ([]RequestLogEntry, error)
	// PurgeRequestFailures removes the failures recorded before the given
	// time, and returns how many it removed. They share the retention of the
	// traces.
	PurgeRequestFailures(ctx context.Context, before time.Time) (int64, error)
	QueryUsage(ctx context.Context, filter UsageFilter) ([]model.UsageRecord, error)
	AggregateUsage(ctx context.Context, filter UsageFilter) (*UsageAggregate, error)
	// SumCostSince sums all PAYG (plan_covered=false) costs for a user+org since the given time.
	// It reads usage_records directly and its cost grows with the history: use it for reports,
	// never on the proxy hot path, where SumQuotaCostSince answers the same question.
	SumCostSince(ctx context.Context, userID model.UserID, orgID model.OrgID, since time.Time) (int64, error)
	// SumQuotaCostSince returns the PAYG spending of one budget scope (a user or an org,
	// always within one organization) since the given time, summed across currencies the
	// way the budget check consumes it.
	//
	// It is answered from the running per-day counters maintained when usage is recorded,
	// not by aggregating the usage history: the yearly window covers the whole table, and
	// running that scan on every proxied request made the database saturate long before
	// the gateway.
	//
	// Those counters have day granularity, so `since` is widened to the start of its own
	// local day: asking from 14:00 returns the whole day's spending. Budget windows all
	// begin at midnight (see model.StartOfDay and friends), so this costs the callers
	// nothing; a rolling window would overstate spending and must not use this method.
	SumQuotaCostSince(ctx context.Context, scope model.QuotaScope, scopeID string, orgID model.OrgID, since time.Time) (int64, error)
	// SumCostSinceByCurrency returns the total PAYG (plan_covered=false) cost per currency for an
	// org (and optionally a subset of users) since the given time. When userIDs is empty, all users
	// are included.
	SumCostSinceByCurrency(ctx context.Context, userIDs []model.UserID, orgID model.OrgID, since time.Time) (map[string]int64, error)
	// SumPlanUsageSince aggregates subscription-covered (plan_covered=true) usage of a plan
	// scope (provider+org, narrowed to some models for a per-model constraint) since the given
	// time, returning total tokens and total provider-currency value (in microcents of provider
	// currency). Used to enforce rolling-window budgets.
	SumPlanUsageSince(ctx context.Context, scope model.PlanUsageScope, since time.Time) (tokens int64, providerValue int64, err error)
	// SumPlanUsageByModelSince is SumPlanUsageSince grouped by model, restricted to one user
	// when userID is set. Models without usage in the window are absent from the result. It
	// lets the dashboards show per-model constraints without one aggregation per model.
	SumPlanUsageByModelSince(ctx context.Context, scope model.PlanUsageScope, userID model.UserID, since time.Time) (map[model.LLMModelID]PlanUsageTotals, error)
	// SumUserPlanUsageSince aggregates subscription-covered (plan_covered=true) usage for a specific
	// user on a plan scope since the given time. Used to enforce per-user fair-share rolling-window budgets.
	SumUserPlanUsageSince(ctx context.Context, userID model.UserID, scope model.PlanUsageScope, since time.Time) (tokens int64, providerValue int64, err error)
	// CountActivePlanUsersSince counts the distinct users who consumed
	// subscription-covered (plan_covered=true) usage on a plan scope since the
	// given time. It sizes the shared part of the per-user fair-share allocation,
	// so that the plan budget left unused by quiet members is redistributed to the
	// members actually competing for it. Requests without a user (application
	// tokens) are not counted.
	//
	// excludeUserID, when set, is left out of the count. Callers allocating for a
	// user add them back unconditionally, which is exact whether or not they have
	// consumed yet — inferring their presence from a zero usage sum is not, since
	// a request can be recorded with no billable token.
	CountActivePlanUsersSince(ctx context.Context, scope model.PlanUsageScope, since time.Time, excludeUserID model.UserID) (int64, error)
	// HasPlanUsageSince reports whether the user consumed subscription-covered
	// (plan_covered=true) usage on a plan scope since the given time. It is a
	// probe that stops at the first matching row, bounded to the caller's rows on
	// the window by idx_usage_org_prov_user. The allocator uses it to tell whether
	// the caller is already among the counted active users, so the expensive
	// count itself can be shared by everyone on the plan.
	HasPlanUsageSince(ctx context.Context, userID model.UserID, scope model.PlanUsageScope, since time.Time) (bool, error)
	// EarliestPlanUsageSince returns the creation time of the oldest subscription-covered
	// (plan_covered=true) usage record of a plan scope still inside the rolling window
	// starting at `since`, restricted to one user when userID is set. Used to display when
	// the window will next free up. Returns a zero time when no such record exists.
	EarliestPlanUsageSince(ctx context.Context, scope model.PlanUsageScope, userID model.UserID, since time.Time) (time.Time, error)
	// SumPlanUsageByKeySince is SumPlanUsageByModelSince grouped by API key of the
	// provider too: one read gives every key of a pool its consumption, each
	// model apart so a shared constraint can weigh it. Keys without usage in the
	// window are absent from the result.
	SumPlanUsageByKeySince(ctx context.Context, scope model.PlanUsageScope, since time.Time) (map[model.ProviderKeyID]map[model.LLMModelID]PlanUsageTotals, error)
	// LastPlanUsage returns the API key of the provider and the model of the
	// user's most recent subscription-covered (plan_covered=true) request on
	// the plan scope, and false when the user has none. A provider spreading
	// its plan over several keys keeps each user on that key, where the
	// upstream prompt cache of their conversations lives; the dashboard
	// measures a per-model window for that model.
	LastPlanUsage(ctx context.Context, scope model.PlanUsageScope, userID model.UserID) (LastPlanUsage, bool, error)
	// AggregateCostByDimension returns cost sub-totals grouped by the given dimension, the
	// record's org, currency and billing arrangement, honoring the filter. It lets the
	// usage/dashboard charts bucket costs in SQL instead of loading every record into memory.
	// The org and currency are returned so callers can convert each sub-total to a display
	// currency exactly as a per-record loop would.
	//
	// Subscription-covered records are included, flagged by DimensionCost.PlanCovered, and
	// carry their equivalent PAYG value: a caller charting billed spend only sets
	// UsageFilter.PlanCovered to false.
	AggregateCostByDimension(ctx context.Context, filter UsageFilter, dimension UsageDimension) ([]DimensionCost, error)
	// AggregateCostByDimensions returns, for each dimension, what
	// AggregateCostByDimension would, in a single pass over the records: a page
	// charting the same period several ways reads it once.
	//
	// A dimension given twice is grouped on once, and no dimension yields an
	// empty map. It accepts at most four dimensions, as many as there are, and
	// fails on an unsupported one. The order of each slice is unspecified.
	AggregateCostByDimensions(ctx context.Context, filter UsageFilter, dimensions ...UsageDimension) (map[UsageDimension][]DimensionCost, error)
	// AggregatePlanTokensByUser returns subscription-covered (plan_covered=true) token
	// sub-totals grouped by user, honoring the filter but its PlanCovered, which
	// it ignores.
	AggregatePlanTokensByUser(ctx context.Context, filter UsageFilter) ([]UserTokenUsage, error)
	// AggregateRequestSizes counts the requests matching the filter by model and
	// token counts. The energy estimate is non-linear per request: these rows
	// give it every request without loading the records of the period.
	//
	// Rows merge on (model, prompt tokens, completion tokens) alone: requests of
	// different orgs, currencies or billing arrangements within the filter share
	// a row. Records without a model are left out.
	AggregateRequestSizes(ctx context.Context, filter UsageFilter) ([]RequestSize, error)
	// AggregateEnergy returns the energy of the usage matching the filter in
	// two parts: the energy estimated as the requests were recorded, which the
	// daily usage sums keep for the whole days of the period, and the request
	// sizes of the rest of the period, for the caller to estimate as
	// AggregateRequestSizes'. A filter the daily sums cannot answer returns
	// sizes only.
	AggregateEnergy(ctx context.Context, filter UsageFilter) (model.UsageEnergy, []RequestSize, error)
}

// PlanUsageTotals is the subscription-covered consumption of a window.
type PlanUsageTotals struct {
	Tokens int64
	// Value is in microcents of the provider currency.
	Value int64
}

// RequestSize counts the requests made to a model with the same token counts.
type RequestSize struct {
	ModelID          model.LLMModelID
	PromptTokens     int64
	CompletionTokens int64
	Requests         int64
}

// UsageDimension identifies a grouping axis for AggregateCostByDimension.
type UsageDimension string

const (
	// UsageDimensionDay groups by calendar day (server-local) of the record.
	UsageDimensionDay UsageDimension = "day"
	// UsageDimensionModel groups by effective model name (resolved name when set,
	// otherwise the proxy model name).
	UsageDimensionModel UsageDimension = "model"
	// UsageDimensionUser groups by user id.
	UsageDimensionUser UsageDimension = "user"
	// UsageDimensionProvider groups by provider id.
	UsageDimensionProvider UsageDimension = "provider"
	// UsageDimensionApplication groups by application id, empty for the
	// requests of a member.
	UsageDimensionApplication UsageDimension = "application"
)

// DimensionCost is a cost sub-total for one value of a grouping dimension, scoped
// to a single org, currency and billing arrangement. Callers convert Cost from
// Currency to the display currency of OrgID.
type DimensionCost struct {
	Key      string
	OrgID    model.OrgID
	Currency string
	Cost     int64
	// Requests counts the requests of the sub-total.
	Requests int64
	// PlanCovered is true when the sub-total gathers requests served by a
	// subscription provider: Cost is then their equivalent PAYG value, not an
	// amount billed.
	PlanCovered bool
}

// SplitPlanCovered separates the pay-as-you-go sub-totals from the ones covered
// by a subscription, preserving their order.
func SplitPlanCovered(rows []DimensionCost) (payg, covered []DimensionCost) {
	for _, row := range rows {
		if row.PlanCovered {
			covered = append(covered, row)
		} else {
			payg = append(payg, row)
		}
	}
	return payg, covered
}

// UserTokenUsage is a token count aggregated for a single user.
type UserTokenUsage struct {
	UserID model.UserID
	Tokens int64
}

type UsageFilter struct {
	UserID         *model.UserID
	UserIDs        []model.UserID
	ApplicationID  *model.ApplicationID
	ApplicationIDs []model.ApplicationID
	OrgID          *model.OrgID
	// OrgIDs, when not nil, keeps the records of these organizations: the
	// platform console reads those of its tenant in one query. Empty, it
	// keeps none.
	OrgIDs []model.OrgID
	// TeamID keeps the records attributed to the team.
	TeamID         *model.TeamID
	ModelID        *model.LLMModelID
	ProviderID     *model.ProviderID
	AuthTokenID    *string
	Currency       *string
	ProxyModelName *string
	PlanCovered    *bool
	Since          *time.Time
	Until          *time.Time
	Limit          *int
	Offset         *int
}

// RequestLogEntry is one request of a log: a usage record, or a request the
// provider failed. Exactly one of the two is set.
type RequestLogEntry struct {
	Record  model.UsageRecord
	Failure *model.RequestFailure
}

// CreatedAt returns when the request was recorded.
func (e RequestLogEntry) CreatedAt() time.Time {
	if e.Failure != nil {
		return e.Failure.CreatedAt
	}
	return e.Record.CreatedAt()
}

// RequestFailureFilter selects request failures. Unset fields do not filter.
type RequestFailureFilter struct {
	OrgID  *model.OrgID
	UserID *model.UserID
	Since  *time.Time
	Until  *time.Time
	Limit  *int
	Offset *int
}

type UsageAggregate struct {
	TotalRequests    int64
	TotalCost        int64  // microcents, in org's currency
	Currency         string // org's currency
	PromptTokens     int64
	CachedTokens     int64
	CompletionTokens int64
	TotalTokens      int64
}

// PerformanceDimension groups the figures QueryPerformance returns.
type PerformanceDimension string

const (
	// PerformanceTotal returns one row, with an empty key.
	PerformanceTotal PerformanceDimension = ""
	// PerformanceByDay keys the rows by server-local day, "YYYY-MM-DD".
	PerformanceByDay PerformanceDimension = "day"
	// PerformanceByProvider keys the rows by provider ID; the refusals, which
	// reached no provider, under an empty key.
	PerformanceByProvider PerformanceDimension = "provider"
	// PerformanceByModel keys the rows by LLM model ID: the model a request
	// resolved to, empty for a refusal that resolved none.
	PerformanceByModel PerformanceDimension = "model"
)

// Performance is the performance of a set of requests.
type Performance struct {
	Key string
	// Requests counts the requests a provider answered.
	Requests int64
	// ProviderFailures counts the calls a provider failed before answering
	// anything, whatever the cause — an HTTP error, a timeout, a stream cut
	// short, a network error; a client hanging up is never recorded as a
	// failure. Refusals counts the requests a pipeline refused before any
	// provider.
	ProviderFailures int64
	Refusals         int64
	// Latency is the histogram of the provider latency of the answered
	// requests whose timing was measured (see model.ProviderLatency).
	Latency model.LatencyHistogram
	// StreamedOutputTokens and StreamedGeneration sum the output and the
	// generation time of the streamed answers (see model.Throughput).
	StreamedOutputTokens int64
	StreamedGeneration   time.Duration
}

// ErrorRate returns the share of the calls to a provider it failed; false
// without any call.
func (p Performance) ErrorRate() (float64, bool) {
	calls := p.Requests + p.ProviderFailures
	if calls == 0 {
		return 0, false
	}
	return float64(p.ProviderFailures) / float64(calls), true
}

// Throughput returns the output tokens per second of the streamed answers;
// false without any.
func (p Performance) Throughput() (float64, bool) {
	if p.StreamedGeneration <= 0 || p.StreamedOutputTokens <= 0 {
		return 0, false
	}
	return float64(p.StreamedOutputTokens) / p.StreamedGeneration.Seconds(), true
}

// Add adds the figures of other.
func (p *Performance) Add(other Performance) {
	p.Requests += other.Requests
	p.ProviderFailures += other.ProviderFailures
	p.Refusals += other.Refusals
	p.Latency.Add(other.Latency)
	p.StreamedOutputTokens += other.StreamedOutputTokens
	p.StreamedGeneration += other.StreamedGeneration
}

// PipelineUsageFilter selects the pipelines whose usage QueryPipelineUsage
// returns. Unset fields do not filter.
type PipelineUsageFilter struct {
	// OrgID keeps one organization. Empty, the reads span every
	// organization, which only a filter on one member may do (UserID): the
	// pipelines of a member's personal models run in all of theirs.
	OrgID model.OrgID
	// UserID keeps the requests of one member, TeamID those charged to one
	// team.
	UserID *model.UserID
	TeamID *model.TeamID
	// Kind keeps one kind of pipeline.
	Kind model.PipelineGraphKind
	// Since is the start of the period: its whole day is counted.
	Since time.Time
}

// PipelineUsage is what a pipeline did over a period.
type PipelineUsage struct {
	Graph    model.PipelineGraphRef
	Runs     int64
	Refusals int64
	// AddedLatency is the histogram of the time its own nodes added to each
	// request.
	AddedLatency model.LatencyHistogram
}

// LastPlanUsage is where a user's most recent subscription-covered request
// went: the API key of the provider and the model it targeted.
type LastPlanUsage struct {
	Key     model.ProviderKeyID
	ModelID model.LLMModelID
}
