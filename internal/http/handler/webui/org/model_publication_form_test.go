package org

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// The model form offers the "Published on the API" switch, checked for a new
// model, and stores it on creation and update (#329).
func TestModelForm_StoresThePublication(t *testing.T) {
	rr, s := postCreateModel(t, url.Values{"proxy_name": {"gpt"}, "real_model": {"gpt-4o"}, "published": {"on"}})
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
	}
	if !s.created[0].Published() {
		t.Error("created off the API, want published")
	}
	rr, s = postCreateModel(t, url.Values{"proxy_name": {"raw"}, "real_model": {"gpt-4o"}})
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
	}
	if s.created[0].Published() {
		t.Error("the switch was off, want the model off the API")
	}

	existing := model.NewLLMModel("", "", "gpt", "gpt-4o", "", 0, 0)
	rr, s = postUpdateModel(t, existing, url.Values{"proxy_name": {"gpt"}, "real_model": {"gpt-4o"}})
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
	}
	if s.saved[0].Published() {
		t.Error("the switch was off, want the model off the API")
	}

	// A refused form renders the switch as it was posted, so that
	// resubmitting it does not change the choice.
	for _, published := range []bool{true, false} {
		fields := url.Values{"proxy_name": {"m"}, "real_model": {"m-real"}, "kind": {"rerank"}}
		if published {
			fields.Set("published", "on")
		}
		rr, _ = postCreateModel(t, fields)
		if got := publishedSwitchChecked(t, rr.Body.String()); got != published {
			t.Errorf("refused creation: switch checked = %v, want the posted %v", got, published)
		}
		existing := model.NewLLMModel("", "", "gpt", "gpt-4o", "", 0, 0)
		fields.Set("proxy_name", "gpt")
		rr, _ = postUpdateModel(t, existing, fields)
		if got := publishedSwitchChecked(t, rr.Body.String()); got != published {
			t.Errorf("refused update: switch checked = %v, want the posted %v", got, published)
		}
	}
}

// publishedSwitchChecked reports whether the publication switch of a
// rendered model form is checked.
func publishedSwitchChecked(t *testing.T, body string) bool {
	t.Helper()
	i := strings.Index(body, `name="published"`)
	if i < 0 {
		t.Fatal("the form must offer the publication switch")
	}
	start := strings.LastIndex(body[:i], "<")
	return strings.Contains(body[start:i+strings.Index(body[i:], ">")], "checked")
}
