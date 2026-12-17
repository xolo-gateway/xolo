package component

import (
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
