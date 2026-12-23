package component

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

func detailsRecord(proxyName string) *model.BaseUsageRecord {
	r := model.NewUsageRecord(model.NewUserID(), "", model.NewOrgID(), "", model.NewProviderID(), model.NewLLMModelID(),
		proxyName, "", 100, 0, 300, 0, "EUR", model.CostSourceComputed, "")
	routing, firstOutput, upstream := 4*time.Millisecond, 200*time.Millisecond, 2200*time.Millisecond
	r.SetTiming(model.UsageTiming{Routing: &routing, FirstOutput: &firstOutput, Upstream: &upstream})
	return r
}

func pipelineTrace() *model.UsageTrace {
	return &model.UsageTrace{Spans: []model.TraceSpan{
		{Kind: model.TraceSpanPipelineNode, Name: "model", Parent: -1, Start: time.Millisecond, Duration: time.Millisecond,
			Status: model.TraceSpanOK, Attributes: map[string]string{"node_id": "llm", "node_type": "model", "phase": "forward"}},
		{Kind: model.TraceSpanModelCall, Name: "org/claude", Parent: 0, Start: 4 * time.Millisecond, Duration: 2200 * time.Millisecond, Status: model.TraceSpanOK},
		{Kind: model.TraceSpanUpstreamAttempt, Name: "key-2", Parent: 1, Start: 4 * time.Millisecond, Duration: 2200 * time.Millisecond, Status: model.TraceSpanOK},
	}}
}

func labels(rows []TimelineRow) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.Label
	}
	return out
}

func TestBuildRequestDetails_FullViewShowsEverySpan(t *testing.T) {
	vm := BuildRequestDetails(context.Background(), RequestDetailsInput{
		Record: detailsRecord("org-router"), Trace: pipelineTrace(), ProviderName: "Anthropic", Level: RequestDetailFull,
	})
	got := labels(vm.Timeline)
	want := []string{"Routage", "model", "org/claude", "key-2", "Génération"}
	if len(got) != len(want) {
		t.Fatalf("rows = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("rows = %v, want %v", got, want)
		}
	}
	if vm.Timeline[3].Depth != 2 {
		t.Errorf("the attempt sits at depth %d, want 2 (under the call, under the node)", vm.Timeline[3].Depth)
	}
	if vm.Folded {
		t.Error("the full view folds nothing")
	}
	if vm.Throughput != 150 {
		t.Errorf("throughput = %v, want 150 tokens/s", vm.Throughput)
	}
}

func TestBuildRequestDetails_MemberViewFoldsAnOrganizationPipeline(t *testing.T) {
	vm := BuildRequestDetails(context.Background(), RequestDetailsInput{
		Record: detailsRecord("org-router"), Trace: pipelineTrace(), ProviderName: "Anthropic", Level: RequestDetailMember,
	})
	got := labels(vm.Timeline)
	want := []string{"Routage", "Pipeline", "Anthropic", "Génération"}
	if len(got) != len(want) || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("rows = %v, want %v", got, want)
	}
	if !vm.Folded {
		t.Error("an organization pipeline is not marked folded")
	}
}

func TestBuildRequestDetails_MemberViewOfSomeoneElsesPersonalModel(t *testing.T) {
	vm := BuildRequestDetails(context.Background(), RequestDetailsInput{
		Record: detailsRecord("~/notes"), Trace: pipelineTrace(), Level: RequestDetailMember,
	})
	if !vm.Folded {
		t.Errorf("rows = %v: the pipeline of another member's personal model is not folded", labels(vm.Timeline))
	}
}

func TestBuildRequestDetails_MemberViewOfAPersonalModel(t *testing.T) {
	vm := BuildRequestDetails(context.Background(), RequestDetailsInput{
		Record: detailsRecord("~/notes"), Trace: pipelineTrace(), Level: RequestDetailMember, OwnRequest: true,
	})
	for _, label := range labels(vm.Timeline) {
		if label == "key-2" {
			t.Error("the member sees an API key of the provider")
		}
	}
	if vm.Folded {
		t.Error("a personal virtual model is folded: its pipeline is the member's own")
	}
	if got := labels(vm.Timeline); len(got) != 4 || got[1] != "model" {
		t.Errorf("rows = %v, want the personal pipeline in full, without the attempt", got)
	}
}

func TestBuildRequestDetails_WithoutTiming(t *testing.T) {
	r := model.NewUsageRecord(model.NewUserID(), "", model.NewOrgID(), "", model.NewProviderID(), model.NewLLMModelID(),
		"m", "", 1, 0, 1, 0, "EUR", model.CostSourceComputed, "")
	vm := BuildRequestDetails(context.Background(), RequestDetailsInput{Record: r, Level: RequestDetailFull})
	if len(vm.Timeline) != 0 || vm.Latency != nil || vm.Throughput != 0 || vm.Measured {
		t.Errorf("a record without timing gets %+v", vm)
	}
}

func TestBuildRequestDetails_Failure(t *testing.T) {
	f := model.NewRequestFailure()
	f.ProxyModelName = "org/claude"
	f.HTTPStatus = 502
	upstream := 900 * time.Millisecond
	routing := 3 * time.Millisecond
	f.Timing = model.UsageTiming{Routing: &routing, Upstream: &upstream}
	f.ProviderKeyID = "key-2"
	f.Trace = &model.UsageTrace{Spans: []model.TraceSpan{
		{Kind: model.TraceSpanUpstreamAttempt, Name: "key-2", Parent: -1, Start: 3 * time.Millisecond, Duration: 900 * time.Millisecond,
			Status: model.TraceSpanError, HTTPStatus: 502, ErrorClass: "http_502"},
	}}

	full := BuildRequestDetails(context.Background(), RequestDetailsInput{Failure: f, ProviderName: "Anthropic", Level: RequestDetailFull})
	if full.Failure != "HTTP 502" {
		t.Errorf("failure = %q, want HTTP 502", full.Failure)
	}
	if got := labels(full.Timeline); len(got) != 2 || got[1] != "key-2" {
		t.Errorf("rows = %v, want the routing then the attempt", got)
	}
	if full.ProviderKey != "key-2" {
		t.Errorf("provider key = %q", full.ProviderKey)
	}

	member := BuildRequestDetails(context.Background(), RequestDetailsInput{Failure: f, ProviderName: "Anthropic", Level: RequestDetailMember})
	got := labels(member.Timeline)
	if len(got) != 2 || got[1] != "Anthropic" {
		t.Errorf("rows = %v, want the routing then the provider, without the attempt", got)
	}
	if member.Timeline[1].Tone != ToneNegative {
		t.Errorf("the provider row of a failure has tone %v", member.Timeline[1].Tone)
	}
	if member.ProviderKey != "" {
		t.Errorf("the member sees the provider key %q", member.ProviderKey)
	}
}

func TestBuildRequestDetails_FoldsNoPipelineWithoutForwardNodes(t *testing.T) {
	trace := &model.UsageTrace{Spans: []model.TraceSpan{
		{Kind: model.TraceSpanPipelineNode, Name: "model", Parent: -1, Start: 3 * time.Second, Duration: time.Millisecond,
			Status: model.TraceSpanOK, Attributes: map[string]string{"node_id": "llm", "node_type": "model", "phase": "backward"}},
		{Kind: model.TraceSpanModelCall, Name: "org/claude", Parent: -1, Start: 4 * time.Millisecond, Duration: 2200 * time.Millisecond, Status: model.TraceSpanOK},
	}}
	vm := BuildRequestDetails(context.Background(), RequestDetailsInput{
		Record: detailsRecord("org-router"), Trace: trace, ProviderName: "Anthropic", Level: RequestDetailMember,
	})
	for _, label := range labels(vm.Timeline) {
		if label == "Pipeline" {
			t.Errorf("rows = %v: a pipeline row without any forward node", labels(vm.Timeline))
		}
	}
}

func TestBuildRequestDetails_ConvertedCostKeepsTheRecordedOne(t *testing.T) {
	r := detailsRecord("m")
	vm := BuildRequestDetails(context.Background(), RequestDetailsInput{
		Record: r, DisplayCost: 1_000_000, DisplayCurrency: "USD", Level: RequestDetailFull,
	})
	if vm.RecordedCost == "" {
		t.Fatal("a converted cost does not keep the recorded one")
	}
	if note := costNote(context.Background(), vm); !strings.Contains(note, vm.RecordedCost) {
		t.Errorf("cost note = %q, want it to mention %q", note, vm.RecordedCost)
	}
	same := BuildRequestDetails(context.Background(), RequestDetailsInput{
		Record: r, DisplayCost: r.Cost(), DisplayCurrency: r.Currency(), Level: RequestDetailFull,
	})
	if same.RecordedCost != "" {
		t.Errorf("an unconverted cost mentions a recorded one: %q", same.RecordedCost)
	}
}

func TestBuildRequestDetails_PipelineRejection(t *testing.T) {
	f := model.NewRequestFailure()
	f.ProxyModelName = "~/guarded"
	f.ErrorClass = "rejected"
	f.Trace = &model.UsageTrace{Spans: []model.TraceSpan{
		{Kind: model.TraceSpanPipelineNode, Name: "value", Parent: -1, Start: time.Millisecond, Duration: time.Millisecond,
			Status: model.TraceSpanOK, Attributes: map[string]string{"node_id": "flag", "node_type": "value", "phase": "forward"}},
		{Kind: model.TraceSpanPipelineNode, Name: "block", Parent: -1, Start: 2 * time.Millisecond, Duration: time.Millisecond,
			Status: model.TraceSpanRejected, ErrorClass: "rejected", Attributes: map[string]string{"node_id": "policy", "node_type": "block", "phase": "forward"}},
	}}

	vm := BuildRequestDetails(context.Background(), RequestDetailsInput{Failure: f, Level: RequestDetailMember, OwnRequest: true})
	if !vm.Rejected {
		t.Error("a refusal of the pipeline is not marked rejected")
	}
	got := labels(vm.Timeline)
	if len(got) != 2 || got[1] != "block" {
		t.Fatalf("rows = %v, want the nodes of the personal pipeline, from the trace alone", got)
	}
	if vm.Timeline[1].Tone != ToneNegative || vm.Total != 3*time.Millisecond {
		t.Errorf("block row tone %v, total %v", vm.Timeline[1].Tone, vm.Total)
	}
}

func TestSpanErrorLabelKeepsAnUnknownClass(t *testing.T) {
	ctx := context.Background()
	if got := spanErrorLabel(ctx, "rejected"); got == "rejected" {
		t.Errorf("a known class is not labelled: %q", got)
	}
	if got := spanErrorLabel(ctx, "error"); got == "error" {
		t.Errorf("the generic class is not labelled: %q", got)
	}
	if got := spanErrorLabel(ctx, "http_418"); got != "http_418" {
		t.Errorf("an unknown class = %q, want it kept", got)
	}
}

func TestBuildRequestDetails_TraceInTheFullViewOnly(t *testing.T) {
	SetTraceURLTemplate("https://tempo.example.test/trace/{trace_id}")
	t.Cleanup(func() { SetTraceURLTemplate("") })
	r := detailsRecord("m")
	r.SetTraceID("0af7651916cd43dd8448eb211c80319c")

	full := BuildRequestDetails(context.Background(), RequestDetailsInput{Record: r, Level: RequestDetailFull})
	if full.TraceID != "0af7651916cd43dd8448eb211c80319c" || full.TraceURL != "https://tempo.example.test/trace/0af7651916cd43dd8448eb211c80319c" {
		t.Errorf("full view trace = %q, %q", full.TraceID, full.TraceURL)
	}
	member := BuildRequestDetails(context.Background(), RequestDetailsInput{Record: r, Level: RequestDetailMember, OwnRequest: true})
	if member.TraceID != "" || member.TraceURL != "" {
		t.Error("the member view shows the operator's trace")
	}

	SetTraceURLTemplate("")
	if got := BuildRequestDetails(context.Background(), RequestDetailsInput{Record: r, Level: RequestDetailFull}); got.TraceURL != "" || got.TraceID == "" {
		t.Errorf("without a template = %q, %q; want the ID alone", got.TraceID, got.TraceURL)
	}
}

// A refusal of the gateway reached no provider: the status it answered (the
// 429 of an exhausted budget) must not read like a provider answer, so the
// class alone labels it.
func TestFailureLabel_RefusalIsLabelledByItsClassNotItsStatus(t *testing.T) {
	ctx := context.Background()
	refused := FailureLabel(ctx, http.StatusTooManyRequests, "rejected")
	notStatused := FailureLabel(ctx, 0, "rejected")
	if refused != notStatused {
		t.Errorf("a gateway refusal is labelled by its status: %q, want %q", refused, notStatused)
	}
	if got := FailureLabel(ctx, http.StatusTooManyRequests, ""); got == refused {
		t.Errorf("a provider 429 must keep its HTTP label, got %q", got)
	}
}
