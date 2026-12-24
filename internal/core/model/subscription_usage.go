package model

import "time"

// SubscriptionConstraintUsage holds runtime consumption data for one plan constraint.
type SubscriptionConstraintUsage struct {
	Constraint PlanConstraint
	// UpstreamModel is the model a per-model constraint's gauge is for; empty
	// for a provider-wide constraint, and for the single row of a per-model
	// constraint no model has consumed in the window.
	UpstreamModel string
	// rolling_window fields
	TokensUsed  int64
	ValueUsed   int64     // microcents, provider currency
	WindowStart time.Time // start of the current window (anchored or sliding)
	// OldestUsage is the creation time of the oldest usage record still counted in
	// the window (zero when the window is empty). For sliding windows, usage frees up
	// progressively from OldestUsage + Duration onwards.
	OldestUsage time.Time
	// Anchored is true when the window is a fixed (tumbling) window aligned on a manual
	// anchor, matching the upstream provider's real reset schedule.
	Anchored bool
	// ResetAt is the instant the current fixed window resets (zero for sliding windows).
	ResetAt time.Time
	// TokenMode and ValueMode explain how each per-user budget above was
	// allocated. They are read per gauge rather than per constraint: the pacing
	// factor depends on how full each budget is, so a constraint can be throttled
	// on tokens while still shared on value. Empty when the figures are org-wide
	// or the allocation could not be computed.
	TokenMode FairShareMode
	ValueMode FairShareMode
	// TokenShare and ValueShare are the viewer's shares, which the regimes
	// above may widen: what they are held to once the plan fills past its
	// share threshold. Zero when unknown.
	TokenShare int64
	ValueShare int64
	// ActiveUsers and MemberCount are the basis of the allocation, displayed so a
	// share that moves between two visits can be accounted for.
	ActiveUsers int
	MemberCount int
	// ShareDegraded reports that the active-user count was unavailable and that
	// the static share was applied, so ActiveUsers is not a measurement.
	ShareDegraded bool
	// concurrency fields
	InFlight  int
	Exhausted bool
	// ExhaustedUntil is when the cooldown that sets Exhausted ends, zero when
	// unknown. Not displayed: it tells which key of a pool frees up first.
	ExhaustedUntil time.Time
}
