package proxy

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/genai/llm"
	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
)

// poolUsageStore answers the plan sums from value totals per user and per
// key, and remembers the key of each user's last request.
type poolUsageStore struct {
	port.UsageStore

	value map[model.UserID]map[model.ProviderKeyID]int64
	last  map[model.UserID]model.ProviderKeyID
	// byKeyReads counts the reads of every key's usage at once.
	byKeyReads int
	// scopes records the scope of every plan read.
	scopes []model.PlanUsageScope
	// memos and sinces record the request memo and the window start of the
	// plan-wide reads and of the reads by key.
	memos  []*port.PlanUsageMemo
	sinces []time.Time
}

func (s *poolUsageStore) sum(scope model.PlanUsageScope, user model.UserID) int64 {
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

func (s *poolUsageStore) SumPlanUsageSince(ctx context.Context, scope model.PlanUsageScope, since time.Time) (int64, int64, error) {
	s.scopes = append(s.scopes, scope)
	s.memos, s.sinces = append(s.memos, port.PlanUsageMemoFrom(ctx)), append(s.sinces, since)
	return 0, s.sum(scope, ""), nil
}

func (s *poolUsageStore) SumUserPlanUsageSince(_ context.Context, user model.UserID, scope model.PlanUsageScope, _ time.Time) (int64, int64, error) {
	return 0, s.sum(scope, user), nil
}

// active reports whether a user consumed on a scope: the whole pool, or one
// key of it.
func (s *poolUsageStore) active(scope model.PlanUsageScope, user model.UserID) bool {
	byKey, ok := s.value[user]
	if !ok || !scope.ByKey {
		return ok
	}
	_, ok = byKey[scope.KeyID]
	return ok
}

func (s *poolUsageStore) CountActivePlanUsersSince(_ context.Context, scope model.PlanUsageScope, _ time.Time, exclude model.UserID) (int64, error) {
	var n int64
	for u := range s.value {
		if u != exclude && s.active(scope, u) {
			n++
		}
	}
	return n, nil
}

func (s *poolUsageStore) HasPlanUsageSince(_ context.Context, user model.UserID, scope model.PlanUsageScope, _ time.Time) (bool, error) {
	return s.active(scope, user), nil
}

func (s *poolUsageStore) SumPlanUsageByKeySince(ctx context.Context, scope model.PlanUsageScope, since time.Time) (map[model.ProviderKeyID]map[model.LLMModelID]port.PlanUsageTotals, error) {
	s.byKeyReads++
	s.scopes = append(s.scopes, scope)
	s.memos, s.sinces = append(s.memos, port.PlanUsageMemoFrom(ctx)), append(s.sinces, since)
	result := map[model.ProviderKeyID]map[model.LLMModelID]port.PlanUsageTotals{}
	for _, byKey := range s.value {
		for key, v := range byKey {
			if result[key] == nil {
				result[key] = map[model.LLMModelID]port.PlanUsageTotals{}
			}
			t := result[key]["kimi"]
			t.Value += v
			result[key]["kimi"] = t
		}
	}
	return result, nil
}

func (s *poolUsageStore) LastPlanUsage(_ context.Context, _ model.PlanUsageScope, user model.UserID) (port.LastPlanUsage, bool, error) {
	key, ok := s.last[user]
	return port.LastPlanUsage{Key: key}, ok, nil
}

type poolFixture struct {
	enforcer *XoloSubscriptionEnforcer
	state    *SubscriptionStateDetailed
	usage    *poolUsageStore
	provider *model.BaseProvider
	kimi     model.LLMModel
}

// newPoolFixture serves a provider holding its own key and two more, "k2"
// and "k3", each with a 10$ plan.
func newPoolFixture(t *testing.T, members int64) *poolFixture {
	t.Helper()
	p := model.NewProvider("org-1", "OpenCode Go", "openai", "https://opencode.ai/zen/go/v1", "key", "USD")
	p.SetBillingMode(model.BillingModeSubscription)
	p.SetSubscriptionPlan(&model.SubscriptionPlan{Label: "Go", Constraints: []model.PlanConstraint{{
		Kind:        model.ConstraintRollingWindow,
		Label:       "5h",
		Duration:    model.PlanDuration(5 * time.Hour),
		ValueBudget: int64Ptr(10_000_000),
	}}})
	p.SetExtraAPIKeys([]model.ProviderKey{{ID: "k2", Label: "member 2", APIKey: "key2"}, {ID: "k3", Label: "member 3", APIKey: "key3"}})

	f := &poolFixture{
		state:    NewSubscriptionState(),
		usage:    &poolUsageStore{value: map[model.UserID]map[model.ProviderKeyID]int64{}, last: map[model.UserID]model.ProviderKeyID{}},
		provider: p,
		kimi:     model.NewLLMModel(p.ID(), "org-1", "kimi", "kimi-k3", "", 0, 0),
	}
	providers := &enforcerProviderStore{provider: p, models: []model.LLMModel{f.kimi}}
	f.enforcer = NewXoloSubscriptionEnforcer(providers, f.usage, service.NewFairShareService(f.usage), f.state, &enforcerOrgStore{members: members})
	return f
}

func (f *poolFixture) consume(user model.UserID, key model.ProviderKeyID, value int64) {
	if f.usage.value[user] == nil {
		f.usage.value[user] = map[model.ProviderKeyID]int64{}
	}
	f.usage.value[user][key] += value
	f.usage.last[user] = key
}

// check runs the pre-request check for a user and returns the request, with
// the key chosen in its metadata, and the denial message, or "".
func (f *poolFixture) check(t *testing.T, user model.UserID) (*genaiProxy.ProxyRequest, string) {
	t.Helper()
	req := &genaiProxy.ProxyRequest{
		Model:    "org/kimi",
		UserID:   string(user),
		Metadata: map[string]any{MetaOrgID: "org-1", MetaModelID: string(f.kimi.ID())},
	}
	res, err := f.enforcer.PreRequest(context.Background(), req)
	if err != nil {
		t.Fatalf("PreRequest: %v", err)
	}
	if res == nil || res.Response == nil {
		return req, ""
	}
	return req, res.Response.Body.(map[string]any)["error"].(map[string]any)["message"].(string)
}

func chosenKey(t *testing.T, req *genaiProxy.ProxyRequest) model.ProviderKeyID {
	t.Helper()
	key, ok := req.Metadata[MetaProviderKey].(model.ProviderKeyID)
	if !ok {
		t.Fatal("no provider key chosen")
	}
	return key
}

func TestSubscriptionEnforcer_PoolSpreadsNewcomersOverTheKeys(t *testing.T) {
	f := newPoolFixture(t, 0)
	keys := model.ProviderKeyIDs(f.provider)

	chosen := map[model.ProviderKeyID]bool{}
	for _, user := range []model.UserID{"u1", "u2", "u3", "u4", "u5", "u6", "u7", "u8"} {
		req, msg := f.check(t, user)
		if msg != "" {
			t.Fatalf("%s denied (%q), want granted", user, msg)
		}
		key := chosenKey(t, req)
		if want := rankKeys(user, keys)[0]; key != want {
			t.Errorf("%s on %q, want %q: on an idle plan each user takes their own first key", user, key, want)
		}
		chosen[key] = true
	}
	if len(chosen) < 2 {
		t.Errorf("every newcomer landed on the same key, want them spread")
	}
}

func TestSubscriptionEnforcer_PoolKeepsAUserOnTheirKey(t *testing.T) {
	f := newPoolFixture(t, 0)
	f.consume("alice", "k2", 9_000_000)
	f.consume("bob", model.PrimaryProviderKey, 8_500_000)
	f.consume("carol", "k3", 8_500_000)

	req, msg := f.check(t, "alice")
	if msg != "" {
		t.Fatalf("alice denied (%q), want granted", msg)
	}
	if key := chosenKey(t, req); key != "k2" {
		t.Errorf("alice moved to %q, want kept on k2: it has room left, is barely fuller than the others and holds her cache", key)
	}
}

func TestSubscriptionEnforcer_PoolMovesAUserOffAKeyFarAhead(t *testing.T) {
	f := newPoolFixture(t, 0)
	f.consume("alice", model.PrimaryProviderKey, 6_000_000)
	f.consume("bob", "k2", 2_000_000)

	req, msg := f.check(t, "alice")
	if msg != "" {
		t.Fatalf("alice denied (%q), want granted", msg)
	}
	if key := chosenKey(t, req); key != "k3" {
		t.Errorf("alice kept on %q, want moved to k3: her key is 60 points ahead of the idle one", key)
	}
	fallbacks, _ := req.Metadata[metaProviderKeyFallbacks].([]model.ProviderKeyID)
	if !slices.Equal(fallbacks, []model.ProviderKeyID{"k2", model.PrimaryProviderKey}) {
		t.Errorf("fallbacks = %q, want the other keys, emptiest first", fallbacks)
	}
}

func TestSubscriptionEnforcer_PoolMovesUsersOffAKeyAFewAtATime(t *testing.T) {
	f := newPoolFixture(t, 0)
	f.provider.SetExtraAPIKeys([]model.ProviderKey{{ID: "k2", Label: "member 2", APIKey: "key2"}})

	// The users arrive on an idle pool and are placed by pickKey itself, so
	// that their margins are those of the users the placement puts on a key.
	var onPrimary []model.UserID
	for i := range 80 {
		user := model.UserID(fmt.Sprintf("u%d", i))
		req, msg := f.check(t, user)
		if msg != "" {
			t.Fatalf("%s denied (%q), want granted", user, msg)
		}
		key := chosenKey(t, req)
		f.consume(user, key, 0)
		if key == model.PrimaryProviderKey {
			onPrimary = append(onPrimary, user)
		}
	}
	if len(onPrimary) < 20 {
		t.Fatalf("%d users placed on the provider's own key, want enough to measure", len(onPrimary))
	}

	// The provider's own key then gets further and further ahead of k2.
	previous := 0
	for _, gap := range []int64{1_000_000, 1_500_000, 2_000_000, 2_500_000, 3_100_000} {
		f.usage.value["bob"] = map[model.ProviderKeyID]int64{model.PrimaryProviderKey: gap}
		moved := 0
		for _, user := range onPrimary {
			req, msg := f.check(t, user)
			if msg != "" {
				t.Fatalf("%s denied (%q), want granted", user, msg)
			}
			if chosenKey(t, req) == "k2" {
				moved++
			}
		}
		if gap == 3_100_000 {
			if moved != len(onPrimary) {
				t.Errorf("%d of %d users moved past the largest margin, want all", moved, len(onPrimary))
			}
			continue
		}
		if moved == len(onPrimary) {
			t.Errorf("every user left at a gap of %d points, want some of them only", gap/100_000)
		}
		if gap > 1_000_000 && moved <= previous {
			t.Errorf("%d users moved at a gap of %d points, %d before: want more as the gap widens", moved, gap/100_000, previous)
		}
		previous = moved
	}
}

func TestSubscriptionEnforcer_PoolMovesAUserOffAnExhaustedKey(t *testing.T) {
	f := newPoolFixture(t, 0)
	f.consume("alice", "k2", 10_000_000)
	f.consume("bob", model.PrimaryProviderKey, 5_000_000)
	f.consume("carol", "k3", 2_000_000)

	req, msg := f.check(t, "alice")
	if msg != "" {
		t.Fatalf("alice denied (%q), want granted on another key", msg)
	}
	if key := chosenKey(t, req); key != "k3" {
		t.Errorf("alice moved to %q, want k3, the key with the most room left", key)
	}
	fallbacks, _ := req.Metadata[metaProviderKeyFallbacks].([]model.ProviderKeyID)
	if !slices.Equal(fallbacks, []model.ProviderKeyID{model.PrimaryProviderKey}) {
		t.Errorf("fallbacks = %q, want the provider's own key alone: k2 is exhausted", fallbacks)
	}
}

func TestSubscriptionEnforcer_PoolDeniesWithoutNamingKeysOnceEveryKeyIsFull(t *testing.T) {
	// Every key full is the pool full, refused on the pool's budget.
	f := newPoolFixture(t, 0)
	f.consume("alice", "k2", 10_000_000)
	f.consume("bob", model.PrimaryProviderKey, 10_000_000)
	f.consume("carol", "k3", 10_000_000)

	_, msg := f.check(t, "alice")
	if msg == "" {
		t.Fatal("alice granted, want denied: every key is used up")
	}
	// The pool's budget is what the users' dashboards show; a key's is not.
	for _, leak := range []string{"k2", "k3", "member", "key", "10.00"} {
		if strings.Contains(msg, leak) {
			t.Errorf("message = %q, want nothing about keys nor their budgets (%q)", msg, leak)
		}
	}
}

func TestSubscriptionEnforcer_PoolDecidesSharesKeyByKey(t *testing.T) {
	// Alice and bob share the provider's own key: alice holds half of it, and
	// has used it. The other keys, where she has used nothing, still hold a
	// share for her.
	f := newPoolFixture(t, 2)
	f.consume("bob", model.PrimaryProviderKey, 3_000_000)
	f.consume("alice", model.PrimaryProviderKey, 5_000_000)
	f.usage.last = map[model.UserID]model.ProviderKeyID{"alice": model.PrimaryProviderKey, "bob": model.PrimaryProviderKey}

	req, msg := f.check(t, "alice")
	if msg != "" {
		t.Fatalf("alice denied (%q), want granted on a key where she has a share left", msg)
	}
	if key := chosenKey(t, req); key == model.PrimaryProviderKey {
		t.Error("alice kept on the provider's own key, want moved off it: she used her share of it")
	}
	fallbacks, _ := req.Metadata[metaProviderKeyFallbacks].([]model.ProviderKeyID)
	if slices.Contains(fallbacks, model.PrimaryProviderKey) {
		t.Errorf("fallbacks = %q, want the provider's own key left out: she used her share of it", fallbacks)
	}

	if _, msg := f.check(t, "bob"); msg != "" {
		t.Errorf("bob denied (%q), want granted: alice's usage is not his", msg)
	}
}

func TestSubscriptionEnforcer_PoolDeniesOnceTheUserUsedTheirShareOfEveryKey(t *testing.T) {
	// No key is full, but alice used her half of each.
	f := newPoolFixture(t, 2)
	for _, key := range []model.ProviderKeyID{model.PrimaryProviderKey, "k2", "k3"} {
		f.consume("bob", key, 1_000_000)
		f.consume("alice", key, 5_000_000)
	}

	_, msg := f.check(t, "alice")
	if !strings.Contains(msg, "fair-share") {
		t.Errorf("message = %q, want a fair-share denial: she used her share of every key", msg)
	}
	// The figures would be those of one key, which she cannot match with
	// anything she is shown.
	if strings.Contains(msg, "$") || strings.Contains(msg, "/") {
		t.Errorf("message = %q, want no amount of a key", msg)
	}
	if _, msg := f.check(t, "bob"); msg != "" {
		t.Errorf("bob denied (%q), want granted: alice's usage is not his", msg)
	}
}

func TestSubscriptionEnforcer_PoolGivesAShareBackWhenAKeyWindowResets(t *testing.T) {
	// Alice used her share of every key; k2's window then resets, while the
	// others' run on. Its usage leaves her count, and k2 is open to her again
	// without waiting for the other keys.
	f := newPoolFixture(t, 2)
	for _, key := range []model.ProviderKeyID{model.PrimaryProviderKey, "k2", "k3"} {
		f.consume("bob", key, 1_000_000)
		f.consume("alice", key, 5_000_000)
	}
	if _, msg := f.check(t, "alice"); !strings.Contains(msg, "fair-share") {
		t.Fatalf("message = %q, want a fair-share denial before k2 resets", msg)
	}

	delete(f.usage.value["alice"], "k2")
	delete(f.usage.value["bob"], "k2")
	req, msg := f.check(t, "alice")
	if msg != "" {
		t.Fatalf("alice denied (%q), want granted on k2, whose window reset", msg)
	}
	if key := chosenKey(t, req); key != "k2" {
		t.Errorf("alice on %q, want k2, the only key she has a share left on", key)
	}
}

func TestSubscriptionEnforcer_PoolHoldsTheShareOfAKeyToItsOwnWindow(t *testing.T) {
	// The share of a key whose window an override moves is counted in that
	// window: its users, the user's consumption and its budget's.
	f := newPoolFixture(t, 2)
	moved := time.Now().Add(-time.Hour)
	f.provider.SetExtraAPIKeys([]model.ProviderKey{
		{ID: "k2", Label: "member 2", APIKey: "key2", Overrides: map[string]model.PlanConstraintOverride{"5h": {WindowAnchor: &moved}}},
		{ID: "k3", Label: "member 3", APIKey: "key3"},
	})
	f.consume("alice", "k2", 1_000_000)

	if _, msg := f.check(t, "alice"); msg != "" {
		t.Fatalf("alice denied (%q), want granted", msg)
	}
	for _, scope := range f.usage.scopes {
		if start, ok := scope.KeyWindows["k2"]; !ok || !start.Equal(moved) {
			t.Errorf("read on %v, want k2 counted from its own window", scope.KeyWindows)
		}
	}
}

func TestSubscriptionEnforcer_PoolCoolsDownTheKeyThe429CameFrom(t *testing.T) {
	f := newPoolFixture(t, 0)
	f.consume("alice", "k2", 1_000_000)

	req, _ := f.check(t, "alice")
	req.Metadata[MetaProviderKeyUsed] = model.ProviderKeyID("k2")
	if _, err := f.enforcer.OnError(context.Background(), req, &llm.HTTPError{StatusCode: http.StatusTooManyRequests}); err != nil {
		t.Fatalf("OnError: %v", err)
	}

	if !f.state.IsKeyExhausted("org-1", f.provider.ID(), "k2", "5h", "") {
		t.Error("k2 not in cooldown")
	}
	if f.state.IsKeyExhausted("org-1", f.provider.ID(), model.PrimaryProviderKey, "5h", "") {
		t.Error("the provider's own key in cooldown, want only the key the 429 came from")
	}
	req, msg := f.check(t, "alice")
	if msg != "" {
		t.Fatalf("alice denied (%q), want moved to another key", msg)
	}
	if key := chosenKey(t, req); key == "k2" {
		t.Error("alice kept on k2, want moved off the key in cooldown")
	}
}

func TestSubscriptionEnforcer_PoolLeavesARefusedKeyAside(t *testing.T) {
	// alice's last request went through k2, which is also the emptiest key:
	// both would send her there.
	f := newPoolFixture(t, 0)
	f.consume("bob", model.PrimaryProviderKey, 6_000_000)
	f.consume("bob", "k3", 6_000_000)
	f.consume("alice", "k2", 1_000_000)

	req, _ := f.check(t, "alice")
	if key := chosenKey(t, req); key != "k2" {
		t.Fatalf("alice on %q before the refusal, want k2", key)
	}
	req.Metadata[MetaModelID] = string(f.kimi.ID())
	f.enforcer.MarkKeyRefused(context.Background(), req.Metadata, "k2", http.StatusForbidden)

	req, msg := f.check(t, "alice")
	if msg != "" {
		t.Fatalf("alice denied (%q), want moved to another key", msg)
	}
	if key := chosenKey(t, req); key == "k2" {
		t.Error("alice kept on k2, want moved off the refused key")
	}
	if fallbacks := req.Metadata[metaProviderKeyFallbacks].([]model.ProviderKeyID); slices.Contains(fallbacks, "k2") {
		t.Errorf("fallbacks = %v, want k2 left out", fallbacks)
	}
	if f.state.IsKeyExhausted("org-1", f.provider.ID(), "k2", "5h", "") {
		t.Error("k2 held exhausted, want refused only: its plan has room left")
	}
}

func TestSubscriptionEnforcer_PoolComesBackToAKeyOnceItsRefusalExpires(t *testing.T) {
	f := newPoolFixture(t, 0)
	f.consume("alice", "k2", 1_000_000)
	f.state.MarkKeyRefused("org-1", f.provider.ID(), "k2", f.kimi.RealModel(), time.Now().Add(-time.Second))

	req, _ := f.check(t, "alice")
	if key := chosenKey(t, req); key != "k2" {
		t.Errorf("alice on %q, want back on k2", key)
	}
}

func TestSubscriptionEnforcer_PoolTellsARefusalFromAUsedUpPlan(t *testing.T) {
	refuse := func(f *poolFixture, keys ...model.ProviderKeyID) {
		for _, key := range keys {
			f.state.MarkKeyRefused("org-1", f.provider.ID(), key, f.kimi.RealModel(), time.Now().Add(time.Minute))
		}
	}

	f := newPoolFixture(t, 0)
	refuse(f, model.PrimaryProviderKey, "k2", "k3")
	if _, msg := f.check(t, "alice"); !strings.Contains(msg, "refuses its requests") {
		t.Errorf("every key refused: denial = %q, want the provider's refusal", msg)
	}

	f = newPoolFixture(t, 0)
	f.consume("bob", model.PrimaryProviderKey, 10_000_000)
	refuse(f, "k2", "k3")
	if _, msg := f.check(t, "alice"); !strings.Contains(msg, "quota exceeded") {
		t.Errorf("the working key full: denial = %q, want its used up plan", msg)
	}
}

func TestSubscriptionState_ARefusalConcernsOneModel(t *testing.T) {
	s := NewSubscriptionState()
	until := time.Now().Add(time.Minute)
	s.MarkKeyRefused("org-1", "p", "k2", "kimi-k3", until)

	if got := s.KeyRefusedUntil("org-1", "p", "k2", "kimi-k3"); !got.Equal(until) {
		t.Errorf("KeyRefusedUntil(kimi-k3) = %s, want %s", got, until)
	}
	if got := s.KeyRefusedUntil("org-1", "p", "k2", ""); !got.Equal(until) {
		t.Errorf("KeyRefusedUntil(any) = %s, want %s", got, until)
	}
	for name, got := range map[string]time.Time{
		"another model":    s.KeyRefusedUntil("org-1", "p", "k2", "glm"),
		"another key":      s.KeyRefusedUntil("org-1", "p", "k3", "kimi-k3"),
		"another provider": s.KeyRefusedUntil("org-1", "q", "k2", "kimi-k3"),
	} {
		if !got.IsZero() {
			t.Errorf("%s: refused until %s, want not refused", name, got)
		}
	}
}

func TestSubscriptionEnforcer_SingleKeyProviderChoosesNoKey(t *testing.T) {
	f := newEnforcerFixture(t, perModelConstraint("5h", 3_000_000, nil))

	req := f.request(f.kimi)
	if _, err := f.enforcer.PreRequest(context.Background(), req); err != nil {
		t.Fatalf("PreRequest: %v", err)
	}
	if _, ok := req.Metadata[MetaProviderKey]; ok {
		t.Error("a key was chosen for a provider holding its own key alone")
	}
}

func TestSubscriptionEnforcer_PoolDeniesWithoutNamingKeysWhenNoKeyHasRoom(t *testing.T) {
	// 26$ of the 30$ pool, but no key with room left for a request: refused on
	// the keys, whose budgets the message does not give.
	f := newPoolFixture(t, 0)
	f.consume("alice", "k2", 10_000_000)
	f.consume("bob", model.PrimaryProviderKey, 10_000_000)
	f.consume("carol", "k3", 6_000_000)
	f.state.MarkExhausted("org-1", f.provider.ID(), "k3", "5h", "", time.Now().Add(time.Hour))

	_, msg := f.check(t, "alice")
	if msg == "" {
		t.Fatal("alice granted, want denied: no key has room left")
	}
	for _, leak := range []string{"k2", "k3", "member", "key", "$"} {
		if strings.Contains(msg, leak) {
			t.Errorf("message = %q, want nothing about keys nor their budgets (%q)", msg, leak)
		}
	}
}

// rankKeys orders the keys of a pool for one user, the order keys with as
// much room left are picked in.
func rankKeys(userID model.UserID, keys []model.ProviderKeyID) []model.ProviderKeyID {
	ranked := slices.Clone(keys)
	slices.SortStableFunc(ranked, func(a, b model.ProviderKeyID) int {
		return cmp.Compare(model.KeyAffinity(userID, a), model.KeyAffinity(userID, b))
	})
	return ranked
}

func TestSubscriptionEnforcer_PoolReadsEveryKeyAtOnce(t *testing.T) {
	f := newPoolFixture(t, 0)
	f.consume("alice", "k2", 10_000_000)

	if _, msg := f.check(t, "alice"); msg != "" {
		t.Fatalf("alice denied (%q), want granted on another key", msg)
	}
	if f.usage.byKeyReads != 1 {
		t.Errorf("%d reads of the keys' usage, want 1 for the plan's one window whatever the number of keys", f.usage.byKeyReads)
	}
}

func TestSubscriptionEnforcer_PoolLeavesFullKeysOutOfTheFallbacks(t *testing.T) {
	f := newPoolFixture(t, 0)
	f.consume("alice", "k2", 1_000_000)
	f.consume("bob", model.PrimaryProviderKey, 10_000_000)
	f.consume("carol", "k3", 3_000_000)

	req, msg := f.check(t, "alice")
	if msg != "" {
		t.Fatalf("alice denied (%q), want granted", msg)
	}
	if key := chosenKey(t, req); key != "k2" {
		t.Errorf("alice on %q, want kept on k2", key)
	}
	fallbacks, _ := req.Metadata[metaProviderKeyFallbacks].([]model.ProviderKeyID)
	if !slices.Equal(fallbacks, []model.ProviderKeyID{"k3"}) {
		t.Errorf("fallbacks = %q, want k3 alone: the provider's own key is used up", fallbacks)
	}
}

func TestSubscriptionEnforcer_PoolHoldsEachKeyToItsOwnBudget(t *testing.T) {
	f := newPoolFixture(t, 0)
	larger := int64(20_000_000)
	f.provider.SetExtraAPIKeys([]model.ProviderKey{
		{ID: "k2", Label: "member 2", APIKey: "key2", Overrides: map[string]model.PlanConstraintOverride{"5h": {ValueBudget: &larger}}},
		{ID: "k3", Label: "member 3", APIKey: "key3"},
	})
	f.consume("alice", "k2", 15_000_000)
	f.consume("bob", model.PrimaryProviderKey, 10_000_000)
	f.consume("carol", "k3", 10_000_000)

	req, msg := f.check(t, "alice")
	if msg != "" {
		t.Fatalf("alice denied (%q), want granted: k2 holds 20$, 5$ of which are left", msg)
	}
	if key := chosenKey(t, req); key != "k2" {
		t.Errorf("alice on %q, want k2, the only key with room left", key)
	}

	f.consume("alice", "k2", 5_000_000)
	if _, msg := f.check(t, "alice"); msg == "" {
		t.Error("alice granted, want denied: every key, k2's 20$ included, is used up")
	}
}

func TestSubscriptionEnforcer_PoolCountsAMovedKeyInItsOwnWindow(t *testing.T) {
	f := newPoolFixture(t, 0)
	moved := time.Now().Add(-time.Hour)
	f.provider.SetExtraAPIKeys([]model.ProviderKey{
		{ID: "k2", Label: "member 2", APIKey: "key2", Overrides: map[string]model.PlanConstraintOverride{"5h": {WindowAnchor: &moved}}},
		{ID: "k3", Label: "member 3", APIKey: "key3"},
	})

	if _, msg := f.check(t, "alice"); msg != "" {
		t.Fatalf("alice denied (%q), want granted", msg)
	}
	if len(f.usage.scopes) == 0 {
		t.Fatal("no plan read")
	}
	for _, scope := range f.usage.scopes {
		if start, ok := scope.KeyWindows["k2"]; !ok || !start.Equal(moved) || len(scope.KeyWindows) != 1 {
			t.Errorf("read on %v, want k2 counted from its own window, the other keys from the plan's", scope.KeyWindows)
		}
	}
}

func TestSubscriptionEnforcer_PoolSkipsTheKeysUsageOfAWindowWithoutBudget(t *testing.T) {
	f := newPoolFixture(t, 0)
	f.provider.SetSubscriptionPlan(&model.SubscriptionPlan{Label: "Go", Constraints: []model.PlanConstraint{{
		Kind: model.ConstraintRollingWindow, Label: "5h", Duration: model.PlanDuration(5 * time.Hour),
	}}})

	if _, msg := f.check(t, "alice"); msg != "" {
		t.Fatalf("alice denied (%q), want granted", msg)
	}
	if f.usage.byKeyReads != 0 {
		t.Errorf("%d reads of the keys' usage, want none: no key holds a budget on the window", f.usage.byKeyReads)
	}
}

func TestSubscriptionEnforcer_PoolHoldsKeysToABudgetSetPerModelOnly(t *testing.T) {
	// A per-model window whose budget lives in its model budgets alone.
	f := newPoolFixture(t, 0)
	kimi := int64(10_000_000)
	f.provider.SetSubscriptionPlan(&model.SubscriptionPlan{Label: "Go", Constraints: []model.PlanConstraint{{
		Kind: model.ConstraintRollingWindow, Label: "5h", Duration: model.PlanDuration(5 * time.Hour),
		Scope: model.PlanScopeModel, ModelBudgets: map[string]model.PlanBudget{"kimi-k3": {ValueBudget: &kimi}},
	}}})
	f.consume("alice", "k2", 10_000_000)

	req, msg := f.check(t, "alice")
	if msg != "" {
		t.Fatalf("alice denied (%q), want granted on another key", msg)
	}
	if key := chosenKey(t, req); key == "k2" {
		t.Error("alice kept on k2, want moved off it: kimi-k3's budget is used up there")
	}
}

// pastHerShareOfEveryKey has alice past her half of every key, each key at
// 6$ of its 10$.
func pastHerShareOfEveryKey(f *poolFixture) {
	for _, key := range []model.ProviderKeyID{model.PrimaryProviderKey, "k2", "k3"} {
		f.consume("bob", key, 500_000)
		f.consume("alice", key, 5_500_000)
	}
}

func TestSubscriptionEnforcer_ShareThresholdLetsAUserPastTheirShare(t *testing.T) {
	f := newPoolFixture(t, 2)
	pastHerShareOfEveryKey(f)

	_, msg := f.check(t, "alice")
	if !strings.Contains(msg, "fair-share") {
		t.Fatalf("message = %q, want a fair-share denial: her 5.50$ are past her share of each 10$ key", msg)
	}

	threshold := 0.7
	plan := *f.provider.SubscriptionPlan()
	plan.Constraints = slices.Clone(plan.Constraints)
	plan.Constraints[0].ShareThreshold = &threshold
	f.provider.SetSubscriptionPlan(&plan)
	if _, msg := f.check(t, "alice"); msg != "" {
		t.Errorf("alice denied (%q), want granted: every key, at 6$ of 10$, is under its 70%% threshold", msg)
	}
}

func TestSubscriptionEnforcer_OpenShareMultiplierBoundsTheOpenPlan(t *testing.T) {
	f := newPoolFixture(t, 2)
	pastHerShareOfEveryKey(f)

	// Under the 70 % threshold, but one share is all the open plan hands out:
	// alice, past hers on every key, stays refused.
	threshold, multiplier := 0.7, 1.0
	plan := *f.provider.SubscriptionPlan()
	plan.Constraints = slices.Clone(plan.Constraints)
	plan.Constraints[0].ShareThreshold = &threshold
	plan.Constraints[0].OpenShareMultiplier = &multiplier
	f.provider.SetSubscriptionPlan(&plan)
	if _, msg := f.check(t, "alice"); !strings.Contains(msg, "fair-share") {
		t.Errorf("message = %q, want a fair-share denial: the open plan is bounded at one share", msg)
	}
}

// The reads of one request share the memo of that request, opened for its
// user, and the same window start, even on a sliding window: the store then
// reads the window once for the plan's total and for the split over the keys
// (#236).
func TestSubscriptionEnforcer_ReadsOfARequestShareItsMemo(t *testing.T) {
	f := newPoolFixture(t, 3)
	f.consume("alice", "k2", 1_000_000)

	if _, msg := f.check(t, "alice"); msg != "" {
		t.Fatalf("alice denied (%q), want granted", msg)
	}
	if len(f.usage.memos) < 2 {
		t.Fatalf("expected the plan-wide read and the read by key, got %d reads", len(f.usage.memos))
	}
	for i, memo := range f.usage.memos {
		if memo == nil || memo != f.usage.memos[0] {
			t.Fatalf("read %d did not get the request's memo", i)
		}
		if !f.usage.sinces[i].Equal(f.usage.sinces[0]) {
			t.Errorf("read %d starts its window at %s, the first at %s", i, f.usage.sinces[i], f.usage.sinces[0])
		}
	}
	if f.usage.memos[0].UserID != "alice" {
		t.Errorf("memo opened for %q, want alice", f.usage.memos[0].UserID)
	}

	// The next request reads afresh: a memo lives as long as its request.
	first := f.usage.memos[0]
	f.usage.memos = nil
	f.check(t, "alice")
	if len(f.usage.memos) == 0 || f.usage.memos[0] == first {
		t.Error("the next request reused the memo of the previous one")
	}
}

func TestSubscriptionState_ExhaustedUntilTheFirstKeyComesOut(t *testing.T) {
	now := time.Now()
	s := NewSubscriptionState()
	keys := []model.ProviderKeyID{model.PrimaryProviderKey, "k2"}
	s.MarkExhausted("org-1", "p1", model.PrimaryProviderKey, "5h", "", now.Add(time.Hour))
	if until := s.ExhaustedUntil("org-1", "p1", keys, "5h", ""); !until.IsZero() {
		t.Errorf("ExhaustedUntil = %s, want zero: k2 is not in cooldown", until)
	}
	s.MarkExhausted("org-1", "p1", "k2", "5h", "", now.Add(time.Minute))
	if until := s.ExhaustedUntil("org-1", "p1", keys, "5h", ""); !until.Equal(now.Add(time.Minute)) {
		t.Errorf("ExhaustedUntil = %s, want k2's, the first to come out, %s", until, now.Add(time.Minute))
	}
}
