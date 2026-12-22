package oidc

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/bornholm/go-x/slogx"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

// nextURLAttr holds the local path the callback redirects to after sign-in.
const nextURLAttr = "nextURL"

// autoSignInCookie marks that LoginRedirect skipped the provider choice. It
// lives apart from the session, which a failed callback clears through the
// logout route, so that a sign-in that keeps failing does not loop between the
// application and the identity provider: while it is set, the login page is
// shown instead.
const autoSignInCookie = "xolo_auto_sign_in"

const autoSignInCooldown = 30 * time.Second

// signedOutCookie marks a browser that signed out. The session at the
// identity provider may still be open (a provider without an
// end_session_endpoint, or a sign-out stopped on the way): skipping the
// provider choice would sign the browser straight back in. Its value names
// the provider whose session the sign-out ends, which is the only one not
// asked to choose an account at the next sign-in (see beginAuth); "1" names
// none. It lasts as long as the browser session and is cleared by the next
// successful sign-in.
const signedOutCookie = "xolo_signed_out"

// LoginRedirect sends an unauthenticated browser to sign in. A GET request
// that is not an HTMX fragment (a boosted navigation is a page) remembers its
// path, so the callback returns to
// the requested page. With a single provider, the provider choice is skipped
// at most once per autoSignInCooldown, and never after a sign-out: a browser
// that still has a session at the identity provider is then signed in without
// any interaction.
func (h *Handler) LoginRedirect(w http.ResponseWriter, r *http.Request) {
	target := browserPath(r, "/auth/oidc/login")

	sess, err := h.getSession(r)
	if err != nil || sess == nil {
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}

	previous, hadNext := sess.Values[nextURLAttr]
	// A boosted navigation is a page the browser goes to, its URL the page's
	// own; any other HTMX request fetches a fragment, whose URL is no page to
	// come back to. Only a page navigation replaces the path stored before: a
	// fragment or a form submission leaves it, such as the invitation the
	// login page stored.
	isFragment := r.Header.Get("HX-Request") != "" && r.Header.Get("HX-Boosted") == ""
	if r.Method == http.MethodGet && !isFragment {
		delete(sess.Values, nextURLAttr)
		if next, ok := localPath(r.URL.RequestURI()); ok && next != "/" {
			sess.Values[nextURLAttr] = browserPath(r, next)
		}
	}

	// An unauthenticated hit that stores nothing leaves the session alone.
	if current, hasNext := sess.Values[nextURLAttr]; hasNext != hadNext || current != previous {
		if err := sess.Save(r, w); err != nil {
			slog.ErrorContext(r.Context(), "could not save sign-in redirect", slogx.Error(err))
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
	}

	// An HTMX request does not follow a redirect to another origin: it goes
	// to the login page, whose provider buttons leave the application.
	if r.Header.Get("HX-Request") == "" {
		if provider, ok := h.autoSignIn(w, r); ok {
			target = provider
		}
	}

	http.Redirect(w, r, target, http.StatusSeeOther)
}

// autoSignIn returns the route of the only provider when the provider choice
// can be skipped: a single provider, at most once per autoSignInCooldown, and
// never after a sign-out. It then sets the cooldown cookie.
func (h *Handler) autoSignIn(w http.ResponseWriter, r *http.Request) (string, bool) {
	if len(h.providers) != 1 || hasCookie(r, autoSignInCookie) || hasCookie(r, signedOutCookie) {
		return "", false
	}
	h.setFlagCookie(w, r, autoSignInCookie, int(autoSignInCooldown.Seconds()))
	return browserPath(r, fmt.Sprintf("/auth/oidc/providers/%s", h.providers[0].ID)), true
}

func hasCookie(r *http.Request, name string) bool {
	_, err := r.Cookie(name)
	return !errors.Is(err, http.ErrNoCookie)
}

// setFlagCookie sets a cookie that only carries a flag, with the Secure
// attribute of the session cookie. A zero maxAge lasts as long as the browser
// session, a negative one deletes the cookie.
func (h *Handler) setFlagCookie(w http.ResponseWriter, r *http.Request, name string, maxAge int) {
	h.setCookie(w, r, name, "1", maxAge)
}

// setCookie sets a cookie with the Secure attribute of the session cookie,
// as setFlagCookie does, with the given value.
func (h *Handler) setCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge int) {
	secure := false
	if sess, err := h.getSession(r); err == nil && sess != nil && sess.Options != nil {
		secure = sess.Options.Secure
	}
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// localPath accepts only an absolute path on the current origin: no scheme,
// no host, and no leading "//" or "/\" a browser would read as another host.
// It refuses every ASCII control character: a browser strips tabs and line
// breaks from a URL before parsing it, so "/\t/host" would become "//host".
func localPath(value string) (string, bool) {
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] == 0x7f {
			return "", false
		}
	}
	if !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || strings.HasPrefix(value, `/\`) {
		return "", false
	}
	return value, true
}

// browserPath is the path the browser sees for a path the server handles:
// the path of the base URL comes first, as in every link and redirection,
// since the callback redirects to the stored path as it is.
func browserPath(r *http.Request, path string) string {
	return strings.TrimSuffix(httpCtx.BaseURL(r.Context()).Path, "/") + path
}
