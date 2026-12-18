package component

import (
	"context"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

func TestThroughputBounds(t *testing.T) {
	for name, tc := range map[string]struct{ low, high, min, max float64 }{
		"in order":     {low: 100, high: 30, min: 30, max: 100},
		"reversed":     {low: 30, high: 100, min: 30, max: 100},
		"only maximum": {low: 100, max: 100},
		"only minimum": {high: 30, min: 30},
		"unset":        {},
	} {
		t.Run(name, func(t *testing.T) {
			m := &model.BaseLLMModel{}
			m.SetTokensPerSecLow(tc.low)
			m.SetTokensPerSecHigh(tc.high)
			vmodel := ModelFormVModel{Model: m}
			if got := minThroughput(vmodel); got != tc.min {
				t.Errorf("min = %v, want %v", got, tc.min)
			}
			if got := maxThroughput(vmodel); got != tc.max {
				t.Errorf("max = %v, want %v", got, tc.max)
			}
		})
	}
	if got := minThroughput(ModelFormVModel{IsNew: true}); got != 0 {
		t.Errorf("min of a new model = %v, want 0", got)
	}
}

// The min throughput is the slowest, which feeds the high energy scenario
// (tokens_per_sec_high); the max throughput feeds the low one. Binding a
// label to the other field inverts the energy range (#159).
func TestModelThroughputFieldsBinding(t *testing.T) {
	for name, tc := range map[string]struct{ low, high float64 }{
		"in order": {low: 100, high: 30},
		"reversed": {low: 30, high: 100},
	} {
		t.Run(name, func(t *testing.T) {
			m := &model.BaseLLMModel{}
			m.SetTokensPerSecLow(tc.low)
			m.SetTokensPerSecHigh(tc.high)
			var b strings.Builder
			if err := modelThroughputFields(ModelFormVModel{Model: m}, false).Render(context.Background(), &b); err != nil {
				t.Fatal(err)
			}
			fields := strings.Split(b.String(), `<div class="space-y-2">`)[1:]
			if len(fields) != 2 {
				t.Fatalf("%d throughput fields, want 2", len(fields))
			}
			for i, want := range [][]string{
				{"Débit min", `for="tokens_per_sec_high"`, `name="tokens_per_sec_high"`, `value="30"`},
				{"Débit max", `for="tokens_per_sec_low"`, `name="tokens_per_sec_low"`, `value="100"`},
			} {
				for _, w := range want {
					if !strings.Contains(fields[i], w) {
						t.Errorf("throughput field %d lacks %s", i, w)
					}
				}
			}
		})
	}
}
