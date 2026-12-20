package org

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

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
			{"check rate limited", "sk-good", 429, `{}`, component.ProviderTestInconclusive, "n'a pas pu vérifier la clé API (HTTP 429)"},
			{"check answered by an unrelated 400", "sk-good", 400, `{}`, component.ProviderTestInconclusive, "n'a pas pu vérifier la clé API (HTTP 400)"},
			// A firewall or a throttle may answer it: it says nothing of the key.
			{"check answered by a 403", "sk-good", 403, `{}`, component.ProviderTestInconclusive, "n'a pas pu vérifier la clé API (HTTP 403)"},
			// A page answered with a 200: its status would read as a success.
			{"check answered by a page", "sk-good", 200, `<html>`, component.ProviderTestInconclusive, "n'a pas pu vérifier la clé API."},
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
				{http.StatusForbidden, `{"error":{"message":"no"}}`, component.ProviderTestFailed, "a refusé l'accès (HTTP 403)"},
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

// A provider that does not answer in time is not taken for an unreachable
// one, whatever the SDK wraps the deadline in.
func TestTestProviderConnection_TimesOut(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(release)

	for _, providerType := range model.ProviderTypes() {
		if providerType == "typesafe" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		got := testProviderConnection(ctx, providerType, server.URL+"/v1", "sk-test", nil)
		cancel()
		if got.Outcome != component.ProviderTestFailed || !strings.Contains(got.Message, "n'a pas répondu en 10 secondes") {
			t.Errorf("%s: got %+v, want the timeout", providerType, got)
		}
	}
}

// A long upstream error is cut after the key was masked: no part of it is
// left at the cut.
func TestTestProviderConnection_TruncatesAMaskedError(t *testing.T) {
	const key = "sk-secret-0123456789"
	server, _ := answering(t, http.StatusUnauthorized, `{"error":{"message":"`+strings.Repeat(key+" ", 100)+`"}}`)
	got := testProviderConnection(context.Background(), "openai", server.URL, key, nil)

	if n := utf8.RuneCountInString(got.Detail); n == 0 || n > maxProbeDetail+1 {
		t.Errorf("detail of %d runes, want at most %d: %q", n, maxProbeDetail+1, got.Detail)
	}
	// Truncating before masking would leave the start of a key at the cut.
	cut := strings.TrimSuffix(got.Detail, "…")
	for i := 2; i <= len(key); i++ {
		if strings.Contains(got.Detail, key) || strings.HasSuffix(cut, key[:i]) {
			t.Fatalf("the detail shows part of the key: %q", got.Detail)
		}
	}
}

// The key an upstream quotes in its error is masked in the logs too, on the
// first list as on the key check.
func TestTestProviderConnection_LogsNoKey(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	// Quotes the key it was sent, and refuses it unless it is sk-good.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if keyOf(r) == "sk-good" && r.Header.Get("X-Pass") == "" {
			_, _ = w.Write([]byte(oneModel))
			return
		}
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"key sk-good, invalid ` + keyOf(r) + `"}}`))
	}))
	defer server.Close()

	testProviderConnection(context.Background(), "openai", server.URL, "sk-good", nil)
	testProviderConnection(context.Background(), "openai", server.URL, "sk-good",
		&model.ProviderRequestHeaders{Headers: map[string]string{"X-Pass": "1"}})

	if !strings.Contains(logs.String(), "provider connection test failed") ||
		!strings.Contains(logs.String(), "could not check that the provider requires a key") {
		t.Fatalf("both failures should be logged: %s", logs.String())
	}
	if strings.Contains(logs.String(), "sk-good") {
		t.Errorf("the key is in the logs: %s", logs.String())
	}
}

// A credential carried by a configured header is masked like the key, on the
// page and in the logs; a plain header value is left as is.
func TestTestProviderConnection_MasksTheCredentialHeaders(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"bad ` + r.Header.Get("Api-Key") + ` from ` + r.Header.Get("X-Team") + `"}`))
	}))
	defer server.Close()
	headers := &model.ProviderRequestHeaders{Headers: map[string]string{"Api-Key": "gw-secret", "X-Team": "blue"}}
	got := testProviderConnection(context.Background(), "openai", server.URL, "sk-test", headers)

	if strings.Contains(got.Detail, "gw-secret") || strings.Contains(logs.String(), "gw-secret") {
		t.Errorf("the header's credential is shown: detail %q, logs %s", got.Detail, logs.String())
	}
	if !strings.Contains(got.Detail, "from blue") {
		t.Errorf("a plain header value should stay: %q", got.Detail)
	}
}

// The credentials of a base URL, which some SDKs quote with the request URL,
// are masked on the page and in the logs, whatever the type.
func TestTestProviderConnection_MasksTheBaseURLCredentials(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	server, _ := answering(t, http.StatusUnauthorized, `{"error":{"message":"no"}}`)
	for _, providerType := range model.ProviderTypes() {
		for _, userinfo := range []string{"user:pa55word@", "us%40er:pa%2Fss@", "tok3n-only@"} {
			logs.Reset()
			baseURL := strings.Replace(server.URL, "http://", "http://"+userinfo, 1) + "/v1"
			got := testProviderConnection(context.Background(), providerType, baseURL, "sk-test", nil)
			shown := got.Message + got.Detail + logs.String()
			for _, secret := range []string{"pa55word", "pa%2Fss", "pa/ss", "tok3n-only"} {
				if strings.Contains(shown, secret) {
					t.Errorf("%s with %s: %q is shown: %s", providerType, userinfo, secret, shown)
				}
			}
		}
		// The web form lets through a base URL without a scheme, which Go
		// does not parse as user info: the request fails quoting it whole.
		for _, baseURL := range []string{"user:pa55word@proxy.local/v1", "tok3n-only@proxy.local/v1"} {
			logs.Reset()
			got := testProviderConnection(context.Background(), providerType, baseURL, "sk-test", nil)
			shown := got.Message + got.Detail + logs.String()
			for _, secret := range []string{"pa55word", "tok3n-only"} {
				if strings.Contains(shown, secret) {
					t.Errorf("%s with %s: %q is shown: %s", providerType, baseURL, secret, shown)
				}
			}
		}
	}
}

// The credentials of a base URL are found whether Go parses them as user info
// or not, and a URL that merely holds an "@" past its host has none.
func TestBaseURLCredentials(t *testing.T) {
	for baseURL, want := range map[string][]string{
		"https://user:secret@proxy.local/v1": {"user:secret", "secret"},
		"https://tok3n@proxy.local/v1":       {"tok3n", "tok3n"},
		"user:secret@proxy.local/v1":         {"user:secret", "secret"},
		"tok3n@proxy.local/v1":               {"tok3n"},
		"http://us er:secret@proxy.local/v1": {"us er:secret", "secret"},
		"https://proxy.local/v1/@foo":        nil,
		"https://proxy.local/v1":             nil,
		"proxy.local/v1":                     nil,
		"@proxy.local/v1":                    nil,
		"":                                   nil,
	} {
		if got := baseURLCredentials(baseURL); !slices.Equal(got, want) {
			t.Errorf("baseURLCredentials(%q) = %q, want %q", baseURL, got, want)
		}
	}
}

// An OpenRouter provider without a base URL lists the models at genai's
// default: its key is checked there too.
func TestOpenRouterKeyURL(t *testing.T) {
	for baseURL, want := range map[string]string{
		"":                             "https://openrouter.ai/api/v1/key",
		"http://proxy.local/api/v1/":   "http://proxy.local/api/v1/key",
		"https://openrouter.ai/api/v1": "https://openrouter.ai/api/v1/key",
	} {
		if got := openRouterKeyURL(baseURL); got != want {
			t.Errorf("openRouterKeyURL(%q) = %q, want %q", baseURL, got, want)
		}
	}
}

// A provider without a base URL, which the Provisionning API allows, is not
// named by an empty host.
func TestTestProviderConnection_NamesAnEmptyBaseURL(t *testing.T) {
	// openai-go has no default: the request fails without leaving the host.
	got := testProviderConnection(context.Background(), "openai", "", "sk-test", nil)
	if !strings.HasPrefix(got.Message, "L'adresse par défaut du fournisseur ") {
		t.Errorf("message = %q, want it to name the default address", got.Message)
	}
}

// A secret that holds another is masked whole.
func TestUpstreamErrorMessage_MasksTheLongestSecretFirst(t *testing.T) {
	got := upstreamErrorMessage(context.Background(), errors.New("echo sk-abc-123"), []string{"sk-abc", "sk-abc-123", ""})
	if strings.Contains(got, "123") || strings.Contains(got, "sk-") {
		t.Errorf("got %q", got)
	}
}

// The host shown never carries the credentials of the base URL, even one the
// form let through without a scheme.
func TestDisplayHost_DropsTheCredentials(t *testing.T) {
	for baseURL, want := range map[string]string{
		"https://user:secret@proxy.local/v1": "https://proxy.local",
		"user:secret@proxy.local/v1":         "proxy.local/v1",
		"http://[::1]:namedport/v1":          "http://[::1]:namedport/v1",
		"proxy.local/v1":                     "proxy.local/v1",
	} {
		if got := displayHost(baseURL); got != want {
			t.Errorf("displayHost(%q) = %q, want %q", baseURL, got, want)
		}
	}
}

func TestTestProviderConnection_UnknownType(t *testing.T) {
	if got := testProviderConnection(context.Background(), "nope", "http://127.0.0.1:9", "k", nil); got.Outcome != component.ProviderTestFailed {
		t.Errorf("got %+v, want a failure", got)
	}
}

// OpenRouter lists its models whatever the key: only /key tells.
func TestTestProviderConnection_ChecksTheOpenRouterKey(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   component.ProviderTestOutcome
	}{
		{http.StatusOK, `{"data":{"label":"sk-or-v1-abc","limit":null,"usage":0}}`, component.ProviderTestSucceeded},
		// A JSON answer, but not OpenRouter's description of a key.
		{http.StatusOK, `{"data":{}}`, component.ProviderTestInconclusive},
		{http.StatusOK, `{"data":{"foo":1}}`, component.ProviderTestInconclusive},
		{http.StatusOK, `{"data":{"label":"x","usage":"none"}}`, component.ProviderTestInconclusive},
		{http.StatusOK, `{"data":[{"id":"m"}]}`, component.ProviderTestInconclusive},
		// Another server behind the base URL, such as a login page.
		{http.StatusOK, `<html>Sign in</html>`, component.ProviderTestInconclusive},
		{http.StatusOK, `{"error":"no"}`, component.ProviderTestInconclusive},
		{http.StatusUnauthorized, `{}`, component.ProviderTestFailed},
		{http.StatusForbidden, `{}`, component.ProviderTestInconclusive},
		{http.StatusNotFound, `{}`, component.ProviderTestInconclusive},
	} {
		keyStatus, want := tc.status, tc.want
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/key" {
				if r.Header.Get("Authorization") != "Bearer sk-or" || r.Header.Get("X-Extra") != "1" {
					t.Errorf("headers = %v, want the key and the provider's headers", r.Header)
				}
				w.WriteHeader(keyStatus)
				_, _ = w.Write([]byte(tc.body))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
		}))
		headers := &model.ProviderRequestHeaders{Headers: map[string]string{"X-Extra": "1"}}
		got := testProviderConnection(context.Background(), "openrouter", server.URL+"/api/v1", "sk-or", headers)
		server.Close()
		if got.Outcome != want {
			t.Errorf("key status %d %s: got %+v, want outcome %d", keyStatus, tc.body, got, want)
		}
		// The status shown is the one of /key, not of the model list, and
		// only when it tells something: a 200 that is not a key would read
		// as a success.
		switch {
		case keyStatus == http.StatusOK && want != component.ProviderTestSucceeded:
			if strings.Contains(got.Message, "HTTP") {
				t.Errorf("message = %q, want no status", got.Message)
			}
		case keyStatus != http.StatusOK && !strings.Contains(got.Message, fmt.Sprintf("(HTTP %d)", keyStatus)):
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
	// The boost defaults of <body> would select parts of the page in the
	// fragment.
	button := regexp.MustCompile(`<button[^>]*hx-post="[^"]*/test"[^>]*>`).FindString(body)
	if !strings.Contains(button, `hx-select="unset"`) || !strings.Contains(button, `hx-select-oob="unset"`) {
		t.Errorf("the test button must unset the selections of <body>: %s", button)
	}
	if !strings.Contains(body, `id="provider-test-result"`) {
		t.Error("the page has nowhere to show the result")
	}
}
