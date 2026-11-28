package model

import "time"

// TraceSpanKind tells what a span of a usage trace measures.
type TraceSpanKind string

const (
	// TraceSpanUpstreamAttempt is one call to a provider: a request moved to
	// another API key of the provider after an exhaustion makes one per key
	// tried. For a stream it covers the opening of the stream, up to the
	// provider's answer or refusal, not the generation that follows.
	TraceSpanUpstreamAttempt TraceSpanKind = "upstream_attempt"
	// TraceSpanPipelineNode is the run of one node of a pipeline, in its
	// forward or backward pass (attribute phase), named after its type or,
	// for a plugin, its plugin. The node_id attribute designates it in the
	// graph.
	TraceSpanPipelineNode TraceSpanKind = "pipeline_node"
	// TraceSpanModelCall is the call to the model a pipeline resolved, under
	// the span of the node that resolved it, the innermost one when pipelines
	// nest. For a stream it lasts until the stream ends.
	//
	// It starts after its parent ended: a node's span times the node's own
	// work, the resolution of a client for a model node, and the call it
	// leads to is attributed to it without being counted in it. A reader
	// wanting a model node's wall time takes the union with its descendants.
	TraceSpanModelCall TraceSpanKind = "model_call"
	// TraceSpanModelCandidate is one model a fallback node tried, named after
	// it. For a stream it covers the wait for its first chunk.
	TraceSpanModelCandidate TraceSpanKind = "model_candidate"
	// TraceSpanModelTurn is one call to the model in a tool loop, named after
	// its round, from 1.
	TraceSpanModelTurn TraceSpanKind = "model_turn"
	// TraceSpanToolCall is the run of a tool the gateway executes itself in a
	// tool loop, named after the tool.
	TraceSpanToolCall TraceSpanKind = "tool_call"
)

// TraceSpanStatus tells how the operation a span measures ended.
type TraceSpanStatus string

const (
	TraceSpanOK    TraceSpanStatus = "ok"
	TraceSpanError TraceSpanStatus = "error"
	// TraceSpanRejected is a node that refused the request.
	TraceSpanRejected TraceSpanStatus = "rejected"
	// TraceSpanSkipped is a node of a backward pass that did not run because
	// the pass ran out of time.
	TraceSpanSkipped TraceSpanStatus = "skipped"
	// TraceSpanUnfinished is a span still open when the trace was kept: the
	// operation outlived the request's accounting.
	TraceSpanUnfinished TraceSpanStatus = "unfinished"
)

// HasDetail reports whether the trace says more than its usage record does:
// several upstream attempts, or anything else than one attempt, a pipeline
// for one. A trace without detail is not kept.
func (t *UsageTrace) HasDetail() bool {
	if t == nil || len(t.Spans) == 0 {
		return false
	}
	if len(t.Spans) > 1 {
		return true
	}
	return t.Spans[0].Kind != TraceSpanUpstreamAttempt
}

// MaxTraceSpans bounds the spans a usage trace keeps. The spans past it are
// dropped and the trace marked truncated: a request looping on a provider must
// not grow its trace without bound.
const MaxTraceSpans = 256

// TraceSpan is one timed operation of a proxy call.
type TraceSpan struct {
	Kind TraceSpanKind
	// Name says which operation it is, the API key of an upstream attempt for
	// one.
	Name string
	// Parent is the index of the enclosing span in the trace, -1 for a span
	// at the top.
	Parent int
	// Start is the offset of the span from the moment the request was
	// received.
	Start    time.Duration
	Duration time.Duration
	Status   TraceSpanStatus
	// HTTPStatus is the status the provider answered, zero when unknown or
	// when it did not answer.
	HTTPStatus int
	// ErrorClass sorts a failure without carrying its message, which may hold
	// what the request or the provider's account contained: "http_429",
	// "timeout", "canceled", "error".
	ErrorClass string
	// Attributes are other facts about the operation, as strings. They never
	// carry request or response content.
	Attributes map[string]string
}

// UsageTrace is the spans recorded during one proxy call, kept beside its
// usage record when they say more than the record does: several upstream
// attempts, or the nodes of a pipeline.
//
// The spans form a tree through TraceSpan.Parent. Their order in Spans is the
// order they were opened in and carries no other meaning: the backward pass,
// for one, opens its spans in the reverse order of the graph.
type UsageTrace struct {
	Spans []TraceSpan
	// Truncated marks a trace that reached MaxTraceSpans and dropped the
	// spans past it.
	Truncated bool
}

// UsageTraceCarrier is implemented by the usage records that carry the trace
// of their request on their way to the store. A record read back does not:
// the trace is read on its own, see port.UsageStore.GetUsageTrace.
type UsageTraceCarrier interface {
	Trace() *UsageTrace
}
