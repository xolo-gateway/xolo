package org

import (
	"html"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// invalidModelNumbers are, per field of the model form, values it must refuse
// rather than save as 0. "1e6" is one a browser lets through a number input.
var invalidModelNumbers = map[string][]string{
	"context_window":          {"abc", "-1", "1.5", "1e6", "99999999999999999999"},
	"output_window":           {"abc", "-1"},
	"prompt_cost":             {"abc", "-1", "NaN", "Inf", "1e400", "1e16", "1e-400", "-1e-400", "0x1p-2000", "0.0001"},
	"cached_prompt_cost":      {"abc", "-0.5"},
	"cache_write_prompt_cost": {"abc", "-0.5"},
	"completion_cost":         {"abc", "9223372036854775"},
	"active_params":           {"abc", "-7", "1e10", "1e-10"},
	"tokens_per_sec_low":      {"abc", "-1", "Inf", "1e-400"},
	"tokens_per_sec_high":     {"abc", "-1"},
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

// The message names the field as the form labels it: tokens_per_sec_high is
// the minimum throughput, tokens_per_sec_low the maximum.
func TestModelNumbers_NameTheFieldAsLabelled(t *testing.T) {
	for field, label := range map[string]string{
		"context_window":      "Fenêtre de contexte",
		"tokens_per_sec_high": "Débit min (tok/s)",
		"tokens_per_sec_low":  "Débit max (tok/s)",
	} {
		t.Run(field, func(t *testing.T) {
			rr, _ := postCreateModel(t, url.Values{"proxy_name": {"qwen"}, "real_model": {"qwen3.8-max"}, field: {"abc"}})
			want := label + ` : valeur invalide "abc"`
			if page := html.UnescapeString(rr.Body.String()); !strings.Contains(page, want) {
				t.Errorf("the page does not say %q", want)
			}
		})
	}
}

// The model's own token limit refuses what it cannot read, an overflow
// included, rather than saving the largest int.
func TestUpdateModel_RefusesAnUnreadableTokenLimit(t *testing.T) {
	existing := model.NewLLMModel("", "", "qwen", "qwen3.8-max", "", 0, 0)
	for _, value := range []string{"", "abc", "0", "-1", "1.5", "99999999999999999999"} {
		t.Run(value, func(t *testing.T) {
			rr, s := postUpdateModel(t, existing, url.Values{
				"proxy_name": {"qwen"}, "real_model": {"qwen3.8-max"},
				"token_limit_enabled": {"on"}, "token_limit_interval_value": {"60"}, "token_limit_interval_unit": {"s"},
				"token_limit_max_tokens": {value},
			})
			if rr.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422", rr.Code)
			}
			if len(s.saved) != 0 {
				t.Errorf("saved %d models, want none", len(s.saved))
			}
		})
	}

	// 307445736 minutes would wrap into a window of about 86 seconds.
	t.Run("interval overflow", func(t *testing.T) {
		rr, s := postUpdateModel(t, existing, url.Values{
			"proxy_name": {"qwen"}, "real_model": {"qwen3.8-max"},
			"token_limit_enabled": {"on"}, "token_limit_interval_value": {"307445736"}, "token_limit_interval_unit": {"min"},
			"token_limit_max_tokens": {"1000"},
		})
		if rr.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422", rr.Code)
		}
		if len(s.saved) != 0 {
			t.Errorf("saved %d models, want none", len(s.saved))
		}
	})

	rr, s := postUpdateModel(t, existing, url.Values{
		"proxy_name": {"qwen"}, "real_model": {"qwen3.8-max"},
		"token_limit_enabled": {"on"}, "token_limit_interval_value": {"60"}, "token_limit_interval_unit": {"s"},
		"token_limit_max_tokens": {" 1000 "},
	})
	if rr.Code != http.StatusSeeOther || len(s.saved) != 1 {
		t.Fatalf("status = %d, %d saved, want a redirect and one", rr.Code, len(s.saved))
	}
	if c := s.saved[0].TokenLimitConfig(); c == nil || c.MaxTokens != 1000 {
		t.Errorf("token limit = %+v, want 1000 tokens", c)
	}
}

// A refused form comes back as posted: fixing the refused value must not mean
// typing the others again, on a creation as on an edit.
func TestModelForm_RefusedComesBackAsPosted(t *testing.T) {
	posted := url.Values{
		"proxy_name":          {"qwen-typed"},
		"real_model":          {"qwen3.8-typed"},
		"description":         {"typed description"},
		"context_window":      {"64000"},
		"output_window":       {"abc"},
		"prompt_cost":         {"1.25"},
		"completion_cost":     {"7.5"},
		"active_params":       {"13"},
		"tokens_per_sec_high": {"21"},
		"tokens_per_sec_low":  {"84"},
		"cap_vision":          {"on"},
		"api_base_url":        {"https://typed.example/v1"},
		"extra_body_count":    {"1"},
		"extra_body_k0_key":   {"top_k"},
		"extra_body_k0_value": {"40"},
	}
	want := []string{
		`value="qwen-typed"`, `value="qwen3.8-typed"`, "typed description", `value="64000"`, `value="abc"`,
		`value="1.25"`, `value="7.5"`, `value="13"`, `value="21"`, `value="84"`,
		`value="https://typed.example/v1"`, `value="top_k"`, `value="40"`,
	}
	check := func(t *testing.T, code int, body string) {
		t.Helper()
		if code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422", code)
		}
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("the page lost %s", w)
			}
		}
		if !regexp.MustCompile(`id="cap_vision"[^>]*checked`).MatchString(body) {
			t.Error("the page lost the vision capability")
		}
		if regexp.MustCompile(`id="cap_tools"[^>]*checked`).MatchString(body) {
			t.Error("the page checks the tools capability, which was not posted")
		}
	}

	t.Run("creation", func(t *testing.T) {
		rr, _ := postCreateModel(t, posted)
		check(t, rr.Code, rr.Body.String())
	})

	t.Run("edit", func(t *testing.T) {
		existing := model.NewLLMModel("", "", "qwen", "qwen3.8-max", "stored description", 2_500, 10_000)
		existing.SetContextWindow(128_000)
		existing.SetCapabilities(model.ModelCapabilities{Tools: true})
		edit := maps.Clone(posted)
		edit["token_limit_enabled"] = []string{"on"}
		edit["token_limit_max_tokens"] = []string{"5000"}
		edit["token_limit_interval_value"] = []string{"2"}
		edit["token_limit_interval_unit"] = []string{"min"}
		rr, _ := postUpdateModel(t, existing, edit)
		body := rr.Body.String()
		check(t, rr.Code, body)
		for _, w := range []string{`value="5000"`, `value="2"`} {
			if !strings.Contains(body, w) {
				t.Errorf("the page lost the token limit %s", w)
			}
		}
		for _, stored := range []string{`value="qwen3.8-max"`, "stored description", `value="128000"`} {
			if strings.Contains(body, stored) {
				t.Errorf("the page shows the stored %s instead of what was posted", stored)
			}
		}
	})
}
