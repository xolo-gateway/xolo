package gorm

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"gorm.io/gorm"
)

// performanceKeyExpr returns the SQL expression of the key of a performance
// row read from the source, "”" for the total.
func (src usageSource) performanceKeyExpr(db *gorm.DB, by port.PerformanceDimension) (string, error) {
	switch by {
	case port.PerformanceTotal:
		return "''", nil
	case port.PerformanceByDay:
		// The records are bucketed by UTC quarter of an hour and turned into
		// the server's day (performanceKey), as the daily sums are: the
		// database's timezone may differ from the server's.
		if !src.daily {
			return utcQuarterExpr(db), nil
		}
		return "day", nil
	case port.PerformanceByProvider:
		return "provider_id", nil
	case port.PerformanceByModel:
		return "model_id", nil
	default:
		return "", errors.Errorf("unsupported performance dimension %q", by)
	}
}

// failureQuery selects the failures of the source matching its filter: their
// daily counts for a source of whole days, the failures themselves otherwise.
func (src usageSource) failureQuery(db *gorm.DB) *gorm.DB {
	var query *gorm.DB
	if src.daily {
		query = db.Model(&FailureDaily{})
	} else {
		query = db.Model(&RequestFailure{})
	}
	query = applyUsageFilter(query, src.filter)
	if src.bound != nil {
		query = src.bound(query)
	}
	return query
}

// performanceKey turns the key a source read into the key of its row: a UTC
// quarter of an hour into the server's day.
func (src usageSource) performanceKey(by port.PerformanceDimension, key string) (string, error) {
	if by == port.PerformanceByDay && !src.daily {
		return localDayOfQuarter(key)
	}
	return key, nil
}

// QueryPerformance implements port.UsageStore.
func (s *Store) QueryPerformance(ctx context.Context, filter port.UsageFilter, by port.PerformanceDimension) ([]port.Performance, error) {
	sources := usageSources(filter, time.Now())
	// A failure has no currency nor subscription coverage: a filter on either
	// is a filter on the answered requests only.
	withFailures := filter.Currency == nil && filter.PlanCovered == nil
	latencyNames := latencyColumnNames("latency_")

	var byKey map[string]*port.Performance
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		return readPeriod(db, sources, func(db *gorm.DB) error {
			// Each attempt of a replayed read starts from zero.
			byKey = map[string]*port.Performance{}
			row := func(key string) *port.Performance {
				p, ok := byKey[key]
				if !ok {
					p = &port.Performance{Key: key}
					byKey[key] = p
				}
				return p
			}
			for _, src := range sources {
				keyExpr, err := src.performanceKeyExpr(db, by)
				if err != nil {
					return err
				}

				selects := []string{keyExpr + " as perf_key"}
				if src.daily {
					selects = append(selects, "COALESCE(SUM(requests), 0) as requests",
						"COALESCE(SUM(streamed_output_tokens), 0) as streamed_output_tokens",
						"COALESCE(SUM(streamed_generation_us), 0) as streamed_generation_us")
					for _, name := range latencyNames {
						selects = append(selects, fmt.Sprintf("COALESCE(SUM(%s), 0) as %s", name, name))
					}
				} else {
					bucket := latencyBucketExpr(providerLatencyUsExpr)
					selects = append(selects, "COUNT(*) as requests",
						"COALESCE(SUM("+streamedOutputTokensExpr+"), 0) as streamed_output_tokens",
						"COALESCE(SUM("+streamedGenerationUsExpr+"), 0) as streamed_generation_us")
					for i, name := range latencyNames {
						selects = append(selects, fmt.Sprintf("COALESCE(SUM(CASE WHEN %s = %d THEN 1 ELSE 0 END), 0) as %s", bucket, i, name))
					}
				}
				var answered []struct {
					PerfKey              string
					Requests             int64
					StreamedOutputTokens int64
					StreamedGenerationUs int64
					Latency              LatencyColumns `gorm:"embedded;embeddedPrefix:latency_"`
				}
				query := src.query(db).Select(strings.Join(selects, ", "))
				if by != port.PerformanceTotal {
					query = query.Group(keyExpr)
				}
				if err := query.Scan(&answered).Error; err != nil {
					return errors.WithStack(err)
				}
				for _, a := range answered {
					key, err := src.performanceKey(by, a.PerfKey)
					if err != nil {
						return err
					}
					row(key).Add(port.Performance{
						Requests:             a.Requests,
						Latency:              a.Latency.histogram(),
						StreamedOutputTokens: a.StreamedOutputTokens,
						StreamedGeneration:   time.Duration(a.StreamedGenerationUs) * time.Microsecond,
					})
				}

				if !withFailures {
					continue
				}
				kindExpr, countExpr := "kind", "COALESCE(SUM(failures), 0)"
				if !src.daily {
					kindExpr, countExpr = failureKindExpr, "COUNT(*)"
				}
				var failed []struct {
					PerfKey  string
					Kind     string
					Failures int64
				}
				query = src.failureQuery(db).Select(keyExpr + " as perf_key, " + kindExpr + " as kind, " + countExpr + " as failures")
				if by != port.PerformanceTotal {
					query = query.Group(keyExpr)
				}
				if err := query.Group(kindExpr).Scan(&failed).Error; err != nil {
					return errors.WithStack(err)
				}
				for _, f := range failed {
					key, err := src.performanceKey(by, f.PerfKey)
					if err != nil {
						return err
					}
					if f.Kind == failureKindRejected {
						row(key).Refusals += f.Failures
					} else {
						row(key).ProviderFailures += f.Failures
					}
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}

	result := make([]port.Performance, 0, len(byKey))
	for _, p := range byKey {
		if p.Requests == 0 && p.ProviderFailures == 0 && p.Refusals == 0 {
			continue
		}
		result = append(result, *p)
	}
	return result, nil
}

// QueryPipelineUsage implements port.UsageStore.
func (s *Store) QueryPipelineUsage(ctx context.Context, filter port.PipelineUsageFilter) ([]port.PipelineUsage, error) {
	names := latencyColumnNames("added_latency_")
	selects := []string{"graph_kind", "graph_id", "COALESCE(SUM(runs), 0) as runs", "COALESCE(SUM(refusals), 0) as refusals"}
	for _, name := range names {
		selects = append(selects, fmt.Sprintf("COALESCE(SUM(%s), 0) as %s", name, name))
	}
	var rows []struct {
		GraphKind, GraphID string
		Runs, Refusals     int64
		AddedLatency       LatencyColumns `gorm:"embedded;embeddedPrefix:added_latency_"`
	}
	if filter.OrgID == "" && filter.UserID == nil {
		return nil, errors.New("reading the pipelines of every organization needs a member")
	}
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		query := db.Model(&PipelineDaily{}).Select(strings.Join(selects, ", "))
		if filter.OrgID != "" {
			query = query.Where("org_id = ?", string(filter.OrgID))
		}
		if !filter.Since.IsZero() {
			query = query.Where("day >= ?", usageDay(filter.Since))
		}
		if filter.UserID != nil {
			query = query.Where("user_id = ?", string(*filter.UserID))
		}
		if filter.TeamID != nil {
			query = query.Where("team_id = ?", string(*filter.TeamID))
		}
		if filter.Kind != "" {
			query = query.Where("graph_kind = ?", string(filter.Kind))
		}
		rows = nil
		return errors.WithStack(query.Group("graph_kind").Group("graph_id").Scan(&rows).Error)
	})
	if err != nil {
		return nil, err
	}
	result := make([]port.PipelineUsage, 0, len(rows))
	for _, r := range rows {
		result = append(result, port.PipelineUsage{
			Graph:        model.PipelineGraphRef{Kind: model.PipelineGraphKind(r.GraphKind), ID: r.GraphID},
			Runs:         r.Runs,
			Refusals:     r.Refusals,
			AddedLatency: r.AddedLatency.histogram(),
		})
	}
	return result, nil
}
