package telemetry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// recording installs an in-memory tracer provider, as Setup installs the
// exporting one.
func recording(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	enabled, trustIncomingContext = true, true
	t.Cleanup(func() {
		enabled, trustIncomingContext = false, false
		otel.SetTracerProvider(previous)
	})
	return recorder
}

func attributesOf(span sdktrace.ReadOnlySpan) map[attribute.Key]attribute.Value {
	out := map[attribute.Key]attribute.Value{}
	for _, kv := range span.Attributes() {
		out[kv.Key] = kv.Value
	}
	return out
}

func TestMiddlewareTracesARequestFromItsOutcome(t *testing.T) {
	recorder := recording(t)
	received := time.Now()
	var traceID string

	handler := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traceID = TraceID(r.Context())
		ExchangeFrom(r.Context()).Record(Outcome{
			RequestedModel: "acme/router",
			ResolvedModel:  "acme/gpt-4o",
			ProviderName:   "openai",
			InputTokens:    12,
			OutputTokens:   34,
			FinishReason:   "stop",
			Status:         "ok",
			OrgID:          "org-1",
			RequestID:      "usg-1",
			HTTPStatus:     200,
			ReceivedAt:     received,
			Trace: &model.UsageTrace{Spans: []model.TraceSpan{
				{Kind: model.TraceSpanPipelineNode, Name: "pseudonymizer", Parent: -1, Start: time.Millisecond, Duration: 2 * time.Millisecond,
					Status: model.TraceSpanOK, Attributes: map[string]string{"node_id": "anon", "phase": "forward"}},
				{Kind: model.TraceSpanModelCall, Name: "acme/gpt-4o", Parent: 0, Start: 3 * time.Millisecond, Duration: time.Second, Status: model.TraceSpanOK},
				{Kind: model.TraceSpanUpstreamAttempt, Name: "key-2", Parent: 1, Start: 3 * time.Millisecond, Duration: 40 * time.Millisecond,
					Status: model.TraceSpanError, HTTPStatus: 429, ErrorClass: "http_429"},
			}},
		})
		w.WriteHeader(http.StatusOK)
	}))
	request := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", nil)
	request.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	handler.ServeHTTP(httptest.NewRecorder(), request)

	spans := recorder.Ended()
	if len(spans) != 4 {
		t.Fatalf("spans = %d, want the server span and three of the trace", len(spans))
	}
	byName := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range spans {
		byName[s.Name()] = s
	}
	root := byName["chat acme/router"]
	if root == nil {
		t.Fatalf("no server span named after the operation and the model: %v", byName)
	}
	if got := root.SpanContext().TraceID().String(); got != "0af7651916cd43dd8448eb211c80319c" || traceID != got {
		t.Errorf("trace = %s (handler saw %s), want the client's", got, traceID)
	}
	attrs := attributesOf(root)
	for key, want := range map[attribute.Key]string{
		"gen_ai.operation.name": "chat", "gen_ai.request.model": "acme/router", "gen_ai.response.model": "acme/gpt-4o",
		"gen_ai.provider.name": "openai", "xolo.organization.id": "org-1", "xolo.request.id": "usg-1",
	} {
		if got := attrs[key].AsString(); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if attrs["xolo.provider.http.status_code"].AsInt64() != 200 {
		t.Errorf("provider status = %v", attrs["xolo.provider.http.status_code"])
	}
	if attrs["gen_ai.usage.input_tokens"].AsInt64() != 12 || attrs["gen_ai.usage.output_tokens"].AsInt64() != 34 {
		t.Errorf("usage = %v / %v", attrs["gen_ai.usage.input_tokens"], attrs["gen_ai.usage.output_tokens"])
	}

	node, call, attempt := byName["pipeline pseudonymizer"], byName["chat acme/gpt-4o"], byName["upstream attempt"]
	if node == nil || call == nil || attempt == nil {
		t.Fatalf("missing spans of the trace: %v", byName)
	}
	if node.Parent().SpanID() != root.SpanContext().SpanID() || call.Parent().SpanID() != node.SpanContext().SpanID() || attempt.Parent().SpanID() != call.SpanContext().SpanID() {
		t.Error("the spans of the trace do not keep their tree")
	}
	if !node.StartTime().Equal(received.Add(time.Millisecond)) || !call.EndTime().Equal(received.Add(1003*time.Millisecond)) {
		t.Error("the spans of the trace are not placed at the times they ran")
	}
	if attempt.Status().Code != codes.Error || attributesOf(attempt)["http.response.status_code"].AsInt64() != 429 {
		t.Errorf("attempt status = %v", attempt.Status())
	}
	if got := attributesOf(node)["xolo.pipeline.node_id"].AsString(); got != "anon" {
		t.Errorf("node id = %q", got)
	}
}

func TestMiddlewareWithoutOutcomeOrDisabled(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if TraceID(r.Context()) == "" && enabled {
			t.Error("an exported request has no trace")
		}
		w.WriteHeader(http.StatusUnauthorized)
	})

	recorder := recording(t)
	Middleware(ok).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", nil))
	spans := recorder.Ended()
	if len(spans) != 1 || spans[0].Name() != "POST /api/v1/chat/completions" {
		t.Fatalf("a request refused before any outcome keeps its server span alone: %v", spans)
	}
	if got := attributesOf(spans[0])["http.response.status_code"].AsInt64(); got != http.StatusUnauthorized {
		t.Errorf("status = %d", got)
	}

	enabled = false
	before := len(recorder.Ended())
	Middleware(ok).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", nil))
	if len(recorder.Ended()) != before {
		t.Error("a span was created with the traces disabled")
	}
	if Transport(http.DefaultTransport) != http.DefaultTransport {
		t.Error("the transport is instrumented with the traces disabled")
	}
}

func TestLayTraceKeepsASpanWithAnInvalidParent(t *testing.T) {
	recorder := recording(t)
	ctx, root := tracer().Start(context.Background(), "request")
	layTrace(ctx, time.Now(), &model.UsageTrace{Spans: []model.TraceSpan{
		{Kind: model.TraceSpanPipelineNode, Name: "orphan", Parent: 5, Duration: time.Millisecond, Status: model.TraceSpanOK},
	}})
	root.End()
	for _, s := range recorder.Ended() {
		if s.Name() == "pipeline orphan" {
			if s.Parent().SpanID() != root.SpanContext().SpanID() {
				t.Error("the span with an invalid parent is not laid under the request")
			}
			return
		}
	}
	t.Error("the span with an invalid parent was dropped")
}

func TestWithEnvResourceKeepsTheDefaultsOnAMalformedVariable(t *testing.T) {
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "not a key value pair")
	t.Setenv("OTEL_SERVICE_NAME", "")
	res := withEnvResource(context.Background(), resource.NewSchemaless(attribute.String("service.name", "xolo")))
	if got, _ := res.Set().Value("service.name"); got.AsString() != "xolo" {
		t.Errorf("service.name = %q, want the default kept", got.AsString())
	}
}

func TestMiddlewareIgnoresAnUntrustedIncomingContext(t *testing.T) {
	recorder := recording(t)
	trustIncomingContext = false
	request := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", nil)
	request.Header.Set("traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})).ServeHTTP(httptest.NewRecorder(), request)

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("spans = %d", len(spans))
	}
	if spans[0].SpanContext().TraceID().String() == "0af7651916cd43dd8448eb211c80319c" || spans[0].Parent().IsValid() {
		t.Error("the server span continued a context it was told not to trust")
	}
}
