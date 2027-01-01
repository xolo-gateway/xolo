package service

import (
	"context"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// pooledPlanUsageStore answers the plan sums from value totals per user and
// per key of a pool.
type pooledPlanUsageStore struct {
	port.UsageStore

	value map[model.UserID]map[model.ProviderKeyID]int64
	// last is the key each user's latest request went through.
	last map[model.UserID]model.ProviderKeyID
}

func (s *pooledPlanUsageStore) LastPlanUsage(_ context.Context, _ model.PlanUsageScope, user model.UserID) (port.LastPlanUsage, bool, error) {
	key, ok := s.last[user]
	return port.LastPlanUsage{Key: key}, ok, nil
}

func (s *pooledPlanUsageStore) sum(scope model.PlanUsageScope, user model.UserID) int64 {
	var total int64
	for u, byKey := range s.value {
		if user != "" && u != user {
			continue
		}
		for key, v := range byKey {
			if !scope.ByKey || key == scope.KeyID {
				total += v
			}
		}
	}
	return total
}

func (s *pooledPlanUsageStore) active(scope model.PlanUsageScope, user model.UserID) bool {
	byKey, ok := s.value[user]
	if !ok || !scope.ByKey {
		return ok
	}
	_, ok = byKey[scope.KeyID]
	return ok
}

func (s *pooledPlanUsageStore) SumPlanUsageSince(_ context.Context, scope model.PlanUsageScope, _ time.Time) (int64, int64, error) {
	return 0, s.sum(scope, ""), nil
}

func (s *pooledPlanUsageStore) SumUserPlanUsageSince(_ context.Context, user model.UserID, scope model.PlanUsageScope, _ time.Time) (int64, int64, error) {
	return 0, s.sum(scope, user), nil
}

func (s *pooledPlanUsageStore) CountActivePlanUsersSince(_ context.Context, scope model.PlanUsageScope, _ time.Time, exclude model.UserID) (int64, error) {
	var n int64
	for u := range s.value {
		if u != exclude && s.active(scope, u) {
			n++
		}
	}
	return n, nil
}

func (s *pooledPlanUsageStore) HasPlanUsageSince(_ context.Context, user model.UserID, scope model.PlanUsageScope, _ time.Time) (bool, error) {
	return s.active(scope, user), nil
}

func (s *pooledPlanUsageStore) EarliestPlanUsageSince(context.Context, model.PlanUsageScope, model.UserID, time.Time) (time.Time, error) {
	return time.Time{}, nil
}

// newPooledDashboardFixture serves a provider holding its own key and "k2",
// with a 10$ monthly window: the plan's window opened a day ago, k2's ten
// days ago.
func newPooledDashboardFixture(t *testing.T, now time.Time) (*PersonalSubscriptionUsage, *pooledPlanUsageStore, *model.BaseProvider) {
	t.Helper()
	planAnchor, keyAnchor := now.Add(-24*time.Hour), now.Add(-240*time.Hour)
	p := model.NewProvider("org-1", "OpenCode", "openai", "https://opencode.ai/zen/go/v1", "key", "USD")
	p.SetBillingMode(model.BillingModeSubscription)
	p.SetSubscriptionPlan(&model.SubscriptionPlan{Label: "Go", Constraints: []model.PlanConstraint{{
		Kind:         model.ConstraintRollingWindow,
		Label:        "Mois",
		Duration:     model.PlanDuration(720 * time.Hour),
		ValueBudget:  int64Ptr(10_000_000),
		WindowAnchor: &planAnchor,
	}}})
	p.SetExtraAPIKeys([]model.ProviderKey{{ID: "k2", Label: "member 2", APIKey: "key2",
		Overrides: map[string]model.PlanConstraintOverride{"Mois": {WindowAnchor: &keyAnchor}}}})

	store := &pooledPlanUsageStore{value: map[model.UserID]map[model.ProviderKeyID]int64{}, last: map[model.UserID]model.ProviderKeyID{}}
	h := &PersonalSubscriptionUsage{usage: store, fairShare: NewFairShareService(store)}
	return h, store, p
}

func int64Ptr(v int64) *int64 { return &v }

func pooledGauges(t *testing.T, h *PersonalSubscriptionUsage, p *model.BaseProvider, now time.Time) (int64, time.Time) {
	t.Helper()
	rows := h.pooledUsage(context.Background(), p, model.PooledPlan(p), model.ProviderKeyIDs(p), nil, "alice", 2, now)
	if len(rows) != 1 {
		t.Fatalf("%d gauges, want one for the plan's one window", len(rows))
	}
	return rows[0].ValueUsed, rows[0].ResetAt
}

func TestPooledDashboardUsage_ShowsTheKeyTheViewerHasRoomOn(t *testing.T) {
	// Alice used her share of k2, whose window runs on; the provider's own
	// key, whose window just reset, holds hers whole.
	now := time.Now()
	h, store, p := newPooledDashboardFixture(t, now)
	store.value["alice"] = map[model.ProviderKeyID]int64{"k2": 6_000_000}
	store.value["bob"] = map[model.ProviderKeyID]int64{"k2": 1_000_000}

	used, reset := pooledGauges(t, h, p, now)
	if used != 0 {
		t.Errorf("ValueUsed = %d, want 0: the gauges of the key she has room on", used)
	}
	if want := now.Add(-24 * time.Hour).Add(720 * time.Hour); !reset.Equal(want) {
		t.Errorf("ResetAt = %s, want the provider's own window, %s", reset, want)
	}
}

func TestPooledDashboardUsage_ShowsTheKeyTheViewerIsKeptOn(t *testing.T) {
	// Alice's requests go through the provider's own key, 10 % full, which the
	// enforcer keeps her on to keep her prompt cache: her gauges are that
	// key's, not those of k2, emptier but where she consumed nothing.
	now := time.Now()
	h, store, p := newPooledDashboardFixture(t, now)
	store.value["alice"] = map[model.ProviderKeyID]int64{model.PrimaryProviderKey: 1_000_000}
	store.last["alice"] = model.PrimaryProviderKey

	if used, _ := pooledGauges(t, h, p, now); used != 1_000_000 {
		t.Errorf("ValueUsed = %d, want 1000000: the gauges of the key her requests go through", used)
	}
}

func TestPooledDashboardUsage_ShowsTheKeyTheViewerIsMovedTo(t *testing.T) {
	// The provider's own key got 40 % full, past any user's margin over the
	// empty k2: the enforcer moves alice to k2, and so does the dashboard.
	now := time.Now()
	h, store, p := newPooledDashboardFixture(t, now)
	store.value["alice"] = map[model.ProviderKeyID]int64{model.PrimaryProviderKey: 1_000_000}
	store.value["bob"] = map[model.ProviderKeyID]int64{model.PrimaryProviderKey: 3_000_000}
	store.last["alice"] = model.PrimaryProviderKey

	if used, _ := pooledGauges(t, h, p, now); used != 0 {
		t.Errorf("ValueUsed = %d, want 0: the gauges of k2, the key she is moved to", used)
	}
}

func TestPooledDashboardUsage_ShowsTheKeyThatFreesUpFirst(t *testing.T) {
	// Alice used her share of both keys: she gets room back when k2's window,
	// opened ten days ago, resets, long before the plan's.
	now := time.Now()
	h, store, p := newPooledDashboardFixture(t, now)
	store.value["alice"] = map[model.ProviderKeyID]int64{model.PrimaryProviderKey: 6_000_000, "k2": 7_000_000}
	store.value["bob"] = map[model.ProviderKeyID]int64{model.PrimaryProviderKey: 1_000_000, "k2": 1_000_000}

	used, reset := pooledGauges(t, h, p, now)
	if used != 7_000_000 {
		t.Errorf("ValueUsed = %d, want k2's 7000000", used)
	}
	if want := now.Add(-240 * time.Hour).Add(720 * time.Hour); !reset.Equal(want) {
		t.Errorf("ResetAt = %s, want k2's window, %s, when she gets room back", reset, want)
	}
}

// cooldownMonitor holds keys of a pool in cooldown until a time each.
type cooldownMonitor struct {
	port.SubscriptionMonitor

	until map[model.ProviderKeyID]time.Time
	// refused are the keys the provider refuses until a time each.
	refused map[model.ProviderKeyID]time.Time
}

func (m *cooldownMonitor) KeyRefusedUntil(_ model.OrgID, _ model.ProviderID, key model.ProviderKeyID, _ string) time.Time {
	return m.refused[key]
}

func (m *cooldownMonitor) ExhaustedUntil(_ model.OrgID, _ model.ProviderID, keys []model.ProviderKeyID, _, _ string) time.Time {
	var first time.Time
	for _, key := range keys {
		until, ok := m.until[key]
		if !ok {
			return time.Time{}
		}
		if first.IsZero() || until.Before(first) {
			first = until
		}
	}
	return first
}

func (m *cooldownMonitor) IsExhausted(orgID model.OrgID, providerID model.ProviderID, keys []model.ProviderKeyID, label, upstreamModel string) bool {
	return !m.ExhaustedUntil(orgID, providerID, keys, label, upstreamModel).IsZero()
}

func TestPooledDashboardUsage_ShowsAKeyThatComesOutOfCooldownFirst(t *testing.T) {
	// The provider's own key holds alice's share whole but is in cooldown for
	// five minutes; she used her share of k2, whose window resets in twenty
	// days. She gets room back on the provider's own key first.
	now := time.Now()
	h, store, p := newPooledDashboardFixture(t, now)
	h.monitor = &cooldownMonitor{until: map[model.ProviderKeyID]time.Time{model.PrimaryProviderKey: now.Add(5 * time.Minute)}}
	store.value["alice"] = map[model.ProviderKeyID]int64{"k2": 6_000_000}
	store.value["bob"] = map[model.ProviderKeyID]int64{"k2": 1_000_000}

	if used, _ := pooledGauges(t, h, p, now); used != 0 {
		t.Errorf("ValueUsed = %d, want 0: the gauges of the key out of cooldown in five minutes", used)
	}
}

func TestPooledDashboardUsage_SkipsAKeyTheProviderRefuses(t *testing.T) {
	// The enforcer leaves the refused key aside, empty as it is: her next
	// request goes through k2.
	now := time.Now()
	h, store, p := newPooledDashboardFixture(t, now)
	h.monitor = &cooldownMonitor{refused: map[model.ProviderKeyID]time.Time{model.PrimaryProviderKey: now.Add(5 * time.Minute)}}
	store.value["alice"] = map[model.ProviderKeyID]int64{"k2": 1_000_000}

	if used, _ := pooledGauges(t, h, p, now); used != 1_000_000 {
		t.Errorf("ValueUsed = %d, want k2's 1000000", used)
	}
}

func TestKeyDashboardGauges_PerModelGaugesCloseTheKeyOnceEveryModelIsUsedUp(t *testing.T) {
	// The enforcer holds a request to the gauge of its own model: a key with
	// room on one model stays open, and once every model is used up it frees
	// up with the first of them.
	now := time.Now()
	gauge := func(used int64, reset time.Time) model.SubscriptionConstraintUsage {
		return model.SubscriptionConstraintUsage{
			Constraint: model.PlanConstraint{ValueBudget: int64Ptr(10)},
			ValueUsed:  used,
			Anchored:   true,
			ResetAt:    reset,
		}
	}
	soon, late := now.Add(time.Hour), now.Add(48*time.Hour)

	var open keyGauges
	open.measure([]model.SubscriptionConstraintUsage{gauge(10, late), gauge(5, late)}, now)
	if open.closed {
		t.Error("key closed, want open: one model has room left")
	}

	var closed keyGauges
	closed.measure([]model.SubscriptionConstraintUsage{gauge(10, late), gauge(10, soon)}, now)
	if !closed.closed || !closed.freeAt.Equal(soon) {
		t.Errorf("closed = %v until %s, want closed until the first model frees up, %s", closed.closed, closed.freeAt, soon)
	}
}

func TestKeyDashboardGauges_AKnownFreeingBoundsAnUnknownOne(t *testing.T) {
	// A used-up model whose freeing is unknown leaves the instant to a known
	// one: the key frees up no later than it. With none known, the instant
	// is unknown.
	now := time.Now()
	soon := now.Add(time.Hour)
	known := model.SubscriptionConstraintUsage{Constraint: model.PlanConstraint{ValueBudget: int64Ptr(10)}, ValueUsed: 10, Anchored: true, ResetAt: soon}
	unknown := model.SubscriptionConstraintUsage{Constraint: model.PlanConstraint{ValueBudget: int64Ptr(10)}, ValueUsed: 10}

	var bounded keyGauges
	bounded.measure([]model.SubscriptionConstraintUsage{unknown, known}, now)
	if bounded.freeUnknown || !bounded.freeAt.Equal(soon) {
		t.Errorf("freeAt = %s (unknown %v), want %s", bounded.freeAt, bounded.freeUnknown, soon)
	}

	var blind keyGauges
	blind.measure([]model.SubscriptionConstraintUsage{unknown}, now)
	if !blind.closed || !blind.freeUnknown {
		t.Errorf("closed = %v, unknown = %v, want a closed key with an unknown freeing", blind.closed, blind.freeUnknown)
	}
}

// A key capped at zero never reopens: the reset of its window must not rank it
// before a key whose share does free up, however late.
func TestPickDashboardKey_AZeroBudgetNeverFreesUp(t *testing.T) {
	now := time.Now()
	zero, budget := int64(0), int64(10)
	key := func(c model.PlanConstraint, used int64, reset time.Duration) keyGauges {
		var g keyGauges
		g.measure([]model.SubscriptionConstraintUsage{{
			Constraint: c, TokensUsed: used, ValueUsed: used, Anchored: true, ResetAt: now.Add(reset),
		}}, now)
		return g
	}
	usedUp := key(model.PlanConstraint{TokenBudget: &budget}, 10, 4*time.Hour)

	for name, c := range map[string]model.PlanConstraint{
		"tokens": {TokenBudget: &zero},
		"value":  {ValueBudget: &zero},
		"both":   {TokenBudget: &budget, ValueBudget: &zero},
	} {
		t.Run(name, func(t *testing.T) {
			capped := key(c, 0, time.Hour)
			if !capped.closed || !capped.freeUnknown {
				t.Errorf("closed = %v, freeUnknown = %v, want a closed key that never frees up", capped.closed, capped.freeUnknown)
			}
			if got := pickShownKey([]keyGauges{capped, usedUp}, []model.ProviderKeyID{model.PrimaryProviderKey, "k2"}, "alice", "", false); got != 1 {
				t.Errorf("shown key = %d, want the one that frees up", got)
			}
		})
	}
}

// An unused per-model constraint whose own budget is 0 still lets through the
// models with a budget of their own: its key stays open.
func TestPickDashboardKey_AZeroBaseBudgetWithModelBudgetsStaysOpen(t *testing.T) {
	now := time.Now()
	zero, five := int64(0), int64(5)
	var g keyGauges
	g.measure([]model.SubscriptionConstraintUsage{{
		Constraint: model.PlanConstraint{
			Kind: model.ConstraintRollingWindow, Scope: model.PlanScopeModel, Duration: model.PlanDuration(5 * time.Hour),
			TokenBudget: &zero, ModelBudgets: map[string]model.PlanBudget{"m": {TokenBudget: &five}},
		},
		ResetAt: now.Add(time.Hour),
	}}, now)
	if g.closed {
		t.Error("closed = true, want an open key: model m still has a budget")
	}
}

// A per-model window counts in a key's fill for the model of the viewer's
// last request, as the enforcer counts it for the requested model: a plan
// made only of per-model windows still ranks its keys by how full they are.
func TestKeyPlanFill_MeasuresAPerModelWindowForTheViewersLastModel(t *testing.T) {
	now := time.Now()
	glmBudget := int64(10_000_000)
	p := model.NewProvider("org-1", "OpenCode", "openai", "https://opencode.ai/zen/go/v1", "key", "USD")
	p.SetBillingMode(model.BillingModeSubscription)
	p.SetSubscriptionPlan(&model.SubscriptionPlan{Constraints: []model.PlanConstraint{{
		Kind:         model.ConstraintRollingWindow,
		Label:        "5h",
		Duration:     model.PlanDuration(5 * time.Hour),
		Scope:        model.PlanScopeModel,
		ModelBudgets: map[string]model.PlanBudget{"glm-5.3": {ValueBudget: &glmBudget}},
	}}})
	glm := model.NewLLMModel(p.ID(), "org-1", "glm", "glm-5.3", "", 0, 0)
	store := &pooledPlanUsageStore{value: map[model.UserID]map[model.ProviderKeyID]int64{
		"bob": {model.PrimaryProviderKey: 4_000_000},
	}}
	h := &PersonalSubscriptionUsage{usage: store}

	if fill := h.keyPlanFill(context.Background(), p, p.SubscriptionPlan(), model.PrimaryProviderKey, []model.LLMModel{glm}, glm, now); fill != 0.4 {
		t.Errorf("fill = %v, want 0.4 of the glm budget", fill)
	}
	if fill := h.keyPlanFill(context.Background(), p, p.SubscriptionPlan(), model.PrimaryProviderKey, []model.LLMModel{glm}, nil, now); fill != 0 {
		t.Errorf("fill = %v, want 0 without a last model", fill)
	}
}
