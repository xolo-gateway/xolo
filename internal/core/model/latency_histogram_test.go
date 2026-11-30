package model

import (
	"testing"
	"time"
)

func TestLatencyBucket(t *testing.T) {
	for d, want := range map[time.Duration]int{
		0: 0, 50 * time.Millisecond: 0, 51 * time.Millisecond: 1, time.Second: 6,
		60 * time.Second: LatencyBuckets - 2, 2 * time.Minute: LatencyBuckets - 1,
	} {
		if got := LatencyBucket(d); got != want {
			t.Errorf("LatencyBucket(%s) = %d, want %d", d, got, want)
		}
	}
}

func TestLatencyHistogramQuantile(t *testing.T) {
	var h LatencyHistogram
	if _, ok := h.Quantile(0.5); ok {
		t.Error("an empty histogram has a quantile")
	}
	// 90 latencies between 200 and 300 ms, 10 between 1.5 and 2 s.
	for range 90 {
		h.Observe(250 * time.Millisecond)
	}
	for range 10 {
		h.Observe(1800 * time.Millisecond)
	}
	p50, _ := h.Quantile(0.5)
	if p50 <= 200*time.Millisecond || p50 > 300*time.Millisecond {
		t.Errorf("p50 = %s, want within the 200–300 ms bucket", p50)
	}
	p95, _ := h.Quantile(0.95)
	if p95 <= 1500*time.Millisecond || p95 > 2*time.Second {
		t.Errorf("p95 = %s, want within the 1.5–2 s bucket", p95)
	}

	var slow LatencyHistogram
	slow.Observe(5 * time.Minute)
	if got, _ := slow.Quantile(0.99); got != 60*time.Second {
		t.Errorf("a quantile past the last bound = %s, want the bound", got)
	}

	var sum LatencyHistogram
	sum.Add(h)
	sum.Add(slow)
	if sum.Count() != 101 {
		t.Errorf("count = %d", sum.Count())
	}
}

func TestPipelineRuns(t *testing.T) {
	mw := PipelineGraphRef{Kind: PipelineGraphMiddleware, ID: "mw"}
	vm := PipelineGraphRef{Kind: PipelineGraphVirtualModel, ID: "vm"}
	node := func(ref PipelineGraphRef, parent int, phase string, d time.Duration, status TraceSpanStatus) TraceSpan {
		return TraceSpan{Kind: TraceSpanPipelineNode, Parent: parent, Duration: d, Status: status,
			Attributes: map[string]string{"phase": phase, TraceAttributeGraph: ref.String()}}
	}
	trace := &UsageTrace{Spans: []TraceSpan{
		node(mw, -1, "forward", 50*time.Millisecond, TraceSpanRejected),
		node(vm, 0, "forward", 30*time.Millisecond, TraceSpanOK),
		node(vm, 0, "forward", 15*time.Millisecond, TraceSpanRejected),
		{Kind: TraceSpanModelCall, Parent: 1, Duration: time.Second},
		node(mw, -1, "backward", 2*time.Millisecond, TraceSpanOK),
	}}
	runs := PipelineRuns(trace)
	if len(runs) != 2 || runs[0].Graph != mw || runs[1].Graph != vm {
		t.Fatalf("runs = %+v", runs)
	}
	if runs[0].Rejected {
		t.Error("the middleware raised the refusal of the virtual model it wraps")
	}
	if runs[0].OwnWork != 7*time.Millisecond {
		t.Errorf("middleware own work = %s, want 7ms (5 forward without the nested run, 2 backward)", runs[0].OwnWork)
	}
	if runs[1].OwnWork != 45*time.Millisecond || !runs[1].Rejected {
		t.Errorf("virtual model run = %+v", runs[1])
	}
	if PipelineRuns(nil) != nil {
		t.Error("no trace, runs")
	}
}

func TestProviderHealthThresholds(t *testing.T) {
	th := DefaultProviderHealthThresholds()
	for name, c := range map[string]struct {
		calls, failures int64
		want            ProviderHealthState
	}{
		"no traffic":       {0, 0, ProviderHealthUnknown},
		"too few calls":    {4, 4, ProviderHealthUnknown},
		"healthy":          {100, 4, ProviderHealthOperational},
		"degraded":         {100, 5, ProviderHealthDegraded},
		"down":             {10, 5, ProviderHealthDown},
		"everything fails": {6, 6, ProviderHealthDown},
	} {
		if got := th.StateOf(c.calls, c.failures); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	if got := WorstProviderHealth(ProviderHealthUnknown, ProviderHealthOperational, ProviderHealthDegraded); got != ProviderHealthDegraded {
		t.Errorf("worst = %q", got)
	}
	if got := WorstProviderHealth(); got != ProviderHealthUnknown {
		t.Errorf("worst of none = %q", got)
	}
}
