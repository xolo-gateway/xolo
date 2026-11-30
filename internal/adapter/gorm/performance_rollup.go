package gorm

import (
	"fmt"
	"reflect"
	"time"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// LatencyColumns holds a model.LatencyHistogram as one column per bucket, so
// that the daily sums add histograms in SQL like any other counter. Embedded
// with a prefix: the columns of the usage_daily latency are latency_b00 to
// latency_b17.
type LatencyColumns struct {
	B00 int64 `gorm:"not null;default:0"`
	B01 int64 `gorm:"not null;default:0"`
	B02 int64 `gorm:"not null;default:0"`
	B03 int64 `gorm:"not null;default:0"`
	B04 int64 `gorm:"not null;default:0"`
	B05 int64 `gorm:"not null;default:0"`
	B06 int64 `gorm:"not null;default:0"`
	B07 int64 `gorm:"not null;default:0"`
	B08 int64 `gorm:"not null;default:0"`
	B09 int64 `gorm:"not null;default:0"`
	B10 int64 `gorm:"not null;default:0"`
	B11 int64 `gorm:"not null;default:0"`
	B12 int64 `gorm:"not null;default:0"`
	B13 int64 `gorm:"not null;default:0"`
	B14 int64 `gorm:"not null;default:0"`
	B15 int64 `gorm:"not null;default:0"`
	B16 int64 `gorm:"not null;default:0"`
	B17 int64 `gorm:"not null;default:0"`
}

func init() {
	if reflect.TypeOf(LatencyColumns{}).NumField() != model.LatencyBuckets {
		panic("LatencyColumns does not hold every bucket of model.LatencyHistogram")
	}
}

// histogram returns the histogram the columns hold.
func (c LatencyColumns) histogram() model.LatencyHistogram {
	var h model.LatencyHistogram
	v := reflect.ValueOf(c)
	for i := range h {
		h[i] = v.Field(i).Int()
	}
	return h
}

// latencyColumns returns the columns of a histogram.
func latencyColumns(h model.LatencyHistogram) LatencyColumns {
	var c LatencyColumns
	v := reflect.ValueOf(&c).Elem()
	for i, n := range h {
		v.Field(i).SetInt(n)
	}
	return c
}

// latencyColumnNames returns the names of the columns of a histogram embedded
// under prefix.
func latencyColumnNames(prefix string) []string {
	names := make([]string, model.LatencyBuckets)
	for i := range names {
		names[i] = fmt.Sprintf("%sb%02d", prefix, i)
	}
	return names
}

// latencyBucketExpr returns the SQL expression of the bucket of a latency in
// microseconds, -1 when it is NULL.
func latencyBucketExpr(column string) string {
	expr := "CASE WHEN " + column + " IS NULL THEN -1"
	for i, bound := range model.LatencyBounds {
		expr += fmt.Sprintf(" WHEN %s <= %d THEN %d", column, bound.Microseconds(), i)
	}
	return expr + fmt.Sprintf(" ELSE %d END", model.LatencyBuckets-1)
}

// providerLatencyUsExpr is the SQL expression of the provider latency of a
// stored request, see model.ProviderLatency.
const providerLatencyUsExpr = "COALESCE(first_output_us, upstream_us)"

// The SQL expressions of the generation time and the output of a request
// that counts towards the throughput, see model.Throughput; zero otherwise.
const (
	streamedThroughputCond   = "first_output_us IS NOT NULL AND upstream_us > first_output_us AND completion_tokens > 0"
	streamedGenerationUsExpr = "CASE WHEN " + streamedThroughputCond + " THEN upstream_us - first_output_us ELSE 0 END"
	streamedOutputTokensExpr = "CASE WHEN " + streamedThroughputCond + " THEN completion_tokens ELSE 0 END"
)

// requestPerformance is the contribution of a stored request to the latency
// and throughput of its day: its latency histogram, and its output tokens and
// generation time when it counts towards the throughput.
func requestPerformance(r *UsageRecord) (LatencyColumns, int64, int64) {
	timing := model.UsageTiming{
		Routing:     microsToDuration(r.RoutingUs),
		FirstOutput: microsToDuration(r.FirstOutputUs),
		Upstream:    microsToDuration(r.UpstreamUs),
	}
	var h model.LatencyHistogram
	if latency, ok := model.ProviderLatency(timing); ok {
		h.Observe(latency)
	}
	var tokens, generationUs int64
	if generation, ok := timing.Generation(); ok && generation > 0 && r.CompletionTokens > 0 {
		tokens, generationUs = int64(r.CompletionTokens), generation.Microseconds()
	}
	return latencyColumns(h), tokens, generationUs
}

// Failure kinds of the failure_daily counts: a call the provider failed, and
// a request the pipeline refused before any provider.
const (
	failureKindProvider = "provider"
	failureKindRejected = "rejected"
)

// failureKind returns the kind of a stored failure.
func failureKind(errorClass string) string {
	if errorClass == "rejected" {
		return failureKindRejected
	}
	return failureKindProvider
}

// failureKindExpr is failureKind in SQL.
const failureKindExpr = "CASE WHEN error_class = 'rejected' THEN '" + failureKindRejected + "' ELSE '" + failureKindProvider + "' END"

const failureDailyTable = "failure_daily"

// FailureDaily counts the request failures of one server-local day sharing
// the attributes the performance indicators filter or group on, as
// usage_daily sums the usage records. The error rates read it instead of the
// failures, which the traces retention purges.
//
// A row is written with the failure, in the same transaction.
type FailureDaily struct {
	OrgID         string `gorm:"primaryKey"`
	Day           string `gorm:"primaryKey"`
	UserID        string `gorm:"primaryKey"`
	ApplicationID string `gorm:"primaryKey"`
	TeamID        string `gorm:"primaryKey"`
	ProviderID    string `gorm:"primaryKey"`
	ModelID       string `gorm:"primaryKey"`
	// ModelName is the model as the client asked for it.
	ModelName string `gorm:"primaryKey"`
	// Kind is failureKindProvider or failureKindRejected.
	Kind     string `gorm:"primaryKey"`
	Failures int64  `gorm:"not null;default:0"`
}

func (FailureDaily) TableName() string { return failureDailyTable }

func failureDailyRow(f *RequestFailure) *FailureDaily {
	return &FailureDaily{
		OrgID: f.OrgID, Day: usageDay(f.CreatedAt), UserID: f.UserID, ApplicationID: f.ApplicationID,
		TeamID: f.TeamID, ProviderID: f.ProviderID, ModelID: f.ModelID, ModelName: f.ProxyModelName,
		Kind: failureKind(f.ErrorClass), Failures: 1,
	}
}

// upsertFailureDaily runs (or, on a dry-run session, renders) the upsert of
// the day a failure falls into.
func upsertFailureDaily(db *gorm.DB, f *RequestFailure) *gorm.DB {
	row := failureDailyRow(f)
	return db.Clauses(clause.OnConflict{
		Columns: []clause.Column{
			{Name: "org_id"}, {Name: "day"}, {Name: "user_id"}, {Name: "application_id"}, {Name: "team_id"},
			{Name: "provider_id"}, {Name: "model_id"}, {Name: "model_name"}, {Name: "kind"},
		},
		DoUpdates: clause.Assignments(map[string]any{
			"failures": gorm.Expr(failureDailyTable+".failures + ?", row.Failures),
		}),
	}).Create(row)
}

const pipelineDailyTable = "pipeline_daily"

// PipelineDaily counts, per server-local day, the requests that ran a
// pipeline — a virtual model, a middleware or a personal virtual model,
// designated by its graph reference (model.PipelineGraphRef) — the refusals
// its nodes raised, and a histogram of the work its own nodes did for each
// request (model.PipelineRun). usage_daily cannot carry it: it files a request
// under the model it resolved to.
//
// Rows are written with the usage record or the failure, in the same
// transaction, from the graph references of its trace.
//
// idx_pipeline_daily_user serves the reads of one member across their
// organizations, which the primary key, led by org_id, cannot (#268).
type PipelineDaily struct {
	OrgID     string `gorm:"primaryKey"`
	Day       string `gorm:"primaryKey;index:idx_pipeline_daily_user,priority:3"`
	UserID    string `gorm:"primaryKey;index:idx_pipeline_daily_user,priority:1"`
	TeamID    string `gorm:"primaryKey"`
	GraphKind string `gorm:"primaryKey;index:idx_pipeline_daily_user,priority:2"`
	GraphID   string `gorm:"primaryKey"`
	Runs      int64  `gorm:"not null;default:0"`
	Refusals  int64  `gorm:"not null;default:0"`
	// AddedLatency is the histogram of the work the pipeline's own nodes did
	// for each request: the time it added to it.
	AddedLatency LatencyColumns `gorm:"embedded;embeddedPrefix:added_latency_"`
}

func (PipelineDaily) TableName() string { return pipelineDailyTable }

// pipelineDailyRows returns the contribution of a request's trace to the
// days of the pipelines it ran.
func pipelineDailyRows(orgID, userID, teamID string, at time.Time, trace *model.UsageTrace) []*PipelineDaily {
	runs := model.PipelineRuns(trace)
	rows := make([]*PipelineDaily, 0, len(runs))
	for _, run := range runs {
		var h model.LatencyHistogram
		h.Observe(run.OwnWork)
		row := &PipelineDaily{
			OrgID: orgID, Day: usageDay(at), UserID: userID, TeamID: teamID,
			GraphKind: string(run.Graph.Kind), GraphID: run.Graph.ID,
			Runs: 1, AddedLatency: latencyColumns(h),
		}
		if run.Rejected {
			row.Refusals = 1
		}
		rows = append(rows, row)
	}
	return rows
}

// upsertPipelineDaily runs (or renders) the upsert of a pipeline's day.
func upsertPipelineDaily(db *gorm.DB, row *PipelineDaily) *gorm.DB {
	add := func(column string, value any) clause.Expr {
		return gorm.Expr(pipelineDailyTable+"."+column+" + ?", value)
	}
	updates := map[string]any{
		"runs":     add("runs", row.Runs),
		"refusals": add("refusals", row.Refusals),
	}
	h := row.AddedLatency.histogram()
	for i, name := range latencyColumnNames("added_latency_") {
		updates[name] = add(name, h[i])
	}
	return db.Clauses(clause.OnConflict{
		Columns: []clause.Column{
			{Name: "org_id"}, {Name: "day"}, {Name: "user_id"}, {Name: "team_id"}, {Name: "graph_kind"}, {Name: "graph_id"},
		},
		DoUpdates: clause.Assignments(updates),
	}).Create(row)
}

// recordFailureRollups adds a stored failure to its day and to the days of
// the pipelines its trace ran.
func recordFailureRollups(db *gorm.DB, f *RequestFailure, trace *model.UsageTrace) error {
	if err := upsertFailureDaily(db, f).Error; err != nil {
		return errors.WithStack(err)
	}
	for _, row := range pipelineDailyRows(f.OrgID, f.UserID, f.TeamID, f.CreatedAt, trace) {
		if err := upsertPipelineDaily(db, row).Error; err != nil {
			return errors.WithStack(err)
		}
	}
	return nil
}

// recordPipelineRows returns the contribution of a usage record to the days
// of the pipelines its trace ran.
func recordPipelineRows(record model.UsageRecord, row *UsageRecord) []*PipelineDaily {
	carrier, ok := record.(model.UsageTraceCarrier)
	if !ok {
		return nil
	}
	// The record's date is set by its own Create, which runs first; the
	// model's is the fallback for a statement rendered before it.
	createdAt := row.CreatedAt
	if createdAt.IsZero() {
		createdAt = record.CreatedAt()
	}
	return pipelineDailyRows(row.OrgID, row.UserID, row.TeamID, createdAt, carrier.Trace())
}

// migratePerformanceRollups adds the latency and throughput of usage_daily
// and creates failure_daily and pipeline_daily, then fills them from the
// history (#265). The history before the timings were measured (#252) keeps
// empty histograms; the pipelines are filled from the traces the retention
// kept.
//
// Like migrateUsageDaily, it must run with the other instances stopped: a
// request an older instance records after the backfill never reaches the new
// sums. RebuildUsageDaily repairs them.
func migratePerformanceRollups(tx *gorm.DB) error {
	if err := tx.AutoMigrate(&UsageDaily{}, &FailureDaily{}, &PipelineDaily{}); err != nil {
		return errors.WithStack(err)
	}
	return errors.WithStack(tx.Transaction(backfillPerformanceRollups))
}

// backfillPerformanceRollups fills the latency and throughput of the
// usage_daily rows and rebuilds failure_daily and pipeline_daily.
func backfillPerformanceRollups(tx *gorm.DB) error {
	if err := backfillUsageLatency(tx); err != nil {
		return err
	}
	if err := backfillFailureDaily(tx); err != nil {
		return err
	}
	return backfillPipelineDaily(tx)
}

// usageDailyKey is the primary key of a usage_daily row.
type usageDailyKey struct {
	OrgID, Day, UserID, ApplicationID, TeamID, ProviderID, ModelID, ModelName, Currency string
	PlanCovered                                                                         int
}

// backfillUsageLatency sets the latency histogram and the throughput sums of
// every usage_daily row from the records of its day, leaving its other sums —
// the energy kept as the requests were recorded among them — as they are.
// The records are bucketed by UTC quarter of an hour in SQL and turned into
// the server's day in Go, as backfillUsageDaily does.
func backfillUsageLatency(tx *gorm.DB) error {
	quarterExpr := utcQuarterExpr(tx)
	keys := "org_id, COALESCE(user_id, ''), COALESCE(application_id, ''), COALESCE(team_id, ''), provider_id, model_id, " +
		"COALESCE(NULLIF(resolved_model_name, ''), proxy_model_name), COALESCE(currency, ''), plan_covered"
	bucketExpr := latencyBucketExpr(providerLatencyUsExpr)
	rows, err := tx.Raw(`
		SELECT ` + quarterExpr + ` as quarter, org_id, COALESCE(user_id, '') as user_id, COALESCE(application_id, '') as application_id,
			COALESCE(team_id, '') as team_id, provider_id, model_id, COALESCE(NULLIF(resolved_model_name, ''), proxy_model_name) as model_name,
			COALESCE(currency, '') as currency, plan_covered, ` + bucketExpr + ` as bucket, COUNT(*) as requests,
			COALESCE(SUM(` + streamedOutputTokensExpr + `), 0) as streamed_output_tokens,
			COALESCE(SUM(` + streamedGenerationUsExpr + `), 0) as streamed_generation_us
		  FROM usage_records
		 WHERE first_output_us IS NOT NULL OR upstream_us IS NOT NULL
		 GROUP BY ` + quarterExpr + `, ` + keys + `, ` + bucketExpr).Rows()
	if err != nil {
		return errors.WithStack(err)
	}
	defer rows.Close()

	type sums struct {
		latency              model.LatencyHistogram
		streamedOutputTokens int64
		streamedGenerationUs int64
	}
	days := map[usageDailyKey]*sums{}
	for rows.Next() {
		var q struct {
			Quarter                                                                        string
			OrgID, UserID, ApplicationID, TeamID, ProviderID, ModelID, ModelName, Currency string
			PlanCovered, Bucket                                                            int
			Requests, StreamedOutputTokens, StreamedGenerationUs                           int64
		}
		if err := tx.ScanRows(rows, &q); err != nil {
			return errors.WithStack(err)
		}
		day, err := localDayOfQuarter(q.Quarter)
		if err != nil {
			return err
		}
		key := usageDailyKey{q.OrgID, day, q.UserID, q.ApplicationID, q.TeamID, q.ProviderID, q.ModelID, q.ModelName, q.Currency, q.PlanCovered}
		s, ok := days[key]
		if !ok {
			s = &sums{}
			days[key] = s
		}
		if q.Bucket >= 0 && q.Bucket < model.LatencyBuckets {
			s.latency[q.Bucket] += q.Requests
		}
		s.streamedOutputTokens += q.StreamedOutputTokens
		s.streamedGenerationUs += q.StreamedGenerationUs
	}
	if err := rows.Err(); err != nil {
		return errors.WithStack(err)
	}
	rows.Close()

	names := latencyColumnNames("latency_")
	for key, s := range days {
		updates := map[string]any{
			"streamed_output_tokens": s.streamedOutputTokens,
			"streamed_generation_us": s.streamedGenerationUs,
		}
		for i, name := range names {
			updates[name] = s.latency[i]
		}
		err := tx.Model(&UsageDaily{}).
			Where("org_id = ? AND day = ? AND user_id = ? AND application_id = ? AND team_id = ? AND provider_id = ? AND model_id = ? AND model_name = ? AND currency = ? AND plan_covered = ?",
				key.OrgID, key.Day, key.UserID, key.ApplicationID, key.TeamID, key.ProviderID, key.ModelID, key.ModelName, key.Currency, key.PlanCovered).
			Updates(updates).Error
		if err != nil {
			return errors.WithStack(err)
		}
	}
	return nil
}

// backfillFailureDaily recounts failure_daily from request_failures, for the
// days they still cover (see replaceRecountedDays): the failures are purged
// on the traces retention, the counts of older days are kept.
func backfillFailureDaily(tx *gorm.DB) error {
	quarterExpr := utcQuarterExpr(tx)
	keys := "org_id, user_id, application_id, team_id, provider_id, model_id, proxy_model_name, " + failureKindExpr
	rows, err := tx.Raw(`
		SELECT ` + quarterExpr + ` as quarter, org_id, user_id, application_id, team_id, provider_id, model_id,
			proxy_model_name as model_name, ` + failureKindExpr + ` as kind, COUNT(*) as failures
		  FROM request_failures
		 GROUP BY ` + quarterExpr + `, ` + keys).Rows()
	if err != nil {
		return errors.WithStack(err)
	}
	defer rows.Close()

	days := map[FailureDaily]*FailureDaily{}
	for rows.Next() {
		var q struct {
			Quarter string
			FailureDaily
		}
		if err := tx.ScanRows(rows, &q); err != nil {
			return errors.WithStack(err)
		}
		day, err := localDayOfQuarter(q.Quarter)
		if err != nil {
			return err
		}
		key := q.FailureDaily
		key.Day, key.Failures = day, 0
		row, ok := days[key]
		if !ok {
			row = new(FailureDaily)
			*row = key
			days[key] = row
		}
		row.Failures += q.Failures
	}
	if err := rows.Err(); err != nil {
		return errors.WithStack(err)
	}
	rows.Close()
	recounted := make([]string, 0, len(days))
	for key := range days {
		recounted = append(recounted, key.Day)
	}
	first, err := replaceRecountedDays(tx, failureDailyTable, recounted)
	if err != nil {
		return err
	}
	// The first day keeps, for each key, the larger count: the stored one
	// when the purge cut the day through.
	var stored []FailureDaily
	if err := tx.Where("day = ?", first).Find(&stored).Error; err != nil {
		return errors.WithStack(err)
	}
	storedFailures := make(map[FailureDaily]int64, len(stored))
	for _, row := range stored {
		key := row
		key.Failures = 0
		storedFailures[key] = row.Failures
	}
	daily := make([]*FailureDaily, 0, len(days))
	for key, row := range days {
		if row.Day == first {
			if n, ok := storedFailures[key]; ok {
				if n >= row.Failures {
					continue
				}
				err := tx.Where("org_id = ? AND day = ? AND user_id = ? AND application_id = ? AND team_id = ? AND provider_id = ? AND model_id = ? AND model_name = ? AND kind = ?",
					key.OrgID, key.Day, key.UserID, key.ApplicationID, key.TeamID, key.ProviderID, key.ModelID, key.ModelName, key.Kind).
					Delete(&FailureDaily{}).Error
				if err != nil {
					return errors.WithStack(err)
				}
			}
		}
		daily = append(daily, row)
	}
	if len(daily) == 0 {
		return nil
	}
	return errors.WithStack(tx.CreateInBatches(daily, 500).Error)
}

// replaceRecountedDays deletes the rows of table for the days recounted from
// sources the traces retention purges, but the first of them, which it
// returns. The days the sources no longer cover keep their rows: the daily
// counts exist to outlive the sources. The first day the sources cover may
// have lost the part of it the purge removed: the caller reconciles it key by
// key, keeping the larger count — a purge only ever removes requests.
func replaceRecountedDays(tx *gorm.DB, table string, days []string) (string, error) {
	first := ""
	for _, day := range days {
		if first == "" || day < first {
			first = day
		}
	}
	later := make([]string, 0, len(days))
	seen := map[string]bool{first: true}
	for _, day := range days {
		if !seen[day] {
			seen[day] = true
			later = append(later, day)
		}
	}
	if len(later) == 0 {
		return first, nil
	}
	if err := tx.Exec("DELETE FROM "+table+" WHERE day IN ?", later).Error; err != nil {
		return "", errors.WithStack(err)
	}
	return first, nil
}

// backfillPipelineDaily recounts pipeline_daily from the traces of the usage
// records and of the failures, for the days they still cover (see
// replaceRecountedDays). The traces are decoded in Go, read as they come
// rather than loaded at once; the retention bounds them.
func backfillPipelineDaily(tx *gorm.DB) error {
	type pipelineKey struct{ OrgID, Day, UserID, TeamID, GraphKind, GraphID string }
	days := map[pipelineKey]*PipelineDaily{}
	add := func(orgID, userID, teamID string, at time.Time, data string) error {
		spans, err := decodeSpans(data)
		if err != nil {
			return err
		}
		for _, row := range pipelineDailyRows(orgID, userID, teamID, at, &model.UsageTrace{Spans: spans}) {
			key := pipelineKey{row.OrgID, row.Day, row.UserID, row.TeamID, row.GraphKind, row.GraphID}
			existing, ok := days[key]
			if !ok {
				days[key] = row
				continue
			}
			existing.Runs += row.Runs
			existing.Refusals += row.Refusals
			h := existing.AddedLatency.histogram()
			h.Add(row.AddedLatency.histogram())
			existing.AddedLatency = latencyColumns(h)
		}
		return nil
	}
	scan := func(query string) error {
		rows, err := tx.Raw(query).Rows()
		if err != nil {
			return errors.WithStack(err)
		}
		defer rows.Close()
		for rows.Next() {
			var q struct {
				OrgID, UserID, TeamID string
				CreatedAt             time.Time
				Spans                 string
			}
			if err := tx.ScanRows(rows, &q); err != nil {
				return errors.WithStack(err)
			}
			if err := add(q.OrgID, q.UserID, q.TeamID, q.CreatedAt, q.Spans); err != nil {
				return err
			}
		}
		return errors.WithStack(rows.Err())
	}
	if err := scan(`SELECT t.org_id as org_id, t.user_id as user_id, COALESCE(r.team_id, '') as team_id, t.created_at as created_at, t.spans as spans
		  FROM usage_traces t LEFT JOIN usage_records r ON r.id = t.usage_record_id`); err != nil {
		return err
	}
	if err := scan(`SELECT org_id, user_id, team_id, created_at, spans FROM request_failures WHERE spans IS NOT NULL`); err != nil {
		return err
	}
	recounted := make([]string, 0, len(days))
	for key := range days {
		recounted = append(recounted, key.Day)
	}
	first, err := replaceRecountedDays(tx, pipelineDailyTable, recounted)
	if err != nil {
		return err
	}
	// The first day keeps, for each pipeline and each figure — runs,
	// refusals, every bucket of the added latency — the larger of the stored
	// and the recounted one: the stored ones still hold the requests whose
	// traces the purge removed when it cut the day through.
	var stored []PipelineDaily
	if err := tx.Where("day = ?", first).Find(&stored).Error; err != nil {
		return errors.WithStack(err)
	}
	storedRows := make(map[pipelineKey]PipelineDaily, len(stored))
	for _, row := range stored {
		storedRows[pipelineKey{row.OrgID, row.Day, row.UserID, row.TeamID, row.GraphKind, row.GraphID}] = row
	}
	daily := make([]*PipelineDaily, 0, len(days))
	for key, row := range days {
		if row.Day == first {
			if previous, ok := storedRows[key]; ok {
				merged := *row
				merged.Runs = max(previous.Runs, row.Runs)
				merged.Refusals = max(previous.Refusals, row.Refusals)
				storedLatency, recountLatency := previous.AddedLatency.histogram(), row.AddedLatency.histogram()
				for i := range storedLatency {
					recountLatency[i] = max(storedLatency[i], recountLatency[i])
				}
				merged.AddedLatency = latencyColumns(recountLatency)
				if merged == previous {
					continue
				}
				err := tx.Where("org_id = ? AND day = ? AND user_id = ? AND team_id = ? AND graph_kind = ? AND graph_id = ?",
					key.OrgID, key.Day, key.UserID, key.TeamID, key.GraphKind, key.GraphID).
					Delete(&PipelineDaily{}).Error
				if err != nil {
					return errors.WithStack(err)
				}
				row = &merged
			}
		}
		daily = append(daily, row)
	}
	if len(daily) == 0 {
		return nil
	}
	return errors.WithStack(tx.CreateInBatches(daily, 500).Error)
}

// rollbackPerformanceRollups drops what migratePerformanceRollups added.
func rollbackPerformanceRollups(tx *gorm.DB) error {
	if err := tx.Migrator().DropTable(&FailureDaily{}, &PipelineDaily{}); err != nil {
		return errors.WithStack(err)
	}
	columns := append(latencyColumnNames("latency_"), "streamed_output_tokens", "streamed_generation_us")
	for _, column := range columns {
		if err := tx.Migrator().DropColumn(&UsageDaily{}, column); err != nil {
			return errors.WithStack(err)
		}
	}
	return nil
}
