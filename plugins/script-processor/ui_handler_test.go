package main

import (
	"testing"
)

// The time limit field is bounded where it is saved, so the stored
// configuration can never contradict the schema (1..10000 ms) nor the
// runtime's cap. An empty or unreadable field keeps the default.
func TestParseTimeoutMs(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want int
	}{
		"empty":      {"", 0},
		"blank":      {"  ", 0},
		"unreadable": {"abc", 0},
		"negative":   {"-5", 0},
		"zero":       {"0", 0},
		"configured": {"50", 50},
		"at maximum": {"10000", 10000},
		"above max":  {"60000", 10000},
		"huge":       {"99999999999999999999999", 10000},
	} {
		t.Run(name, func(t *testing.T) {
			if got := parseTimeoutMs(tc.raw); got != tc.want {
				t.Errorf("parseTimeoutMs(%q) = %d, want %d", tc.raw, got, tc.want)
			}
		})
	}
}
