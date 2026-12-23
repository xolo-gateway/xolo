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
		gothic.BeginAuthHandler(w, r)
	}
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

	h.setFlagCookie(w, r, signedOutCookie, 0)

	if user == nil {
		// next, a local path, is where a sign-in that failed was to come back
		// to (see signInFailed): the login page keeps it for the retry.
		if next, ok := localPath(r.URL.Query().Get(NextParam)); ok && next != "/" {
			http.Redirect(w, r, loginURL(httpCtx.BaseURL(ctx), next), http.StatusTemporaryRedirect)
			return
		}
		http.Redirect(w, r, "/", http.StatusTemporaryRedirect)
		return
	}

	baseURL := httpCtx.BaseURL(ctx)

	redirectURL := baseURL.JoinPath(fmt.Sprintf("/auth/oidc/providers/%s/logout", user.Provider))

	http.Redirect(w, r, redirectURL.String(), http.StatusTemporaryRedirect)
}

func (h *Handler) handleProviderLogout(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	if err := gothic.Logout(w, r); err != nil {
		slog.WarnContext(ctx, "could not logout user", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	h.setFlagCookie(w, r, signedOutCookie, 0)

	baseURL := httpCtx.BaseURL(ctx)

	http.Redirect(w, r, baseURL.String(), http.StatusTemporaryRedirect)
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
