package component

import (
	"context"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

func TestBuildPerformanceSeries(t *testing.T) {
	since := time.Date(2026, 11, 1, 0, 0, 0, 0, time.Local)
	until := time.Date(2026, 11, 3, 12, 0, 0, 0, time.Local)
	var slow, fast model.LatencyHistogram
	for range 10 {
		slow.Observe(4 * time.Second)
		fast.Observe(200 * time.Millisecond)
	}
	series := BuildPerformanceSeries(context.Background(), []port.Performance{
		{Key: "2026-11-01", Requests: 10, Latency: slow},
		{Key: "2026-11-03", Requests: 3, ProviderFailures: 1, Latency: fast},
		{Key: "not a day", Requests: 99},
	}, since, until, "7d")

	if len(series.Labels) != 3 || len(series.P95) != 3 || len(series.ErrorRate) != 3 {
		t.Fatalf("want one point per day of the period, got %+v", series)
	}
	if series.P95[0] < 3 || series.P95[0] > 5 {
		t.Errorf("p95 of the first day = %v s, want about 4 s", series.P95[0])
	}
	if series.P50[1] != 0 || series.ErrorRate[1] != 0 {
		t.Error("a day without requests is not charted at zero")
	}
	if series.ErrorRate[2] != 25 {
		t.Errorf("error rate of the third day = %v %%, want 25 %%", series.ErrorRate[2])
	}
	if series.P95[2] <= 0 || series.P95[2] >= 1 {
		t.Errorf("p95 of the third day = %v s, want under a second", series.P95[2])
	}

	monthly := BuildPerformanceSeries(context.Background(), []port.Performance{
		{Key: "2026-10-01", Requests: 1, ProviderFailures: 1},
		{Key: "2026-10-20", Requests: 3},
	}, time.Date(2026, 6, 1, 0, 0, 0, 0, time.Local), until, "180d")
	for i, label := range monthly.Labels {
		if monthly.ErrorRate[i] != 0 && monthly.ErrorRate[i] != 20 {
			t.Errorf("%s: %v %%, want the days of a month merged (1 failure out of 5 calls)", label, monthly.ErrorRate[i])
		}
	}
}
