package component

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// RequestDetailLevel is how much of a request its viewer sees.
type RequestDetailLevel int

const (
	// RequestDetailMember is the view of whoever may not see how the
	// organization routes its requests: the member who made the request, on
	// their personal page, and the usage readers of the organization who do
	// not read its providers. It shows the provider that answered, but
	// neither the API keys of the provider nor the attempts on them, and the
	// pipeline of an organization's virtual model folded into one row. The
	// pipeline of a personal virtual model is shown to its author only.
	RequestDetailMember RequestDetailLevel = iota
	// RequestDetailFull is the view of the organization's readers of its
	// providers: every span, the provider keys included.
	RequestDetailFull
)

// RequestDetailsInput is what the details of one request are built from.
type RequestDetailsInput struct {
	// Record is the request, unless it failed: Failure is then set instead.
	Record  model.UsageRecord
	Failure *model.RequestFailure
	// Trace is the trace kept with the record, nil when it kept none.
	Trace *model.UsageTrace
	// ProviderName names the provider that answered, empty when unknown.
	ProviderName string
	// Caller names who made the request, for the organization's view; empty
	// on the personal page.
	Caller string
	// DisplayCost is the cost in DisplayCurrency, the viewer's currency.
	DisplayCost     int64
	DisplayCurrency string
	Level           RequestDetailLevel
	// OwnRequest reports a request the viewer made: the pipeline of their
	// personal virtual model is theirs to see.
	OwnRequest bool
}

// RequestDetailsVModel is the details panel of one request.
type RequestDetailsVModel struct {
	ID                  string
	CreatedAt           time.Time
	RequestedModel      string
	ResolvedModel       string
	ProviderName        string
	Caller              string
	ProviderKey         string
	Status              model.UsageStatus
	FinishReason        string
	Streamed            bool
	SessionID           string
	PlanCovered         bool
	CostSource          model.CostSource
	PromptTokens        int
	CachedTokens        int
	CacheCreationTokens int
	Completion          int
	DisplayCost         int64
	DisplayCurrency     string
	// RecordedCost is the cost as recorded, when DisplayCost converts it.
	RecordedCost string
	// Latency is the provider latency: the time to the first output of a
	// stream, the duration of the call otherwise. Nil when unknown.
	Latency *time.Duration
	// LatencyIsFirstOutput tells which of the two Latency is.
	LatencyIsFirstOutput bool
	// Throughput is the output tokens per second of a stream, 0 when unknown.
	Throughput float64
	// Measured reports a request whose timing was recorded. A record written
	// before the timings were tells neither its latency nor whether it was
	// streamed: Streamed is then false for want of knowing.
	Measured bool
	// Timeline is the waterfall of the request, empty for a record written
	// before its timing was measured.
	Timeline []TimelineRow
	// Total is the duration the timeline spans.
	Total time.Duration
	// Folded reports a pipeline the viewer sees as one row.
	Folded bool
	// Failure says how the provider failed a request it never answered,
	// empty for a request it answered: such a request has no tokens nor cost.
	Failure string
	// Rejected reports a request the pipeline refused before any provider.
	Rejected bool
	// TraceID is the OpenTelemetry trace of the request, shown in the full
	// view only; TraceURL opens it in the operator's tracing tool, empty
	// when none is configured.
	TraceID  string
	TraceURL string
	// Graphs are the pipelines the request ran that the viewer may open,
	// each with the request's timings laid over it. Set by the handler.
	Graphs []RequestGraphLink
}

// RequestGraphLink opens a pipeline the request ran, with the request's
// timings laid over its graph.
type RequestGraphLink struct {
	// Kind names what holds the graph: a virtual model, a middleware.
	Kind  string
	Label string
	Href  string
}

// TimelineRow is one bar of the waterfall.
type TimelineRow struct {
	Label string
	// Detail is a secondary label: the phase of a node, the volume of a
	// generation.
	Detail string
	Depth  int
	Tone   Tone
	// Badge is a short marker, the HTTP status of a failed attempt.
	Badge string
	// Offset and Width place the bar, in percent of the timeline.
	Offset, Width float64
	Duration      time.Duration
}

// BuildRequestDetails returns the details panel of a request.
func BuildRequestDetails(ctx context.Context, in RequestDetailsInput) RequestDetailsVModel {
	if in.Failure != nil {
		return buildFailureDetails(ctx, in)
	}
	r := in.Record
	vm := RequestDetailsVModel{
		ID:                  string(r.ID()),
		CreatedAt:           r.CreatedAt(),
		RequestedModel:      r.ProxyModelName(),
		ResolvedModel:       r.ResolvedModelName(),
		ProviderName:        in.ProviderName,
		Caller:              in.Caller,
		Status:              r.Status(),
		FinishReason:        r.FinishReason(),
		Streamed:            r.Streamed(),
		SessionID:           r.SessionID(),
		PlanCovered:         r.PlanCovered(),
		CostSource:          r.CostSource(),
		PromptTokens:        r.PromptTokens(),
		CachedTokens:        r.CachedTokens(),
		CacheCreationTokens: r.CacheCreationTokens(),
		Completion:          r.CompletionTokens(),
		DisplayCost:         in.DisplayCost,
		DisplayCurrency:     in.DisplayCurrency,
	}
	if in.Level == RequestDetailFull && r.ProviderKeyID() != model.PrimaryProviderKey {
		vm.ProviderKey = string(r.ProviderKeyID())
	}
	if in.Level == RequestDetailFull {
		vm.TraceID, vm.TraceURL = r.TraceID(), traceURL(r.TraceID())
	}
	if in.DisplayCurrency != "" && in.DisplayCurrency != r.Currency() {
		vm.RecordedCost = FormatCost(ctx, r.Cost(), r.Currency())
	}

	timing := r.Timing()
	vm.Measured = timing.Upstream != nil || timing.FirstOutput != nil
	switch {
	case timing.FirstOutput != nil:
		vm.Latency, vm.LatencyIsFirstOutput = timing.FirstOutput, true
	case timing.Upstream != nil:
		vm.Latency = timing.Upstream
	}
	if throughput, ok := model.Throughput(timing, r.CompletionTokens()); ok {
		vm.Throughput = throughput
	}

	vm.Timeline, vm.Total, vm.Folded = buildTimeline(ctx, in, vm, timing, statusTone(r.Status()))
	return vm
}

// buildFailureDetails returns the details panel of a request the provider
// failed: its timeline, and how it failed, in place of its tokens and cost.
func buildFailureDetails(ctx context.Context, in RequestDetailsInput) RequestDetailsVModel {
	f := in.Failure
	vm := RequestDetailsVModel{
		ID:             string(f.ID),
		CreatedAt:      f.CreatedAt,
		RequestedModel: f.ProxyModelName,
		ProviderName:   in.ProviderName,
		Caller:         in.Caller,
		Streamed:       f.Streamed,
		SessionID:      f.SessionID,
		Failure:        FailureLabel(ctx, f.HTTPStatus, f.ErrorClass),
		Rejected:       f.ErrorClass == "rejected",
	}
	if in.Level == RequestDetailFull && f.ProviderKeyID != model.PrimaryProviderKey {
		vm.ProviderKey = string(f.ProviderKeyID)
	}
	if in.Level == RequestDetailFull {
		vm.TraceID, vm.TraceURL = f.TraceID, traceURL(f.TraceID)
	}
	if f.Timing.Upstream != nil {
		vm.Latency = f.Timing.Upstream
	}
	vm.Measured = f.Timing.Upstream != nil || f.Timing.FirstOutput != nil
	in.Trace = f.Trace
	// A failure delivered nothing: its timeline stops with the provider's
	// answer, and has no generation.
	timing := f.Timing
	timing.FirstOutput = nil
	vm.Timeline, vm.Total, vm.Folded = buildTimeline(ctx, in, vm, timing, ToneNegative)
	return vm
}

// spanErrorLabel names the error class of a span: its label when it has
// one, the class itself otherwise, more precise than a generic error.
func spanErrorLabel(ctx context.Context, class string) string {
	switch class {
	case "timeout", "canceled", "truncated", "rejected", "access", "error":
		return FailureLabel(ctx, 0, class)
	default:
		return class
	}
}

// traceURLTemplate is the URL of a trace in the operator's tracing tool, its
// "{trace_id}" replaced by the ID of a trace (XOLO_OTEL_TRACE_URL). Set once,
// at startup.
var traceURLTemplate atomic.Pointer[string]

// SetTraceURLTemplate configures where the full view of a request's details
// links its trace.
func SetTraceURLTemplate(template string) { traceURLTemplate.Store(&template) }

// traceURL returns the URL of the trace traceID, empty without one or
// without a configured template.
func traceURL(traceID string) string {
	template := traceURLTemplate.Load()
	if traceID == "" || template == nil || *template == "" {
		return ""
	}
	return strings.ReplaceAll(*template, "{trace_id}", url.PathEscape(traceID))
}

// FailureLabel says how the provider failed a request: the HTTP status it
// answered, or the class of the error when it did not answer. A refusal of
// the gateway reached no provider: its own status (the 429 of an exhausted
// budget) would read like a provider answer, so the class alone labels it.
func FailureLabel(ctx context.Context, httpStatus int, class string) string {
	if httpStatus != 0 && class != "rejected" {
		return i18n.T(ctx, "request_details.failure.http", httpStatus)
	}
	switch class {
	case "timeout":
		return i18n.T(ctx, "request_details.failure.timeout")
	case "canceled":
		return i18n.T(ctx, "request_details.failure.canceled")
	case "truncated":
		return i18n.T(ctx, "request_details.failure.truncated")
	case "rejected":
		return i18n.T(ctx, "request_details.failure.rejected")
	case "access":
		return i18n.T(ctx, "request_details.failure.access")
	default:
		return i18n.T(ctx, "request_details.failure.error")
	}
}

// span is a bar of the waterfall before it is placed: its start and end from
// the receipt of the request.
type span struct {
	row        TimelineRow
	start, end time.Duration
}

// buildTimeline lays the request out; tone is the one of its provider row
// when no trace says more.
func buildTimeline(ctx context.Context, in RequestDetailsInput, vm RequestDetailsVModel, timing model.UsageTiming, tone Tone) ([]TimelineRow, time.Duration, bool) {
	traced, folded := visibleTrace(ctx, in, vm)
	if timing.Upstream == nil {
		// No call to a provider: a request the pipeline refused is laid out
		// from its trace alone, a record written before the timings from
		// nothing.
		if len(traced) == 0 {
			return nil, 0, false
		}
		return placeAll(traced, 0), spansEnd(traced, 0), folded
	}
	routing := time.Duration(0)
	if timing.Routing != nil {
		routing = *timing.Routing
	}
	callEnd := routing + *timing.Upstream

	spans := []span{{
		row:   TimelineRow{Label: i18n.T(ctx, "request_details.timeline.routing"), Tone: ToneNeutral},
		start: 0, end: routing,
	}}

	if len(traced) == 0 {
		// No trace, or none the viewer may see: the provider's wait, then its
		// generation.
		waitEnd := callEnd
		if timing.FirstOutput != nil {
			waitEnd = routing + *timing.FirstOutput
		}
		traced = []span{{
			row:   TimelineRow{Label: providerLabel(ctx, in), Tone: tone},
			start: routing, end: waitEnd,
		}}
	}
	spans = append(spans, traced...)

	if timing.FirstOutput != nil {
		detail := i18n.T(ctx, "request_details.timeline.tokens", FormatCount(ctx, int64(vm.Completion)))
		if throughput, ok := model.Throughput(timing, vm.Completion); ok {
			detail = i18n.T(ctx, "request_details.timeline.tokens_rate",
				FormatCount(ctx, int64(vm.Completion)), FormatDecimal(ctx, throughput, 1))
		}
		spans = append(spans, span{
			row:   TimelineRow{Label: i18n.T(ctx, "request_details.timeline.generation"), Detail: detail, Tone: ToneInfo},
			start: routing + *timing.FirstOutput, end: callEnd,
		})
	}

	total := spansEnd(spans, callEnd)
	return placeAll(spans, total), total, folded
}

// visibleTrace returns the spans of the trace the viewer may see, and
// whether the pipeline is folded for them.
func visibleTrace(ctx context.Context, in RequestDetailsInput, vm RequestDetailsVModel) ([]span, bool) {
	trace := in.Trace
	switch {
	case trace == nil || len(trace.Spans) == 0:
		return nil, false
	case in.Level == RequestDetailMember && !(in.OwnRequest && personalModel(vm.RequestedModel)) && hasPipeline(trace):
		return foldedSpans(ctx, in, trace), true
	default:
		return traceSpans(ctx, in, trace), false
	}
}

// spansEnd returns the latest end of spans, at least floor.
func spansEnd(spans []span, floor time.Duration) time.Duration {
	end := floor
	for _, s := range spans {
		if s.end > end {
			end = s.end
		}
	}
	return end
}

// placeAll places spans on a timeline of total, the end of the latest when
// total is zero.
func placeAll(spans []span, total time.Duration) []TimelineRow {
	if total == 0 {
		total = spansEnd(spans, 0)
	}
	rows := make([]TimelineRow, len(spans))
	for i, s := range spans {
		rows[i] = place(s, total)
	}
	return rows
}

// place converts a span to percentages of total, keeping a bar visible however
// short it is.
func place(s span, total time.Duration) TimelineRow {
	row := s.row
	row.Duration = s.end - s.start
	if total <= 0 {
		return row
	}
	row.Offset = float64(s.start) / float64(total) * 100
	row.Width = float64(s.end-s.start) / float64(total) * 100
	if row.Width < 0.6 {
		row.Width = 0.6
	}
	if row.Offset+row.Width > 100 {
		row.Offset = 100 - row.Width
	}
	return row
}

func providerLabel(ctx context.Context, in RequestDetailsInput) string {
	if in.ProviderName != "" {
		return in.ProviderName
	}
	return i18n.T(ctx, "request_details.timeline.provider")
}

// personalModel reports a member's own virtual model, whose pipeline is theirs
// to see.
func personalModel(name string) bool {
	parsed, ok := model.ParseModelName(name, nil)
	return ok && parsed.Personal()
}

func hasPipeline(trace *model.UsageTrace) bool {
	for _, s := range trace.Spans {
		if s.Kind == model.TraceSpanPipelineNode {
			return true
		}
	}
	return false
}

// foldedSpans shows an organization's pipeline to a member as one row, and the
// call to the model without what ran under it.
func foldedSpans(ctx context.Context, in RequestDetailsInput, trace *model.UsageTrace) []span {
	var (
		pipeline     span
		seenPipeline bool
		spans        []span
	)
	for _, s := range trace.Spans {
		start, end := s.Start, s.Start+s.Duration
		switch s.Kind {
		case model.TraceSpanPipelineNode:
			if s.Attributes["phase"] != "forward" {
				continue
			}
			if !seenPipeline || start < pipeline.start {
				pipeline.start = start
			}
			if !seenPipeline || end > pipeline.end {
				pipeline.end = end
			}
			seenPipeline = true
		case model.TraceSpanModelCall:
			spans = append(spans, span{
				row:   TimelineRow{Label: providerLabel(ctx, in), Detail: s.Name, Tone: spanTone(s)},
				start: start, end: end,
			})
		}
	}
	if !seenPipeline {
		// No node ran forward: there is no pipeline row to show.
		return spans
	}
	pipeline.row = TimelineRow{Label: i18n.T(ctx, "request_details.timeline.pipeline"), Tone: ToneNeutral}
	return append([]span{pipeline}, spans...)
}

// traceSpans lays the trace out as a tree: every span after its parent,
// indented by its depth. The member sees no API key of the provider.
func traceSpans(ctx context.Context, in RequestDetailsInput, trace *model.UsageTrace) []span {
	children := map[int][]int{}
	var roots []int
	for i, s := range trace.Spans {
		if s.Kind == model.TraceSpanUpstreamAttempt && in.Level != RequestDetailFull {
			continue
		}
		if s.Parent >= 0 && s.Parent < len(trace.Spans) && s.Parent != i {
			children[s.Parent] = append(children[s.Parent], i)
		} else {
			roots = append(roots, i)
		}
	}

	var spans []span
	var walk func(i, depth int)
	walk = func(i, depth int) {
		s := trace.Spans[i]
		spans = append(spans, span{row: traceRow(ctx, s, depth), start: s.Start, end: s.Start + s.Duration})
		for _, child := range children[i] {
			walk(child, depth+1)
		}
	}
	for _, root := range roots {
		walk(root, 0)
	}
	return spans
}

func traceRow(ctx context.Context, s model.TraceSpan, depth int) TimelineRow {
	row := TimelineRow{Label: s.Name, Depth: depth, Tone: spanTone(s)}
	switch s.Kind {
	case model.TraceSpanPipelineNode:
		row.Detail = phaseLabel(ctx, s.Attributes["phase"])
	case model.TraceSpanModelCall:
		row.Detail = i18n.T(ctx, "request_details.kind.model_call")
	case model.TraceSpanModelCandidate:
		row.Detail = i18n.T(ctx, "request_details.kind.model_candidate")
	case model.TraceSpanModelTurn:
		row.Label = i18n.T(ctx, "request_details.kind.model_turn", s.Name)
	case model.TraceSpanToolCall:
		row.Detail = i18n.T(ctx, "request_details.kind.tool_call")
	case model.TraceSpanUpstreamAttempt:
		row.Detail = i18n.T(ctx, "request_details.kind.upstream_attempt")
	}
	if s.HTTPStatus != 0 {
		row.Badge = strconv.Itoa(s.HTTPStatus)
	} else if s.ErrorClass != "" && s.Status != model.TraceSpanOK {
		row.Badge = spanErrorLabel(ctx, s.ErrorClass)
	}
	return row
}

func spanTone(s model.TraceSpan) Tone {
	switch s.Status {
	case model.TraceSpanError, model.TraceSpanRejected:
		return ToneNegative
	case model.TraceSpanSkipped, model.TraceSpanUnfinished:
		return ToneWarning
	default:
		if s.Kind == model.TraceSpanModelCall || s.Kind == model.TraceSpanModelCandidate || s.Kind == model.TraceSpanUpstreamAttempt {
			return TonePositive
		}
		return ToneNeutral
	}
}

// statusTone is the tone of how a request ended.
func statusTone(status model.UsageStatus) Tone {
	switch status {
	case model.UsageStatusOK:
		return TonePositive
	case model.UsageStatusClientGone:
		return ToneWarning
	default:
		return ToneNegative
	}
}

// FinishReasonTone is the tone of why the model stopped: a cut by the token
// limit or the content filter is worth noticing.
func FinishReasonTone(reason string) Tone {
	switch reason {
	case "length":
		return ToneWarning
	case "content_filter":
		return ToneNegative
	default:
		return ToneNeutral
	}
}

// RequestStatusTone is the tone of how a request ended, for its badge.
func RequestStatusTone(status model.UsageStatus) Tone {
	return statusTone(status)
}

// FormatLatency renders a duration of the request: milliseconds under a
// second, seconds with two decimals above.
func FormatLatency(ctx context.Context, d time.Duration) string {
	if d < time.Second {
		ms := d.Milliseconds()
		if ms == 0 && d > 0 {
			return i18n.T(ctx, "request_details.duration.sub_ms")
		}
		return i18n.T(ctx, "request_details.duration.ms", FormatCount(ctx, ms))
	}
	return i18n.T(ctx, "request_details.duration.s", FormatDecimal(ctx, d.Seconds(), 2))
}

// timelineBarClass returns the fill of a waterfall bar: the semantic
// indicators of the design system, a neutral grey for the gateway's own work.
func timelineBarClass(tone Tone) string {
	switch tone {
	case TonePositive:
		return "bg-success-indicator"
	case ToneWarning:
		return "bg-warning-indicator"
	case ToneNegative:
		return "bg-destructive-indicator"
	case ToneInfo:
		return "bg-primary/70"
	default:
		return "bg-muted-foreground/40"
	}
}

// costNote says what the cost tile does not: whether a subscription covered
// the request, and whether the cost is an estimate.
func costNote(ctx context.Context, vm RequestDetailsVModel) string {
	note := costSourceNote(ctx, vm)
	if vm.RecordedCost == "" {
		return note
	}
	converted := i18n.T(ctx, "request_details.kpi.cost_converted", vm.RecordedCost)
	if note == "" {
		return converted
	}
	return note + " " + converted
}

func costSourceNote(ctx context.Context, vm RequestDetailsVModel) string {
	switch {
	case vm.PlanCovered:
		return i18n.T(ctx, "request_details.kpi.cost_plan_covered")
	case vm.CostSource == model.CostSourceEstimated:
		return i18n.T(ctx, "request_details.kpi.cost_estimated")
	case vm.CostSource == model.CostSourceProvider:
		return i18n.T(ctx, "request_details.kpi.cost_provider")
	default:
		return ""
	}
}

// cachedNote counts the prompt tokens read from the provider's cache, and
// those written to it.
func cachedNote(ctx context.Context, vm RequestDetailsVModel) string {
	var notes []string
	if vm.CachedTokens > 0 {
		notes = append(notes, i18n.T(ctx, "request_details.kpi.tokens_cached", FormatCount(ctx, int64(vm.CachedTokens))))
	}
	if vm.CacheCreationTokens > 0 {
		notes = append(notes, i18n.T(ctx, "request_details.kpi.tokens_cache_written", FormatCount(ctx, int64(vm.CacheCreationTokens))))
	}
	return strings.Join(notes, ", ")
}

// phaseLabel names the pass of a pipeline a node span belongs to.
func phaseLabel(ctx context.Context, phase string) string {
	switch phase {
	case "forward":
		return i18n.T(ctx, "request_details.phase.forward")
	case "backward":
		return i18n.T(ctx, "request_details.phase.backward")
	default:
		return phase
	}
}

// RequestStatusLabel names how a request ended.
func RequestStatusLabel(ctx context.Context, status model.UsageStatus) string {
	switch status {
	case model.UsageStatusOK:
		return i18n.T(ctx, "request_details.status.ok")
	case model.UsageStatusInterrupted:
		return i18n.T(ctx, "request_details.status.interrupted")
	case model.UsageStatusClientGone:
		return i18n.T(ctx, "request_details.status.client_gone")
	case model.UsageStatusWriteFailed:
		return i18n.T(ctx, "request_details.status.write_failed")
	case model.UsageStatusTruncated:
		return i18n.T(ctx, "request_details.status.truncated")
	default:
		return string(status)
	}
}

// detailOffset is where the label of a bar starts: with its bar, pulled back
// when the bar sits so far right that the label would leave the track.
func detailOffset(row TimelineRow) float64 {
	const room = 70
	if row.Offset > room {
		return room
	}
	return row.Offset
}
