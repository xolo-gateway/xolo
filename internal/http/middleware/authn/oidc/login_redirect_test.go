package oidc

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/gorilla/sessions"
	"github.com/stretchr/testify/require"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

func newLoginRedirectHandler(providers ...Provider) *Handler {
	return NewHandler(sessions.NewCookieStore([]byte("a-32-byte-key-for-session-tests!")), WithProviders(providers...))
}

// storedNextURL reads the post-login path the browser's session holds.
func storedNextURL(t *testing.T, h *Handler, b *browser) (string, bool) {
	t.Helper()
	sess, err := h.getSession(b.request(http.MethodGet, "/auth/oidc/providers/idp/callback"))
	require.NoError(t, err)
	next, ok := sess.Values[nextURLAttr].(string)
	return next, ok
}

func TestLoginRedirectSkipsProviderChoiceOnce(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"})
	b := newBrowser()

	rec := httptest.NewRecorder()
	h.LoginRedirect(rec, b.request(http.MethodGet, "/orgs/home/admin/providers?tab=models"))
	b.keep(rec)
	require.Equal(t, http.StatusSeeOther, rec.Code)
	require.Equal(t, "/auth/oidc/providers/dex", rec.Header().Get("Location"))
	next, ok := storedNextURL(t, h, b)
	require.True(t, ok)
	require.Equal(t, "/orgs/home/admin/providers?tab=models", next)

	// A failed sign-in clears the session and comes back: the login page is
	// shown instead of looping through the identity provider.
	delete(b.cookies, "xolo_auth_oidc")
	rec = httptest.NewRecorder()
	h.LoginRedirect(rec, b.request(http.MethodGet, "/orgs/home/"))
	require.Equal(t, "/auth/oidc/login", rec.Header().Get("Location"))
}

func TestLoginRedirectShowsChoiceWithSeveralProviders(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"}, Provider{ID: "google"})
	b := newBrowser()

	rec := httptest.NewRecorder()
	h.LoginRedirect(rec, b.request(http.MethodGet, "/orgs/home/"))
	b.keep(rec)
	require.Equal(t, "/auth/oidc/login", rec.Header().Get("Location"))
	next, ok := storedNextURL(t, h, b)
	require.True(t, ok)
	require.Equal(t, "/orgs/home/", next)
}

func TestLoginRedirectRemembersOnlyPageNavigations(t *testing.T) {
	for _, c := range []struct {
		name   string
		method string
		target string
		htmx   bool
	}{
		{"root", http.MethodGet, "/", false},
		{"htmx fragment", http.MethodGet, "/orgs/home/", true},
		{"form submission", http.MethodPost, "/orgs/home/", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newLoginRedirectHandler(Provider{ID: "dex"}, Provider{ID: "google"})
			b := newBrowser()
			r := b.request(c.method, c.target)
			if c.htmx {
				r.Header.Set("HX-Request", "true")
			}
			rec := httptest.NewRecorder()
			h.LoginRedirect(rec, r)
			require.Empty(t, rec.Result().Cookies(), "a hit that stores nothing saved the session")
			b.keep(rec)
			_, ok := storedNextURL(t, h, b)
			require.False(t, ok)
		})
	}
}

func TestLocalPath(t *testing.T) {
	for value, want := range map[string]bool{
		"/orgs/home/":           true,
		"/orgs/home/?a=b":       true,
		"":                      false,
		"orgs":                  false,
		"//evil.example":        false,
		`/\evil.example`:        false,
		"https://evil.example/": false,
		"/a\r\nSet-Cookie: x":   false,
		"/\t/evil.example":      false,
		"/\n/evil.example":      false,
		"/\x7f/evil.example":    false,
		"/\x00/evil.example":    false,
	} {
		_, ok := localPath(value)
		require.Equal(t, want, ok, value)
	}
}

// Signing out of Xolo leaves the session at the identity provider open: the
// next unauthenticated page shows the login page instead of signing the
// browser straight back in.
func TestLoginRedirectShowsChoiceAfterLogout(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"})
	b := newBrowser()

	rec := httptest.NewRecorder()
	h.handleLogout(rec, b.request(http.MethodGet, "/auth/oidc/logout"))
	b.keep(rec)

	rec = httptest.NewRecorder()
	h.LoginRedirect(rec, b.request(http.MethodGet, "/"))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	require.Equal(t, "/auth/oidc/login", rec.Header().Get("Location"))
}

// A previously stored path that the current hit does not replace is removed,
// which needs the session to be saved.
func TestLoginRedirectForgetsPreviousPath(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"}, Provider{ID: "google"})
	b := newBrowser()

	rec := httptest.NewRecorder()
	h.LoginRedirect(rec, b.request(http.MethodGet, "/orgs/home/"))
	b.keep(rec)

	rec = httptest.NewRecorder()
	h.LoginRedirect(rec, b.request(http.MethodGet, "/"))
	b.keep(rec)
	_, ok := storedNextURL(t, h, b)
	require.False(t, ok)
}

// A page that does not require authentication, such as an invitation, sends
// the browser to the login page with the path to come back to: the callback
// then returns there.
func TestLoginPageRemembersNextPath(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"}, Provider{ID: "google"})
	b := newBrowser()

	rec := httptest.NewRecorder()
	h.getLoginPage(rec, b.request(http.MethodGet, "/auth/oidc/login?next=%2Fjoin%2Ftoken"))
	b.keep(rec)
	require.Equal(t, http.StatusOK, rec.Code)
	next, ok := storedNextURL(t, h, b)
	require.True(t, ok)
	require.Equal(t, "/join/token", next)
}

// With a single provider, the login page skips the provider choice as
// LoginRedirect does, once the path is stored.
func TestLoginPageWithNextSkipsProviderChoice(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"})
	b := newBrowser()

	rec := httptest.NewRecorder()
	h.getLoginPage(rec, b.request(http.MethodGet, "/auth/oidc/login?next=%2Fjoin%2Ftoken"))
	b.keep(rec)
	require.Equal(t, http.StatusSeeOther, rec.Code)
	require.Equal(t, "/auth/oidc/providers/dex", rec.Header().Get("Location"))
	next, ok := storedNextURL(t, h, b)
	require.True(t, ok)
	require.Equal(t, "/join/token", next)

	// Without a path to come back to, the login page stays a page: after a
	// sign-out, it is where the browser chooses again.
	rec = httptest.NewRecorder()
	h.getLoginPage(rec, newBrowser().request(http.MethodGet, "/auth/oidc/login"))
	require.Equal(t, http.StatusOK, rec.Code)
}

// After a sign-out, the provider choice is shown, and the stored path waits
// for the provider the person picks.
func TestLoginPageWithNextAfterLogoutShowsChoice(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"})
	b := newBrowser()

	rec := httptest.NewRecorder()
	h.handleLogout(rec, b.request(http.MethodGet, "/auth/oidc/logout"))
	b.keep(rec)

	rec = httptest.NewRecorder()
	h.getLoginPage(rec, b.request(http.MethodGet, "/auth/oidc/login?next=%2Fjoin%2Ftoken"))
	b.keep(rec)
	require.Equal(t, http.StatusOK, rec.Code)
	next, ok := storedNextURL(t, h, b)
	require.True(t, ok)
	require.Equal(t, "/join/token", next)
}

func TestLoginPageIgnoresForeignNextPath(t *testing.T) {
	for _, next := range []string{"https://evil.example/", "//evil.example", `/\evil.example`, "/\t/evil.example", "join", "/"} {
		t.Run(next, func(t *testing.T) {
			h := newLoginRedirectHandler(Provider{ID: "dex"})
			b := newBrowser()

			rec := httptest.NewRecorder()
			h.getLoginPage(rec, b.request(http.MethodGet, "/auth/oidc/login?next="+url.QueryEscape(next)))
			b.keep(rec)
			require.Equal(t, http.StatusOK, rec.Code)
			_, ok := storedNextURL(t, h, b)
			require.False(t, ok)
		})
	}
}

// With a base URL that has a path, the stored path is the one the browser
// sees, as the callback redirects to it as it is.
func TestLoginRedirectStoresTheBrowserPath(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"}, Provider{ID: "google"})
	b := newBrowser()
	r := b.request(http.MethodGet, "/orgs/home/?tab=models")
	r = r.WithContext(httpCtx.SetBaseURL(r.Context(), "https://xolo.example.test/xolo/"))

	rec := httptest.NewRecorder()
	h.LoginRedirect(rec, r)
	b.keep(rec)
	next, ok := storedNextURL(t, h, b)
	require.True(t, ok)
	require.Equal(t, "/xolo/orgs/home/?tab=models", next)
}

// With a base URL that has a path, the login page and the provider route the
// browser is sent to carry it.
func TestLoginRedirectTargetsCarryTheBasePath(t *testing.T) {
	withBase := func(r *http.Request) *http.Request {
		return r.WithContext(httpCtx.SetBaseURL(r.Context(), "https://xolo.example.test/xolo/"))
	}

	rec := httptest.NewRecorder()
	newLoginRedirectHandler(Provider{ID: "dex"}).LoginRedirect(rec, withBase(newBrowser().request(http.MethodGet, "/orgs/home/")))
	require.Equal(t, "/xolo/auth/oidc/providers/dex", rec.Header().Get("Location"))

	rec = httptest.NewRecorder()
	newLoginRedirectHandler(Provider{ID: "dex"}, Provider{ID: "google"}).LoginRedirect(rec, withBase(newBrowser().request(http.MethodGet, "/orgs/home/")))
	require.Equal(t, "/xolo/auth/oidc/login", rec.Header().Get("Location"))
}

// An HTMX request, such as a boosted form, is shown the login page instead of
// a redirect to the provider it could not follow; the path is still stored.
func TestLoginPageWithNextForHTMXShowsThePage(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"})
	b := newBrowser()
	r := b.request(http.MethodGet, "/auth/oidc/login?next=%2Fjoin%2Ftoken")
	r.Header.Set("HX-Request", "true")

	rec := httptest.NewRecorder()
	h.getLoginPage(rec, r)
	b.keep(rec)
	require.Equal(t, http.StatusOK, rec.Code)
	next, ok := storedNextURL(t, h, b)
	require.True(t, ok)
	require.Equal(t, "/join/token", next)
}

// LoginRedirect sends an HTMX request to the login page, never straight to the
// provider, whose origin it could not follow.
func TestLoginRedirectSendsHTMXToTheLoginPage(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"})
	r := newBrowser().request(http.MethodGet, "/orgs/home/")
	r.Header.Set("HX-Request", "true")

	rec := httptest.NewRecorder()
	h.LoginRedirect(rec, r)
	require.Equal(t, http.StatusSeeOther, rec.Code)
	require.Equal(t, "/auth/oidc/login", rec.Header().Get("Location"))
}

// A boosted navigation is a page: its path is remembered, unlike a fragment's.
func TestLoginRedirectRemembersBoostedNavigation(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"}, Provider{ID: "google"})
	b := newBrowser()
	r := b.request(http.MethodGet, "/orgs/home/usage")
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-Boosted", "true")

	rec := httptest.NewRecorder()
	h.LoginRedirect(rec, r)
	b.keep(rec)
	require.Equal(t, "/auth/oidc/login", rec.Header().Get("Location"))
	next, ok := storedNextURL(t, h, b)
	require.True(t, ok)
	require.Equal(t, "/orgs/home/usage", next)
}

// A fragment request or a form submission leaves the path stored before, such
// as the invitation the login page stored; a page navigation replaces it.
func TestLoginRedirectKeepsTheStoredPathOnFragments(t *testing.T) {
	for _, c := range []struct {
		name, method, target string
		htmx                 bool
		want                 string
	}{
		{"htmx fragment", http.MethodGet, "/orgs/home/widgets", true, "/join/token"},
		{"form submission", http.MethodPost, "/orgs/home/", false, "/join/token"},
		{"page navigation", http.MethodGet, "/orgs/home/usage", false, "/orgs/home/usage"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newLoginRedirectHandler(Provider{ID: "dex"}, Provider{ID: "google"})
			b := newBrowser()
			rec := httptest.NewRecorder()
			h.getLoginPage(rec, b.request(http.MethodGet, "/auth/oidc/login?next=%2Fjoin%2Ftoken"))
			b.keep(rec)

			r := b.request(c.method, c.target)
			if c.htmx {
				r.Header.Set("HX-Request", "true")
			}
			rec = httptest.NewRecorder()
			h.LoginRedirect(rec, r)
			b.keep(rec)
			next, ok := storedNextURL(t, h, b)
			require.True(t, ok)
			require.Equal(t, c.want, next)
		})
	}
}

// A boosted navigation to the login page came from a redirect the browser
// followed inside an HTMX request: the standalone page must not be swapped
// into the application's shell, so htmx is told to load it as a page.
func TestLoginPageTellsBoostedNavigationToReload(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"}, Provider{ID: "google"})
	b := newBrowser()
	r := b.request(http.MethodGet, "/auth/oidc/login")
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-Boosted", "true")

	rec := httptest.NewRecorder()
	h.getLoginPage(rec, r)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "/auth/oidc/login", rec.Header().Get("HX-Redirect"))
	require.Empty(t, rec.Body.String())

	// With a base URL that has a path, the browser is sent to the login page
	// under that path.
	r = r.WithContext(httpCtx.SetBaseURL(r.Context(), "https://xolo.example.test/xolo/"))
	rec = httptest.NewRecorder()
	h.getLoginPage(rec, r)
	require.Equal(t, "/xolo/auth/oidc/login", rec.Header().Get("HX-Redirect"))
}

// A boosted navigation to the login page with a next path stores it before
// reloading, so the invitation survives the page load.
func TestLoginPageBoostedNavigationWithNextStoresIt(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"}, Provider{ID: "google"})
	b := newBrowser()
	r := b.request(http.MethodGet, "/auth/oidc/login?next=%2Fjoin%2Ftoken")
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-Boosted", "true")

	rec := httptest.NewRecorder()
	h.getLoginPage(rec, r)
	b.keep(rec)
	require.Equal(t, http.StatusOK, rec.Code)
	next, ok := storedNextURL(t, h, b)
	require.True(t, ok)
	require.Equal(t, "/join/token", next)

	// The path travels along in the redirect target, so the load stores it
	// again even if this request could not write the session.
	require.Equal(t, "/auth/oidc/login?next=%2Fjoin%2Ftoken", rec.Header().Get("HX-Redirect"))
}

// A boosted navigation with a single provider loads the provider as any page
// navigation with a path to come back to does.
func TestLoginPageBoostedNavigationWithNextSkipsProviderChoice(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"})
	b := newBrowser()
	r := b.request(http.MethodGet, "/auth/oidc/login?next=%2Fjoin%2Ftoken")
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-Boosted", "true")

	rec := httptest.NewRecorder()
	h.getLoginPage(rec, r)
	b.keep(rec)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "/auth/oidc/providers/dex", rec.Header().Get("HX-Redirect"))
}

// A boosted navigation to a bare login page keeps showing the provider
// choice: there is no path to come back to, as after a sign-out.
func TestLoginPageBoostedNavigationWithoutNextShowsChoice(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"})
	b := newBrowser()
	r := b.request(http.MethodGet, "/auth/oidc/login")
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-Boosted", "true")

	rec := httptest.NewRecorder()
	h.getLoginPage(rec, r)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "/auth/oidc/login", rec.Header().Get("HX-Redirect"))
}

// A path stored before a boosted navigation, such as the one LoginRedirect
// remembered for the requested page, sends a single provider straight away.
func TestLoginPageBoostedNavigationUsesTheStoredPath(t *testing.T) {
	h := newLoginRedirectHandler(Provider{ID: "dex"})
	b := newBrowser()
	r := b.request(http.MethodGet, "/orgs/home/usage")
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-Boosted", "true")
	rec := httptest.NewRecorder()
	h.LoginRedirect(rec, r)
	b.keep(rec)

	r = b.request(http.MethodGet, "/auth/oidc/login")
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-Boosted", "true")
	rec = httptest.NewRecorder()
	h.getLoginPage(rec, r)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "/auth/oidc/providers/dex", rec.Header().Get("HX-Redirect"))
}

// failingSessionStore refuses to read or save sessions, as a store whose key
// rotated or whose cookie the browser dropped.
type failingSessionStore struct{ sessions.Store }

func (s failingSessionStore) Get(*http.Request, string) (*sessions.Session, error) {
	return nil, errors.New("session store unavailable")
}

// When the session cannot take the next path, the boosted shortcut leaves the
// login page in charge of it (the travelling query) instead of sending the
// browser straight to the only provider without a path to come back to.
func TestLoginPageBoostedNavigationSkipsProviderChoiceOnlyWhenStored(t *testing.T) {
	h := NewHandler(failingSessionStore{sessions.NewCookieStore([]byte("a-32-byte-key-for-session-tests!"))}, WithProviders(Provider{ID: "dex"}))
	r := newBrowser().request(http.MethodGet, "/auth/oidc/login?next=%2Fjoin%2Ftoken")
	r.Header.Set("HX-Request", "true")
	r.Header.Set("HX-Boosted", "true")

	rec := httptest.NewRecorder()
	h.getLoginPage(rec, r)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "/auth/oidc/login?next=%2Fjoin%2Ftoken", rec.Header().Get("HX-Redirect"))
}
