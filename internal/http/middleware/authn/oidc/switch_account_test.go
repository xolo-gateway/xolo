package oidc

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/gorilla/sessions"
	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

func newSwitchAccountHandler(withJWKS ...ProviderWithJWKS) *Handler {
	return NewHandler(
		sessions.NewCookieStore([]byte("a-32-byte-key-for-session-tests!")),
		WithProviders(Provider{ID: "dex"}, Provider{ID: "google"}),
		WithProvidersWithJWKS(withJWKS),
	)
}

// A provider that publishes an end_session_endpoint ends its own session too:
// the browser goes there, then back to the login page.
func TestProviderLogoutEndsTheSessionAtTheProvider(t *testing.T) {
	h := newSwitchAccountHandler(ProviderWithJWKS{ID: "dex", ClientID: "xolo", EndSessionURL: "https://idp.example.test/logout?ui=1"})

	rec := serve(h, newBrowser(), "/auth/oidc/providers/dex/logout")
	require.Equal(t, http.StatusTemporaryRedirect, rec.Code)
	location, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "idp.example.test", location.Host)
	require.Equal(t, "/logout", location.Path)
	require.Equal(t, url.Values{
		"ui":                       {"1"},
		"client_id":                {"xolo"},
		"post_logout_redirect_uri": {"https://xolo.example.test/auth/oidc/login"},
	}, location.Query())
}

func TestProviderLogoutWithoutEndSessionGoesToTheLoginPage(t *testing.T) {
	h := newSwitchAccountHandler(ProviderWithJWKS{ID: "dex", ClientID: "xolo"})

	rec := serve(h, newBrowser(), "/auth/oidc/providers/dex/logout")
	require.Equal(t, http.StatusTemporaryRedirect, rec.Code)
	require.Equal(t, "https://xolo.example.test/auth/oidc/login", rec.Header().Get("Location"))
}

// Switching accounts from an invitation: the path to come back to goes
// through the sign-out, into a new session that the callback reads.
func TestLogoutKeepsThePathToComeBackTo(t *testing.T) {
	h := newSwitchAccountHandler(ProviderWithJWKS{ID: "dex", ClientID: "xolo", EndSessionURL: "https://idp.example.test/logout"})
	b := newBrowser()
	require.NoError(t, signIn(t, h, b))

	rec := serve(h, b, "/auth/oidc/logout?next=%2Fjoin%2Ftok")
	require.Equal(t, http.StatusTemporaryRedirect, rec.Code)
	providerLogout, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "/join/tok", providerLogout.Query().Get("next"))

	serve(h, b, providerLogout.RequestURI())
	next, ok := storedNextURL(t, h, b)
	require.True(t, ok)
	require.Equal(t, "/join/tok", next)
}

func TestLogoutIgnoresForeignPathToComeBackTo(t *testing.T) {
	h := newSwitchAccountHandler()
	b := newBrowser()

	serve(h, b, "/auth/oidc/providers/dex/logout?next="+url.QueryEscape("//evil.example"))
	_, ok := storedNextURL(t, h, b)
	require.False(t, ok)
}

// After a sign-out, every provider is asked to let the person choose an
// account, except the one whose session the sign-out ended.
func TestSignInAfterLogoutAsksToChooseAnAccount(t *testing.T) {
	useFauxProviders(t)
	h := newSwitchAccountHandler(
		ProviderWithJWKS{ID: "dex", ClientID: "xolo", EndSessionURL: "https://dex.example.test/logout"},
		ProviderWithJWKS{ID: "google", ClientID: "xolo", EndSessionURL: "https://google.example.test/logout"},
	)
	prompt := func(b *browser, provider string) string {
		return beginSignIn(t, h, b, provider).Query().Get("prompt")
	}

	require.Empty(t, prompt(newBrowser(), "dex"), "a first sign-in is left alone")

	// A sign-out that ended no session at a provider.
	b := newBrowser()
	serve(h, b, "/auth/oidc/logout")
	require.Equal(t, "select_account", prompt(b, "dex"))
	require.Equal(t, "select_account", prompt(b, "google"))

	// The session at google was ended: only dex, still open, is asked.
	b = newBrowser()
	serve(h, b, "/auth/oidc/providers/google/logout")
	require.Equal(t, "select_account", prompt(b, "dex"))
	require.Empty(t, prompt(b, "google"))
}

// A sign-out stopped before its provider logout route leaves the marker
// naming the provider of the ended session, as that route would, rather
// than one asking every provider to choose an account.
func TestLogoutStoppedBeforeTheProviderNamesItsProvider(t *testing.T) {
	useFauxProviders(t)
	h := newSwitchAccountHandler(ProviderWithJWKS{ID: testProvider, ClientID: "xolo", EndSessionURL: "https://idp.example.test/logout"})
	b := newBrowser()
	require.NoError(t, signIn(t, h, b))

	rec := serve(h, b, "/auth/oidc/logout")
	require.Equal(t, http.StatusTemporaryRedirect, rec.Code)
	require.Empty(t, beginSignIn(t, h, b, testProvider).Query().Get("prompt"))
	require.Equal(t, "select_account", beginSignIn(t, h, b, "dex").Query().Get("prompt"))
}

// A provider that cannot end its own session is not named: its session is
// still open, and the next sign-in through it asks to choose an account.
func TestLogoutStoppedBeforeAProviderWithoutEndSessionNamesNone(t *testing.T) {
	useFauxProviders(t)
	h := newSwitchAccountHandler(ProviderWithJWKS{ID: testProvider, ClientID: "xolo"})
	b := newBrowser()
	require.NoError(t, signIn(t, h, b))

	serve(h, b, "/auth/oidc/logout")
	require.Equal(t, "select_account", beginSignIn(t, h, b, testProvider).Query().Get("prompt"))
}

// The provider logout route, reached with a Xolo session still open, goes
// through the sign-out first.
func TestProviderLogoutWithAnOpenSessionSignsOutFirst(t *testing.T) {
	h := newSwitchAccountHandler(ProviderWithJWKS{ID: "dex", ClientID: "xolo", EndSessionURL: "https://idp.example.test/logout"})
	b := newBrowser()
	require.NoError(t, signIn(t, h, b))

	rec := serve(h, b, "/auth/oidc/providers/dex/logout?next=%2Fjoin%2Ftok")
	require.Equal(t, http.StatusTemporaryRedirect, rec.Code)
	require.Equal(t, "https://xolo.example.test/auth/oidc/logout?next=%2Fjoin%2Ftok", rec.Header().Get("Location"))
}

func TestLogoutWithoutSessionGoesToTheLoginPage(t *testing.T) {
	h := newSwitchAccountHandler()

	rec := serve(h, newBrowser(), "/auth/oidc/logout?next=%2Fjoin%2Ftok")
	require.Equal(t, http.StatusTemporaryRedirect, rec.Code)
	require.Equal(t, "https://xolo.example.test/auth/oidc/login?next=%2Fjoin%2Ftok", rec.Header().Get("Location"))
}

// Without a session nor a path to come back to, the sign-out lands on the
// home page of the base URL, prefix included.
func TestLogoutWithoutSessionNorPathGoesToTheBaseURL(t *testing.T) {
	h := newSwitchAccountHandler()
	r := newBrowser().request(http.MethodGet, "/logout")
	r = r.WithContext(httpCtx.SetBaseURL(r.Context(), "https://xolo.example.test/xolo/"))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	require.Equal(t, http.StatusTemporaryRedirect, rec.Code)
	require.Equal(t, "https://xolo.example.test/xolo/", rec.Header().Get("Location"))
}

// Switching accounts from an invitation, end to end: the sign-out, the round
// trip to the provider, the new sign-in and its callback, which lands on the
// invitation.
func TestSwitchAccountComesBackToTheInvitation(t *testing.T) {
	useFauxProviders(t)
	// signIn opens a session through testProvider.
	h := newSwitchAccountHandler(ProviderWithJWKS{ID: testProvider, ClientID: "xolo", EndSessionURL: "https://idp.example.test/logout"})
	b := newBrowser()
	require.NoError(t, signIn(t, h, b))

	location := serve(h, b, "/auth/oidc/logout?next=%2Fjoin%2Ftok").Header().Get("Location")
	providerLogout, err := url.Parse(location)
	require.NoError(t, err)
	endSession, err := url.Parse(serve(h, b, providerLogout.RequestURI()).Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "idp.example.test", endSession.Host)

	// The provider sends the browser back to the login page.
	require.Equal(t, http.StatusOK, serve(h, b, "/auth/oidc/login").Code)

	// Another provider than the one signed out of: it is asked to let the
	// person choose an account.
	authURL := beginSignIn(t, h, b, "dex")
	require.Equal(t, "select_account", authURL.Query().Get("prompt"))
	rec := finishSignIn(t, h, b, "dex", authURL)
	require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
	require.Equal(t, "/join/tok", rec.Header().Get("Location"))
}

// uncheckableRegistry opens sessions but cannot check them, as a registry whose
// database is down.
type uncheckableRegistry struct{ port.SessionRegistry }

func (uncheckableRegistry) OpenSession(context.Context, model.OIDCSession) (string, error) {
	return "session", nil
}

func (uncheckableRegistry) CheckSession(context.Context, string, model.TenantID, string, string) error {
	return errors.New("database unavailable")
}

func (uncheckableRegistry) CloseSession(context.Context, string) error {
	return errors.New("database unavailable")
}

// A session that cannot be read is not taken for an absent one: the route
// goes through the sign-out, which fails on it, instead of claiming the
// person is signed out.
func TestProviderLogoutWithAnUnreadableSessionSignsOutFirst(t *testing.T) {
	h := NewHandler(
		sessions.NewCookieStore([]byte("a-32-byte-key-for-session-tests!")),
		WithProviders(Provider{ID: "dex"}),
		WithSessionRegistry(uncheckableRegistry{}),
	)
	b := newBrowser()
	require.NoError(t, signIn(t, h, b))

	rec := serve(h, b, "/auth/oidc/providers/dex/logout")
	require.Equal(t, http.StatusTemporaryRedirect, rec.Code)
	require.Equal(t, "https://xolo.example.test/auth/oidc/logout", rec.Header().Get("Location"))

	// The sign-out cannot close the session either, and says so.
	rec = serve(h, b, "/auth/oidc/logout")
	require.Equal(t, http.StatusInternalServerError, rec.Code)
}
