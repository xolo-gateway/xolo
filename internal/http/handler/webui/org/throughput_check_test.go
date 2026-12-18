package org

import (
	"context"
	stdhtml "html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

// memoryThroughputChecks is a port.ThroughputCheckStore in memory.
type memoryThroughputChecks struct {
	ids     []model.LLMModelID
	listed  int
	cleared []model.LLMModelID
}

func (s *memoryThroughputChecks) ListThroughputChecks(context.Context, model.OrgID) ([]model.LLMModelID, error) {
	s.listed++
	return s.ids, nil
}

func (s *memoryThroughputChecks) ClearThroughputCheck(_ context.Context, id model.LLMModelID) error {
	s.cleared = append(s.cleared, id)
	return nil
}

const throughputCheckNotice = "affiché maintenant en Débit max (tok/s) : 60"

// throughputCheckFixture is a handler with one model saved with a lone
// throughput of 60, stored in tokens_per_sec_low: it shows as the max
// throughput, and is on the list to check.
func throughputCheckFixture(t *testing.T, perms rbac.PermissionSet) (*Handler, *memoryThroughputChecks, func() *http.Request) {
	t.Helper()
	h, s, tenant := importFixture(t, "https://api.example.com/v1", "sk")
	m := model.NewLLMModel(s.provider.ID(), s.org.ID(), "large", "large-latest", "", 0, 0)
	m.SetTokensPerSecLow(60)
	s.created = append(s.created, m)
	checks := &memoryThroughputChecks{ids: []model.LLMModelID{m.ID()}}
	h.SetThroughputChecks(checks)
	return h, checks, func() *http.Request {
		req := importRequest(t, s, tenant, http.MethodGet, nil)
		req.SetPathValue("modelID", string(m.ID()))
		return req.WithContext(httpCtx.SetPermissionResolver(req.Context(), func(context.Context, model.OrgID) (rbac.PermissionSet, error) {
			return perms, nil
		}))
	}
}

func TestModelForm_AsksToCheckALoneThroughput(t *testing.T) {
	h, _, request := throughputCheckFixture(t, rbac.OwnerPermissionSet())
	rr := httptest.NewRecorder()
	h.getEditModelPage(rr, request())
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
	}
	if page := stdhtml.UnescapeString(rr.Body.String()); !strings.Contains(page, throughputCheckNotice) {
		t.Error("the form should ask to check the throughput, under the label it shows under")
	}

	rr = httptest.NewRecorder()
	h.getModelsPage(rr, request())
	if page := stdhtml.UnescapeString(rr.Body.String()); strings.Count(page, "Débit à vérifier") != 1 {
		t.Error("the model list should mark the model to check")
	}
}

func TestModelForm_DoesNotAskAReaderToCheckAThroughput(t *testing.T) {
	h, checks, request := throughputCheckFixture(t, rbac.NewPermissionSet([]string{string(rbac.PermProvidersRead)}, nil))
	rr := httptest.NewRecorder()
	h.getEditModelPage(rr, request())
	if page := stdhtml.UnescapeString(rr.Body.String()); strings.Contains(page, throughputCheckNotice) {
		t.Error("a reader cannot save the model: nothing to ask")
	}
	rr = httptest.NewRecorder()
	h.getModelsPage(rr, request())
	if page := stdhtml.UnescapeString(rr.Body.String()); strings.Contains(page, "Débit à vérifier") {
		t.Error("a reader sees no mark")
	}
	if checks.listed != 0 {
		t.Errorf("listed the checks %d times for a reader, want none", checks.listed)
	}
}

func TestModelForm_AsksNothingWithoutAThroughputCheck(t *testing.T) {
	h, _, request := throughputCheckFixture(t, rbac.OwnerPermissionSet())
	h.SetThroughputChecks(&memoryThroughputChecks{})
	rr := httptest.NewRecorder()
	h.getEditModelPage(rr, request())
	if page := stdhtml.UnescapeString(rr.Body.String()); strings.Contains(page, throughputCheckNotice) {
		t.Error("a model off the list asks nothing")
	}
}

// Saving the form confirms the throughputs the operator saw; a form refused
// confirms nothing.
func TestUpdateModel_ClearsTheThroughputCheck(t *testing.T) {
	checks := &memoryThroughputChecks{}
	existing := model.NewLLMModel("", "", "qwen", "qwen3.8-max", "", 0, 0)
	rr, s := postUpdateModel(t, existing, url.Values{"proxy_name": {"qwen"}, "real_model": {"qwen3.8-max"}, "tokens_per_sec_low": {"60"}},
		func(h *Handler) { h.SetThroughputChecks(checks) })
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want a redirect: %s", rr.Code, rr.Body.String())
	}
	if len(checks.cleared) != 1 || checks.cleared[0] != s.created[0].ID() {
		t.Errorf("cleared %v, want the saved model", checks.cleared)
	}

	checks = &memoryThroughputChecks{}
	rr, _ = postUpdateModel(t, existing, url.Values{"proxy_name": {"qwen"}, "real_model": {"qwen3.8-max"}, "api_base_url": {"ftp://example.com"}},
		func(h *Handler) { h.SetThroughputChecks(checks) })
	if rr.Code != http.StatusUnprocessableEntity || len(checks.cleared) != 0 {
		t.Errorf("status = %d, cleared %v: a refused form confirms nothing", rr.Code, checks.cleared)
	}
}
