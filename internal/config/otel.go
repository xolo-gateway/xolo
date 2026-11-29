package config

// OTel configures the export of the traces of the proxied requests with
// OpenTelemetry. The exporter, its endpoint and the sampler are read from the
// standard variables (OTEL_EXPORTER_OTLP_*, OTEL_TRACES_SAMPLER*,
// OTEL_SERVICE_NAME, OTEL_RESOURCE_ATTRIBUTES); this only turns the export
// on, and says where an operator reads a trace.
type OTel struct {
	// TracesEnabled exports a trace per proxied request. Disabled by default:
	// no span is created, and the provider calls are not instrumented.
	TracesEnabled bool `env:"TRACES_ENABLED" envDefault:"false"`
	// TrustIncomingContext continues the trace context a client sends
	// (traceparent, baggage). The context is read before authentication, so
	// it is off by default and every request opens a trace of its own: turn
	// it on when Xolo is reached through services the operator trusts, whose
	// traces it then continues.
	TrustIncomingContext bool `env:"TRUST_INCOMING_CONTEXT" envDefault:"false"`
	// TraceURL is the URL of a trace in the operator's tracing tool, its
	// "{trace_id}" replaced by the ID of the trace. The organization's view
	// of a request's details links its trace there. Empty shows the ID only.
	TraceURL string `env:"TRACE_URL"`
}
