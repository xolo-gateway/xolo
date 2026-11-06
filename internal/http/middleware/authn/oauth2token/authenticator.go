package oauth2token

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authn"
	"golang.org/x/sync/singleflight"
)

var errInvalidToken = errors.New("invalid token")

// errClientRejected is an introspection endpoint answering 401 or 403: it
// refused Xolo as a client (RFC 7662 §2.1), which says nothing of the token.
var errClientRejected = errors.New("introspection refused the client")

// DefaultTimeout bounds the validation of a token by the providers. It is
// short enough that a client giving up after 10 seconds receives the 503 of
// an unreachable provider rather than its own timeout (issue #342).
const DefaultTimeout = 5 * time.Second

// Options configures a Handler.
type Options struct {
	// CacheTTL bounds how long a validation result, a refusal included, is
	// cached.
	CacheTTL time.Duration
	// CacheSize is the maximum number of cached results.
	CacheSize int
	// Timeout bounds the whole validation of a token: the calls to every
	// provider, UserInfo enrichment included. A provider that hangs would
	// otherwise hold every request carrying an opaque token.
	Timeout time.Duration
	// HTTPClient is used for introspection and userinfo requests (defaults to
	// http.DefaultClient: Timeout bounds the calls).
	HTTPClient *http.Client
}

type OptionFunc func(*Options)

func WithCacheTTL(d time.Duration) OptionFunc {
	return func(o *Options) { o.CacheTTL = d }
}

func WithCacheSize(n int) OptionFunc {
	return func(o *Options) { o.CacheSize = n }
}

// WithTimeout bounds the validation of a token by the providers.
func WithTimeout(d time.Duration) OptionFunc {
	return func(o *Options) { o.Timeout = d }
}

func WithHTTPClient(c *http.Client) OptionFunc {
	return func(o *Options) { o.HTTPClient = c }
}

// cachedIdentity is a previously-resolved identity, kept until ExpiresAt.
type cachedIdentity struct {
	user      *authn.User
	expiresAt time.Time
}

// Handler authenticates API requests by validating the bearer access token
// against an OAuth2 provider's RFC 7662 introspection endpoint.
type Handler struct {
	providers []Provider
	options   Options
	client    *http.Client
	cache     *expirable.LRU[string, cachedIdentity]
	// refusals holds the tokens every provider refused. It is apart from
	// cache so that bogus tokens, which anyone can send, only ever evict
	// other refusals, never a cached identity.
	refusals *expirable.LRU[string, struct{}]
	// inflight shares one validation between the concurrent requests that
	// carry the same uncached token.
	inflight singleflight.Group
}

// introspectionResponse is the subset of RFC 7662 fields we consume.
type introspectionResponse struct {
	Active            bool            `json:"active"`
	Subject           string          `json:"sub"`
	Username          string          `json:"username"`
	PreferredUsername string          `json:"preferred_username"`
	Name              string          `json:"name"`
	Email             string          `json:"email"`
	EmailVerified     authn.BoolClaim `json:"email_verified"`
	Issuer            string          `json:"iss"`
	Scope             string          `json:"scope"`
	Audience          json.RawMessage `json:"aud"`
	Expiry            int64           `json:"exp"`
}

func NewHandler(providers []Provider, funcs ...OptionFunc) *Handler {
	opts := Options{
		CacheTTL:   60 * time.Second,
		CacheSize:  1024,
		Timeout:    DefaultTimeout,
		HTTPClient: http.DefaultClient,
	}
	for _, f := range funcs {
		f(&opts)
	}
	if opts.CacheSize <= 0 {
		opts.CacheSize = 1024
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = http.DefaultClient
	}

	return &Handler{
		providers: providers,
		options:   opts,
		client:    opts.HTTPClient,
		// The expirable LRU evicts on its own TTL; we also store a per-entry
		// expiry so short-lived tokens are dropped before the LRU TTL elapses.
		cache:    expirable.NewLRU[string, cachedIdentity](opts.CacheSize, nil, opts.CacheTTL),
		refusals: expirable.NewLRU[string, struct{}](opts.CacheSize, nil, opts.CacheTTL),
	}
}

// cached returns the cached answer for a token: its identity, or nil for a
// refusal. ok is false when the token must be validated.
func (h *Handler) cached(key string) (user *authn.User, ok bool) {
	if entry, found := h.cache.Get(key); found {
		if time.Now().Before(entry.expiresAt) {
			return entry.user, true
		}
		h.cache.Remove(key)
	}
	if _, refused := h.refusals.Get(key); refused {
		return nil, true
	}
	return nil, false
}

func (h *Handler) Authenticate(w http.ResponseWriter, r *http.Request) (*authn.User, error) {
	token := bearerToken(r)
	if token == "" {
		return nil, nil
	}

	key := cacheKey(token)
	if user, ok := h.cached(key); ok {
		return user, nil
	}

	// The validation outlives the request that started it: the others
	// waiting on it must not fail because that one was cancelled.
	ctx := context.WithoutCancel(r.Context())
	user, err, _ := h.inflight.Do(key, func() (any, error) {
		// A validation that completed since the lookup above has cached
		// its answer: do not ask the providers again.
		if user, ok := h.cached(key); ok {
			return user, nil
		}
		return h.validate(ctx, token, key)
	})
	if err != nil {
		return nil, err
	}
	return user.(*authn.User), nil
}

// validate asks each provider in turn, and caches its answer: the identity of
// the first provider that accepts the token, else a refusal. When none
// accepts it and one could not answer, the token may be valid: validate
// returns authn.ErrUnavailable, and caches nothing.
//
// The timeout bounds the whole validation, not each provider: past it, the
// client must receive the 503 before its own deadline, however many providers
// there are. A provider that answers slowly therefore leaves less time to the
// next ones, which then count as unavailable.
func (h *Handler) validate(ctx context.Context, token, key string) (*authn.User, error) {
	ctx, cancel := context.WithTimeout(ctx, h.options.Timeout)
	defer cancel()

	var unavailable error
	for _, provider := range h.providers {
		// Prefer introspection (validates scope/audience/active state); fall back
		// to userinfo for providers without an introspection endpoint (e.g. Auth0).
		var (
			user      *authn.User
			expiresAt time.Time
			err       error
		)
		switch {
		case provider.IntrospectionURL != "":
			user, expiresAt, err = h.introspect(ctx, token, provider)
			if errors.Is(err, errClientRejected) && userInfoCanReplaceIntrospection(provider) {
				// The token itself authenticates the UserInfo request: it
				// still gets a verdict while the provider refuses Xolo.
				slog.WarnContext(ctx, "oauth2token: the introspection endpoint refused the client, validating the token through userinfo",
					slog.String("provider", provider.ID),
					slog.Any("error", err))
				user, expiresAt, err = h.resolveViaUserInfo(ctx, token, provider)
			}
		case provider.UserInfoURL != "":
			user, expiresAt, err = h.resolveViaUserInfo(ctx, token, provider)
		default:
			continue
		}

		if err != nil {
			if errors.Is(err, errInvalidToken) {
				continue
			}
			// Transport / endpoint failure: another provider may still
			// accept the token.
			slog.WarnContext(ctx, "oauth2token: token validation failed",
				slog.String("provider", provider.ID),
				slog.Any("error", err))
			if unavailable == nil {
				unavailable = errors.Wrapf(err, "provider %s", provider.ID)
			}
			continue
		}

		h.cache.Add(key, cachedIdentity{user: user, expiresAt: expiresAt})
		return user, nil
	}

	if unavailable != nil {
		// Retrying before another validation could complete is pointless.
		return nil, &authn.UnavailableError{Err: errors.Wrap(unavailable, "oauth2token"), RetryAfter: h.options.Timeout}
	}
	// Every provider refused the token: a request carrying it again is
	// refused without calling them.
	h.refusals.Add(key, struct{}{})
	return nil, nil
}

// userInfoCanReplaceIntrospection reports whether the UserInfo endpoint of
// provider can validate a token its introspection endpoint could not: it
// exposes neither scope nor audience, so not when one is required.
func userInfoCanReplaceIntrospection(provider Provider) bool {
	return provider.UserInfoURL != "" && provider.RequiredScope == "" && provider.RequiredAudience == ""
}

// resolveViaUserInfo validates an opaque access token by calling the OIDC
// UserInfo endpoint with it: a 200 response carrying a subject means the token
// is valid. Used for providers without an introspection endpoint. Note that
// userinfo exposes neither scope nor audience, so RequiredScope/RequiredAudience
// cannot be enforced on this path.
func (h *Handler) resolveViaUserInfo(ctx context.Context, token string, provider Provider) (*authn.User, time.Time, error) {
	info, err := h.fetchUserInfo(ctx, token, provider.UserInfoURL)
	if err != nil {
		return nil, time.Time{}, err
	}
	if info.Subject == "" {
		return nil, time.Time{}, errInvalidToken
	}

	user := &authn.User{
		Provider:      provider.ID,
		Issuer:        provider.Issuer,
		Subject:       info.Subject,
		Email:         info.Email,
		EmailVerified: bool(info.EmailVerified),
		Claims:        info.claims,
		ClaimsSource:  info.source,
	}
	switch {
	case info.PreferredUsername != "":
		user.DisplayName = info.PreferredUsername
	case info.Name != "":
		user.DisplayName = info.Name
	}

	// UserInfo carries no expiry; rely on the configured cache TTL.
	return user, time.Now().Add(h.options.CacheTTL), nil
}

func (h *Handler) introspect(ctx context.Context, token string, provider Provider) (*authn.User, time.Time, error) {
	if provider.IntrospectionURL == "" {
		return nil, time.Time{}, errInvalidToken
	}

	form := url.Values{}
	form.Set("token", token)
	form.Set("token_type_hint", "access_token")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, provider.IntrospectionURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, time.Time{}, errors.WithStack(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if provider.ClientID != "" {
		req.SetBasicAuth(provider.ClientID, provider.ClientSecret)
	}

	resp, err := h.client.Do(req)
	if err != nil {
		return nil, time.Time{}, errors.WithStack(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, time.Time{}, errors.Wrapf(errClientRejected, "introspection failed with status %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, time.Time{}, errors.Errorf("introspection failed with status %d", resp.StatusCode)
	}

	var out introspectionResponse
	claims, source, err := decode(resp.Body, &out)
	if err != nil {
		return nil, time.Time{}, errors.WithStack(err)
	}

	if !out.Active {
		return nil, time.Time{}, errInvalidToken
	}

	if provider.RequiredScope != "" && !slices.Contains(strings.Fields(out.Scope), provider.RequiredScope) {
		slog.DebugContext(ctx, "oauth2token: token missing required scope",
			slog.String("provider", provider.ID),
			slog.String("requiredScope", provider.RequiredScope))
		return nil, time.Time{}, errInvalidToken
	}

	if provider.RequiredAudience != "" && !audienceContains(out.Audience, provider.RequiredAudience) {
		slog.DebugContext(ctx, "oauth2token: token missing required audience",
			slog.String("provider", provider.ID),
			slog.String("requiredAudience", provider.RequiredAudience))
		return nil, time.Time{}, errInvalidToken
	}

	subject := out.Subject
	if subject == "" {
		subject = out.Username
	}
	if subject == "" {
		return nil, time.Time{}, errInvalidToken
	}

	user := &authn.User{
		Provider:      provider.ID,
		Subject:       subject,
		Email:         out.Email,
		EmailVerified: bool(out.EmailVerified),
		Claims:        claims,
		ClaimsSource:  source,
	}
	// A username is no OIDC subject, and a token another issuer minted proves
	// nothing about the configured one.
	if out.Subject != "" && (out.Issuer == "" || out.Issuer == provider.Issuer) {
		user.Issuer = provider.Issuer
	}
	switch {
	case out.PreferredUsername != "":
		user.DisplayName = out.PreferredUsername
	case out.Username != "":
		user.DisplayName = out.Username
	case out.Name != "":
		user.DisplayName = out.Name
	}

	// Introspection may omit identity attributes (Gitea omits email); enrich
	// from the UserInfo endpoint using the access token itself.
	if provider.UserInfoURL != "" && (user.Email == "" || user.DisplayName == "") {
		h.enrichFromUserInfo(ctx, token, provider, user)
	}

	// Cap the cache entry lifetime by the token's own expiry.
	expiresAt := time.Now().Add(h.options.CacheTTL)
	if out.Expiry > 0 {
		if tokenExp := time.Unix(out.Expiry, 0); tokenExp.Before(expiresAt) {
			expiresAt = tokenExp
		}
	}

	return user, expiresAt, nil
}

// userInfoResponse is the subset of OIDC UserInfo fields we consume.
type userInfoResponse struct {
	Subject           string          `json:"sub"`
	Email             string          `json:"email"`
	EmailVerified     authn.BoolClaim `json:"email_verified"`
	PreferredUsername string          `json:"preferred_username"`
	Name              string          `json:"name"`

	claims authn.Claims
	source authn.ClaimsSource
}

// decode reads a provider response into out and returns its claims. When some
// do not fit, it returns a source instead, which keeps the response to make
// room for the claims the rules compare.
func decode(body io.Reader, out any) (authn.Claims, authn.ClaimsSource, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return nil, nil, errors.WithStack(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, nil, errors.WithStack(err)
	}
	claims, dropped := authn.NewClaims(raw)
	if len(dropped) > 0 {
		return nil, authn.PayloadClaims(data), nil
	}
	return claims, nil, nil
}

// fetchUserInfo calls the OIDC UserInfo endpoint with the access token as a
// bearer credential and decodes the response.
func (h *Handler) fetchUserInfo(ctx context.Context, token, userInfoURL string) (*userInfoResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, userInfoURL, nil)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := h.client.Do(req)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, errInvalidToken
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.Errorf("userinfo failed with status %d", resp.StatusCode)
	}

	var info userInfoResponse
	claims, source, err := decode(resp.Body, &info)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	info.claims, info.source = claims, source
	return &info, nil
}

// enrichFromUserInfo fills the user's missing email/display name from the OIDC
// UserInfo endpoint. Failures are non-fatal: the token is already validated by
// introspection, so we keep whatever identity we have.
func (h *Handler) enrichFromUserInfo(ctx context.Context, token string, provider Provider, user *authn.User) {
	info, err := h.fetchUserInfo(ctx, token, provider.UserInfoURL)
	if err != nil {
		slog.WarnContext(ctx, "oauth2token: userinfo enrichment failed", slog.Any("error", err))
		return
	}

	// Guard against a UserInfo response for a different subject.
	if info.Subject != "" && user.Subject != "" && info.Subject != user.Subject {
		slog.WarnContext(ctx, "oauth2token: userinfo subject mismatch, ignoring",
			slog.String("introspectionSub", user.Subject),
			slog.String("userinfoSub", info.Subject))
		return
	}

	if user.Email == "" {
		user.Email = info.Email
		user.EmailVerified = bool(info.EmailVerified)
	}
	if user.DisplayName == "" {
		switch {
		case info.PreferredUsername != "":
			user.DisplayName = info.PreferredUsername
		case info.Name != "":
			user.DisplayName = info.Name
		}
	}
}

// bearerToken extracts the token from the Authorization header.
func bearerToken(r *http.Request) string {
	authHeader := r.Header.Get("Authorization")
	if len(authHeader) < len("Bearer ") || !strings.EqualFold(authHeader[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(authHeader[7:])
}

func cacheKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// audienceContains reports whether the RFC 7662 `aud` value (either a string or
// an array of strings) contains want.
func audienceContains(raw json.RawMessage, want string) bool {
	if len(raw) == 0 {
		return false
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return single == want
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err == nil {
		return slices.Contains(many, want)
	}
	return false
}

var _ authn.Authenticator = &Handler{}
