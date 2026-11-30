package config

import (
	"fmt"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// ProviderHealth configures how the health of a provider is judged from the
// calls the gateway made to it (#266): the providers page and the topbar
// badge show it. No probe is sent.
type ProviderHealth struct {
	// Window is how far back the calls are read.
	Window time.Duration `env:"WINDOW" envDefault:"15m"`
	// DegradedRate and DownRate are the shares of failed calls from which a
	// provider is degraded, and down.
	DegradedRate float64 `env:"DEGRADED_RATE" envDefault:"0.05"`
	DownRate     float64 `env:"DOWN_RATE" envDefault:"0.5"`
	// MinCalls is the number of calls below which the health is unknown.
	MinCalls int64 `env:"MIN_CALLS" envDefault:"5"`
}

// Thresholds returns the thresholds the configuration describes, the default
// of each one left at zero.
func (c ProviderHealth) Thresholds() model.ProviderHealthThresholds {
	t := model.DefaultProviderHealthThresholds()
	if c.Window != 0 {
		t.Window = c.Window
	}
	if c.DegradedRate != 0 {
		t.DegradedRate = c.DegradedRate
	}
	if c.DownRate != 0 {
		t.DownRate = c.DownRate
	}
	if c.MinCalls != 0 {
		t.MinCalls = c.MinCalls
	}
	return t
}

// Validate checks the thresholds once their defaults are applied: zero keeps
// the default of a field.
func (c ProviderHealth) Validate() error {
	t := c.Thresholds()
	if t.Window < time.Minute || t.Window > 24*time.Hour {
		return fmt.Errorf("XOLO_PROVIDER_HEALTH_WINDOW must be between 1m and 24h")
	}
	if t.DegradedRate <= 0 || t.DegradedRate > 1 {
		return fmt.Errorf("XOLO_PROVIDER_HEALTH_DEGRADED_RATE must be above 0 and at most 1")
	}
	if t.DownRate < t.DegradedRate || t.DownRate > 1 {
		return fmt.Errorf("XOLO_PROVIDER_HEALTH_DOWN_RATE must be between XOLO_PROVIDER_HEALTH_DEGRADED_RATE and 1")
	}
	if t.MinCalls < 1 {
		return fmt.Errorf("XOLO_PROVIDER_HEALTH_MIN_CALLS must be at least 1")
	}
	return nil
}
