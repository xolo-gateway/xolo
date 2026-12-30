package oidc

import (
	"log/slog"
	"net/http"

	"github.com/a-h/templ"
	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/build"
	oidccomponent "github.com/xolo-gateway/xolo/internal/http/middleware/authn/oidc/component"
)

// NextParam names the query parameter of the login page that holds the local
// path to return to after sign-in, for the pages that do not require
// authentication and so never go through LoginRedirect, such as an
// invitation.
const NextParam = "next"

// getLoginPage stores a valid next and, without one, keeps the path already
// stored instead of forgetting it as LoginRedirect does. The bare login page
// is where an RP-initiated logout comes back to: its post_logout_redirect_uri
// is a fixed URI the provider has registered, so it cannot carry the path,
// which the sign-out keeps in the session instead (issue #377, pull
// request #379). The callback
// deletes the path once it has used it.
func (h *Handler) getLoginPage(w http.ResponseWriter, r *http.Request) {
	if next, ok := localPath(r.URL.Query().Get(NextParam)); ok && next != "/" {
		// An HTMX request does not follow a redirect to another origin: it is
		// shown the login page, whose provider buttons leave the application.
		if h.rememberNextURL(w, r, next) && r.Header.Get("HX-Request") == "" {
			if provider, ok := h.autoSignIn(w, r); ok {
				http.Redirect(w, r, provider, http.StatusSeeOther)
				return
			}
		}
	}

	// A boosted navigation is a page the browser goes to: htmx followed the
	// redirect from the application to the login page and would swap the page
	// into the application's shell, keeping the login URL in the address bar.
	// The standalone login page does not belong in the shell, so let the
	// browser load it as a page of its own.
	if r.Header.Get("HX-Boosted") != "" {
		w.Header().Set("HX-Redirect", browserPath(r, "/auth/oidc/login"))
		w.WriteHeader(http.StatusOK)
		return
	}

	vmodel := oidccomponent.LoginPageVModel{
		Providers: h.providers,
		Version:   build.ShortVersion,
	}

	loginPage := oidccomponent.LoginPage(vmodel)

	templ.Handler(loginPage).ServeHTTP(w, r)
}

// rememberNextURL stores the path the callback returns to. It reports whether
// the path was stored.
func (h *Handler) rememberNextURL(w http.ResponseWriter, r *http.Request, next string) bool {
	sess, err := h.getSession(r)
	if err != nil || sess == nil {
		return false
	}
	sess.Values[nextURLAttr] = next
	if err := sess.Save(r, w); err != nil {
		slog.ErrorContext(r.Context(), "could not save sign-in redirect", slogx.Error(err))
		return false
	}
	return true
}
