package model

import "time"

// ProviderHealthState is how a provider has been doing lately, judged from
// the calls the gateway made to it: no probe is sent.
type ProviderHealthState string

const (
	// ProviderHealthUnknown is a provider with too few recent calls to judge.
	ProviderHealthUnknown     ProviderHealthState = ""
	ProviderHealthOperational ProviderHealthState = "operational"
	ProviderHealthDegraded    ProviderHealthState = "degraded"
	ProviderHealthDown        ProviderHealthState = "down"
)

// ProviderHealthThresholds decide the health of a provider from its recent
// calls.
type ProviderHealthThresholds struct {
	// Window is how far back the calls are read.
	Window time.Duration
	// DegradedRate and DownRate are the shares of failed calls from which a
	// provider is degraded, and down.
	DegradedRate float64
	DownRate     float64
	// MinCalls is the number of calls below which the health is unknown.
	MinCalls int64
}

// DefaultProviderHealthThresholds are the thresholds of #266: over the last
// 15 minutes, degraded from 5 % of failed calls, down from 50 %, judged from
// 5 calls.
func DefaultProviderHealthThresholds() ProviderHealthThresholds {
	return ProviderHealthThresholds{Window: 15 * time.Minute, DegradedRate: 0.05, DownRate: 0.5, MinCalls: 5}
}

// StateOf returns the health of a provider that answered calls-failures of
// its calls and failed the others.
func (t ProviderHealthThresholds) StateOf(calls, failures int64) ProviderHealthState {
	if calls <= 0 || calls < t.MinCalls {
		return ProviderHealthUnknown
	}
	rate := float64(failures) / float64(calls)
	switch {
	case rate >= t.DownRate:
		return ProviderHealthDown
	case rate >= t.DegradedRate:
		return ProviderHealthDegraded
	default:
		return ProviderHealthOperational
	}
}

// healthRank orders the states from the best to the worst.
func healthRank(s ProviderHealthState) int {
	switch s {
	case ProviderHealthOperational:
		return 1
	case ProviderHealthDegraded:
		return 2
	case ProviderHealthDown:
		return 3
	default:
		return 0
	}
}

// WorstProviderHealth returns the worst of states, unknown when none is
// known.
func WorstProviderHealth(states ...ProviderHealthState) ProviderHealthState {
	worst := ProviderHealthUnknown
	for _, s := range states {
		if healthRank(s) > healthRank(worst) {
			worst = s
		}
	}
	return worst
}
