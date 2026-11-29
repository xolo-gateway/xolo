package pipelinetest

import (
	"sync"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/pipeline"
)

// Tracer records the spans a pipeline opens, for a test to assert on. It
// keeps no time: a test asserts the structure, not the durations.
type Tracer struct {
	mu    sync.Mutex
	spans []model.TraceSpan
	open  []bool
}

// NewTracer returns an empty Tracer.
func NewTracer() *Tracer { return &Tracer{} }

// BeginSpan implements pipeline.Tracer.
func (t *Tracer) BeginSpan(span model.TraceSpan) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.spans = append(t.spans, span)
	t.open = append(t.open, true)
	return len(t.spans) - 1
}

// EndSpan implements pipeline.Tracer.
func (t *Tracer) EndSpan(index int, status model.TraceSpanStatus, httpStatus int, errorClass string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if index < 0 || index >= len(t.spans) {
		return
	}
	t.spans[index].Status = status
	t.spans[index].HTTPStatus = httpStatus
	t.spans[index].ErrorClass = errorClass
	t.open[index] = false
}

// AnnotateSpan implements pipeline.SpanAnnotator.
func (t *Tracer) AnnotateSpan(index int, attributes map[string]string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if index < 0 || index >= len(t.spans) {
		return
	}
	merged := make(map[string]string, len(t.spans[index].Attributes)+len(attributes))
	for k, v := range t.spans[index].Attributes {
		merged[k] = v
	}
	for k, v := range attributes {
		merged[k] = v
	}
	t.spans[index].Attributes = merged
}

// Spans returns a copy of the spans recorded so far.
func (t *Tracer) Spans() []model.TraceSpan {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]model.TraceSpan(nil), t.spans...)
}

// Open reports whether the span at index was begun and not ended.
func (t *Tracer) Open(index int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return index >= 0 && index < len(t.open) && t.open[index]
}

var _ pipeline.Tracer = &Tracer{}
