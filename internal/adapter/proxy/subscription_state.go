package proxy

import (
	"sync"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

type scopeKey struct {
	orgID      model.OrgID
	providerID model.ProviderID
}

// constraintKey identifies one constraint's cooldown. upstreamModel is set for
// a per-model constraint, whose models are exhausted one by one, and empty for
// a provider-wide one. key is the API key of the provider the cooldown applies
// to: each key of a provider holds a plan of its own.
type constraintKey struct {
	scope         scopeKey
	key           model.ProviderKeyID
	label         string
	upstreamModel string
}

// refusedKey identifies the cooldown of an API key the provider refused for
// an upstream model.
type refusedKey struct {
	scope         scopeKey
	key           model.ProviderKeyID
	upstreamModel string
}

type userScopeKey struct {
	orgID      model.OrgID
	providerID model.ProviderID
	userID     model.UserID
}

type SubscriptionStateDetailed struct {
	mu             sync.Mutex
	inFlight       map[scopeKey]int
	userInFlight   map[userScopeKey]int
	exhaustedUntil map[constraintKey]time.Time
	// exhaustedPurgeAt is the size past which MarkExhausted sweeps expired
	// cooldowns.
	exhaustedPurgeAt int
	refusedUntil     map[refusedKey]time.Time
}

func NewSubscriptionState() *SubscriptionStateDetailed {
	return &SubscriptionStateDetailed{
		inFlight:         make(map[scopeKey]int),
		userInFlight:     make(map[userScopeKey]int),
		exhaustedUntil:   make(map[constraintKey]time.Time),
		exhaustedPurgeAt: minPurgeAt,
		refusedUntil:     make(map[refusedKey]time.Time),
	}
}

// IncrementInFlight atomically increments the in-flight counter and returns the new value.
func (s *SubscriptionStateDetailed) IncrementInFlight(orgID model.OrgID, providerID model.ProviderID) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := scopeKey{orgID, providerID}
	s.inFlight[k]++
	return s.inFlight[k]
}

// DecrementInFlight atomically decrements the in-flight counter (floors at 0).
func (s *SubscriptionStateDetailed) DecrementInFlight(orgID model.OrgID, providerID model.ProviderID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := scopeKey{orgID, providerID}
	if s.inFlight[k] > 0 {
		s.inFlight[k]--
	}
}

// CurrentInFlight returns the current number of in-flight requests for the scope.
func (s *SubscriptionStateDetailed) CurrentInFlight(orgID model.OrgID, providerID model.ProviderID) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inFlight[scopeKey{orgID, providerID}]
}

// IncrementUserInFlight atomically increments the per-user in-flight counter and returns the new value.
func (s *SubscriptionStateDetailed) IncrementUserInFlight(orgID model.OrgID, providerID model.ProviderID, userID model.UserID) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := userScopeKey{orgID, providerID, userID}
	s.userInFlight[k]++
	return s.userInFlight[k]
}

// DecrementUserInFlight atomically decrements the per-user in-flight counter (floors at 0).
func (s *SubscriptionStateDetailed) DecrementUserInFlight(orgID model.OrgID, providerID model.ProviderID, userID model.UserID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := userScopeKey{orgID, providerID, userID}
	if s.userInFlight[k] > 0 {
		s.userInFlight[k]--
	}
}

// CurrentUserInFlight returns the per-user in-flight count for the given scope.
func (s *SubscriptionStateDetailed) CurrentUserInFlight(orgID model.OrgID, providerID model.ProviderID, userID model.UserID) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.userInFlight[userScopeKey{orgID, providerID, userID}]
}

// MarkExhausted sets a cooldown for a specific constraint label of one API key
// of the provider until the given time. upstreamModel names the model of a
// per-model constraint, empty for a provider-wide one.
func (s *SubscriptionStateDetailed) MarkExhausted(orgID model.OrgID, providerID model.ProviderID, key model.ProviderKeyID, label, upstreamModel string, until time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// An expired cooldown is otherwise only dropped when its key is checked
	// again, and per-model cooldowns of models nobody requests any more never
	// are. Sweeping once the map outgrows its last sweep keeps the cost
	// amortised over the insertions.
	if len(s.exhaustedUntil) >= s.exhaustedPurgeAt {
		now := time.Now()
		for k, u := range s.exhaustedUntil {
			if now.After(u) {
				delete(s.exhaustedUntil, k)
			}
		}
		s.exhaustedPurgeAt = max(2*len(s.exhaustedUntil), minPurgeAt)
	}
	s.exhaustedUntil[constraintKey{scopeKey{orgID, providerID}, key, label, upstreamModel}] = until
}

// IsKeyExhausted reports whether a constraint of one API key of the provider
// is currently in cooldown, for one upstream model when the constraint is per
// model.
func (s *SubscriptionStateDetailed) IsKeyExhausted(orgID model.OrgID, providerID model.ProviderID, key model.ProviderKeyID, label, upstreamModel string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exhaustedLocked(constraintKey{scopeKey{orgID, providerID}, key, label, upstreamModel})
}

// IsExhausted reports whether a constraint is in cooldown on every one of the
// given keys of the provider: a request can still be served while one of them
// is not.
func (s *SubscriptionStateDetailed) IsExhausted(orgID model.OrgID, providerID model.ProviderID, keys []model.ProviderKeyID, label, upstreamModel string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(keys) == 0 {
		keys = []model.ProviderKeyID{model.PrimaryProviderKey}
	}
	for _, key := range keys {
		if !s.exhaustedLocked(constraintKey{scopeKey{orgID, providerID}, key, label, upstreamModel}) {
			return false
		}
	}
	return true
}

// ExhaustedUntil returns when the cooldown of a constraint ends on the first
// of the given keys to come out of it, zero when one of them is not in
// cooldown.
func (s *SubscriptionStateDetailed) ExhaustedUntil(orgID model.OrgID, providerID model.ProviderID, keys []model.ProviderKeyID, label, upstreamModel string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(keys) == 0 {
		keys = []model.ProviderKeyID{model.PrimaryProviderKey}
	}
	var first time.Time
	for _, key := range keys {
		k := constraintKey{scopeKey{orgID, providerID}, key, label, upstreamModel}
		if !s.exhaustedLocked(k) {
			return time.Time{}
		}
		if until := s.exhaustedUntil[k]; first.IsZero() || until.Before(first) {
			first = until
		}
	}
	return first
}

// MarkKeyRefused leaves an API key the provider refused aside until the given
// time, for one upstream model.
func (s *SubscriptionStateDetailed) MarkKeyRefused(orgID model.OrgID, providerID model.ProviderID, key model.ProviderKeyID, upstreamModel string, until time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Few keys are refused at once: every expired entry is dropped here.
	now := time.Now()
	for k, u := range s.refusedUntil {
		if now.After(u) {
			delete(s.refusedUntil, k)
		}
	}
	s.refusedUntil[refusedKey{scopeKey{orgID, providerID}, key, upstreamModel}] = until
}

// KeyRefusedUntil returns until when an API key the provider refused is left
// aside, zero when it is not. With no upstream model it answers for the one
// left aside the longest.
func (s *SubscriptionStateDetailed) KeyRefusedUntil(orgID model.OrgID, providerID model.ProviderID, key model.ProviderKeyID, upstreamModel string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	var last time.Time
	now := time.Now()
	for k, until := range s.refusedUntil {
		if k.scope != (scopeKey{orgID, providerID}) || k.key != key || now.After(until) {
			continue
		}
		if (upstreamModel == "" || k.upstreamModel == upstreamModel) && until.After(last) {
			last = until
		}
	}
	return last
}

func (s *SubscriptionStateDetailed) exhaustedLocked(key constraintKey) bool {
	until, ok := s.exhaustedUntil[key]
	if !ok {
		return false
	}
	if time.Now().After(until) {
		delete(s.exhaustedUntil, key)
		return false
	}
	return true
}
