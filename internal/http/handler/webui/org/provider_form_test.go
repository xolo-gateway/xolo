package org

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

type savedProviderStore struct {
	*modelFormStore
	providers []model.Provider
}

func (s *savedProviderStore) SaveProvider(_ context.Context, p model.Provider) error {
	s.providers = append(s.providers, p)
	return nil
}

// TestUpdateProvider_TokenBudget posts the whole edit form: a refused token
// budget must reach the operator and leave the stored plan alone.
func TestUpdateProvider_TokenBudget(t *testing.T) {
	post := func(t *testing.T, planBudget, keyBudget string) (*httptest.ResponseRecorder, *savedProviderStore) {
		t.Helper()
		h, s, tenant := importFixture(t, "https://example.test/v1", "sk")
		s.provider.(*model.BaseProvider).SetExtraAPIKeys([]model.ProviderKey{{ID: "k2", Label: "member 2", APIKey: "encrypted-2"}})
		store := &savedProviderStore{modelFormStore: s}
		h.providerStore = store
		rr := httptest.NewRecorder()
		h.updateProvider(rr, importRequest(t, s, tenant, http.MethodPost, url.Values{
			"name":                            {"OpenCode Go"},
			"provider_type":                   {"openai"},
			"currency":                        {"USD"},
			"active":                          {"on"},
			"billing_mode":                    {"subscription"},
			"plan_label":                      {"as typed"},
			"plan_constraint_count":           {"1"},
			"plan_c0_kind":                    {"rolling_window"},
			"plan_c0_label":                   {"5h"},
			"plan_c0_duration":                {"5h"},
			"plan_c0_token_budget":            {planBudget},
			"provider_key_count":              {"1"},
			"provider_key_k0_id":              {"k2"},
			"provider_key_k0_label":           {"member 2"},
			"provider_key_k0_o0_label":        {"5h"},
			"provider_key_k0_o0_token_budget": {keyBudget},
		}))
		return rr, store
	}

	for name, budgets := range map[string][2]string{"plan": {"1e6", ""}, "key override": {"1000", "1e6"}} {
		t.Run("refuses an invalid "+name+" budget", func(t *testing.T) {
			rr, store := post(t, budgets[0], budgets[1])
			if rr.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422", rr.Code)
			}
			if len(store.providers) != 0 {
				t.Error("the provider was saved despite the invalid budget")
			}
			page := rr.Body.String()
			if !strings.Contains(page, "nombre entier de tokens attendu") || !strings.Contains(page, "1e6") {
				t.Error("the page does not say which value is refused and why")
			}
			if !strings.Contains(page, `value="as typed"`) {
				t.Error("the page lost the plan as typed")
			}
		})
	}

	t.Run("saves 0 as a strict cap", func(t *testing.T) {
		rr, store := post(t, "0", "")
		if rr.Code != http.StatusSeeOther || len(store.providers) != 1 {
			t.Fatalf("status = %d, %d providers saved, want a redirect and one", rr.Code, len(store.providers))
		}
		if got := store.providers[0].SubscriptionPlan().Constraints[0].TokenBudget; got == nil || *got != 0 {
			t.Errorf("token budget = %v, want 0", got)
		}
	})
}
