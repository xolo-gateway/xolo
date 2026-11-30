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
	// percentage. A bucket without a measured request is zero.
	P50       []float64
	P95       []float64
	ErrorRate []float64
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
		if p, ok := byKey[cursor.Format(keyLayout(bucket))]; ok {
			if d, ok := p.Latency.Quantile(0.5); ok {
				p50 = d.Seconds()
			}
			if d, ok := p.Latency.Quantile(0.95); ok {
				p95 = d.Seconds()
			}
			if r, ok := p.ErrorRate(); ok {
				rate = r * 100
			}
		}
		series.P50 = append(series.P50, p50)
		series.P95 = append(series.P95, p95)
		series.ErrorRate = append(series.ErrorRate, rate)
	}
	return series
}
