package service

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// PersonalSubscriptionUsageProviders are the provider reads of
// PersonalSubscriptionUsage.
type PersonalSubscriptionUsageProviders interface {
	ListProviders(ctx context.Context, orgID model.OrgID) ([]model.Provider, error)
	ListLLMModels(ctx context.Context, orgID model.OrgID) ([]model.LLMModel, error)
}

// PersonalSubscriptionUsageMembers counts the members of an organization.
type PersonalSubscriptionUsageMembers interface {
	ListOrgMembers(ctx context.Context, orgID model.OrgID, opts port.ListOrgMembersOptions) ([]model.Membership, int64, error)
}

// PersonalSubscriptionUsage measures a user's own consumption of the
// subscription plans of an organization's providers, against the share the
// subscription enforcer grants them: the personal dashboard's gauges and the
// personal usage API read it alike.
type PersonalSubscriptionUsage struct {
	providers PersonalSubscriptionUsageProviders
	members   PersonalSubscriptionUsageMembers
	usage     port.UsageStore
	// monitor and fairShare are optional: without the monitor no gauge is
	// marked exhausted nor counts requests in flight, without fairShare the
	// budgets are the static division by the member count.
	monitor   port.SubscriptionMonitor
	fairShare *FairShareService
}

// NewPersonalSubscriptionUsage measures the subscription usage from these
// stores. monitor and fairShare may be nil.
func NewPersonalSubscriptionUsage(providers PersonalSubscriptionUsageProviders, members PersonalSubscriptionUsageMembers, usage port.UsageStore, monitor port.SubscriptionMonitor, fairShare *FairShareService) *PersonalSubscriptionUsage {
	return &PersonalSubscriptionUsage{providers: providers, members: members, usage: usage, monitor: monitor, fairShare: fairShare}
}

// PersonalProviderUsage is a user's consumption of the plan of one
// subscription-billed provider: the plan, pooled when the provider spreads
// it over several keys, and one gauge per constraint, or per upstream model
// of a per-model constraint.
type PersonalProviderUsage struct {
	Provider    model.Provider
	Plan        model.SubscriptionPlan
	Constraints []model.SubscriptionConstraintUsage
}

// Measure is Usage, also telling whether every read it made succeeded: a
// figure left out or zeroed because a read failed is not to be reused.
func (s *PersonalSubscriptionUsage) Measure(ctx context.Context, orgID model.OrgID, userID model.UserID) ([]PersonalProviderUsage, bool) {
	failed := false
	usage := s.Usage(context.WithValue(ctx, measureFailuresKey{}, &failed), orgID, userID)
	return usage, !failed
}

// measureFailuresKey carries, in the context of a measurement, whether a read
// of it failed (see Measure).
type measureFailuresKey struct{}

// measureFailed reports a failed read of a measurement: logged, and marked
// for Measure. The figures it fed fall back to what is known.
func measureFailed(ctx context.Context, msg string, err slog.Attr) {
	slog.WarnContext(ctx, msg, err)
	if failed, ok := ctx.Value(measureFailuresKey{}).(*bool); ok {
		*failed = true
	}
}

// Usage builds subscription plan consumption for one org,
// scoped to a single user's personal share, and usage figures reflect only this
// user. Rolling-window budgets go through the same allocator as the enforcer, so
// the denominators shown are the ones a request is actually decided against;
// concurrency limits keep the static division by the member count. Reset
// countdowns of anchored windows are window-level and stay org-wide, those of
// a pool of keys the shown key's (see pooledUsage); the free-up hint
// of a sliding window follows the viewer's own records.
func (s *PersonalSubscriptionUsage) Usage(ctx context.Context, orgID model.OrgID, userID model.UserID) []PersonalProviderUsage {
	providers, err := s.providers.ListProviders(ctx, orgID)
	if err != nil {
		measureFailed(ctx, "could not list providers for subscription usage", slogx.Error(err))
		return nil
	}

	// Member count for fair-share division (mirrors the subscription enforcer).
	memberCount := int64(0)
	if _, count, err := s.members.ListOrgMembers(ctx, orgID, port.ListOrgMembersOptions{}); err != nil {
		measureFailed(ctx, "could not count org members for fair-share usage", slogx.Error(err))
	} else {
		memberCount = count
	}

	now := time.Now()
	var result []PersonalProviderUsage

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

		pu := PersonalProviderUsage{
			Provider:    p,
			Plan:        *plan,
			Constraints: make([]model.SubscriptionConstraintUsage, 0, len(plan.Constraints)),
		}

		providerScope := model.PlanUsageScope{OrgID: orgID, ProviderID: p.ID()}
		var models []model.LLMModel
		if plan.HasPerModelConstraint() || plan.HasSharedConstraint() {
			if models, err = s.providers.ListLLMModels(ctx, orgID); err != nil {
				measureFailed(ctx, "could not list models for per-model plan usage", slogx.Error(err))
			}
		}

		if len(keys) > 1 {
			pu.Constraints = s.pooledUsage(ctx, p, plan, keys, models, userID, memberCount, now)
		} else {
			for _, c := range plan.Constraints {
				pu.Constraints = append(pu.Constraints, s.constraintUsage(ctx, p, c, providerScope, keys, models, userID, memberCount, now)...)
			}
		}

		result = append(result, pu)
	}

	return result
}

// constraintUsage returns the viewer's gauges of one constraint of a
// provider's plan on a plan scope: the whole provider, or one key of a pool.
// keys are the keys the scope covers, whose cooldowns mark the gauges
// exhausted.
func (s *PersonalSubscriptionUsage) constraintUsage(
	ctx context.Context,
	p model.Provider,
	c model.PlanConstraint,
	scope model.PlanUsageScope,
	keys []model.ProviderKeyID,
	models []model.LLMModel,
	userID model.UserID,
	memberCount int64,
	now time.Time,
) []model.SubscriptionConstraintUsage {
	// The keys whose window an override moves are counted in it.
	scope.KeyWindows = model.KeyWindows(p, c.Label, now)
	if c.PerModel() {
		return s.perModelUsage(ctx, c, scope, keys, models, userID, memberCount, now)
	}

	// Fall back to the static share; rolling windows below replace it with
	// the allowance the enforcer actually grants right now.
	cu := model.SubscriptionConstraintUsage{Constraint: fairShareConstraint(c, memberCount)}

	switch c.Kind {
	case model.ConstraintRollingWindow:
		s.fillRollingWindowUsage(ctx, &cu, c, scope, models, userID, memberCount, now)
		if s.monitor != nil && scope.ByKey {
			// On one key of a pool, a cooldown closes the key to the viewer.
			// One read, so that a cooldown ending in between cannot leave
			// the gauge exhausted with no end.
			cu.ExhaustedUntil = s.monitor.ExhaustedUntil(scope.OrgID, p.ID(), keys, c.Label, "")
			cu.Exhausted = !cu.ExhaustedUntil.IsZero()
		}

	case model.ConstraintConcurrency:
		if s.monitor != nil {
			cu.InFlight = s.monitor.CurrentUserInFlight(scope.OrgID, p.ID(), userID)
			if c.MaxConcurrent != nil {
				cu.Exhausted = s.monitor.IsExhausted(scope.OrgID, p.ID(), keys, c.Label, "")
			}
		}
	}

	return []model.SubscriptionConstraintUsage{cu}
}

// pooledUsage returns the viewer's gauges of a plan a provider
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
func (s *PersonalSubscriptionUsage) pooledUsage(
	ctx context.Context,
	p model.Provider,
	pooled *model.SubscriptionPlan,
	keys []model.ProviderKeyID,
	models []model.LLMModel,
	userID model.UserID,
	memberCount int64,
	now time.Time,
) []model.SubscriptionConstraintUsage {
	// The keys' reads of one window share one read of it, as a proxied
	// request's; a key whose window an override moves reads its own.
	ctx = port.WithPlanUsageMemo(ctx, userID)

	// The key and the model of the viewer's last request: the enforcer keeps
	// them on that key, and the dashboard measures a per-model window for
	// that model. Not fatal: they are then shown the key a newcomer gets.
	last, hasLast, err := s.usage.LastPlanUsage(ctx, model.PlanUsageScope{OrgID: p.OrgID(), ProviderID: p.ID()}, userID)
	if err != nil {
		measureFailed(ctx, "could not read the user's last provider key", slogx.Error(err))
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

	gauges := make([]keyGauges, len(keys))
	for k, key := range keys {
		scope := model.PlanUsageScope{OrgID: p.OrgID(), ProviderID: p.ID(), ByKey: true, KeyID: key}
		kp := model.KeyPlan(p, key)
		gauges[k].constraints = make([][]model.SubscriptionConstraintUsage, len(kp.Constraints))
		for i, c := range kp.Constraints {
			if c.Kind == model.ConstraintConcurrency {
				continue
			}
			rows := s.constraintUsage(ctx, p, c, scope, []model.ProviderKeyID{key}, models, userID, memberCount, now)
			gauges[k].constraints[i] = rows
			gauges[k].measure(rows, now)
		}
		if s.monitor != nil {
			lastUpstream := ""
			if lastModel != nil {
				lastUpstream = lastModel.RealModel()
			}
			if until := s.monitor.KeyRefusedUntil(p.OrgID(), p.ID(), key, lastUpstream); !until.IsZero() {
				gauges[k].closed = true
				gauges[k].freeAt = latest(gauges[k].freeAt, until)
			}
		}
		gauges[k].keyFill = s.keyPlanFill(ctx, p, kp, key, models, lastModel, now)
	}
	shown := pickShownKey(gauges, keys, userID, last.Key, hasLast)

	result := make([]model.SubscriptionConstraintUsage, 0, len(pooled.Constraints))
	for i, c := range pooled.Constraints {
		if c.Kind == model.ConstraintConcurrency {
			scope := model.PlanUsageScope{OrgID: p.OrgID(), ProviderID: p.ID()}
			result = append(result, s.constraintUsage(ctx, p, c, scope, keys, models, userID, memberCount, now)...)
			continue
		}
		result = append(result, gauges[shown].constraints[i]...)
	}
	return result
}

// keyGauges are the viewer's gauges of one key of a pool, per
// constraint of its plan, and how much room they leave the viewer.
type keyGauges struct {
	constraints [][]model.SubscriptionConstraintUsage
	// keyFill is how much of its own plan the key consumed, all users
	// together: the enforcer ranks the keys by it.
	keyFill float64
	// closed reports that a constraint is used up or in cooldown, or that the
	// provider refuses the key: the key is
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
func (g *keyGauges) measure(rows []model.SubscriptionConstraintUsage, now time.Time) {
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
func (s *PersonalSubscriptionUsage) keyPlanFill(ctx context.Context, p model.Provider, kp *model.SubscriptionPlan, key model.ProviderKeyID, models []model.LLMModel, lastModel model.LLMModel, now time.Time) float64 {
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
		usage, err := s.readPlanUsage(ctx, c, scope, models, "", c.CurrentWindowStart(now))
		if err != nil {
			measureFailed(ctx, "could not sum a pooled key's plan usage", slogx.Error(err))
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
func gaugeFill(cu model.SubscriptionConstraintUsage) float64 {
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
func gaugeFreeAt(cu model.SubscriptionConstraintUsage, now time.Time) (time.Time, bool) {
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

// pickShownKey returns the index of the key whose gauges the viewer is
// shown: among the keys open to them, the one the enforcer sends their next
// request to (model.OrderPoolKeys), last being the key their latest request
// went through; when every key is closed to them, the one that frees up
// first, a key whose freeing is unknown last.
func pickShownKey(gauges []keyGauges, keys []model.ProviderKeyID, userID model.UserID, last model.ProviderKeyID, hasLast bool) int {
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

// fillRollingWindowUsage fills the viewer's gauge of a rolling-window
// constraint on a plan scope: the whole provider, or one upstream model.
// models are the organization's, from which a shared constraint weighs each
// model consumed.
func (s *PersonalSubscriptionUsage) fillRollingWindowUsage(
	ctx context.Context,
	cu *model.SubscriptionConstraintUsage,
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
	var planUsage *PlanUsage
	planUsageFailed := false
	if fairShareApplies(s.fairShare, c, userID, memberCount) {
		if usage, sumErr := s.readPlanUsage(ctx, c, scope, models, "", since); sumErr != nil {
			measureFailed(ctx, "could not sum org plan usage", slogx.Error(sumErr))
			planUsageFailed = true
		} else {
			planUsage = usage
		}
	}
	// A shared constraint weighs each model by its own budget, which the
	// allocator's plain sum cannot: the viewer's figures are weighed here and
	// handed to it.
	var userUsage *PlanUsage
	if c.Shared() {
		if usage, sumErr := s.readPlanUsage(ctx, c, scope, models, userID, since); sumErr != nil {
			measureFailed(ctx, "could not sum user plan usage", slogx.Error(sumErr))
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
	if planUsageFailed || sharedFailed || !applyFairShare(ctx, s.fairShare, cu, c, scope, userID, memberCount, now, planUsage, userUsage) {
		// A shared constraint whose weighed read failed shows nothing: the
		// plain sum would show figures the constraint does not count.
		if !c.Shared() {
			if usage, sumErr := s.readPlanUsage(ctx, c, scope, models, userID, since); sumErr != nil {
				measureFailed(ctx, "could not sum user plan usage", slogx.Error(sumErr))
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
	if oldest, oldestErr := s.usage.EarliestPlanUsageSince(ctx, scope, userID, since); oldestErr != nil {
		measureFailed(ctx, "could not get earliest user plan usage", slogx.Error(oldestErr))
	} else {
		cu.OldestUsage = oldest
	}
}

// readPlanUsage reads the consumption a constraint counts since the start
// of its window, for the whole plan or, when userID is set, for one user. A
// shared constraint reads it per model to weigh each by its own budget.
func (s *PersonalSubscriptionUsage) readPlanUsage(ctx context.Context, c model.PlanConstraint, scope model.PlanUsageScope, models []model.LLMModel, userID model.UserID, since time.Time) (*PlanUsage, error) {
	if !c.Shared() {
		var (
			tokens, value int64
			err           error
		)
		if userID == "" {
			tokens, value, err = s.usage.SumPlanUsageSince(ctx, scope, since)
		} else {
			tokens, value, err = s.usage.SumUserPlanUsageSince(ctx, userID, scope, since)
		}
		if err != nil {
			return nil, err
		}
		return &PlanUsage{Tokens: tokens, Value: value}, nil
	}
	byModel, err := s.usage.SumPlanUsageByModelSince(ctx, scope, userID, since)
	if err != nil {
		return nil, err
	}
	weighed := WeighSharedPlanUsage(c, models, byModel)
	return &weighed, nil
}

// perModelUsage expands a per-model constraint into one gauge per
// upstream model the viewer consumed in the current window, each with the
// viewer's share of that model's budget. When the viewer used none, a single
// row says so.
func (s *PersonalSubscriptionUsage) perModelUsage(
	ctx context.Context,
	c model.PlanConstraint,
	providerScope model.PlanUsageScope,
	keys []model.ProviderKeyID,
	models []model.LLMModel,
	userID model.UserID,
	memberCount int64,
	now time.Time,
) []model.SubscriptionConstraintUsage {
	idle := model.SubscriptionConstraintUsage{Constraint: c, Anchored: c.IsAnchored(), ResetAt: c.NextResetAt(now)}
	if c.Duration.Duration() <= 0 || userID == "" {
		return []model.SubscriptionConstraintUsage{idle}
	}

	byModel, err := s.usage.SumPlanUsageByModelSince(ctx, providerScope, userID, c.CurrentWindowStart(now))
	if err != nil {
		measureFailed(ctx, "could not sum per-model plan usage", slogx.Error(err))
		return []model.SubscriptionConstraintUsage{idle}
	}

	upstream := GroupPlanUsageByUpstreamModel(models, providerScope.ProviderID, byModel)
	if len(upstream) == 0 {
		return []model.SubscriptionConstraintUsage{idle}
	}

	result := make([]model.SubscriptionConstraintUsage, 0, len(upstream))
	for _, um := range upstream {
		mc := c.ForModel(um.UpstreamModel)
		cu := model.SubscriptionConstraintUsage{Constraint: fairShareConstraint(mc, memberCount), UpstreamModel: um.UpstreamModel}
		scope := providerScope
		scope.ModelIDs = um.ModelIDs
		s.fillRollingWindowUsage(ctx, &cu, mc, scope, models, userID, memberCount, now)
		if s.monitor != nil {
			cu.ExhaustedUntil = s.monitor.ExhaustedUntil(providerScope.OrgID, providerScope.ProviderID, keys, c.Label, um.UpstreamModel)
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
func fairShareApplies(fairShare *FairShareService, c model.PlanConstraint, userID model.UserID, memberCount int64) bool {
	return fairShare != nil && memberCount > 0 && userID != "" && (c.TokenBudget != nil || c.ValueBudget != nil)
}

// applyFairShare replaces a constraint's budgets with the allowance the
// subscription enforcer grants the viewer right now, and records how each was
// produced. Any failure degrades to the static budget/members share, exactly as
// the enforcer does — a dashboard promising more than the enforcer allows is
// worse than one showing a conservative figure.
func applyFairShare(
	ctx context.Context,
	fairShare *FairShareService,
	cu *model.SubscriptionConstraintUsage,
	c model.PlanConstraint,
	scope model.PlanUsageScope,
	userID model.UserID,
	memberCount int64,
	now time.Time,
	planUsage *PlanUsage,
	userUsage *PlanUsage,
) bool {
	if !fairShareApplies(fairShare, c, userID, memberCount) {
		return false
	}

	share, err := fairShare.Resolve(ctx, FairShareRequest{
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
		measureFailed(ctx, "could not resolve fair-share denominators", slogx.Error(err))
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
