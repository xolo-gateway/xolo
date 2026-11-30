package model

import (
	"sort"
	"time"
)

// LatencyBounds are the upper bounds of the buckets of a LatencyHistogram,
// on a roughly logarithmic scale; the last bucket holds what lies above the
// last bound. A latency is read back to the precision of its bucket.
var LatencyBounds = [...]time.Duration{
	50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond, 300 * time.Millisecond,
	500 * time.Millisecond, 750 * time.Millisecond, time.Second, 1500 * time.Millisecond,
	2 * time.Second, 3 * time.Second, 5 * time.Second, 7500 * time.Millisecond,
	10 * time.Second, 15 * time.Second, 20 * time.Second, 30 * time.Second, 60 * time.Second,
}

// LatencyBuckets is the number of buckets of a LatencyHistogram.
const LatencyBuckets = len(LatencyBounds) + 1

// LatencyHistogram counts latencies by bucket (see LatencyBounds). Summed
// over days and dimensions, it gives percentiles without keeping every
// latency.
type LatencyHistogram [LatencyBuckets]int64

// LatencyBucket returns the bucket of a latency.
func LatencyBucket(d time.Duration) int {
	return sort.Search(len(LatencyBounds), func(i int) bool { return d <= LatencyBounds[i] })
}

// Observe counts a latency.
func (h *LatencyHistogram) Observe(d time.Duration) { h[LatencyBucket(d)]++ }

// Add adds the counts of another histogram.
func (h *LatencyHistogram) Add(other LatencyHistogram) {
	for i := range h {
		h[i] += other[i]
	}
}

// Count returns the number of latencies counted.
func (h LatencyHistogram) Count() int64 {
	var n int64
	for _, c := range h {
		n += c
	}
	return n
}

// Quantile returns the latency under which a share q (0 to 1) of the counted
// latencies lie, interpolated linearly within its bucket; false when nothing
// was counted. A quantile falling in the last bucket, which has no upper
// bound, is its lower bound.
func (h LatencyHistogram) Quantile(q float64) (time.Duration, bool) {
	total := h.Count()
	if total == 0 {
		return 0, false
	}
	q = min(max(q, 0), 1)
	rank := q * float64(total)
	var seen float64
	for i, c := range h {
		if c == 0 {
			continue
		}
		if seen+float64(c) < rank && i < LatencyBuckets-1 {
			seen += float64(c)
			continue
		}
		lower := time.Duration(0)
		if i > 0 {
			lower = LatencyBounds[i-1]
		}
		if i == LatencyBuckets-1 {
			return lower, true
		}
		upper := LatencyBounds[i]
		within := (rank - seen) / float64(c)
		return lower + time.Duration(within*float64(upper-lower)), true
	}
	return LatencyBounds[len(LatencyBounds)-1], true
}

// ProviderLatency returns the provider latency of a request: the time to its
// first output when it was streamed, the duration of the call otherwise;
// false when neither was measured.
func ProviderLatency(timing UsageTiming) (time.Duration, bool) {
	switch {
	case timing.FirstOutput != nil:
		return *timing.FirstOutput, true
	case timing.Upstream != nil:
		return *timing.Upstream, true
	default:
		return 0, false
	}
}
