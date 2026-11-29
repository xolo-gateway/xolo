// Package telemetry exports the traces of the proxied requests with
// OpenTelemetry, when the operator turns it on (XOLO_OTEL_TRACES_ENABLED).
//
// A request gets a server span from Middleware, live, so that the calls it
// makes carry its context: the HTTP calls to the providers (otelhttp, see
// Transport) and the gRPC calls to the plugins (otelgrpc, see pkg/pluginsdk).
// The spans of what Xolo did inside — pipeline nodes, model calls, upstream
// attempts — are built once the request is over, from the same collector as
// the usage traces the request details show (see Exchange.Finish).
//
// Nothing of the request's content is exported: no prompt, no response, no
// value on the ports of a pipeline.
package telemetry

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/pkg/errors"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/xolo-gateway/xolo/internal/build"
)

// instrumentationName names the tracer of the spans Xolo creates.
const instrumentationName = "github.com/xolo-gateway/xolo"

// EnabledEnv is the variable through which Xolo tells its plugins that the
// traces are exported, so that they extract the context of the calls they
// receive (see pkg/pluginsdk).
const EnabledEnv = "XOLO_OTEL_TRACES_ENABLED"

var (
	enabled              bool
	trustIncomingContext bool
)

// Enabled reports whether the traces are exported.
func Enabled() bool { return enabled }

// Options configures the export of the traces.
type Options struct {
	// TracesEnabled exports the traces of the proxied requests.
	TracesEnabled bool
	// TrustIncomingContext continues the trace context the clients send.
	TrustIncomingContext bool
}

// Setup installs the tracer provider and the propagator when the traces are
// exported, and returns what flushes and stops them. Disabled, it installs
// nothing and returns a shutdown that does nothing.
func Setup(ctx context.Context, opts Options) (func(context.Context) error, error) {
	noop := func(context.Context) error { return nil }
	if !opts.TracesEnabled {
		return noop, nil
	}
	trustIncomingContext = opts.TrustIncomingContext

	exporter, err := newExporter(ctx)
	if err != nil {
		return noop, errors.WithStack(err)
	}

	res, err := resource.Merge(
		resource.Default(),
		resource.NewWithAttributes(semconv.SchemaURL,
			semconv.ServiceName("xolo"),
			semconv.ServiceVersion(build.ShortVersion),
		),
	)
	if err != nil {
		return noop, errors.WithStack(err)
	}
	// OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES win over the defaults.
	res = withEnvResource(ctx, res)

	// The sampler is read from OTEL_TRACES_SAMPLER and
	// OTEL_TRACES_SAMPLER_ARG by the SDK itself.
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		sdktrace.WithResource(res),
	)
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	enabled = true
	// The plugins inherit the environment of Xolo: they learn from it that
	// the context of their calls is to be extracted.
	if err := os.Setenv(EnabledEnv, "true"); err != nil {
		slog.WarnContext(ctx, "could not tell the plugins the traces are exported", slog.Any("error", err))
	}

	slog.InfoContext(ctx, "exporting the traces of the proxied requests with OpenTelemetry")
	return provider.Shutdown, nil
}

// withEnvResource merges the resource the OTEL_* variables describe into res.
// A variable it cannot read is reported, not fatal: the traces are exported
// all the same, under the attributes that could be read.
func withEnvResource(ctx context.Context, res *resource.Resource) *resource.Resource {
	fromEnv, err := resource.New(ctx, resource.WithFromEnv())
	if err != nil {
		slog.WarnContext(ctx, "could not read the resource of the traces from the environment, check OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES", slog.Any("error", err))
	}
	if fromEnv == nil {
		return res
	}
	merged, err := resource.Merge(res, fromEnv)
	if err != nil {
		// A conflict of schema URLs still merges the attributes.
		if errors.Is(err, resource.ErrSchemaURLConflict) && merged != nil {
			return merged
		}
		slog.WarnContext(ctx, "could not merge the resource of the traces read from the environment", slog.Any("error", err))
		return res
	}
	return merged
}

// newExporter returns the OTLP exporter the standard variables describe:
// gRPC when OTEL_EXPORTER_OTLP_TRACES_PROTOCOL (or OTEL_EXPORTER_OTLP_PROTOCOL)
// is "grpc", HTTP with protobuf otherwise, as the specification defaults to.
// Each exporter reads its endpoint, headers and TLS from the variables.
func newExporter(ctx context.Context) (sdktrace.SpanExporter, error) {
	protocol := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL")
	if protocol == "" {
		protocol = os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL")
	}
	switch strings.ToLower(protocol) {
	case "grpc":
		exporter, err := otlptracegrpc.New(ctx)
		return exporter, errors.WithStack(err)
	case "", "http/protobuf":
		exporter, err := otlptracehttp.New(ctx)
		return exporter, errors.WithStack(err)
	default:
		return nil, errors.Errorf("unsupported OTLP protocol %q: use grpc or http/protobuf", protocol)
	}
}

// Transport instruments the HTTP calls to the providers, when the traces are
// exported; it returns next itself otherwise. It fits
// provider.CommonOptions.Transport.
func Transport(next http.RoundTripper) http.RoundTripper {
	if !enabled {
		return next
	}
	return otelhttp.NewTransport(next)
}

// TraceID returns the ID of the trace ctx belongs to, empty when the traces
// are not exported or the request is not sampled.
func TraceID(ctx context.Context) string {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() || !sc.IsSampled() {
		return ""
	}
	return sc.TraceID().String()
}

func tracer() trace.Tracer {
	return otel.Tracer(instrumentationName, trace.WithInstrumentationVersion(build.ShortVersion))
}
