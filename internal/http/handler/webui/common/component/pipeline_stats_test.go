package component

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

func TestPipelineStats(t *testing.T) {
	vm := model.PipelineGraphRef{Kind: model.PipelineGraphVirtualModel, ID: "vm-1"}
	var latency model.LatencyHistogram
	latency.Observe(300 * time.Millisecond)
	stats := PipelineStatsOf([]port.PipelineUsage{
		{Graph: vm, Runs: 3, Refusals: 1, AddedLatency: latency},
		{Graph: model.PipelineGraphRef{Kind: model.PipelineGraphMiddleware, ID: "vm-1"}, Runs: 9},
	}, vm)
	if !stats.Read || stats.Runs != 3 || stats.Refusals != 1 || stats.AddedLatency.Count() != 1 {
		t.Errorf("stats = %+v, want the runs of the virtual model only", stats)
	}

	render := func(stats PipelineStats) string {
		var b strings.Builder
		if err := PipelineStatsRow(stats).Render(context.Background(), &b); err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(b.String(), " ")), " ")
	}
	for name, c := range map[string]struct {
		stats PipelineStats
		want  string
	}{
		"unread":       {PipelineStats{}, "Appels 30 j — lecture impossible Latence ajoutée p50 — lecture impossible Refus 30 j — lecture impossible"},
		"never run":    {PipelineStats{Read: true}, "Appels 30 j 0 Latence ajoutée p50 — Refus 30 j 0"},
		"not measured": {PipelineStats{Read: true, Runs: 2}, "Appels 30 j 2 Latence ajoutée p50 — non mesurée Refus 30 j 0"},
	} {
		if got := render(c.stats); !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
