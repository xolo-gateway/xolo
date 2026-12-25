package gorm

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"gorm.io/gorm"
)

// RequestFailure is a call the provider failed before answering, see
// model.RequestFailure. It is a table of its own, apart from usage_records, so
// that no count of requests, budget or plan ever reads it.
//
// idx_request_failures_org_created and idx_request_failures_user_created serve
// the request logs, which list an organization's or a user's failures over a
// period, the most recent first.
type RequestFailure struct {
	ID             string    `gorm:"primaryKey;autoIncrement:false"`
	CreatedAt      time.Time `gorm:"not null;index;index:idx_request_failures_org_created,priority:2;index:idx_request_failures_user_created,priority:2"`
	UserID         string    `gorm:"not null;default:'';index:idx_request_failures_user_created,priority:1"`
	ApplicationID  string    `gorm:"not null;default:''"`
	OrgID          string    `gorm:"not null;index:idx_request_failures_org_created,priority:1"`
	TeamID         string    `gorm:"not null;default:''"`
	ProviderID     string    `gorm:"not null;default:''"`
	ModelID        string    `gorm:"not null;default:''"`
	ProxyModelName string    `gorm:"not null;default:''"`
	AuthTokenID    string    `gorm:"not null;default:''"`
	ProviderKeyID  string    `gorm:"not null;default:''"`
	HTTPStatus     int       `gorm:"not null;default:0"`
	ErrorClass     string    `gorm:"not null;default:''"`
	RoutingUs      *int64
	FirstOutputUs  *int64
	UpstreamUs     *int64
	Streamed       bool   `gorm:"not null;default:false"`
	SessionID      string `gorm:"not null;default:''"`
	TraceID        string `gorm:"not null;default:''"`
	// Spans is the JSON of the trace's spans, see traceSpanRow; NULL when the
	// failure kept no trace.
	Spans          *string `gorm:"type:text"`
	TraceTruncated bool    `gorm:"not null;default:false"`
}

func fromRequestFailure(f *model.RequestFailure) (*RequestFailure, error) {
	row := &RequestFailure{
		ID:             string(f.ID),
		CreatedAt:      f.CreatedAt,
		UserID:         string(f.UserID),
		ApplicationID:  string(f.ApplicationID),
		OrgID:          string(f.OrgID),
		TeamID:         string(f.TeamID),
		ProviderID:     string(f.ProviderID),
		ModelID:        string(f.ModelID),
		ProxyModelName: f.ProxyModelName,
		AuthTokenID:    f.AuthTokenID,
		ProviderKeyID:  string(f.ProviderKeyID),
		HTTPStatus:     f.HTTPStatus,
		ErrorClass:     f.ErrorClass,
		RoutingUs:      durationToMicros(f.Timing.Routing),
		FirstOutputUs:  durationToMicros(f.Timing.FirstOutput),
		UpstreamUs:     durationToMicros(f.Timing.Upstream),
		Streamed:       f.Streamed,
		SessionID:      f.SessionID,
		TraceID:        f.TraceID,
	}
	if f.Trace != nil && len(f.Trace.Spans) > 0 {
		spans, err := encodeSpans(f.Trace.Spans)
		if err != nil {
			return nil, err
		}
		row.Spans = &spans
		row.TraceTruncated = f.Trace.Truncated
	}
	return row, nil
}

func (r *RequestFailure) toModel() (*model.RequestFailure, error) {
	f := &model.RequestFailure{
		ID:             model.RequestFailureID(r.ID),
		CreatedAt:      r.CreatedAt,
		UserID:         model.UserID(r.UserID),
		ApplicationID:  model.ApplicationID(r.ApplicationID),
		OrgID:          model.OrgID(r.OrgID),
		TeamID:         model.TeamID(r.TeamID),
		ProviderID:     model.ProviderID(r.ProviderID),
		ModelID:        model.LLMModelID(r.ModelID),
		ProxyModelName: r.ProxyModelName,
		AuthTokenID:    r.AuthTokenID,
		ProviderKeyID:  model.ProviderKeyID(r.ProviderKeyID),
		HTTPStatus:     r.HTTPStatus,
		ErrorClass:     r.ErrorClass,
		Timing: model.UsageTiming{
			Routing:     microsToDuration(r.RoutingUs),
			FirstOutput: microsToDuration(r.FirstOutputUs),
			Upstream:    microsToDuration(r.UpstreamUs),
		},
		Streamed:  r.Streamed,
		SessionID: r.SessionID,
		TraceID:   r.TraceID,
	}
	if r.Spans != nil {
		spans, err := decodeSpans(*r.Spans)
		if err != nil {
			return nil, err
		}
		f.Trace = &model.UsageTrace{Spans: spans, Truncated: r.TraceTruncated}
	}
	return f, nil
}

// RecordRequestFailure implements port.UsageStore.
func (s *Store) RecordRequestFailure(ctx context.Context, failure *model.RequestFailure) error {
	row, err := fromRequestFailure(failure)
	if err != nil {
		return err
	}
	// The failure and its share of the daily counts are written together:
	// the error rates read the counts.
	return s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		if err := db.Create(row).Error; err != nil {
			return errors.WithStack(err)
		}
		return recordFailureRollups(db, row, failure.Trace)
	})
}

// QueryRequestFailures implements port.UsageStore.
func (s *Store) QueryRequestFailures(ctx context.Context, filter port.RequestFailureFilter) ([]*model.RequestFailure, error) {
	var failures []*model.RequestFailure
	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		query := db.Model(&RequestFailure{})
		if filter.OrgID != nil {
			query = query.Where("org_id = ?", string(*filter.OrgID))
		}
		if filter.UserID != nil {
			query = query.Where("user_id = ?", string(*filter.UserID))
		}
		if filter.Since != nil {
			query = query.Where("created_at >= ?", startBound(query, *filter.Since))
		}
		if filter.Until != nil {
			query = query.Where("created_at < ?", startBound(query, *filter.Until))
		}
		if filter.Limit != nil {
			query = query.Limit(*filter.Limit)
		}
		if filter.Offset != nil {
			query = query.Offset(*filter.Offset)
		}
		var rows []RequestFailure
		if err := query.Order("created_at DESC").Order("id DESC").Find(&rows).Error; err != nil {
			return errors.WithStack(err)
		}
		failures = make([]*model.RequestFailure, 0, len(rows))
		for i := range rows {
			failure, err := rows[i].toModel()
			if err != nil {
				return err
			}
			failures = append(failures, failure)
		}
		return nil
	})
	return failures, err
}

// PurgeRequestFailures implements port.UsageStore, like PurgeUsageTraces.
func (s *Store) PurgeRequestFailures(ctx context.Context, before time.Time) (int64, error) {
	var purged int64
	for {
		if err := ctx.Err(); err != nil {
			return purged, err
		}
		var removed int64
		err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
			batch := db.Model(&RequestFailure{}).Select("id").
				Where("created_at < ?", startBound(db, before)).
				Where(notFrozen("request_failures", "request_failures")).
				Limit(purgeBatchSize)
			result := db.Where("id IN (?)", batch).Delete(&RequestFailure{})
			removed = result.RowsAffected
			return errors.WithStack(result.Error)
		})
		if err != nil {
			return purged, err
		}
		purged += removed
		if removed < purgeBatchSize {
			return purged, nil
		}
	}
}

// requestLogRow is one row of the union the request log pages through.
type requestLogRow struct {
	ID        string
	CreatedAt time.Time
	Kind      string
}

// QueryRequestLog implements port.UsageStore. The two tables are paged
// through together in one query, a UNION ALL of their identifiers and dates;
// the rows of the page are then read from each table by identifier.
func (s *Store) QueryRequestLog(ctx context.Context, filter port.UsageFilter) ([]port.RequestLogEntry, error) {
	var entries []port.RequestLogEntry
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		// Each table is read in the order of the log and, for a page, cut at
		// its end: the page is within the first offset+limit rows of either,
		// so neither is read past them, and their (org or user, date) indexes
		// serve the scan as they serve the usage log.
		branch := func(table any, kind string) *gorm.DB {
			query := applyUsageFilter(db.Model(table).Select("id, created_at, ? AS kind", kind), filter).
				Order("created_at DESC").Order("id DESC")
			if filter.Limit != nil {
				end := *filter.Limit
				if filter.Offset != nil {
					end += *filter.Offset
				}
				query = query.Limit(end)
			}
			return query
		}
		// SQLite takes no ORDER BY nor LIMIT in a member of a compound
		// select: each branch is wrapped in a subquery.
		log := db.Raw("SELECT * FROM (?) AS usage_log", branch(&UsageRecord{}, "usage"))
		// A failure has no currency nor subscription coverage: a filter on
		// either is a filter on the usage records only.
		if filter.Currency == nil && filter.PlanCovered == nil {
			log = db.Raw("SELECT * FROM (?) AS usage_log UNION ALL SELECT * FROM (?) AS failure_log",
				branch(&UsageRecord{}, "usage"), branch(&RequestFailure{}, "failure"))
		}
		query := db.Table("(?) AS request_log", log).Order("created_at DESC").Order("id DESC")
		if filter.Limit != nil {
			query = query.Limit(*filter.Limit)
		}
		if filter.Offset != nil {
			query = query.Offset(*filter.Offset)
		}
		var rows []requestLogRow
		if err := query.Scan(&rows).Error; err != nil {
			return errors.WithStack(err)
		}

		var recordIDs, failureIDs []string
		for _, row := range rows {
			if row.Kind == "failure" {
				failureIDs = append(failureIDs, row.ID)
			} else {
				recordIDs = append(recordIDs, row.ID)
			}
		}
		records := map[string]*UsageRecord{}
		if len(recordIDs) > 0 {
			var found []*UsageRecord
			if err := db.Where("id IN ?", recordIDs).Find(&found).Error; err != nil {
				return errors.WithStack(err)
			}
			for _, r := range found {
				records[r.ID] = r
			}
		}
		failures := map[string]*RequestFailure{}
		if len(failureIDs) > 0 {
			var found []*RequestFailure
			if err := db.Where("id IN ?", failureIDs).Find(&found).Error; err != nil {
				return errors.WithStack(err)
			}
			for _, f := range found {
				failures[f.ID] = f
			}
		}

		entries = make([]port.RequestLogEntry, 0, len(rows))
		for _, row := range rows {
			switch {
			case row.Kind == "failure" && failures[row.ID] != nil:
				failure, err := failures[row.ID].toModel()
				if err != nil {
					return err
				}
				entries = append(entries, port.RequestLogEntry{Failure: failure})
			case row.Kind != "failure" && records[row.ID] != nil:
				entries = append(entries, port.RequestLogEntry{Record: &wrappedUsageRecord{records[row.ID]}})
			}
		}
		return nil
	})
	return entries, err
}

// GetRequestFailure implements port.UsageStore.
func (s *Store) GetRequestFailure(ctx context.Context, id model.RequestFailureID) (*model.RequestFailure, error) {
	var failure *model.RequestFailure
	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		var row RequestFailure
		if err := db.Where("id = ?", string(id)).First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.WithStack(port.ErrNotFound)
			}
			return errors.WithStack(err)
		}
		var err error
		failure, err = row.toModel()
		return err
	})
	return failure, err
}
