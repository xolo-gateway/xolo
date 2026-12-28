package org

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// withOtherModel adds a model named "taken" to the organization.
func withOtherModel(enabled bool) func(*Handler) {
	return func(h *Handler) {
		s := h.providerStore.(*modelFormStore)
		other := model.NewLLMModel(s.provider.ID(), s.org.ID(), "taken", "gpt-4o", "", 0, 0)
		other.SetEnabled(enabled)
		s.created = append(s.created, other)
	}
}

// A disabled model keeps its name: the form refuses it as it refuses the name
// of an enabled one, and says that it is disabled, instead of failing on the unique index (#431).
func TestModelForm_RefusesTheNameOfAnotherModel(t *testing.T) {
	for message, enabled := range map[string]bool{
		"Un modèle avec le nom proxy « taken » existe déjà":           true,
		"Un modèle désactivé avec le nom proxy « taken » existe déjà": false,
	} {
		t.Run(message, func(t *testing.T) {
			fields := url.Values{"proxy_name": {"taken"}, "real_model": {"gpt-4o"}}

			rr, s := postCreateModel(t, fields, withOtherModel(enabled))
			if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), message) {
				t.Errorf("creation: status = %d, the name must be refused", rr.Code)
			}
			if len(s.created) != 1 {
				t.Errorf("creation: %d models stored, want only the other one", len(s.created))
			}

			existing := model.NewLLMModel("", "", "gpt", "gpt-4o", "", 0, 0)
			rr, s = postUpdateModel(t, existing, fields, withOtherModel(enabled))
			if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), message) {
				t.Errorf("rename: status = %d, the name must be refused", rr.Code)
			}
			if len(s.saved) != 0 {
				t.Errorf("rename: saved %d models, want none", len(s.saved))
			}
		})
	}
}

// When the names cannot be read, nothing is written.
func TestModelForm_FailsWhenTheNamesCannotBeRead(t *testing.T) {
	failing := func(h *Handler) {
		h.providerStore = &listFailingStore{modelFormStore: h.providerStore.(*modelFormStore)}
	}
	fields := url.Values{"proxy_name": {"free"}, "real_model": {"gpt-4o"}}

	rr, s := postCreateModel(t, fields, failing)
	if rr.Code != http.StatusInternalServerError || len(s.created) != 0 {
		t.Errorf("creation: status = %d, %d models stored", rr.Code, len(s.created))
	}

	existing := model.NewLLMModel("", "", "gpt", "gpt-4o", "", 0, 0)
	rr, s = postUpdateModel(t, existing, fields, failing)
	if rr.Code != http.StatusInternalServerError || len(s.saved) != 0 {
		t.Errorf("rename: status = %d, %d models saved", rr.Code, len(s.saved))
	}

	// An update that keeps the name does not need them.
	rr, s = postUpdateModel(t, existing, url.Values{"proxy_name": {"gpt"}, "real_model": {"gpt-4o"}}, failing)
	if rr.Code != http.StatusSeeOther || len(s.saved) != 1 {
		t.Errorf("same name: status = %d, %d models saved", rr.Code, len(s.saved))
	}
}
