package component

import (
	"context"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/port"
)

// PerformanceSeries is the performance of a period bucket by bucket, on the
// same timeline as the cost chart (see StackedCostSeries): one point per day,
// or per month past a quarter, the buckets without requests included at zero.
type PerformanceSeries struct {
	Labels []string
	// P50 and P95 are provider latencies in seconds; ErrorRate is a
	// percentage. NoLatency flags the buckets without a measured latency, no
	// request or none timed, and NoCalls those without a call to a provider:
	// their values are unknown, not zero.
	P50       []float64
	P95       []float64
	ErrorRate []float64
	NoLatency []bool
	NoCalls   []bool
}

// HasLatency reports whether a bucket has a measured latency.
func (s PerformanceSeries) HasLatency() bool { return hasFalse(s.NoLatency) }

// HasCalls reports whether a bucket has a call to a provider.
func (s PerformanceSeries) HasCalls() bool { return hasFalse(s.NoCalls) }

func hasFalse(flags []bool) bool {
	for _, f := range flags {
		if !f {
			return true
		}
	}
	return false
}

// BuildPerformanceSeries buckets the per-day performance of a period, keyed
// by day "YYYY-MM-DD" as QueryPerformance returns it by day.
func BuildPerformanceSeries(ctx context.Context, perDay []port.Performance, since, until time.Time, r string) PerformanceSeries {
	var series PerformanceSeries
	if until.Before(since) {
		return series
	}
	bucket := RangeBucket(r)
	byKey := map[string]*port.Performance{}
	for _, row := range perDay {
		key, err := seriesKey(row.Key, bucket)
		if err != nil {
			continue
		}
		p, ok := byKey[key]
		if !ok {
			p = &port.Performance{}
			byKey[key] = p
		}
		p.Add(row)
	}
	for cursor := truncate(since, bucket); !cursor.After(until); cursor = next(cursor, bucket) {
		series.Labels = append(series.Labels, seriesLabel(ctx, cursor, bucket))
		var p50, p95, rate float64
		noLatency, noCalls := true, true
		if p, ok := byKey[cursor.Format(keyLayout(bucket))]; ok {
			if d, ok := p.Latency.Quantile(0.5); ok {
				p50, noLatency = d.Seconds(), false
			}
			if d, ok := p.Latency.Quantile(0.95); ok {
				p95 = d.Seconds()
			}
			if r, ok := p.ErrorRate(); ok {
				rate, noCalls = r*100, false
			}
		}
		series.P50 = append(series.P50, p50)
		series.P95 = append(series.P95, p95)
		series.ErrorRate = append(series.ErrorRate, rate)
		series.NoLatency = append(series.NoLatency, noLatency)
		series.NoCalls = append(series.NoCalls, noCalls)
	}
	return series
}
