package oidc

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/bornholm/go-x/slogx"
	"github.com/markbates/goth"
	"github.com/markbates/goth/gothic"
	"github.com/pkg/errors"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authn"
)

func (h *Handler) handleProvider(w http.ResponseWriter, r *http.Request) {
	if _, err := gothic.CompleteUserAuth(w, r); err == nil {
		// A goth session already complete: the sign-out clears it, keeping
		// the path to come back to, as after a failed sign-in.
		h.signInFailed(w, r)
	} else {
		if h.sessions != nil {
			if err := h.startAuthentication(w, r); err != nil {
				slog.ErrorContext(r.Context(), "could not start authentication", slogx.Error(err))
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				return
			}
		}
		h.beginAuth(w, r)
	}
}

// beginAuth redirects to the provider's authorization endpoint, as
// gothic.BeginAuthHandler does. After a sign-out, a provider whose session the
// sign-out did not end is asked to let the person choose an account, or it
// would sign the same account straight back in: every provider but the one
// the signed-out marker names, which is set only after an RP-initiated logout.
func (h *Handler) beginAuth(w http.ResponseWriter, r *http.Request) {
	authURL, err := gothic.GetAuthURL(w, r)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintln(w, err)
		return
	}

	if signedOut, err := r.Cookie(signedOutCookie); err == nil && signedOut.Value != r.PathValue("provider") {
		authURL = withQuery(authURL, url.Values{"prompt": {"select_account"}})
	}

	http.Redirect(w, r, authURL, http.StatusTemporaryRedirect)
}

// withQuery sets values on the query of rawURL. A URL that does not parse is
// returned unchanged.
func withQuery(rawURL string, values url.Values) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	query := u.Query()
	for key, vals := range values {
		query[key] = vals
	}
	u.RawQuery = query.Encode()
	return u.String()
}

// startAuthentication records when the sign-in starts, before the redirection
// to the identity provider.
func (h *Handler) startAuthentication(w http.ResponseWriter, r *http.Request) error {
	sess, err := h.getSession(r)
	if err != nil {
		return errors.WithStack(err)
	}
	sess.Values[authenticationStartedAttr] = time.Now().UnixNano()
	return errors.WithStack(sess.Save(r, w))
}

func (h *Handler) handleProviderCallback(w http.ResponseWriter, r *http.Request) {
	gothUser, err := gothic.CompleteUserAuth(w, r)
	if err != nil {
		slog.ErrorContext(r.Context(), "could not complete user auth", slog.Any("error", errors.WithStack(err)))
		h.signInFailed(w, r)
		return
	}

	// Never log gothUser: it carries the access, refresh and ID tokens.

	// A multi-tenant instance registers one goth provider per tenant host, so the
	// name goth hands back carries that host. Identities are keyed on
	// (tenant, provider, subject): strip it, or the same account would be a
	// different user on every hostname it ever signed in from.
	user := &authn.User{
		Email:       gothUser.Email,
		Provider:    BaseProviderID(gothUser.Provider),
		DisplayName: getUserDisplayName(gothUser),
	}

	rawSubject := gothUser.RawData["sub"]
	if subject, ok := rawSubject.(string); ok {
		user.Subject = subject
	}

	if user.Subject == "" {
		user.Subject = gothUser.UserID
	}

	if user.Subject == "" {
		slog.ErrorContext(r.Context(), "could not authenticate user", slog.Any("error", errors.New("user subject missing")))
		h.signInFailed(w, r)
		return
	}

	if user.Email == "" {
		slog.ErrorContext(r.Context(), "could not authenticate user", slog.Any("error", errors.New("user email missing")))
		h.signInFailed(w, r)
		return
	}

	if user.Provider == "" {
		slog.ErrorContext(r.Context(), "could not authenticate user", slog.Any("error", errors.New("user provider missing")))
		h.signInFailed(w, r)
		return
	}

	if err := h.proveIdentity(user, gothUser.RawData); err != nil {
		slog.ErrorContext(r.Context(), "could not authenticate user", slog.Any("error", err), slog.String("provider", user.Provider))
		h.signInFailed(w, r)
		return
	}

	if err := h.storeSessionUser(w, r, user); err != nil {
		slog.ErrorContext(r.Context(), "could not store session user", slog.Any("error", errors.WithStack(err)))
		h.signInFailed(w, r)
		return
	}

	if hasCookie(r, signedOutCookie) {
		h.setFlagCookie(w, r, signedOutCookie, -1)
	}

	// Honour a post-login redirect stored in the session (see LoginRedirect).
	redirectTo := "/"
	if sess, err := h.getSession(r); err == nil && sess != nil {
		if next, ok := sess.Values[nextURLAttr].(string); ok {
			if local, ok := localPath(next); ok {
				redirectTo = local
			}
			delete(sess.Values, nextURLAttr)
			_ = sess.Save(r, w)
		}
	}

	http.Redirect(w, r, redirectTo, http.StatusSeeOther)
}

// signInFailed ends a sign-in that failed through the sign-out, which clears
// the session and marks the browser signed out, so the login page is shown
// instead of looping through the provider. The path the sign-in was to come
// back to goes along: the retry still lands there.
func (h *Handler) signInFailed(w http.ResponseWriter, r *http.Request) {
	target := httpCtx.BaseURL(r.Context()).JoinPath("/auth/oidc/logout")
	if sess, err := h.getSession(r); err == nil && sess != nil {
		if stored, ok := sess.Values[nextURLAttr].(string); ok {
			if next, ok := localPath(stored); ok {
				target.RawQuery = url.Values{NextParam: {next}}.Encode()
			}
		}
	}
	http.Redirect(w, r, target.String(), http.StatusTemporaryRedirect)
}

// loginURL is the login page of baseURL, with the path to come back to after
// sign-in when next is not empty.
func loginURL(baseURL *url.URL, next string) string {
	login := baseURL.JoinPath("/auth/oidc/login")
	if next != "" {
		login.RawQuery = url.Values{NextParam: {next}}.Encode()
	}
	return login.String()
}

func (h *Handler) handleLogout(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	user, err := h.retrieveSessionUser(r)
	if err != nil && !errors.Is(err, errSessionNotFound) {
		slog.WarnContext(ctx, "could not retrieve user from session", slogx.Error(err))
	}

	if err := h.clearSession(w, r); err != nil && !errors.Is(err, errSessionNotFound) {
		slog.ErrorContext(ctx, "could not retrieve clear session", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	// The marker is the one the provider logout route will set: the provider
	// of the session ended here when that provider can end its own session,
	// else a flag naming none. A sign-out stopped on the way then leaves the
	// marker that route would have left.
	if _, _, canEnd := h.endSession(providerOf(user)); canEnd {
		h.setCookie(w, r, signedOutCookie, user.Provider, 0)
	} else {
		h.setFlagCookie(w, r, signedOutCookie, 0)
	}

	// next, a local path, is where the person comes back to once signed in
	// again, with another account: an invitation, for instance.
	next, hasNext := localPath(r.URL.Query().Get(NextParam))

	baseURL := httpCtx.BaseURL(ctx)

	if user == nil {
		// next is where a sign-in that failed was to come back to (see
		// signInFailed): the login page keeps it for the retry.
		if hasNext && next != "/" {
			http.Redirect(w, r, loginURL(baseURL, next), http.StatusTemporaryRedirect)
			return
		}
		http.Redirect(w, r, baseURL.String(), http.StatusTemporaryRedirect)
		return
	}

	redirectURL := baseURL.JoinPath(fmt.Sprintf("/auth/oidc/providers/%s/logout", user.Provider))
	if hasNext {
		redirectURL.RawQuery = url.Values{NextParam: {next}}.Encode()
	}

	http.Redirect(w, r, redirectURL.String(), http.StatusTemporaryRedirect)
}

func (h *Handler) handleProviderLogout(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	next, hasNext := localPath(r.URL.Query().Get(NextParam))

	// Reached with a Xolo session still open (a bookmark, a link), the route
	// goes through the sign-out first, which ends that session and comes back.
	// A session that cannot be read goes there too: the sign-out tells an
	// absent session from a failure, and fails on the latter.
	user, err := h.retrieveSessionUser(r)
	if (err == nil && user != nil) || (err != nil && !errors.Is(err, errSessionNotFound)) {
		logout := httpCtx.BaseURL(ctx).JoinPath("/auth/oidc/logout")
		if hasNext {
			logout.RawQuery = url.Values{NextParam: {next}}.Encode()
		}
		http.Redirect(w, r, logout.String(), http.StatusTemporaryRedirect)
		return
	}

	if err := gothic.Logout(w, r); err != nil {
		slog.WarnContext(ctx, "could not logout user", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	baseURL := httpCtx.BaseURL(ctx)

	// The Xolo session cookie was removed by the sign-out: the path to come
	// back to goes into a new one, which outlives the round trip to the
	// provider. rememberNextURL logs a failure to save it.
	if hasNext && next != "/" {
		h.rememberNextURL(w, r, next)
	}

	// The login page, and not the home page: the home page would send the
	// browser to the login page anyway, but through LoginRedirect, which
	// forgets the stored path.
	afterLogout := loginURL(baseURL, "")

	provider := r.PathValue("provider")
	endpoint, clientID, ok := h.endSession(provider)
	if !ok {
		h.setFlagCookie(w, r, signedOutCookie, 0)
		http.Redirect(w, r, afterLogout, http.StatusTemporaryRedirect)
		return
	}

	// The signed-out marker names the provider whose session ends here: the
	// next sign-in through any other provider still asks to choose an
	// account (see beginAuth).
	h.setCookie(w, r, signedOutCookie, provider, 0)

	// RP-initiated logout: client_id stands for id_token_hint, which would
	// mean keeping the ID token in the session cookie. The provider must list
	// afterLogout among the client's post-logout redirect URIs.
	http.Redirect(w, r, withQuery(endpoint, url.Values{
		"client_id":                {clientID},
		"post_logout_redirect_uri": {afterLogout},
	}), http.StatusTemporaryRedirect)
}

func getUserDisplayName(user goth.User) string {
	var displayName string

	rawPreferredUsername, exists := user.RawData["preferred_username"]
	if exists {
		if preferredUsername, ok := rawPreferredUsername.(string); ok {
			displayName = preferredUsername
		}
	}

	if displayName == "" {
		displayName = user.NickName
	}

	if displayName == "" {
		displayName = user.Name
	}

	if displayName == "" {
		displayName = user.FirstName + " " + user.LastName
	}

	if displayName == "" {
		displayName = user.UserID
	}

	return displayName
}

// proveIdentity records what the provider proved about the sign-in: its
// issuer, when the provider has a genuine one, and whether it verified the
// email. The code flow reads the claims straight from the provider's token and
// userinfo endpoints over TLS (OIDC Core 3.1.3.7); an iss claim naming another
// issuer is refused.
func (h *Handler) proveIdentity(user *authn.User, raw map[string]any) error {
	if issuer, ok := h.provenIssuer(user.Provider); ok {
		if iss, present := raw["iss"].(string); present && iss != issuer {
			return errors.New("unexpected issuer")
		}
		user.Issuer = issuer
	}

	user.EmailVerified = authn.IsTrue(raw["email_verified"])
	// Google's v2 userinfo names the claim verified_email.
	if verified, present := raw["verified_email"]; present && user.Provider == "google" {
		user.EmailVerified = authn.IsTrue(verified)
	}
	return nil
}

// providerOf is the provider user signed in with, or "" without a user.
func providerOf(user *authn.User) string {
	if user == nil {
		return ""
	}
	return user.Provider
}
