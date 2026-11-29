// Copyright The Xolo Authors
// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"os"
	"strconv"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"google.golang.org/grpc"
)

// DefaultMaxMessageSize is the default bound of every gRPC message exchanged
// between Xolo and a plugin, in both directions. A PreRequest carries the
// request body, so a long agent conversation, or one with inline attachments,
// quickly outgrows the gRPC default of 4 MiB.
const DefaultMaxMessageSize = 64 << 20

// MaxMessageSizeEnv is the environment variable through which the plugin
// manager hands its message size bound to each plugin subprocess, so that
// both sides of the plugin boundary accept the same messages.
const MaxMessageSizeEnv = "XOLO_PLUGIN_MAX_MESSAGE_SIZE"

// MaxMessageSizeFromEnv returns the message size bound set by the plugin
// manager in MaxMessageSizeEnv, or DefaultMaxMessageSize when it is unset or
// invalid.
func MaxMessageSizeFromEnv() int {
	size, err := strconv.Atoi(os.Getenv(MaxMessageSizeEnv))
	if err != nil || size <= 0 {
		return DefaultMaxMessageSize
	}
	return size
}

// TracesEnabledEnv is the environment variable through which Xolo tells its
// plugins that it exports OpenTelemetry traces. Serve and ServeWithUI then
// extract the trace context of every call: a span a plugin starts from the
// context it receives belongs to the trace of the request.
const TracesEnabledEnv = "XOLO_OTEL_TRACES_ENABLED"

// TracesEnabled reports whether Xolo exports OpenTelemetry traces. A plugin
// that exports its own spans installs its tracer provider when it does; the
// standard OTEL_* variables of Xolo are in its environment.
func TracesEnabled() bool {
	return os.Getenv(TracesEnabledEnv) == "true"
}

// configureTracingFromEnv installs the W3C trace context propagator when Xolo
// exports traces, so that the context of each call is extracted. A plugin
// that installed a propagator of its own before serving keeps it: one that
// carries no traceparent field is not one Xolo's context reaches through,
// so the default no-op is the only one replaced.
func configureTracingFromEnv() {
	if TracesEnabled() && len(otel.GetTextMapPropagator().Fields()) == 0 {
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	}
}

// GRPCServerOptions bounds the messages of a gRPC server exchanging with the
// other side of the plugin boundary to size bytes and, when Xolo exports
// traces, extracts the trace context of the calls it receives.
func GRPCServerOptions(size int) []grpc.ServerOption {
	opts := []grpc.ServerOption{
		grpc.MaxRecvMsgSize(size),
		grpc.MaxSendMsgSize(size),
	}
	if TracesEnabled() {
		opts = append(opts, grpc.StatsHandler(otelgrpc.NewServerHandler()))
	}
	return opts
}

// GRPCDialOptions bounds the messages of a gRPC client connection to the
// other side of the plugin boundary to size bytes and, when Xolo exports
// traces, carries the trace context of the calls it makes.
func GRPCDialOptions(size int) []grpc.DialOption {
	opts := []grpc.DialOption{
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(size),
			grpc.MaxCallSendMsgSize(size),
		),
	}
	if TracesEnabled() {
		opts = append(opts, grpc.WithStatsHandler(otelgrpc.NewClientHandler()))
	}
	return opts
}

// GRPCServerFactory returns a gRPC server constructor that adds the message
// size bound of GRPCServerOptions to the options it is given. It fits
// plugin.ServeConfig.GRPCServer and GRPCBroker.AcceptAndServe.
func GRPCServerFactory(size int) func([]grpc.ServerOption) *grpc.Server {
	return func(opts []grpc.ServerOption) *grpc.Server {
		return grpc.NewServer(append(opts, GRPCServerOptions(size)...)...)
	}
}
