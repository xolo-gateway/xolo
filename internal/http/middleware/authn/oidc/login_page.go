package oidc

import (
	"log/slog"
	"net/http"

	"github.com/a-h/templ"
	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/build"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	oidccomponent "github.com/xolo-gateway/xolo/internal/http/middleware/authn/oidc/component"
)

// nextParam names the query parameter of the login page that holds the local
// path to return to after sign-in, for the pages that do not require
// authentication and so never go through LoginRedirect, such as an
// invitation.
const nextParam = "next"

func (h *Handler) getLoginPage(w http.ResponseWriter, r *http.Request) {
	if next, ok := localPath(r.URL.Query().Get(nextParam)); ok && next != "/" {
		if h.rememberNextURL(w, r, next) {
			if provider, ok := h.autoSignIn(w, r); ok {
				http.Redirect(w, r, provider, http.StatusSeeOther)
				return
			}
		}
	}

	vmodel := oidccomponent.LoginPageVModel{
		Providers: h.providers,
		Version:   build.ShortVersion,
		APIDocURL: string(component.BaseURL(r.Context(), component.WithPath("/docs/index.html"))),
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
