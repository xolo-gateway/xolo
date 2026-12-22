package oidc

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/gorilla/sessions"
	"github.com/markbates/goth"
	"github.com/markbates/goth/gothic"
	"github.com/markbates/goth/providers/faux"
	"github.com/stretchr/testify/require"
)

// namedFaux is goth's fake provider under another name: faux.Provider keeps
// the name "faux" whatever SetName is given.
type namedFaux struct {
	faux.Provider
	name string
}

func (p *namedFaux) Name() string { return p.name }

// FetchUser adds the email the callback requires, which faux leaves empty.
func (p *namedFaux) FetchUser(session goth.Session) (goth.User, error) {
	user, err := p.Provider.FetchUser(session)
	user.Provider = p.name
	user.Email = "u@example.test"
	return user, err
}

// useFauxProviders registers goth's fake provider under the names dex,
// google and testProvider, with a gothic store, for the tests that go through
// goth.
func useFauxProviders(t *testing.T) {
	t.Helper()
	goth.UseProviders(&namedFaux{name: "dex"}, &namedFaux{name: "google"}, &namedFaux{name: testProvider})
	t.Cleanup(goth.ClearProviders)
	previousStore := gothic.Store
	gothic.Store = sessions.NewCookieStore([]byte("a-32-byte-key-for-gothic-tests!!"))
	t.Cleanup(func() { gothic.Store = previousStore })
}

// serve sends a request to the handler's routes, mounted under /auth/oidc.
func serve(h *Handler, b *browser, target string) *httptest.ResponseRecorder {
	r := b.request(http.MethodGet, target)
	r.URL.Path = r.URL.Path[len("/auth/oidc"):]
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	b.keep(rec)
	return rec
}

// beginSignIn starts a sign-in through provider and returns the
// authorization URL the browser is sent to.
func beginSignIn(t *testing.T, h *Handler, b *browser, provider string) *url.URL {
	t.Helper()
	rec := serve(h, b, "/auth/oidc/providers/"+provider)
	require.Equal(t, http.StatusTemporaryRedirect, rec.Code, rec.Body.String())
	location, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)
	return location
}

// finishSignIn comes back from the provider to the callback, as the provider
// would after authorizationURL.
func finishSignIn(t *testing.T, h *Handler, b *browser, provider string, authorizationURL *url.URL) *httptest.ResponseRecorder {
	t.Helper()
	state := url.QueryEscape(authorizationURL.Query().Get("state"))
	return serve(h, b, "/auth/oidc/providers/"+provider+"/callback?code=c&state="+state)
}

// The path the login page stores is the one the callback lands on, once.
func TestCallbackLandsOnThePathTheLoginPageStored(t *testing.T) {
	useFauxProviders(t)
	h := newLoginRedirectHandler(Provider{ID: "dex"}, Provider{ID: "google"})
	b := newBrowser()

	require.Equal(t, http.StatusOK, serve(h, b, "/auth/oidc/login?next=%2Fjoin%2Ftok").Code)
	rec := finishSignIn(t, h, b, "dex", beginSignIn(t, h, b, "dex"))
	require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
	require.Equal(t, "/join/tok", rec.Header().Get("Location"))
	_, ok := storedNextURL(t, h, b)
	require.False(t, ok, "the callback leaves the path stored")
}

// failingFaux is goth's fake provider under the name dex, whose sign-in
// always fails at the callback.
type failingFaux struct{ namedFaux }

func (p *failingFaux) FetchUser(goth.Session) (goth.User, error) {
	return goth.User{}, errors.New("provider refused")
}

// A sign-in that fails goes through the sign-out, which shows the login page
// again: the path to come back to is still stored there, for the retry.
func TestFailedSignInKeepsThePathToComeBackTo(t *testing.T) {
	useFauxProviders(t)
	goth.UseProviders(&failingFaux{namedFaux{name: "dex"}})
	h := newLoginRedirectHandler(Provider{ID: "dex"}, Provider{ID: "google"})
	b := newBrowser()

	serve(h, b, "/auth/oidc/login?next=%2Fjoin%2Ftok")
	rec := finishSignIn(t, h, b, "dex", beginSignIn(t, h, b, "dex"))
	require.Equal(t, http.StatusTemporaryRedirect, rec.Code)
	logout, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "https://xolo.example.test/auth/oidc/logout?next=%2Fjoin%2Ftok", logout.String())

	rec = serve(h, b, logout.RequestURI())
	require.Equal(t, http.StatusTemporaryRedirect, rec.Code)
	login, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, serve(h, b, login.RequestURI()).Code)
	next, ok := storedNextURL(t, h, b)
	require.True(t, ok)
	require.Equal(t, "/join/tok", next)
}
