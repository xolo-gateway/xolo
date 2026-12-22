package oidc

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/gorilla/sessions"
	"github.com/markbates/goth"
	"github.com/markbates/goth/gothic"
	"github.com/stretchr/testify/require"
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

// After a sign-out, a provider whose session could not be ended is asked to
// let the person choose an account; one whose session was ended is not.
func TestSignInAfterLogoutAsksToChooseAnAccount(t *testing.T) {
	goth.UseProviders(&namedFaux{name: "dex"}, &namedFaux{name: "google"})
	t.Cleanup(goth.ClearProviders)
	previousStore := gothic.Store
	gothic.Store = sessions.NewCookieStore([]byte("a-32-byte-key-for-gothic-tests!!"))
	t.Cleanup(func() { gothic.Store = previousStore })

	h := newSwitchAccountHandler(ProviderWithJWKS{ID: "google", ClientID: "xolo", EndSessionURL: "https://idp.example.test/logout"})

	prompt := func(b *browser, provider string) string {
		rec := serve(h, b, "/auth/oidc/providers/"+provider)
		require.Equal(t, http.StatusTemporaryRedirect, rec.Code, rec.Body.String())
		location, err := url.Parse(rec.Header().Get("Location"))
		require.NoError(t, err)
		return location.Query().Get("prompt")
	}

	require.Empty(t, prompt(newBrowser(), "dex"), "a first sign-in is left alone")

	b := newBrowser()
	serve(h, b, "/auth/oidc/logout")
	require.Equal(t, "select_account", prompt(b, "dex"))
	require.Empty(t, prompt(b, "google"))
}
