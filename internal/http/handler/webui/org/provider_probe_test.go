package org

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/org/component"
)

// oneModel reads as a list of one model in both the OpenAI and the Gemini
// format.
const oneModel = `{"object":"list","data":[{"id":"m","object":"model"}],"models":[{"name":"models/m"}]}`

// answering serves every request with status and body, and counts them.
func answering(t *testing.T, status int, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server, &requests
}

// keyOf is the API key of a request, wherever its provider puts it.
func keyOf(r *http.Request) string {
	for _, name := range []string{"x-api-key", "x-goog-api-key"} {
		if key := r.Header.Get(name); key != "" {
			return key
		}
	}
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
}

// A list counts as a success only when an invalid key is refused.
func TestTestProviderConnection_ChecksThatTheKeyCounts(t *testing.T) {
	const geminiRefusal = `{"error":{"code":400,"message":"API key not valid.","status":"INVALID_ARGUMENT","details":[{"reason":"API_KEY_INVALID"}]}}`
	for _, providerType := range []string{"openai", "openai-responses", "anthropic", "gemini", "mistral"} {
		for _, tc := range []struct {
			name    string
			key     string
			status  int // the answer to any other key than sk-good
			body    string
			outcome component.ProviderTestOutcome
			message string
		}{
			{"accepted", "sk-good", 401, `{}`, component.ProviderTestSucceeded, "a accepté la clé API : 1 modèle listé"},
			{"accepted, refusals are 400", "sk-good", 400, geminiRefusal, component.ProviderTestSucceeded, "a accepté la clé API"},
			{"refused with a 400", "sk-bad", 400, geminiRefusal, component.ProviderTestFailed, "a refusé la clé API (HTTP 400)"},
			{"ignored", "sk-good", 200, oneModel, component.ProviderTestInconclusive, "répond de même à une clé invalide"},
			{"check rate limited", "sk-good", 429, `{}`, component.ProviderTestInconclusive, "n'a pas pu vérifier la clé API"},
			{"check answered by an unrelated 400", "sk-good", 400, `{}`, component.ProviderTestInconclusive, "n'a pas pu vérifier la clé API"},
		} {
			t.Run(providerType+"/"+tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if keyOf(r) == "sk-good" {
						_, _ = w.Write([]byte(oneModel))
						return
					}
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer server.Close()
				got := testProviderConnection(context.Background(), providerType, server.URL, tc.key, nil)
				if got.Outcome != tc.outcome || !strings.Contains(got.Message, tc.message) {
					t.Errorf("got %+v, want outcome %d and %q", got, tc.outcome, tc.message)
				}
			})
		}
	}
}

// Every type of the form contacts its provider, or says that it cannot.
func TestTestProviderConnection_ContactsEveryFormType(t *testing.T) {
	for _, providerType := range model.ProviderTypes() {
		t.Run(providerType, func(t *testing.T) {
			for _, tc := range []struct {
				status  int
				body    string
				outcome component.ProviderTestOutcome
				message string
			}{
				{http.StatusUnauthorized, `{"error":{"message":"no"}}`, component.ProviderTestFailed, "a refusé la clé API (HTTP 401)"},
				{http.StatusForbidden, `{"error":{"message":"no"}}`, component.ProviderTestFailed, "a refusé la clé API (HTTP 403)"},
				{http.StatusNotFound, `not found`, component.ProviderTestInconclusive, "HTTP 404"},
				{http.StatusServiceUnavailable, `down`, component.ProviderTestFailed, "HTTP 503"},
				{http.StatusOK, `<html>`, component.ProviderTestFailed, "pas par une liste de modèles"},
			} {
				server, requests := answering(t, tc.status, tc.body)
				got := testProviderConnection(context.Background(), providerType, server.URL, "sk-test", nil)

				if providerType == "typesafe" {
					if got.Outcome != component.ProviderTestInconclusive || requests.Load() != 0 {
						t.Errorf("typesafe cannot be tested for free: got %+v after %d requests", got, requests.Load())
					}
					continue
				}
				if requests.Load() == 0 {
					t.Errorf("%d: the provider was never contacted", tc.status)
				}
				if got.Outcome != tc.outcome || !strings.Contains(got.Message, tc.message) {
					t.Errorf("%d %s: got %+v, want outcome %d and %q", tc.status, tc.body, got, tc.outcome, tc.message)
				}
			}
		})
	}
}

func TestTestProviderConnection_Unreachable(t *testing.T) {
	server, _ := answering(t, http.StatusOK, "{}")
	server.Close()
	got := testProviderConnection(context.Background(), "openai", server.URL, "sk-test", nil)
	if got.Outcome != component.ProviderTestFailed || !strings.Contains(got.Message, "injoignable") {
		t.Errorf("got %+v", got)
	}
}

func TestTestProviderConnection_UnknownType(t *testing.T) {
	if got := testProviderConnection(context.Background(), "nope", "http://127.0.0.1:9", "k", nil); got.Outcome != component.ProviderTestFailed {
		t.Errorf("got %+v, want a failure", got)
	}
}

// OpenRouter lists its models whatever the key: only /key tells.
func TestTestProviderConnection_ChecksTheOpenRouterKey(t *testing.T) {
	for keyStatus, want := range map[int]component.ProviderTestOutcome{
		http.StatusOK:           component.ProviderTestSucceeded,
		http.StatusUnauthorized: component.ProviderTestFailed,
		http.StatusNotFound:     component.ProviderTestInconclusive,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/key" {
				if r.Header.Get("Authorization") != "Bearer sk-or" || r.Header.Get("X-Extra") != "1" {
					t.Errorf("headers = %v, want the key and the provider's headers", r.Header)
				}
				w.WriteHeader(keyStatus)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
		}))
		headers := &model.ProviderRequestHeaders{Headers: map[string]string{"X-Extra": "1"}}
		got := testProviderConnection(context.Background(), "openrouter", server.URL+"/api/v1", "sk-or", headers)
		server.Close()
		if got.Outcome != want {
			t.Errorf("key status %d: got %+v, want outcome %d", keyStatus, got, want)
		}
		// The status shown is the one of /key, not of the model list.
		if want == component.ProviderTestFailed && !strings.Contains(got.Message, "HTTP 401") {
			t.Errorf("message = %q, want the status of the key check", got.Message)
		}
	}
}

// The upstream's answer is shown escaped, and never with the key.
func TestTestProvider_RendersAnUntrustedError(t *testing.T) {
	upstream, _ := answering(t, http.StatusUnauthorized, `{"error":{"message":"<script>bad sk-secret</script>"}}`)
	h, s, tenant := importFixture(t, upstream.URL, "sk-secret")

	rr := httptest.NewRecorder()
	h.testProvider(rr, importRequest(t, s, tenant, http.MethodPost, nil))

	body := rr.Body.String()
	if rr.Code != http.StatusOK || !strings.Contains(body, "Échec de la connexion") {
		t.Fatalf("status = %d: %s", rr.Code, body)
	}
	if strings.Contains(body, "<script>") || strings.Contains(body, "sk-secret") {
		t.Errorf("unsafe upstream error: %s", body)
	}
}

// The route only answers POST: a plain link to it would fail.
func TestEditProviderPage_PostsTheConnectionTest(t *testing.T) {
	h, s, tenant := importFixture(t, "http://127.0.0.1:9", "sk")

	req := importRequest(t, s, tenant, http.MethodGet, nil)
	req = req.WithContext(httpCtx.SetPermissionResolver(req.Context(), func(context.Context, model.OrgID) (rbac.PermissionSet, error) {
		return rbac.NewPermissionSet([]string{string(rbac.PermProvidersWrite)}, nil), nil
	}))
	rr := httptest.NewRecorder()
	h.getEditProviderPage(rr, req)

	body := rr.Body.String()
	path := "/orgs/" + s.org.Slug() + "/admin/providers/" + string(s.provider.ID()) + "/test"
	if !strings.Contains(body, `hx-post="http://xolo.test`+path+`"`) {
		t.Errorf("the test button must post to %s", path)
	}
	if strings.Contains(body, `href="http://xolo.test`+path+`"`) {
		t.Error("the test button must not be a link")
	}
	if !strings.Contains(body, `id="provider-test-result"`) {
		t.Error("the page has nowhere to show the result")
	}
}
