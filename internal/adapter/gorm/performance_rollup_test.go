package gorm_test

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/rs/xid"
	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	gormpkg "gorm.io/gorm"
)

func micros(d time.Duration) *int64 {
	us := d.Microseconds()
	return &us
}

// pastTimedUsage writes a past usage record with its timing, as the proxy
// records them since #252.
func pastTimedUsage(t *testing.T, db *gormpkg.DB, at time.Time, userID, orgID, teamID, providerID string, firstOutput, upstream time.Duration, completion int) string {
	t.Helper()
	rec := &xologorm.UsageRecord{
		ID: xid.New().String(), CreatedAt: at, UserID: userID, OrgID: orgID, TeamID: teamID, ProviderID: providerID, ModelID: "m-" + providerID,
		ProxyModelName: "router", ResolvedModelName: "org/" + providerID, PromptTokens: 10, CompletionTokens: completion, TotalTokens: 10 + completion,
		Cost: 5, Currency: "EUR", Status: "ok", Streamed: firstOutput > 0, UpstreamUs: micros(upstream),
	}
	if firstOutput > 0 {
		rec.FirstOutputUs = micros(firstOutput)
	}
	if err := db.Create(rec).Error; err != nil {
		t.Fatalf("create past usage: %v", err)
	}
	return rec.ID
}

// pipelineTrace is the trace of a request through a middleware wrapping a
// virtual model, whose block node refused it when refused is set.
func pipelineTrace(refused bool) []model.TraceSpan {
	mw := model.PipelineGraphRef{Kind: model.PipelineGraphMiddleware, ID: "mw-1"}
	vm := model.PipelineGraphRef{Kind: model.PipelineGraphVirtualModel, ID: "vm-1"}
	status := model.TraceSpanOK
	if refused {
		status = model.TraceSpanRejected
	}
	node := func(ref model.PipelineGraphRef, parent int, d time.Duration, status model.TraceSpanStatus) model.TraceSpan {
		return model.TraceSpan{Kind: model.TraceSpanPipelineNode, Name: "n", Parent: parent, Duration: d, Status: status,
			Attributes: map[string]string{"node_id": "n", "phase": "forward", model.TraceAttributeGraph: ref.String()}}
	}
	return []model.TraceSpan{
		node(mw, -1, 30*time.Millisecond, status),
		node(vm, 0, 20*time.Millisecond, status),
	}
}

func pastTrace(t *testing.T, db *gormpkg.DB, recordID, orgID, userID string, at time.Time, spans []model.TraceSpan) {
	t.Helper()
	data, err := xologorm.EncodeTraceSpans(spans)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&xologorm.UsageTrace{UsageRecordID: recordID, OrgID: orgID, UserID: userID, CreatedAt: at, Spans: data}).Error; err != nil {
		t.Fatalf("create past trace: %v", err)
	}
}

func pastFailure(t *testing.T, db *gormpkg.DB, at time.Time, userID, orgID, providerID, errorClass string, spans []model.TraceSpan) {
	t.Helper()
	row := &xologorm.RequestFailure{
		ID: xid.New().String(), CreatedAt: at, UserID: userID, OrgID: orgID, ProviderID: providerID, ModelID: "m-" + providerID,
		ProxyModelName: "router", ErrorClass: errorClass,
	}
	if spans != nil {
		data, err := xologorm.EncodeTraceSpans(spans)
		if err != nil {
			t.Fatal(err)
		}
		row.Spans = &data
	}
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("create past failure: %v", err)
	}
}

func sortedPerformance(rows []port.Performance) []port.Performance {
	sort.Slice(rows, func(i, j int) bool { return rows[i].Key < rows[j].Key })
	return rows
}

// The performance of a period reads the whole days from the daily sums and
// the rest from the records and the failures: it must be the one they alone
// give, and the sums written as requests are recorded must be the ones a
// rebuild computes.
func TestPerformanceRollups(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := context.Background()
		store := newStoreOn(t, db)
		migrateSchema(t, store)

		since := localNoon(5).Add(2 * time.Hour)
		// Before the period.
		pastTimedUsage(t, db, localNoon(9), "u1", "org-1", "", "p1", 0, time.Second, 10)
		// The partial first day, and whole days.
		pastTimedUsage(t, db, localNoon(5).Add(3*time.Hour), "u1", "org-1", "", "p1", 0, 250*time.Millisecond, 10)
		traced := pastTimedUsage(t, db, localNoon(4), "u1", "org-1", "team-1", "p1", 200*time.Millisecond, 2*time.Second, 90)
		pastTrace(t, db, traced, "org-1", "u1", localNoon(4), pipelineTrace(false))
		pastTimedUsage(t, db, localNoon(3), "u2", "org-1", "", "p2", 0, 1800*time.Millisecond, 10)
		pastTimedUsage(t, db, localNoon(2), "u2", "org-2", "", "p1", 0, 40*time.Millisecond, 10)
		// A record from before the timings were measured.
		pastUsage(t, db, localNoon(3), "u1", "org-1", "legacy", 1, false)
		pastFailure(t, db, localNoon(3), "u1", "org-1", "p1", "http_502", nil)
		pastFailure(t, db, localNoon(2), "u1", "org-1", "", "rejected", pipelineTrace(true))
		if err := xologorm.RebuildUsageDaily(db); err != nil {
			t.Fatalf("RebuildUsageDaily: %v", err)
		}

		// Today, through the store.
		upstream, firstOutput := 3*time.Second, 300*time.Millisecond
		today := model.NewUsageRecord("u1", "", "org-1", "", "p1", "m-p1", "router", "", 10, 0, 60, 5, "EUR", model.CostSourceComputed, "org/p1")
		today.SetTiming(model.UsageTiming{FirstOutput: &firstOutput, Upstream: &upstream})
		today.SetTrace(&model.UsageTrace{Spans: pipelineTrace(false)})
		if err := store.RecordUsage(ctx, today); err != nil {
			t.Fatalf("RecordUsage: %+v", err)
		}
		failure := model.NewRequestFailure()
		failure.UserID, failure.OrgID, failure.ErrorClass = "u2", "org-1", "rejected"
		failure.ProxyModelName = "router"
		failure.Trace = &model.UsageTrace{Spans: pipelineTrace(true)}
		if err := store.RecordRequestFailure(ctx, failure); err != nil {
			t.Fatalf("RecordRequestFailure: %+v", err)
		}

		org1, user1, team1 := model.OrgID("org-1"), model.UserID("u1"), model.TeamID("team-1")
		until := time.Now().Add(time.Hour)
		filters := map[string]port.UsageFilter{
			"organization": {OrgID: &org1, Since: &since},
			"user":         {OrgID: &org1, UserID: &user1, Since: &since},
			"team":         {OrgID: &org1, TeamID: &team1, Since: &since},
		}
		dimensions := []port.PerformanceDimension{port.PerformanceTotal, port.PerformanceByDay, port.PerformanceByProvider, port.PerformanceByModel}
		read := func() map[string][]port.Performance {
			out := map[string][]port.Performance{}
			for name, filter := range filters {
				for _, by := range dimensions {
					got, err := store.QueryPerformance(ctx, filter, by)
					if err != nil {
						t.Fatalf("%s by %q: %+v", name, by, err)
					}
					recordsOnly := filter
					recordsOnly.Until = &until
					want, err := store.QueryPerformance(ctx, recordsOnly, by)
					if err != nil {
						t.Fatalf("%s by %q, records only: %+v", name, by, err)
					}
					got, want = sortedPerformance(got), sortedPerformance(want)
					if len(got) != len(want) {
						t.Fatalf("%s by %q: %d rows, %d from the records alone: %+v / %+v", name, by, len(got), len(want), got, want)
					}
					for i := range got {
						if got[i] != want[i] {
							t.Errorf("%s by %q: %+v, records alone give %+v", name, by, got[i], want[i])
						}
					}
					out[name+"/"+string(by)] = got
				}
			}
			return out
		}
		before := read()

		total := before["organization/"][0]
		if total.Requests != 5 || total.ProviderFailures != 1 || total.Refusals != 2 {
			t.Errorf("organization total = %+v, want 5 answered (one unmeasured), 1 provider failure, 2 refusals", total)
		}
		if total.Latency.Count() != 4 {
			t.Errorf("latencies counted = %d, want the 4 measured answers", total.Latency.Count())
		}
		if total.StreamedOutputTokens != 150 || total.StreamedGeneration != 1800*time.Millisecond+2700*time.Millisecond {
			t.Errorf("throughput sums = %d tokens over %s", total.StreamedOutputTokens, total.StreamedGeneration)
		}
		if rate, ok := total.ErrorRate(); !ok || rate != 1.0/6 {
			t.Errorf("error rate = %v, %v", rate, ok)
		}

		pipelines := func() map[model.PipelineGraphRef]port.PipelineUsage {
			usage, err := store.QueryPipelineUsage(ctx, port.PipelineUsageFilter{OrgID: org1, Since: since})
			if err != nil {
				t.Fatalf("QueryPipelineUsage: %+v", err)
			}
			out := map[model.PipelineGraphRef]port.PipelineUsage{}
			for _, u := range usage {
				out[u.Graph] = u
			}
			return out
		}
		live := pipelines()
		vm := live[model.PipelineGraphRef{Kind: model.PipelineGraphVirtualModel, ID: "vm-1"}]
		mw := live[model.PipelineGraphRef{Kind: model.PipelineGraphMiddleware, ID: "mw-1"}]
		if vm.Runs != 4 || vm.Refusals != 2 || vm.AddedLatency.Count() != 4 {
			t.Errorf("virtual model = %+v, want 4 runs and 2 refusals", vm)
		}
		if mw.Runs != 4 || mw.Refusals != 0 {
			t.Errorf("middleware = %+v, want 4 runs and the refusals left to the virtual model", mw)
		}

		// A rebuild computes what the live writes summed.
		if err := xologorm.RebuildUsageDaily(db); err != nil {
			t.Fatalf("RebuildUsageDaily: %v", err)
		}
		after := read()
		for key, rows := range before {
			for i := range rows {
				if after[key][i] != rows[i] {
					t.Errorf("%s after a rebuild: %+v, before %+v", key, after[key][i], rows[i])
				}
			}
		}
		rebuilt := pipelines()
		for ref, usage := range live {
			if rebuilt[ref] != usage {
				t.Errorf("%s after a rebuild: %+v, before %+v", ref, rebuilt[ref], usage)
			}
		}
	})
}
