package gorm_test

import (
	"context"
	"errors"
	"testing"
	"time"

	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

func TestUsageStore_RequestLog(t *testing.T) {
	eachBackend(t, scenarioUsageStoreRequestLog)
}

// scenarioUsageStoreRequestLog asserts that the request log interleaves the
// usage records and the failures by date, pages through both at once, keeps
// the filters of the usage log, and leaves the failures out when a filter only
// a usage record can match is set.
func scenarioUsageStoreRequestLog(t *testing.T, store *xologorm.Store) {
	ctx := context.Background()
	orgID, otherOrgID := model.NewOrgID(), model.NewOrgID()
	user := model.NewUserID()

	newRecord := func(org model.OrgID) model.UsageRecord {
		r := model.NewUsageRecord(user, "", org, "", model.NewProviderID(), model.NewLLMModelID(),
			"m", "", 1, 0, 1, 10, "EUR", model.CostSourceComputed, "")
		if err := store.RecordUsage(ctx, r); err != nil {
			t.Fatalf("RecordUsage: %+v", err)
		}
		got, err := store.GetUsageRecord(ctx, r.ID())
		if err != nil {
			t.Fatalf("GetUsageRecord: %+v", err)
		}
		return got
	}
	newFailure := func(org model.OrgID, at time.Time) *model.RequestFailure {
		f := model.NewRequestFailure()
		f.UserID = user
		f.OrgID = org
		f.ErrorClass = "http_502"
		f.HTTPStatus = 502
		f.CreatedAt = at
		if err := store.RecordRequestFailure(ctx, f); err != nil {
			t.Fatalf("RecordRequestFailure: %+v", err)
		}
		return f
	}

	older := newRecord(orgID)
	newer := newRecord(orgID)
	newRecord(otherOrgID)
	// Dated around the records: the oldest entry, one between them and the
	// newest one.
	first := newFailure(orgID, older.CreatedAt().Add(-time.Hour))
	newFailure(orgID, older.CreatedAt().Add(newer.CreatedAt().Sub(older.CreatedAt())/2))
	last := newFailure(orgID, newer.CreatedAt().Add(time.Hour))
	newFailure(otherOrgID, newer.CreatedAt())

	ids := func(entries []port.RequestLogEntry) []string {
		out := make([]string, len(entries))
		for i, e := range entries {
			if e.Failure != nil {
				out[i] = "failure:" + string(e.Failure.ID)
			} else {
				out[i] = "usage:" + string(e.Record.ID())
			}
		}
		return out
	}

	entries, err := store.QueryRequestLog(ctx, port.UsageFilter{OrgID: &orgID})
	if err != nil {
		t.Fatalf("QueryRequestLog: %+v", err)
	}
	got := ids(entries)
	if len(got) != 5 {
		t.Fatalf("entries = %v, want the 2 records and the 3 failures of the organization", got)
	}
	if got[0] != "failure:"+string(last.ID) || got[4] != "failure:"+string(first.ID) {
		t.Errorf("entries = %v, want the newest failure first and the oldest last", got)
	}
	positions := map[string]int{}
	for i, id := range got {
		positions[id] = i
	}
	if positions["usage:"+string(newer.ID())] > positions["usage:"+string(older.ID())] {
		t.Errorf("entries = %v, want the newer record before the older one", got)
	}
	if entries[0].Failure == nil || entries[0].Failure.HTTPStatus != 502 {
		t.Errorf("the failure is not read back whole: %+v", entries[0].Failure)
	}

	limit, offset := 2, 1
	page, err := store.QueryRequestLog(ctx, port.UsageFilter{OrgID: &orgID, Limit: &limit, Offset: &offset})
	if err != nil {
		t.Fatalf("QueryRequestLog page: %+v", err)
	}
	if p := ids(page); len(p) != 2 || p[0] != got[1] || p[1] != got[2] {
		t.Errorf("page = %v, want %v", p, got[1:3])
	}

	eur := "EUR"
	billed, err := store.QueryRequestLog(ctx, port.UsageFilter{OrgID: &orgID, Currency: &eur})
	if err != nil {
		t.Fatalf("QueryRequestLog currency: %+v", err)
	}
	for _, e := range billed {
		if e.Failure != nil {
			t.Errorf("a filter on the currency keeps a failure: %v", ids(billed))
			break
		}
	}
	if len(billed) != 2 {
		t.Errorf("entries = %v, want the 2 records", ids(billed))
	}

	// The OpenTelemetry trace of a request survives the round trip.
	traced := model.NewUsageRecord(user, "", orgID, "", model.NewProviderID(), model.NewLLMModelID(),
		"m", "", 1, 0, 1, 10, "EUR", model.CostSourceComputed, "")
	traced.SetTraceID("4bf92f3577b34da6a3ce929d0e0e4736")
	if err := store.RecordUsage(ctx, traced); err != nil {
		t.Fatalf("RecordUsage: %+v", err)
	}
	if got, err := store.GetUsageRecord(ctx, traced.ID()); err != nil || got.TraceID() != traced.TraceID() {
		t.Errorf("record trace = %v, %v", got, err)
	}
	tracedFailure := model.NewRequestFailure()
	tracedFailure.UserID, tracedFailure.OrgID, tracedFailure.ErrorClass = user, orgID, "rejected"
	tracedFailure.TraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	if err := store.RecordRequestFailure(ctx, tracedFailure); err != nil {
		t.Fatalf("RecordRequestFailure: %+v", err)
	}
	if got, err := store.GetRequestFailure(ctx, tracedFailure.ID); err != nil || got.TraceID != tracedFailure.TraceID {
		t.Errorf("failure trace = %+v, %v", got, err)
	}

	if _, err := store.GetUsageRecord(ctx, "unknown"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("GetUsageRecord(unknown) = %v, want ErrNotFound", err)
	}
	got1, err := store.GetRequestFailure(ctx, first.ID)
	if err != nil || got1.ErrorClass != "http_502" {
		t.Errorf("GetRequestFailure = %+v, %v", got1, err)
	}
	if _, err := store.GetRequestFailure(ctx, "unknown"); !errors.Is(err, port.ErrNotFound) {
		t.Errorf("GetRequestFailure(unknown) = %v, want ErrNotFound", err)
	}
}
