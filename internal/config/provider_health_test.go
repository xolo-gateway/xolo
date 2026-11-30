package config

import (
	"testing"
	"time"
)

func TestParse_ProviderHealthDefaults(t *testing.T) {
	t.Setenv("XOLO_SECRET_KEY", testSecretKey)
	conf, err := Parse()
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	th := conf.ProviderHealth.Thresholds()
	if th.Window != 15*time.Minute || th.DegradedRate != 0.05 || th.DownRate != 0.5 || th.MinCalls != 5 {
		t.Errorf("thresholds = %+v", th)
	}
}

func TestParse_ProviderHealthValidation(t *testing.T) {
	for name, c := range map[string]struct {
		key, value string
		valid      bool
	}{
		"window too short":    {"XOLO_PROVIDER_HEALTH_WINDOW", "30s", false},
		"window":              {"XOLO_PROVIDER_HEALTH_WINDOW", "1h", true},
		"degraded above one":  {"XOLO_PROVIDER_HEALTH_DEGRADED_RATE", "1.5", false},
		"down below degraded": {"XOLO_PROVIDER_HEALTH_DOWN_RATE", "0.01", false},
		"down":                {"XOLO_PROVIDER_HEALTH_DOWN_RATE", "0.8", true},
		"negative minimum":    {"XOLO_PROVIDER_HEALTH_MIN_CALLS", "-1", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XOLO_SECRET_KEY", testSecretKey)
			t.Setenv(c.key, c.value)
			if _, err := Parse(); (err == nil) != c.valid {
				t.Errorf("%s=%s: got %v", c.key, c.value, err)
			}
		})
	}
}
