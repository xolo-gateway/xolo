package org

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/a-h/templ"
	"github.com/bornholm/genai/llm/provider"
	"github.com/bornholm/genai/llm/provider/openrouter"
	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	xologenai "github.com/xolo-gateway/xolo/internal/adapter/genai"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/crypto"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/org/component"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// providerProbeTimeout bounds a connection test: someone is waiting for it.
const providerProbeTimeout = 10 * time.Second

// maxProbeDetail bounds the upstream error shown to the administrator, in
// runes: a wrong base URL may answer with a whole HTML page.
const maxProbeDetail = 300

// maxKeyAnswer bounds the answer of OpenRouter's /key read by the test, in
// bytes: a few hundred are expected.
const maxKeyAnswer = 64 << 10

// invalidProbeKey is a key no provider issued: one that lists its models with
// it does not check the keys there.
const invalidProbeKey = "xolo-invalid-key"

// keyCheck is what a connection test learned about the API key.
type keyCheck int

const (
	// keyUnknown is a check that could not conclude.
	keyUnknown keyCheck = iota
	keyAccepted
	keyRefused
	// keyIgnored is a provider that answers whatever the key.
	keyIgnored
)

// testProvider runs the connection test of a saved provider and renders its
// result as a fragment. The status is 200 whatever the result, as the test
// itself ran.
func (h *Handler) testProvider(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	_, p, err := h.resolveOrgAndProvider(ctx, r.PathValue("orgSlug"), r.PathValue("providerID"))
	if err != nil {
		writeResourceLookupError(ctx, w, err)
		return
	}

	var result component.ProviderTestResult
	apiKey, err := crypto.Decrypt(h.secretKey, p.APIKey())
	if err != nil {
		slog.ErrorContext(ctx, "could not decrypt provider API key",
			slog.String("provider", string(p.ID())), slogx.Error(err))
		result = component.ProviderTestResult{
			Outcome: component.ProviderTestFailed,
			Message: i18n.T(ctx, "org.provider_test.key_unreadable"),
		}
	} else {
		result = testProviderConnection(ctx, p.Type(), p.BaseURL(), apiKey, p.RequestHeaders())
	}

	templ.Handler(component.ProviderTestResultAlert(result)).ServeHTTP(w, r)
}

// testProviderConnection lists the models of the provider, a free request
// that goes through its base URL, key and headers, checks that the key counted
// for something, and words what it learned.
func testProviderConnection(ctx context.Context, providerType, baseURL, apiKey string, headers *model.ProviderRequestHeaders) component.ProviderTestResult {
	name := provider.Name(providerType)
	opts := newProviderOptions(provider.NewDiscoveryProviderOptions, name, baseURL, apiKey, "", headers)
	if opts == nil {
		if !model.IsKnownProviderType(providerType) {
			return component.ProviderTestResult{
				Outcome: component.ProviderTestFailed,
				Message: unknownProviderTypeMessage(ctx, providerType),
			}
		}
		// Such as typesafe, whose only endpoint bills a decision.
		return component.ProviderTestResult{
			Outcome: component.ProviderTestInconclusive,
			Message: i18n.T(ctx, "org.provider_test.unverifiable", providerType),
		}
	}

	ctx, cancel := context.WithTimeout(ctx, providerProbeTimeout)
	defer cancel()

	// Each SDK has its own error type: the status is read on the transport
	// they all go through.
	var status atomic.Int32
	common := xologenai.CommonOptions(opts)
	if common != nil {
		common.Transport = recordStatus(common.Transport, &status)
	}

	host := displayHost(baseURL)
	if baseURL == "" {
		// Allowed by the Provisionning API: the SDK picks its own, if any.
		host = i18n.T(ctx, "org.provider_test.default_host")
	}
	secrets := providerSecrets(apiKey, baseURL, headers)
	models, err := listProviderModels(ctx, name, opts)
	if err != nil {
		// The error may quote the key, as on the page.
		slog.WarnContext(ctx, "provider connection test failed",
			slog.String("type", providerType), slog.Int("status", int(status.Load())),
			slog.String("error", upstreamErrorMessage(ctx, err, secrets)))
		return failedProbe(ctx, host, int(status.Load()), err, secrets)
	}

	// A list proves nothing about the key by itself: some servers give it to
	// anyone.
	check, keyStatus := keyUnknown, 0
	if common != nil && apiKey != "" {
		if name == openrouter.Name {
			check, keyStatus = checkOpenRouterKey(ctx, common, secrets)
		} else {
			check, keyStatus = checkKeyIsRequired(ctx, name, opts, common, &status, secrets)
		}
	}

	result := component.ProviderTestResult{Outcome: component.ProviderTestInconclusive}
	listed := i18n.T(ctx, "org.import.listed_count", len(models))
	switch check {
	case keyAccepted:
		result.Outcome = component.ProviderTestSucceeded
		result.Message = i18n.T(ctx, "org.provider_test.success", host, listed)
	case keyRefused:
		// Only OpenRouter gets here: the other types refuse the key when
		// listing the models, see failedProbe.
		result.Outcome = component.ProviderTestFailed
		result.Message = i18n.T(ctx, "org.provider_test.key_refused", host, keyStatus)
	case keyIgnored:
		result.Message = i18n.T(ctx, "org.provider_test.key_ignored", host, listed)
	case keyUnknown:
		// A 2xx that could not settle the check would read as a success.
		if keyStatus >= http.StatusMultipleChoices {
			result.Message = i18n.T(ctx, "org.provider_test.key_unchecked_status", host, listed, keyStatus)
		} else {
			result.Message = i18n.T(ctx, "org.provider_test.key_unchecked", host, listed)
		}
	}
	return result
}

// checkKeyIsRequired lists the models again with an invalid key, after the
// provider listed them with its own: a refusal shows that the provider checks
// the keys, so that it accepted the first one. It replaces the key of common,
// the options embedded in opts, and masks secrets in what it logs. It also
// returns the status of the answer, 0 without one.
//
// Only a refusal that names the key counts: a 403 may as well come from a
// firewall or a throttle that the first request triggered.
func checkKeyIsRequired(ctx context.Context, name provider.Name, opts any, common *provider.CommonOptions, status *atomic.Int32, secrets []string) (keyCheck, int) {
	common.APIKey = invalidProbeKey
	status.Store(0)
	_, err := listProviderModels(ctx, name, opts)
	answered := int(status.Load())
	switch {
	case err == nil:
		return keyIgnored, answered
	case isKeyRefusal(answered, err):
		return keyAccepted, answered
	default:
		slog.WarnContext(ctx, "could not check that the provider requires a key",
			slog.String("type", string(name)), slog.Int("status", answered),
			slog.String("error", upstreamErrorMessage(ctx, err, secrets)))
		return keyUnknown, answered
	}
}

// failedProbe words a model list that failed. status is the last one the
// provider answered, 0 when it never did. secrets are masked in the detail.
func failedProbe(ctx context.Context, host string, status int, err error, secrets []string) component.ProviderTestResult {
	result := component.ProviderTestResult{
		Outcome: component.ProviderTestFailed,
		Detail:  truncateRunes(upstreamErrorMessage(ctx, err, secrets), maxProbeDetail),
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		result.Message = i18n.T(ctx, "org.provider_test.timeout", host, int(providerProbeTimeout.Seconds()))
	case status == 0:
		result.Message = i18n.T(ctx, "org.provider_test.unreachable", host)
	case isKeyRefusal(status, err):
		result.Message = i18n.T(ctx, "org.provider_test.key_refused", host, status)
	case status == http.StatusForbidden:
		// A missing permission, a firewall or a ban as much as the key.
		result.Message = i18n.T(ctx, "org.provider_test.access_denied", host, status)
	case status == http.StatusNotFound, status == http.StatusMethodNotAllowed, status == http.StatusNotImplemented:
		// A compatible server may not list its models and still work.
		result.Outcome = component.ProviderTestInconclusive
		result.Message = i18n.T(ctx, "org.provider_test.list_unsupported", host, status)
	case status >= 200 && status < 300:
		result.Message = i18n.T(ctx, "org.provider_test.unexpected_answer", host)
	default:
		result.Message = i18n.T(ctx, "org.provider_test.http_error", host, status)
	}
	return result
}

// isKeyRefusal reports whether the provider refused the key, from the status
// and the error of a request. Gemini refuses one with a 400, which only its
// body tells from another bad request. A 403 is not one: it also answers a
// missing permission or a network block.
func isKeyRefusal(status int, err error) bool {
	switch status {
	case http.StatusUnauthorized:
		return true
	case http.StatusBadRequest:
		return err != nil && strings.Contains(err.Error(), "API_KEY_INVALID")
	}
	return false
}

// checkOpenRouterKey asks OpenRouter about the key itself (GET /key), as it
// lists its models to anyone. It also returns the status of the answer, 0
// without one, and masks secrets in what it logs. Only its JSON answer
// accepts the key: a base URL that leads to another server may answer 200 as
// well. Its label and usage are always there, so an answer without them is
// not one.
func checkOpenRouterKey(ctx context.Context, common *provider.CommonOptions, secrets []string) (keyCheck, int) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, openRouterKeyURL(common.BaseURL), nil)
	if err != nil {
		slog.WarnContext(ctx, "could not check the OpenRouter key",
			slog.String("error", upstreamErrorMessage(ctx, err, secrets)))
		return keyUnknown, 0
	}
	req.Header.Set("Authorization", "Bearer "+common.APIKey)
	res, err := common.HTTPClient(http.DefaultClient).Do(req)
	if err != nil {
		slog.WarnContext(ctx, "could not check the OpenRouter key",
			slog.String("error", upstreamErrorMessage(ctx, err, secrets)))
		return keyUnknown, 0
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusOK:
		var answer struct {
			Data *struct {
				Label *string  `json:"label"`
				Usage *float64 `json:"usage"`
			} `json:"data"`
		}
		err = json.NewDecoder(io.LimitReader(res.Body, maxKeyAnswer)).Decode(&answer)
		if err != nil || answer.Data == nil || answer.Data.Label == nil || answer.Data.Usage == nil {
			slog.WarnContext(ctx, "OpenRouter answered the key check with something else than a key")
			return keyUnknown, res.StatusCode
		}
		return keyAccepted, res.StatusCode
	case isKeyRefusal(res.StatusCode, nil):
		return keyRefused, res.StatusCode
	default:
		return keyUnknown, res.StatusCode
	}
}

// openRouterKeyURL is the URL of the key endpoint under baseURL. An empty one
// stands for the default of genai, which lists the models there.
func openRouterKeyURL(baseURL string) string {
	if baseURL == "" {
		if defaults := provider.NewDiscoveryProviderOptions(openrouter.Name); defaults != nil {
			if common := xologenai.CommonOptions(defaults); common != nil {
				baseURL = common.BaseURL
			}
		}
	}
	return strings.TrimSuffix(baseURL, "/") + "/key"
}

// recordStatus adds to the transport wrapper next, which may be nil, the
// recording of the last response status.
func recordStatus(next func(http.RoundTripper) http.RoundTripper, status *atomic.Int32) func(http.RoundTripper) http.RoundTripper {
	return func(rt http.RoundTripper) http.RoundTripper {
		if next != nil {
			if wrapped := next(rt); wrapped != nil {
				rt = wrapped
			}
		}
		return roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			res, err := rt.RoundTrip(req)
			if err == nil {
				status.Store(int32(res.StatusCode))
			}
			return res, err
		})
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// displayHost is the scheme and host of a base URL, without the credentials
// it may hold. The web form does not check the URL: one it cannot read, such
// as user:secret@proxy.local/v1 without a scheme, is shown from its last @.
func displayHost(baseURL string) string {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		if i := strings.LastIndex(baseURL, "@"); i >= 0 {
			return baseURL[i+1:]
		}
		return baseURL
	}
	return u.Scheme + "://" + u.Host
}

func truncateRunes(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit]) + "…"
}
