package config

import (
	"testing"
	"time"
)

func TestParse_UsageTracesRetentionDefault(t *testing.T) {
	t.Setenv("XOLO_SECRET_KEY", testSecretKey)

	conf, err := Parse()
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if conf.Usage.TracesRetention != 720*time.Hour {
		t.Errorf("TracesRetention = %s, want 720h", conf.Usage.TracesRetention)
	}
}

func TestParse_UsageTracesRetention(t *testing.T) {
	for value, valid := range map[string]bool{"0": true, "1h": true, "2160h": true, "30m": false, "-1h": false} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("XOLO_SECRET_KEY", testSecretKey)
			t.Setenv("XOLO_USAGE_TRACES_RETENTION", value)
			if _, err := Parse(); (err == nil) != valid {
				t.Errorf("%s: got %v", value, err)
			}
		})
	}
}

func TestParse_UsageFailureRecordTimeout(t *testing.T) {
	t.Setenv("XOLO_SECRET_KEY", testSecretKey)
	conf, err := Parse()
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	if conf.Usage.FailureRecordTimeout != 5*time.Second {
		t.Errorf("FailureRecordTimeout = %s, want 5s", conf.Usage.FailureRecordTimeout)
	}

	for value, valid := range map[string]bool{"500ms": true, "5s": true, "1m": true, "0": true, "-1s": false, "2m": false} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("XOLO_SECRET_KEY", testSecretKey)
			t.Setenv("XOLO_USAGE_FAILURE_RECORD_TIMEOUT", value)
			if _, err := Parse(); (err == nil) != valid {
				t.Errorf("%s: got %v", value, err)
			}
		})
	}
}

func TestParse_UsageRetention(t *testing.T) {
	for _, tc := range []struct {
		records, traces string
		valid           bool
	}{
		{"", "", true},
		{"", "0", true},
		{"0", "0", true},
		{"720h", "", true},
		{"8760h", "2160h", true},
		{"719h", "1h", false},
		{"-1h", "", false},
		// A trace is read through its usage record.
		{"2160h", "2161h", false},
		{"2160h", "0", false},
	} {
		t.Run(tc.records+"/"+tc.traces, func(t *testing.T) {
			t.Setenv("XOLO_SECRET_KEY", testSecretKey)
			if tc.records != "" {
				t.Setenv("XOLO_USAGE_RETENTION", tc.records)
			}
			if tc.traces != "" {
				t.Setenv("XOLO_USAGE_TRACES_RETENTION", tc.traces)
			}
			if _, err := Parse(); (err == nil) != tc.valid {
				t.Errorf("got %v", err)
			}
		})
	}
}
