package gorm

import (
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

type UsageRecord struct {
	ID string `gorm:"primaryKey;autoIncrement:false"`
	// Composite indexes cover the time-ranged aggregations (SumCostSince*, chart
	// GROUP BYs) that filter on org/user + created_at, avoiding full table scans.
	//
	// idx_usage_org_payg_cost is a covering index for the PAYG cost sums run by
	// the quota enforcer on every proxy request (org, plan_covered, created_at
	// range, then user_id / currency / cost read from the index itself): on a
	// yearly budget it otherwise visited every row of the org since January.
	//
	// idx_usage_org_prov_plan is its subscription counterpart. It leads on
	// provider_id, which the PAYG index does not carry, and serves the plan-wide
	// reads of the fair-share allocator. The DISTINCT count of active users is
	// answered from the index alone; the window totals use it for the range only
	// and then read total_tokens and provider_cost from the table.
	//
	// idx_usage_org_prov_user answers the per-user presence probe of the same
	// allocator: user_id comes before the created_at range, so the equality on
	// the caller bounds the index and the probe stops at the first entry. On
	// idx_usage_org_prov_plan user_id sits after the range and cannot do that.
	// It does not serve the caller's own totals — user_id sits after the
	// created_at range, so an equality on it cannot be used as a prefix; that
	// query stays on idx_usage_user_org_created.
	//
	// idx_usage_org_prov_model_plan serves the same plan-wide reads for a
	// per-model constraint, which narrows them to the models targeting one
	// upstream model: model_id comes before the created_at range so the IN
	// list bounds the index.
	//
	// idx_usage_user_created serves the personal pages, which filter on the
	// user and a period without an organization: idx_usage_user_org_created
	// cannot bound the period there, so they read every record of the user, and
	// the paginated list sorted them all to return one page. It also serves the
	// lookups on user_id alone, which had an index of their own until then.
	CreatedAt     time.Time `gorm:"index:idx_usage_user_created,priority:2;index:idx_usage_org_created,priority:2;index:idx_usage_user_org_created,priority:3;index:idx_usage_org_payg_cost,priority:3;index:idx_usage_org_prov_plan,priority:4;index:idx_usage_org_prov_user,priority:5;index:idx_usage_org_prov_model_plan,priority:5"`
	UserID        string    `gorm:"index:idx_usage_user_created,priority:1;index:idx_usage_user_org_created,priority:1;index:idx_usage_org_payg_cost,priority:4;index:idx_usage_org_prov_plan,priority:5;index:idx_usage_org_prov_user,priority:4;index:idx_usage_org_prov_model_plan,priority:6"`
	ApplicationID string    `gorm:"index"`
	// TeamID is the team the request was attributed to, empty when charged to
	// the organization alone.
	TeamID            string `gorm:"index"`
	OrgID             string `gorm:"index;not null;index:idx_usage_org_created,priority:1;index:idx_usage_user_org_created,priority:2;index:idx_usage_org_payg_cost,priority:1;index:idx_usage_org_prov_plan,priority:1;index:idx_usage_org_prov_user,priority:1;index:idx_usage_org_prov_model_plan,priority:1"`
	ProviderID        string `gorm:"index;not null;index:idx_usage_org_prov_plan,priority:2;index:idx_usage_org_prov_user,priority:2;index:idx_usage_org_prov_model_plan,priority:2"`
	ModelID           string `gorm:"index;not null;index:idx_usage_org_prov_model_plan,priority:3"`
	ProxyModelName    string `gorm:"not null"`
	ResolvedModelName string `gorm:""`      // actual model used when virtual model was resolved
	AuthTokenID       string `gorm:"index"` // empty = web session
	PromptTokens      int
	CachedTokens      int
	// CacheCreationTokens is 0 on the records stored before it.
	CacheCreationTokens int `gorm:"not null;default:0"`
	CompletionTokens    int
	TotalTokens         int
	Cost                int64  `gorm:"index:idx_usage_org_payg_cost,priority:6"` // microcents, frozen at recording time (converted to org currency)
	Currency            string `gorm:"index:idx_usage_org_payg_cost,priority:5"` // frozen from provider
	CostSource          string // "provider" or "computed", see model.CostSource
	PlanCovered         int    `gorm:"index;default:0;index:idx_usage_org_payg_cost,priority:2;index:idx_usage_org_prov_plan,priority:3;index:idx_usage_org_prov_user,priority:3;index:idx_usage_org_prov_model_plan,priority:4"` // 1 if served by a subscription provider
	ProviderCost        int64  // equivalent PAYG cost in provider currency (microcents), for plan value budgets
	// ProviderKeyID is the API key of the provider the request went through,
	// empty for the provider's own. A plan spread over several keys is metered
	// on each of them through it.
	ProviderKeyID string `gorm:"not null;default:''"`
	// Status is "ok", "interrupted", "client_gone", "write_failed" or
	// "truncated", see model.UsageStatus for what each one means and
	// usageStatus for the genai cause each maps from. It is indexed so usage
	// reports can filter the calls that ended early without scanning the
	// table; every status counts toward quotas and costs.
	Status string `gorm:"index;default:ok"`
	// RoutingUs, FirstOutputUs and UpstreamUs are the stages of
	// model.UsageTiming in microseconds, NULL for a stage the call did not
	// reach and for every record written before they were measured.
	RoutingUs     *int64
	FirstOutputUs *int64
	UpstreamUs    *int64
	// FinishReason is why the model stopped, empty when unknown.
	FinishReason string `gorm:"not null;default:''"`
	Streamed     bool   `gorm:"not null;default:false"`
	// SessionID names the conversation of the request, empty for a
	// standalone call.
	SessionID string `gorm:"not null;default:''"`
	// TraceID is the OpenTelemetry trace of the request, empty when none
	// was exported.
	TraceID string `gorm:"not null;default:''"`
}

// durationToMicros stores an optional duration, nil staying NULL.
func durationToMicros(d *time.Duration) *int64 {
	if d == nil {
		return nil
	}
	us := d.Microseconds()
	return &us
}

// microsToDuration reads back an optional duration.
func microsToDuration(us *int64) *time.Duration {
	if us == nil {
		return nil
	}
	d := time.Duration(*us) * time.Microsecond
	return &d
}

type wrappedUsageRecord struct {
	r *UsageRecord
}

func (w *wrappedUsageRecord) ID() model.UsageRecordID { return model.UsageRecordID(w.r.ID) }
func (w *wrappedUsageRecord) UserID() model.UserID    { return model.UserID(w.r.UserID) }
func (w *wrappedUsageRecord) ApplicationID() model.ApplicationID {
	return model.ApplicationID(w.r.ApplicationID)
}
func (w *wrappedUsageRecord) OrgID() model.OrgID           { return model.OrgID(w.r.OrgID) }
func (w *wrappedUsageRecord) TeamID() model.TeamID         { return model.TeamID(w.r.TeamID) }
func (w *wrappedUsageRecord) ProviderID() model.ProviderID { return model.ProviderID(w.r.ProviderID) }
func (w *wrappedUsageRecord) ModelID() model.LLMModelID    { return model.LLMModelID(w.r.ModelID) }
func (w *wrappedUsageRecord) ProxyModelName() string       { return w.r.ProxyModelName }
func (w *wrappedUsageRecord) AuthTokenID() string          { return w.r.AuthTokenID }
func (w *wrappedUsageRecord) PromptTokens() int            { return w.r.PromptTokens }
func (w *wrappedUsageRecord) CachedTokens() int            { return w.r.CachedTokens }
func (w *wrappedUsageRecord) CacheCreationTokens() int     { return w.r.CacheCreationTokens }
func (w *wrappedUsageRecord) CompletionTokens() int        { return w.r.CompletionTokens }
func (w *wrappedUsageRecord) TotalTokens() int             { return w.r.TotalTokens }
func (w *wrappedUsageRecord) Cost() int64                  { return w.r.Cost }
func (w *wrappedUsageRecord) Currency() string             { return w.r.Currency }
func (w *wrappedUsageRecord) CostSource() model.CostSource { return model.CostSource(w.r.CostSource) }
func (w *wrappedUsageRecord) ResolvedModelName() string    { return w.r.ResolvedModelName }
func (w *wrappedUsageRecord) CreatedAt() time.Time         { return w.r.CreatedAt }
func (w *wrappedUsageRecord) PlanCovered() bool            { return w.r.PlanCovered != 0 }
func (w *wrappedUsageRecord) ProviderCost() int64          { return w.r.ProviderCost }
func (w *wrappedUsageRecord) ProviderKeyID() model.ProviderKeyID {
	return model.ProviderKeyID(w.r.ProviderKeyID)
}

// Status defaults to model.UsageStatusOK for rows written before the column
// existed: they are all completed calls, the only ones recorded back then.
func (w *wrappedUsageRecord) Status() model.UsageStatus {
	if w.r.Status == "" {
		return model.UsageStatusOK
	}
	return model.UsageStatus(w.r.Status)
}

// Energy reports none: only usage_daily keeps the energy of the records.
func (w *wrappedUsageRecord) Energy() model.UsageEnergy { return model.UsageEnergy{} }

func (w *wrappedUsageRecord) Timing() model.UsageTiming {
	return model.UsageTiming{
		Routing:     microsToDuration(w.r.RoutingUs),
		FirstOutput: microsToDuration(w.r.FirstOutputUs),
		Upstream:    microsToDuration(w.r.UpstreamUs),
	}
}

func (w *wrappedUsageRecord) FinishReason() string { return w.r.FinishReason }
func (w *wrappedUsageRecord) Streamed() bool       { return w.r.Streamed }
func (w *wrappedUsageRecord) SessionID() string    { return w.r.SessionID }
func (w *wrappedUsageRecord) TraceID() string      { return w.r.TraceID }

var _ model.UsageRecord = &wrappedUsageRecord{}

func fromUsageRecord(r model.UsageRecord) *UsageRecord {
	timing := r.Timing()
	return &UsageRecord{
		RoutingUs:           durationToMicros(timing.Routing),
		FirstOutputUs:       durationToMicros(timing.FirstOutput),
		UpstreamUs:          durationToMicros(timing.Upstream),
		FinishReason:        r.FinishReason(),
		Streamed:            r.Streamed(),
		SessionID:           r.SessionID(),
		TraceID:             r.TraceID(),
		ID:                  string(r.ID()),
		UserID:              string(r.UserID()),
		ApplicationID:       string(r.ApplicationID()),
		OrgID:               string(r.OrgID()),
		TeamID:              string(r.TeamID()),
		ProviderID:          string(r.ProviderID()),
		ModelID:             string(r.ModelID()),
		ProxyModelName:      r.ProxyModelName(),
		ResolvedModelName:   r.ResolvedModelName(),
		AuthTokenID:         r.AuthTokenID(),
		PromptTokens:        r.PromptTokens(),
		CachedTokens:        r.CachedTokens(),
		CacheCreationTokens: r.CacheCreationTokens(),
		CompletionTokens:    r.CompletionTokens(),
		TotalTokens:         r.TotalTokens(),
		Cost:                r.Cost(),
		Currency:            r.Currency(),
		CostSource:          string(r.CostSource()),
		PlanCovered:         boolToInt(r.PlanCovered()),
		ProviderCost:        r.ProviderCost(),
		ProviderKeyID:       string(r.ProviderKeyID()),
		Status:              string(r.Status()),
	}
}
