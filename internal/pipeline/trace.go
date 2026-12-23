package pipeline

import (
	"context"
	"errors"
	"strconv"

	"github.com/bornholm/genai/llm"
	"github.com/xolo-gateway/xolo/internal/core/model"
)

// Tracer collects the spans of one request. The proxy hands one to the
// pipeline through the context, see WithTracer; without one, nothing is
// recorded and tracing costs nothing.
type Tracer interface {
	// BeginSpan opens span, its start taken now, and returns its index in
	// the trace, -1 when the trace is full and the span dropped.
	BeginSpan(span model.TraceSpan) int
	// EndSpan closes the span at index, its end taken now. An index of -1 is
	// ignored.
	EndSpan(index int, status model.TraceSpanStatus, httpStatus int, errorClass string)
}

// SpanAnnotator is a Tracer that takes attributes on a span still open.
type SpanAnnotator interface {
	AnnotateSpan(index int, attributes map[string]string)
}

type tracerKey struct{}

// traceScope is what the context carries: the tracer and the span the next
// ones open under.
type traceScope struct {
	tracer Tracer
	parent int
}

// WithTracer returns a context whose spans go to tracer, at the top of the
// trace.
func WithTracer(ctx context.Context, tracer Tracer) context.Context {
	if tracer == nil {
		return ctx
	}
	return context.WithValue(ctx, tracerKey{}, traceScope{tracer: tracer, parent: -1})
}

// WithSpanParent returns a context whose next spans open under the span at
// index, -1 for the top of the trace. It does nothing without a tracer.
func WithSpanParent(ctx context.Context, index int) context.Context {
	scope, ok := ctx.Value(tracerKey{}).(traceScope)
	if !ok {
		return ctx
	}
	scope.parent = index
	return context.WithValue(ctx, tracerKey{}, scope)
}

// SpanParent returns the index of the span the next ones open under, -1 at
// the top of the trace or without a tracer.
func SpanParent(ctx context.Context) int {
	scope, ok := ctx.Value(tracerKey{}).(traceScope)
	if !ok {
		return -1
	}
	return scope.parent
}

// Span is an open span. A nil Span, returned when the context carries no
// tracer, is valid and does nothing.
type Span struct {
	tracer Tracer
	index  int
}

// Index returns the index of the span in the trace, -1 for none.
func (s *Span) Index() int {
	if s == nil {
		return -1
	}
	return s.index
}

// StartSpan opens a span of kind under the current parent of ctx and returns
// a context whose next spans open under it.
func StartSpan(ctx context.Context, kind model.TraceSpanKind, name string, attributes map[string]string) (context.Context, *Span) {
	scope, ok := ctx.Value(tracerKey{}).(traceScope)
	if !ok {
		return ctx, nil
	}
	index := scope.tracer.BeginSpan(model.TraceSpan{
		Kind:       kind,
		Name:       name,
		Parent:     scope.parent,
		Attributes: attributes,
	})
	span := &Span{tracer: scope.tracer, index: index}
	if index < 0 {
		return ctx, span
	}
	scope.parent = index
	return context.WithValue(ctx, tracerKey{}, scope), span
}

// Annotate adds attributes to the span, when its tracer takes them.
func (s *Span) Annotate(attributes map[string]string) {
	if s == nil || s.index < 0 || len(attributes) == 0 {
		return
	}
	if annotator, ok := s.tracer.(SpanAnnotator); ok {
		annotator.AnnotateSpan(s.index, attributes)
	}
}

// End closes the span, ok when err is nil, an error sorted by ClassifyError
// otherwise.
func (s *Span) End(err error) {
	if s == nil {
		return
	}
	if err == nil {
		s.tracer.EndSpan(s.index, model.TraceSpanOK, 0, "")
		return
	}
	status, class := ClassifyError(err)
	spanStatus := model.TraceSpanError
	if class == "rejected" {
		spanStatus = model.TraceSpanRejected
	}
	s.tracer.EndSpan(s.index, spanStatus, status, class)
}

// EndWith closes the span with an explicit status and error class.
func (s *Span) EndWith(status model.TraceSpanStatus, errorClass string) {
	if s == nil {
		return
	}
	s.tracer.EndSpan(s.index, status, 0, errorClass)
}

// nodeSpanName names the span of a node after what it runs: its plugin for a
// plugin node, its type otherwise. The node_id attribute designates the node
// itself in the graph.
func nodeSpanName(node model.PipelineNode) string {
	if node.Type == model.NodeTypePlugin {
		var data model.PluginNodeData
		if decodeNodeData(node, &data) == nil && data.PluginName != "" {
			return data.PluginName
		}
	}
	return string(node.Type)
}

// nodeSpanAttributes are the attributes of the span of node in phase,
// "forward" or "backward", of the graph it belongs to. They never carry the
// node's configuration nor the values on its ports, which may hold the
// request's content.
func nodeSpanAttributes(node model.PipelineNode, phase string, graph model.PipelineGraphRef) map[string]string {
	attributes := map[string]string{
		"node_id":   node.ID,
		"node_type": string(node.Type),
		"phase":     phase,
	}
	if !graph.IsZero() {
		attributes[model.TraceAttributeGraph] = graph.String()
	}
	return attributes
}

// ErrUpstreamTimeout marks the gateway's own timeout on a call to a provider.
// The client receives a 504 for it, but the provider answered nothing: an
// error wrapping it is classified as a timeout, whatever HTTP error it also
// wraps.
var ErrUpstreamTimeout = errors.New("upstream timeout")

// ErrStreamTruncated is the failure of a stream that ended without its
// completion, its context still alive: the provider stopped short.
var ErrStreamTruncated = errors.New("stream ended before completion")

// ClassifyError sorts a failure without keeping its message, which may quote
// the request or a provider's account: the HTTP status a provider answered
// and a class, "http_<status>", "timeout", "canceled", "truncated",
// "rejected", "access" or "error". A timeout has no status: the provider
// answered nothing. A model_fallback refusal of the gateway is "rejected",
// with the status of the refusal it carries.
//
// A status the provider answered wins over what else the error says, but the
// gateway's own timeout and an expired deadline: a cancellation or a network
// error implementing Timeout() bool keeps the status it carries, and is a
// cancellation or a timeout when it carries none.
func ClassifyError(err error) (status int, class string) {
	var (
		httpErr      *llm.HTTPError
		rejectionErr *RejectionError
		accessErr    *ModelAccessError
		refusalErr   *ModelRefusalError
		timeout      interface{ Timeout() bool }
	)
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, ErrUpstreamTimeout):
		return 0, "timeout"
	case errors.As(err, &httpErr):
		return httpErr.StatusCode, "http_" + strconv.Itoa(httpErr.StatusCode)
	case errors.Is(err, context.Canceled):
		return 0, "canceled"
	case errors.Is(err, ErrStreamTruncated):
		return 0, "truncated"
	case errors.As(err, &rejectionErr):
		return 0, "rejected"
	case errors.As(err, &accessErr):
		return 0, "access"
	case errors.As(err, &refusalErr):
		// A refusal of the gateway itself, not of a provider: the class is
		// "rejected", as for a pipeline rejection, and the status is the
		// carried response's so the client's 429 stays visible.
		return refusalStatus(refusalErr), "rejected"
	case errors.As(err, &timeout) && timeout.Timeout():
		return 0, "timeout"
	default:
		return 0, "error"
	}
}

// refusalStatus is the HTTP status a model_fallback refusal carries, or 0 when
// it carries no response.
func refusalStatus(err *ModelRefusalError) int {
	if err.Response == nil {
		return 0
	}
	return err.Response.StatusCode
}
