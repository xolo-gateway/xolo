package gorm_test

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// traceThrough returns the trace of a request that ran the graphs given, each
// nested in the previous one, the last one spending own and refusing when
// refused.
func traceThrough(own time.Duration, refused bool, graphs ...model.PipelineGraphRef) *model.UsageTrace {
	var spans []model.TraceSpan
	for i, ref := range graphs {
		status, d := model.TraceSpanOK, own
		if i < len(graphs)-1 {
			// An outer graph's node encloses the next one.
			d = own + 5*time.Millisecond
		}
		if refused {
			status = model.TraceSpanRejected
		}
		spans = append(spans, model.TraceSpan{Kind: model.TraceSpanPipelineNode, Name: "n", Parent: i - 1, Duration: d, Status: status,
			Attributes: map[string]string{"node_id": "n", "phase": "forward", model.TraceAttributeGraph: ref.String()}})
	}
	return &model.UsageTrace{Spans: spans}
}

// statsSection returns the stats row of a model page's detail pane.
func statsSection(page string) string {
	start := strings.Index(page, "Appels 30 j")
	if start < 0 {
		return ""
	}
	text := page[start:min(len(page), start+3000)]
	return strings.Join(strings.Fields(tagPattern.ReplaceAllString(text, " ")), " ")
}

var tagPattern = regexp.MustCompile(`<[^>]*>`)

// TestModelPagesPipelineStats asserts that the virtual and personal models
// pages show what their pipelines did over 30 days (#268): calls, refusals
// and the latency their own nodes added, a virtual model reached through a
// middleware counting the requests that ran it, a personal model counting
// its author's requests in every organization.
func TestModelPagesPipelineStats(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		f := newTeamPagesFixture(t, store)
		ctx := context.Background()

		vm := model.NewVirtualModel(f.org.ID(), "router", "")
		require.NoError(t, store.CreateVirtualModel(ctx, vm))
		vmRef := model.PipelineGraphRef{Kind: model.PipelineGraphVirtualModel, ID: string(vm.ID())}
		mwRef := model.PipelineGraphRef{Kind: model.PipelineGraphMiddleware, ID: "mw-1"}

		record := func(org model.OrgID, trace *model.UsageTrace) {
			r := model.NewUsageRecord(f.owner.ID(), "", org, "", "p1", "m1", "router", "", 10, 0, 10, 0, "EUR", model.CostSourceProvider, "")
			r.SetTrace(trace)
			require.NoError(t, store.RecordUsage(ctx, r))
		}
		// Twice directly, once through a middleware.
		record(f.org.ID(), traceThrough(40*time.Millisecond, false, vmRef))
		record(f.org.ID(), traceThrough(40*time.Millisecond, false, vmRef))
		record(f.org.ID(), traceThrough(40*time.Millisecond, false, mwRef, vmRef))
		refused := model.NewRequestFailure()
		refused.UserID, refused.OrgID, refused.ErrorClass, refused.ProxyModelName = f.owner.ID(), f.org.ID(), "rejected", "router"
		refused.Trace = traceThrough(2*time.Millisecond, true, vmRef)
		require.NoError(t, store.RecordRequestFailure(ctx, refused))

		rr := f.do(t, f.owner, http.MethodGet, "/orgs/acme/admin/virtual-models?vm="+string(vm.ID()), nil)
		require.Equal(t, http.StatusOK, rr.Code)
		stats := statsSection(rr.Body.String())
		require.NotEmpty(t, stats)
		// 4 runs, the refusal and the run through the middleware included;
		// 1 refused; the p50 of 40, 40, 40 and 2 ms, read in the 50 ms
		// bucket of the histogram.
		require.Contains(t, stats, "Appels 30 j 4 Latence ajoutée p50 25 ms Refus 30 j 1")

		// A personal model: its author's requests in two organizations.
		other := model.NewOrganization(f.tenant.ID(), "elsewhere", "Elsewhere", "", "EUR")
		require.NoError(t, store.CreateOrg(ctx, other))
		personal := model.NewPersonalVirtualModel(f.owner.ID(), "mine", "")
		require.NoError(t, store.CreatePersonalVirtualModel(ctx, personal))
		personalRef := model.PipelineGraphRef{Kind: model.PipelineGraphPersonalVM, ID: string(personal.ID())}
		record(f.org.ID(), traceThrough(10*time.Millisecond, false, personalRef))
		record(other.ID(), traceThrough(10*time.Millisecond, false, personalRef))
		record(other.ID(), traceThrough(10*time.Millisecond, false, personalRef))

		rr = f.do(t, f.owner, http.MethodGet, "/profile/personal-models?vm="+string(personal.ID()), nil)
		require.Equal(t, http.StatusOK, rr.Code)
		stats = statsSection(rr.Body.String())
		require.NotEmpty(t, stats)
		require.Contains(t, stats, "Appels 30 j 3 ")

		// Reading every organization needs a member.
		_, err := store.QueryPipelineUsage(ctx, port.PipelineUsageFilter{Kind: model.PipelineGraphPersonalVM})
		require.Error(t, err)
	})
}
