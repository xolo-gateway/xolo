package org

import (
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/port"
)

func TestPerformanceRows(t *testing.T) {
	rows := performanceRows([]port.Performance{
		{Key: "", Refusals: 4},
		{Key: "quiet", Requests: 1},
		{Key: "busy", Requests: 5, ProviderFailures: 2},
		{Key: "gone", Requests: 3},
		{Key: "idle"},
	}, map[string]string{"quiet": "Quiet", "busy": "Busy", "idle": "Idle"})
	var names []string
	for _, r := range rows {
		names = append(names, r.Name)
	}
	if got, want := names, []string{"Busy", "gone", "Quiet"}; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("rows = %v, want %v (busiest first, refusals and idle rows out, a deleted one under its id)", got, want)
	}
}
