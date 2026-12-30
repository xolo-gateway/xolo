package org

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/i18n"
)

func TestParseCostField(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
	}{
		{"", 0},
		{"  ", 0},
		{"0", 0},
		{"2.50", 2500},
		{" 15 ", 15000},
		{"0.001", 1},
		{"0.0e-400", 0},
	} {
		got, err := parseCostField(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("parseCostField(%q) = %d, %v; want %d", tc.in, got, err, tc.want)
		}
	}
	for _, in := range []string{"abc", "2,50", "-1", "NaN", "Inf", "1e300", "0.0001", "1e-400"} {
		if _, err := parseCostField(in); err == nil {
			t.Errorf("parseCostField(%q) accepted, want refused", in)
		}
	}
}

// An unreadable price is refused with a message naming the field and quoting
// the value, instead of saving a free model.
func TestParseModelCostsFromForm_InvalidCostIsReported(t *testing.T) {
	ctx := t.Context() // French, without a language
	form := url.Values{"prompt_cost": {"2.50"}, "cached_prompt_cost": {""}, "completion_cost": {"abc"}}
	r := httptest.NewRequest("POST", "/", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	_, msg := parseModelCostsFromForm(ctx, r, "EUR")
	if !strings.Contains(msg, i18n.T(ctx, "org.model.completion_cost", "EUR")) || !strings.Contains(msg, `"abc"`) {
		t.Fatalf("message = %q, want the completion cost named and the value quoted", msg)
	}

	form.Set("completion_cost", "10")
	form.Set("cache_write_prompt_cost", "3.125")
	r = httptest.NewRequest("POST", "/", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	costs, msg := parseModelCostsFromForm(ctx, r, "EUR")
	if msg != "" || costs != (modelCosts{prompt: 2500, cacheWritePrompt: 3125, completion: 10000}) {
		t.Fatalf("costs = %+v, %q; want the prices read", costs, msg)
	}
}
