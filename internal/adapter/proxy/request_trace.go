package proxy

import (
	"sync"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/pipeline"
)

// metaRequestTrace carries the *requestTrace of a request in its metadata,
// which every hook and the clients built for the request share.
const metaRequestTrace = "xolo.request.trace"

// requestTrace collects the spans of one proxy call as it runs. It keeps
// absolute times: the offsets are taken from the moment the proxy received the
// request, which only the usage tracker knows once the call is over.
type requestTrace struct {
	mu        sync.Mutex
	spans     []tracedSpan
	truncated bool
}

// tracedSpan is a span as it was recorded, with absolute times. open marks a
// span begun and not ended yet.
type tracedSpan struct {
	span  model.TraceSpan
	start time.Time
	end   time.Time
	open  bool
}

// BeginSpan implements pipeline.Tracer.
func (t *requestTrace) BeginSpan(span model.TraceSpan) int {
	if t == nil {
		return -1
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.spans) >= model.MaxTraceSpans {
		t.truncated = true
		return -1
	}
	t.spans = append(t.spans, tracedSpan{span: span, start: time.Now(), open: true})
	return len(t.spans) - 1
}

// EndSpan implements pipeline.Tracer.
func (t *requestTrace) EndSpan(index int, status model.TraceSpanStatus, httpStatus int, errorClass string) {
	if t == nil || index < 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if index >= len(t.spans) || !t.spans[index].open {
		return
	}
	recorded := &t.spans[index]
	recorded.end = time.Now()
	recorded.open = false
	recorded.span.Status = status
	recorded.span.HTTPStatus = httpStatus
	recorded.span.ErrorClass = errorClass
}

// AnnotateSpan implements pipeline.SpanAnnotator.
func (t *requestTrace) AnnotateSpan(index int, attributes map[string]string) {
	if t == nil || index < 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if index >= len(t.spans) || !t.spans[index].open {
		return
	}
	recorded := &t.spans[index]
	merged := make(map[string]string, len(recorded.span.Attributes)+len(attributes))
	for k, v := range recorded.span.Attributes {
		merged[k] = v
	}
	for k, v := range attributes {
		merged[k] = v
	}
	recorded.span.Attributes = merged
}

var _ pipeline.Tracer = &requestTrace{}
var _ pipeline.SpanAnnotator = &requestTrace{}

// requestTraceOf returns the trace of the request metadata belongs to,
// creating it on first use. A nil metadata has none.
func requestTraceOf(metadata map[string]any) *requestTrace {
	if metadata == nil {
		return nil
	}
	if trace, ok := metadata[metaRequestTrace].(*requestTrace); ok {
		return trace
	}
	trace := &requestTrace{}
	metadata[metaRequestTrace] = trace
	return trace
}

// existingRequestTrace returns the trace of a request, nil when nothing
// recorded a span for it.
func existingRequestTrace(metadata map[string]any) *requestTrace {
	trace, _ := metadata[metaRequestTrace].(*requestTrace)
	return trace
}

// add records a span that ran from start to end. The times of span are
// ignored: they are computed when the trace is built.
func (t *requestTrace) add(span model.TraceSpan, start, end time.Time) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.spans) >= model.MaxTraceSpans {
		t.truncated = true
		return
	}
	t.spans = append(t.spans, tracedSpan{span: span, start: start, end: end})
}

// len returns the number of spans recorded.
func (t *requestTrace) len() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.spans)
}

// usageTrace builds the trace kept with the usage record, its offsets taken
// from origin, the moment the request was received. An origin left zero takes
// the start of the first span.
func (t *requestTrace) usageTrace(origin time.Time) *model.UsageTrace {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.spans) == 0 {
		return nil
	}
	if origin.IsZero() {
		origin = t.spans[0].start
	}
	trace := &model.UsageTrace{Spans: make([]model.TraceSpan, len(t.spans)), Truncated: t.truncated}
	for i, recorded := range t.spans {
		span := recorded.span
		span.Start = recorded.start.Sub(origin)
		if recorded.open {
			// Still running when the request was accounted for: its end is
			// unknown, not now.
			span.Status = model.TraceSpanUnfinished
		} else {
			span.Duration = recorded.end.Sub(recorded.start)
		}
		trace.Spans[i] = span
	}
	return trace
}

// upstreamAttemptSpan describes a call to a provider through key, ended by
// err, at the top of the trace.
func upstreamAttemptSpan(key model.ProviderKeyID, err error) model.TraceSpan {
	span := model.TraceSpan{
		Kind:   model.TraceSpanUpstreamAttempt,
		Name:   string(key),
		Parent: -1,
		Status: model.TraceSpanOK,
	}
	if err != nil {
		span.Status = model.TraceSpanError
		span.HTTPStatus, span.ErrorClass = classifyUpstreamError(err)
	}
	return span
}

// classifyUpstreamError sorts the failure of a call to a provider without
// keeping its message, see pipeline.ClassifyError. The gateway's own timeout
// is a timeout there too, though the client receives a 504.
func classifyUpstreamError(err error) (status int, class string) {
	return pipeline.ClassifyError(err)
}
