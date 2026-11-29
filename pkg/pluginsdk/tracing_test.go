// Copyright The Xolo Authors
// SPDX-License-Identifier: Apache-2.0

package pluginsdk_test

import (
	"context"
	"net"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/test/bufconn"

	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
)

// TestGRPCOptionsCarryTheTraceContext asserts that a call made with
// GRPCDialOptions to a server built with GRPCServerOptions continues the
// trace of the caller.
func TestGRPCOptionsCarryTheTraceContext(t *testing.T) {
	t.Setenv(pluginsdk.TracesEnabledEnv, "true")
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previousProvider, previousPropagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(previousProvider)
		otel.SetTextMapPropagator(previousPropagator)
	})

	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer(pluginsdk.GRPCServerOptions(pluginsdk.DefaultMaxMessageSize)...)
	healthpb.RegisterHealthServer(server, health.NewServer())
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet", append(pluginsdk.GRPCDialOptions(pluginsdk.DefaultMaxMessageSize),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx, request := provider.Tracer("test").Start(context.Background(), "request")
	if _, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{}); err != nil {
		t.Fatal(err)
	}
	request.End()
	server.GracefulStop()

	traceID := request.SpanContext().TraceID()
	var sides int
	for _, span := range recorder.Ended() {
		if span.Name() == "grpc.health.v1.Health/Check" {
			sides++
			if span.SpanContext().TraceID() != traceID {
				t.Errorf("the %s side of the call left the trace of the request", span.SpanKind())
			}
		}
	}
	if sides != 2 {
		t.Errorf("spans of the call = %d, want the client and the server side", sides)
	}
}

// TestGRPCOptionsWithoutTraces asserts that nothing instruments the plugin
// boundary when Xolo exports no trace.
func TestGRPCOptionsWithoutTraces(t *testing.T) {
	t.Setenv(pluginsdk.TracesEnabledEnv, "")
	if got := len(pluginsdk.GRPCServerOptions(1)); got != 2 {
		t.Errorf("server options = %d, want the message bounds only", got)
	}
	if got := len(pluginsdk.GRPCDialOptions(1)); got != 1 {
		t.Errorf("dial options = %d, want the message bounds only", got)
	}
	t.Setenv(pluginsdk.TracesEnabledEnv, "true")
	if len(pluginsdk.GRPCServerOptions(1)) != 3 || len(pluginsdk.GRPCDialOptions(1)) != 2 {
		t.Error("the trace context is not carried when Xolo exports traces")
	}
}

func TestTracesEnabled(t *testing.T) {
	t.Setenv(pluginsdk.TracesEnabledEnv, "true")
	if !pluginsdk.TracesEnabled() {
		t.Error("TracesEnabled ignores the variable")
	}
	t.Setenv(pluginsdk.TracesEnabledEnv, "")
	if pluginsdk.TracesEnabled() {
		t.Error("TracesEnabled without the variable")
	}
}
