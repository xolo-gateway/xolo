package telemetry

import (
	"bufio"
	"context"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/pkg/errors"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// Outcome is what a proxied request came to, as the usage tracker recorded
// it: what the spans of the request are built from. It never holds the
// request's content.
type Outcome struct {
	// Operation is the GenAI operation, "chat" or "embeddings".
	Operation      string
	RequestedModel string
	ResolvedModel  string
	// ProviderName is the API the provider speaks ("openai", "anthropic"…),
	// the gen_ai.provider.name of the call.
	ProviderName string
	InputTokens  int
	OutputTokens int
	FinishReason string
	// Status is how the request ended (model.UsageStatus), or "failed" for
	// a request the provider failed or the pipeline refused.
	Status     string
	ErrorClass string
	// HTTPStatus is the status of the provider's answer as the proxy relayed
	// it, the status the provider failed with, or zero when it answered
	// nothing: a refusal the gateway pronounced before any provider reached
	// (a 429 for an exhausted budget, for instance) leaves it zero.
	HTTPStatus int
	TenantID   string
	OrgID      string
	TeamID     string
	// RequestID is the usage record or the request failure.
	RequestID string
	// ReceivedAt is when the proxy received the request: the spans of the
	// trace are offsets from it.
	ReceivedAt time.Time
	Trace      *model.UsageTrace
}

// Exchange is the trace of one proxied request, from Middleware to the
// recording of its outcome.
type Exchange struct {
	mu      sync.Mutex
	ctx     context.Context
	span    trace.Span
	outcome *Outcome
}

type exchangeKey struct{}

// ExchangeFrom returns the exchange of the request ctx belongs to, nil when
// the traces are not exported.
func ExchangeFrom(ctx context.Context) *Exchange {
	exchange, _ := ctx.Value(exchangeKey{}).(*Exchange)
	return exchange
}

// WithExchange returns a context carrying a new exchange without a span, for
// a caller that records an outcome outside Middleware: a test of what a hook
// hands to the trace, through Recorded.
func WithExchange(ctx context.Context) (context.Context, *Exchange) {
	exchange := &Exchange{ctx: ctx}
	return context.WithValue(ctx, exchangeKey{}, exchange), exchange
}

// Recorded returns the outcome recorded so far, nil before any.
func (e *Exchange) Recorded() *Outcome {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.outcome
}

// Record keeps what the request came to, for its spans. The last record
// wins: a request is recorded once.
func (e *Exchange) Record(outcome Outcome) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.outcome = &outcome
}

// Middleware gives every request a server span, carrying the context the
// client sent when it is trusted (Options.TrustIncomingContext), and builds
// the spans of what Xolo did once the request is over. It does nothing when
// the traces are not exported.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !enabled {
			next.ServeHTTP(w, r)
			return
		}
		ctx := r.Context()
		if trustIncomingContext {
			ctx = otel.GetTextMapPropagator().Extract(ctx, propagation.HeaderCarrier(r.Header))
		}
		ctx, span := tracer().Start(ctx, r.Method+" "+r.URL.Path,
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(
				semconv.HTTPRequestMethodKey.String(r.Method),
				semconv.URLPath(r.URL.Path),
			),
		)
		exchange := &Exchange{ctx: ctx, span: span}
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

		defer func() {
			span.SetAttributes(semconv.HTTPResponseStatusCode(recorder.status))
			if recorder.status >= 500 {
				span.SetStatus(codes.Error, http.StatusText(recorder.status))
			}
			exchange.finish()
			span.End()
		}()
		next.ServeHTTP(recorder, r.WithContext(context.WithValue(ctx, exchangeKey{}, exchange)))
	})
}

// finish names the server span after what the request did and lays the
// spans of its trace under it.
func (e *Exchange) finish() {
	e.mu.Lock()
	outcome := e.outcome
	e.mu.Unlock()
	if outcome == nil {
		return
	}

	operation := outcome.Operation
	if operation == "" {
		operation = "chat"
	}
	if outcome.RequestedModel != "" {
		e.span.SetName(operation + " " + outcome.RequestedModel)
	}
	attributes := []attribute.KeyValue{
		semconv.GenAIOperationNameKey.String(operation),
		semconv.GenAIRequestModel(outcome.RequestedModel),
		attribute.String("xolo.request.status", outcome.Status),
	}
	optional := func(key, value string) {
		if value != "" {
			attributes = append(attributes, attribute.String(key, value))
		}
	}
	optional(string(semconv.GenAIResponseModelKey), outcome.ResolvedModel)
	optional(string(semconv.GenAIProviderNameKey), outcome.ProviderName)
	optional("xolo.tenant.id", outcome.TenantID)
	optional("xolo.organization.id", outcome.OrgID)
	optional("xolo.team.id", outcome.TeamID)
	optional("xolo.request.id", outcome.RequestID)
	if outcome.FinishReason != "" {
		attributes = append(attributes, semconv.GenAIResponseFinishReasons(outcome.FinishReason))
	}
	if outcome.InputTokens > 0 || outcome.OutputTokens > 0 {
		attributes = append(attributes,
			semconv.GenAIUsageInputTokens(outcome.InputTokens),
			semconv.GenAIUsageOutputTokens(outcome.OutputTokens),
		)
	}
	if outcome.HTTPStatus != 0 {
		// The status the provider answered; http.response.status_code is the
		// one Xolo answered its client.
		attributes = append(attributes, attribute.Int("xolo.provider.http.status_code", outcome.HTTPStatus))
	}
	if outcome.ErrorClass != "" {
		attributes = append(attributes, semconv.ErrorTypeKey.String(outcome.ErrorClass))
		e.span.SetStatus(codes.Error, outcome.ErrorClass)
	}
	e.span.SetAttributes(attributes...)

	if outcome.Trace != nil && !outcome.ReceivedAt.IsZero() {
		layTrace(e.ctx, outcome.ReceivedAt, outcome.Trace)
	}
}

// layTrace creates a span per span of the trace, under its parent, at the
// times it ran.
func layTrace(ctx context.Context, receivedAt time.Time, t *model.UsageTrace) {
	contexts := make([]context.Context, len(t.Spans))
	for i, s := range t.Spans {
		parent := ctx
		switch {
		case s.Parent >= 0 && s.Parent < i && contexts[s.Parent] != nil:
			parent = contexts[s.Parent]
		case s.Parent >= 0:
			// A span opens after its parent: a parent past it breaks the
			// collector's invariant, and the span is laid under the request.
			slog.WarnContext(ctx, "telemetry: span of the trace with an invalid parent, laid under the request",
				slog.Int("span", i), slog.Int("parent", s.Parent))
		}
		start := receivedAt.Add(s.Start)
		spanCtx, span := tracer().Start(parent, spanName(s),
			trace.WithTimestamp(start),
			trace.WithSpanKind(spanKind(s)),
			trace.WithAttributes(spanAttributes(s)...),
		)
		switch s.Status {
		case model.TraceSpanError, model.TraceSpanRejected:
			span.SetStatus(codes.Error, s.ErrorClass)
		}
		span.End(trace.WithTimestamp(start.Add(s.Duration)))
		contexts[i] = spanCtx
	}
	if t.Truncated {
		trace.SpanFromContext(ctx).SetAttributes(attribute.Bool("xolo.trace.truncated", true))
	}
}

func spanName(s model.TraceSpan) string {
	switch s.Kind {
	case model.TraceSpanPipelineNode:
		return "pipeline " + s.Name
	case model.TraceSpanModelCall:
		return "chat " + s.Name
	case model.TraceSpanModelCandidate:
		return "candidate " + s.Name
	case model.TraceSpanModelTurn:
		return "tool round " + s.Name
	case model.TraceSpanToolCall:
		return "execute_tool " + s.Name
	case model.TraceSpanUpstreamAttempt:
		return "upstream attempt"
	default:
		return string(s.Kind)
	}
}

func spanKind(s model.TraceSpan) trace.SpanKind {
	if s.Kind == model.TraceSpanUpstreamAttempt {
		return trace.SpanKindClient
	}
	return trace.SpanKindInternal
}

// spanAttributes are the attributes of the span s. The attributes of a
// pipeline node never hold the request's content (see
// pipeline.nodeSpanAttributes); they are exported under xolo.pipeline.
func spanAttributes(s model.TraceSpan) []attribute.KeyValue {
	attributes := []attribute.KeyValue{attribute.String("xolo.span.status", string(s.Status))}
	for key, value := range s.Attributes {
		attributes = append(attributes, attribute.String("xolo.pipeline."+key, value))
	}
	switch s.Kind {
	case model.TraceSpanModelCall, model.TraceSpanModelCandidate:
		attributes = append(attributes, semconv.GenAIRequestModel(s.Name))
	case model.TraceSpanToolCall:
		attributes = append(attributes, semconv.GenAIToolName(s.Name))
	case model.TraceSpanUpstreamAttempt:
		// The name of an attempt is the label of the provider key, never
		// the key itself.
		attributes = append(attributes, attribute.String("xolo.provider.key", s.Name))
	}
	if s.HTTPStatus != 0 {
		attributes = append(attributes, semconv.HTTPResponseStatusCode(s.HTTPStatus))
	}
	if s.ErrorClass != "" && s.Status != model.TraceSpanOK {
		attributes = append(attributes, semconv.ErrorTypeKey.String(s.ErrorClass))
	}
	return attributes
}

// statusRecorder keeps the status of the response, and lets a streamed
// response flush through it.
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *statusRecorder) WriteHeader(status int) {
	if !r.wroteHeader {
		r.status, r.wroteHeader = status, true
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hijacker, ok := r.ResponseWriter.(http.Hijacker); ok {
		return hijacker.Hijack()
	}
	return nil, nil, errors.New("the response does not support hijacking")
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
