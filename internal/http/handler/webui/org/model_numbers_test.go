package org

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// invalidModelNumbers are, per field of the model form, values it must refuse
// rather than save as 0. "1e6" is one a browser lets through a number input.
var invalidModelNumbers = map[string][]string{
	"context_window":      {"abc", "-1", "1.5", "1e6", "99999999999999999999"},
	"output_window":       {"abc", "-1"},
	"prompt_cost":         {"abc", "-1", "NaN", "Inf", "1e400", "1e16", "1e-400", "-1e-400", "0x1p-2000", "0.0001"},
	"cached_prompt_cost":  {"abc", "-0.5"},
	"completion_cost":     {"abc", "9223372036854775"},
	"active_params":       {"abc", "-7", "1e10", "1e-10"},
	"tokens_per_sec_low":  {"abc", "-1", "Inf", "1e-400"},
	"tokens_per_sec_high": {"abc", "-1"},
}

func TestCreateModel_RefusesAnUnreadableNumber(t *testing.T) {
	for field, values := range invalidModelNumbers {
		for _, value := range values {
			t.Run(field+"="+value, func(t *testing.T) {
				rr, s := postCreateModel(t, url.Values{"proxy_name": {"qwen"}, "real_model": {"qwen3.8-max"}, field: {value}})
				if rr.Code != http.StatusUnprocessableEntity {
					t.Fatalf("status = %d, want 422", rr.Code)
				}
				if len(s.created) != 0 {
					t.Errorf("created %d models, want none", len(s.created))
				}
				// The message names the value; the form shows the label next to
				// the field too, so the value is what tells them apart.
				if page := html.UnescapeString(rr.Body.String()); !strings.Contains(page, "valeur invalide \""+value+"\"") {
					t.Errorf("the page does not say %q is refused", value)
				}
			})
		}
	}
}

func TestUpdateModel_RefusesAnUnreadableNumber(t *testing.T) {
	existing := model.NewLLMModel("", "", "qwen", "qwen3.8-max", "", 0, 0)
	for field, values := range invalidModelNumbers {
		for _, value := range values {
			t.Run(field+"="+value, func(t *testing.T) {
				rr, s := postUpdateModel(t, existing, url.Values{"proxy_name": {"qwen"}, "real_model": {"qwen3.8-max"}, field: {value}})
				if rr.Code != http.StatusUnprocessableEntity {
					t.Fatalf("status = %d, want 422", rr.Code)
				}
				if len(s.saved) != 0 {
					t.Errorf("saved %d models, want none", len(s.saved))
				}
			})
		}
	}
}

func TestCreateModel_ReadsTheNumbers(t *testing.T) {
	rr, s := postCreateModel(t, url.Values{
		"proxy_name":          {"qwen"},
		"real_model":          {"qwen3.8-max"},
		"context_window":      {" 128000 "},
		"output_window":       {""},
		"prompt_cost":         {"2.50"},
		"cached_prompt_cost":  {"0.0e-400"},
		"completion_cost":     {"1e1"},
		"active_params":       {"7"},
		"tokens_per_sec_low":  {"30.5"},
		"tokens_per_sec_high": {""},
	})
	if rr.Code != http.StatusSeeOther || len(s.created) != 1 {
		t.Fatalf("status = %d, %d models, want a redirect and one: %s", rr.Code, len(s.created), rr.Body.String())
	}
	m := s.created[0]
	got := []any{m.ContextWindow(), m.OutputWindow(), m.PromptCostPer1KTokens(), m.CachedPromptCostPer1KTokens(),
		m.CompletionCostPer1KTokens(), m.ActiveParams(), m.TokensPerSecLow(), m.TokensPerSecHigh()}
	// A cached prompt cost of 0 is read as the prompt cost (see the model).
	want := []any{int64(128_000), int64(0), int64(2_500), int64(2_500), int64(10_000), int64(7_000_000_000), 30.5, 0.0}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("stored %v, want %v (empty is 0, unknown)", got, want)
			break
		}
	}
}

// Each refusal says what the field expects, and a value too small to be
// stored is told apart from an unreadable one.
func TestModelNumbers_SayWhyAValueIsRefused(t *testing.T) {
	for _, tc := range []struct {
		field, value, want string
	}{
		{"context_window", "99999999999999999999", "nombre entier positif ou nul attendu"},
		{"context_window", "-1", "nombre entier positif ou nul attendu"},
		{"context_window", "1.5", "nombre entier positif ou nul attendu"},
		{"active_params", "abc", "nombre positif ou nul attendu"},
		{"tokens_per_sec_high", "-1", "nombre positif ou nul attendu"},
		{"prompt_cost", "1e400", "prix positif ou nul attendu"},
		{"prompt_cost", "-1", "prix positif ou nul attendu"},
		// Below the storage unit or too close to zero, it would be saved as 0.
		{"prompt_cost", "0.0001", "inférieure à la plus petite valeur enregistrable"},
		{"prompt_cost", "1e-400", "inférieure à la plus petite valeur enregistrable"},
		{"active_params", "1e-10", "inférieure à la plus petite valeur enregistrable"},
		{"tokens_per_sec_low", "1e-400", "inférieure à la plus petite valeur enregistrable"},
	} {
		t.Run(tc.field+"="+tc.value, func(t *testing.T) {
			rr, _ := postCreateModel(t, url.Values{"proxy_name": {"qwen"}, "real_model": {"qwen3.8-max"}, tc.field: {tc.value}})
			if page := html.UnescapeString(rr.Body.String()); !strings.Contains(page, tc.want) {
				t.Errorf("the page does not say %q", tc.want)
			}
		})
	}
}
