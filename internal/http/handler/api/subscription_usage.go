package api

import (
	"context"
	"time"

	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/service"
	"golang.org/x/sync/singleflight"
)

// subscriptionUsageReader measures a user's consumption of the subscription
// plans of an organization, as service.PersonalSubscriptionUsage does.
type subscriptionUsageReader interface {
	// Measure answers the gauges and whether every read they needed
	// succeeded.
	Measure(ctx context.Context, orgID model.OrgID, userID model.UserID) ([]service.PersonalProviderUsage, bool)
}

// SubscriptionUsageCacheTTL is how long the quota endpoints reuse a user's
// subscription gauges in an organization. Measuring them reads the plan
// usage of each constraint: the applications that poll the endpoints on
// behalf of their users would otherwise pay those reads on every call.
const SubscriptionUsageCacheTTL = 15 * time.Second

// subscriptionUsageMeasureTimeout bounds a measurement, which outlives the
// request that started it: a read that hangs fails it rather than holding
// every request of the pair.
const subscriptionUsageMeasureTimeout = 10 * time.Second

// subscriptionUsageCacheSize bounds the (organization, user) pairs cached.
const subscriptionUsageCacheSize = 4096

// WithSubscriptionUsage has the quota endpoints report the caller's shares
// of the subscription plans, read from usage and reused for
// SubscriptionUsageCacheTTL. Without it, they report none.
func (h *Handler) WithSubscriptionUsage(usage subscriptionUsageReader) *Handler {
	h.subscriptionUsage = &cachedSubscriptionUsage{
		usage:   usage,
		cache:   expirable.NewLRU[subscriptionUsageKey, []service.PersonalProviderUsage](subscriptionUsageCacheSize, nil, SubscriptionUsageCacheTTL),
		timeout: subscriptionUsageMeasureTimeout,
	}
	return h
}

type subscriptionUsageKey struct {
	org  model.OrgID
	user model.UserID
}

// cachedSubscriptionUsage reuses the gauges of a user in an organization for
// the cache's TTL.
type cachedSubscriptionUsage struct {
	usage subscriptionUsageReader
	cache *expirable.LRU[subscriptionUsageKey, []service.PersonalProviderUsage]
	// measures runs one measurement at a time per pair: the requests that
	// miss the cache together share it.
	measures singleflight.Group
	// timeout bounds each measurement.
	timeout time.Duration
}

// Usage returns the same slice to every reader until it expires: the readers
// only encode it, and must not change it.
//
// The measurement is shared by the requests waiting for it, so it does not
// stop when the request that started it goes away, but it stops after the
// timeout, its pending reads failed. A measurement one of
// whose reads failed is answered, the figures it could read, but not
// reused: the next request measures again. Usage tells whether the
// gauges answered are complete.
func (c *cachedSubscriptionUsage) Usage(ctx context.Context, orgID model.OrgID, userID model.UserID) ([]service.PersonalProviderUsage, bool) {
	key := subscriptionUsageKey{orgID, userID}
	if usage, ok := c.cache.Get(key); ok {
		return usage, true
	}
	measured, _, _ := c.measures.Do(string(orgID)+"\x00"+string(userID), func() (any, error) {
		measureCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.timeout)
		defer cancel()
		usage, complete := c.usage.Measure(measureCtx, orgID, userID)
		if complete {
			c.cache.Add(key, usage)
		}
		return measurement{usage, complete}, nil
	})
	m, _ := measured.(measurement)
	return m.usage, m.complete
}

// measurement is what a shared measurement answers its waiters.
type measurement struct {
	usage    []service.PersonalProviderUsage
	complete bool
}

// subscriptionQuota is the user's consumption of the plan of one
// subscription-billed provider of the organization.
type subscriptionQuota struct {
	ProviderID   string `json:"provider_id"`
	ProviderName string `json:"provider_name"`
	Plan         string `json:"plan"`
	// Currency is the provider's: the value amounts are in its microcents.
	Currency    string                   `json:"currency"`
	Constraints []subscriptionConstraint `json:"constraints"`
}

// subscriptionConstraint is the user's gauge of one constraint of a plan, or
// of one upstream model of a per-model constraint.
type subscriptionConstraint struct {
	Label string `json:"label"`
	// Kind is rolling_window or concurrency.
	Kind string `json:"kind"`
	// UpstreamModel is the model a per-model constraint's gauge is for.
	UpstreamModel string `json:"upstream_model,omitempty"`

	// The window of a rolling_window constraint.
	WindowSeconds *int64 `json:"window_seconds,omitempty"`
	// Anchored reports a fixed window, which resets as a whole at ResetsAt;
	// a sliding one frees up its oldest consumption from FreesUpFrom on.
	Anchored    bool       `json:"anchored"`
	WindowStart *time.Time `json:"window_start,omitempty"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"`
	FreesUpFrom *time.Time `json:"frees_up_from,omitempty"`
	// Tokens and Value are the user's allowance on each budget the
	// constraint sets.
	Tokens *subscriptionAllowance `json:"tokens,omitempty"`
	Value  *subscriptionAllowance `json:"value,omitempty"`
	// Allocation is the basis of the user's share, when the subscription
	// enforcer computed one.
	Allocation *subscriptionAllocation `json:"allocation,omitempty"`

	// Concurrency is the user's requests in flight on a concurrency
	// constraint.
	Concurrency *subscriptionConcurrency `json:"concurrency,omitempty"`

	// Exhausted reports that the provider refused the plan for now: requests
	// are refused until ExhaustedUntil, when known.
	Exhausted      bool       `json:"exhausted"`
	ExhaustedUntil *time.Time `json:"exhausted_until,omitempty"`
}

// subscriptionAllowance is what the user consumed of one budget of a
// constraint, and what the subscription enforcer lets them consume.
type subscriptionAllowance struct {
	Used int64 `json:"used"`
	// Budget is the user's allowance right now, Remaining what is left of it.
	Budget    int64 `json:"budget"`
	Remaining int64 `json:"remaining"`
	// Mode is the rule that produced the allowance (shared, throttled,
	// happy_hour, capped, open, open_paced); empty for the static division
	// by the member count.
	Mode string `json:"mode,omitempty"`
	// Share is the user's share, which Mode may widen; absent when unknown.
	Share *int64 `json:"share,omitempty"`
}

// subscriptionAllocation is the basis of a share: the users active in the
// window and the members of the organization.
type subscriptionAllocation struct {
	ActiveUsers int `json:"active_users"`
	MemberCount int `json:"member_count"`
	// Degraded reports that the active users could not be counted: the
	// enforcer then divides between every member, the narrower share, which
	// is the one reported.
	Degraded bool `json:"degraded"`
}

type subscriptionConcurrency struct {
	InFlight int `json:"in_flight"`
	// Max is the user's share of the concurrent requests, absent when the
	// constraint sets none.
	Max *int `json:"max,omitempty"`
}

// subscriptionQuotas reads the user's subscription gauges in the
// organization, and whether they are complete: none, complete, without
// WithSubscriptionUsage.
func (h *Handler) subscriptionQuotas(ctx context.Context, orgID model.OrgID, userID model.UserID) ([]subscriptionQuota, bool) {
	quotas := []subscriptionQuota{}
	if h.subscriptionUsage == nil {
		return quotas, true
	}
	usage, complete := h.subscriptionUsage.Usage(ctx, orgID, userID)
	for _, pu := range usage {
		q := subscriptionQuota{
			ProviderID:   string(pu.Provider.ID()),
			ProviderName: pu.Provider.Name(),
			Plan:         pu.Plan.Label,
			Currency:     pu.Provider.Currency(),
			Constraints:  make([]subscriptionConstraint, 0, len(pu.Constraints)),
		}
		for _, cu := range pu.Constraints {
			q.Constraints = append(q.Constraints, newSubscriptionConstraint(cu))
		}
		quotas = append(quotas, q)
	}
	return quotas, complete
}

func newSubscriptionConstraint(cu model.SubscriptionConstraintUsage) subscriptionConstraint {
	c := cu.Constraint
	sc := subscriptionConstraint{
		Label:          c.Label,
		Kind:           string(c.Kind),
		UpstreamModel:  cu.UpstreamModel,
		Exhausted:      cu.Exhausted,
		ExhaustedUntil: optionalTime(cu.ExhaustedUntil),
	}
	switch c.Kind {
	case model.ConstraintConcurrency:
		sc.Concurrency = &subscriptionConcurrency{InFlight: cu.InFlight, Max: c.MaxConcurrent}
	case model.ConstraintRollingWindow:
		if d := c.Duration.Duration(); d > 0 {
			seconds := int64(d / time.Second)
			sc.WindowSeconds = &seconds
		}
		sc.Anchored = cu.Anchored
		sc.WindowStart = optionalTime(cu.WindowStart)
		sc.ResetsAt = optionalTime(cu.ResetAt)
		if !cu.Anchored && !cu.OldestUsage.IsZero() {
			free := cu.OldestUsage.Add(c.Duration.Duration())
			sc.FreesUpFrom = &free
		}
		sc.Tokens = newSubscriptionAllowance(c.TokenBudget, cu.TokensUsed, cu.TokenMode, cu.TokenShare)
		sc.Value = newSubscriptionAllowance(c.ValueBudget, cu.ValueUsed, cu.ValueMode, cu.ValueShare)
		if cu.MemberCount > 0 {
			sc.Allocation = &subscriptionAllocation{ActiveUsers: cu.ActiveUsers, MemberCount: cu.MemberCount, Degraded: cu.ShareDegraded}
		}
	}
	return sc
}

func newSubscriptionAllowance(budget *int64, used int64, mode model.FairShareMode, share int64) *subscriptionAllowance {
	if budget == nil {
		return nil
	}
	a := &subscriptionAllowance{Used: used, Budget: *budget, Remaining: max(*budget-used, 0), Mode: string(mode)}
	if share > 0 {
		a.Share = &share
	}
	return a
}

func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
