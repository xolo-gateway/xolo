// Copyright The Xolo Authors
// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// TestConfigureTracingKeepsThePluginsPropagator asserts that serving installs
// the trace context propagator when none is, and keeps one the plugin
// installed itself.
func TestConfigureTracingKeepsThePluginsPropagator(t *testing.T) {
	previous := otel.GetTextMapPropagator()
	t.Cleanup(func() { otel.SetTextMapPropagator(previous) })
	t.Setenv(TracesEnabledEnv, "true")

	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
	configureTracingFromEnv()
	if fields := otel.GetTextMapPropagator().Fields(); len(fields) == 0 {
		t.Error("no propagator installed while Xolo exports traces")
	}

	own := propagation.Baggage{}
	otel.SetTextMapPropagator(own)
	configureTracingFromEnv()
	if got := otel.GetTextMapPropagator(); got != own {
		t.Errorf("the plugin's propagator was replaced by %T", got)
	}
}
