package common

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/a-h/templ"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/i18n"
	"github.com/pkg/errors"
)

type HTTPError interface {
	error
	StatusCode() int
}

type UserFacingError interface {
	error
	UserMessage() string
}

type WithErrorLinks interface {
	error
	Links() []component.LinkItem
}

func HandleError(w http.ResponseWriter, r *http.Request, err error) {
	vmodel := component.ErrorPageVModel{}

	statusCode := http.StatusInternalServerError

	var httpErr HTTPError
	if errors.As(err, &httpErr) {
		statusCode = httpErr.StatusCode()
	}

	var userFacingErr UserFacingError
	if errors.As(err, &userFacingErr) {
		vmodel.Message = userFacingErr.UserMessage()
	}
	if vmodel.Message == "" {
		vmodel.Message = statusMessage(r.Context(), statusCode)
	}

	var errLinks WithErrorLinks
	if errors.As(err, &errLinks) {
		vmodel.Links = errLinks.Links()
	}

	if httpErr == nil && userFacingErr == nil {
		slog.ErrorContext(r.Context(), "unexpected error", slog.Any("error", errors.WithStack(err)))
	}

	errorPage := component.ErrorPage(vmodel)
	if targetsFragment(r) {
		// The element that asked may keep only a part of the response, or
		// replace its target: the alert goes inside the target whatever it
		// says, so that the next request still finds it.
		w.Header().Set("HX-Reselect", component.ErrorAlertSelector)
		w.Header().Set("HX-Reswap", "innerHTML")
		errorPage = component.ErrorAlert(vmodel)
	}

	templ.Handler(errorPage, templ.WithStatus(statusCode)).ServeHTTP(w, r)
}

// targetsFragment reports whether HTMX will put the response in a part of the
// page other than #content, such as a drawer or the result of a test: a whole
// page would be nested in the one on screen. HTMX names the target by its id:
// give one to every hx-target.
func targetsFragment(r *http.Request) bool {
	target := r.Header.Get("HX-Target")
	return r.Header.Get("HX-Request") == "true" && target != "" && target != "content"
}

// statusMessage words a status for an error that says nothing more.
func statusMessage(ctx context.Context, statusCode int) string {
	switch statusCode {
	case http.StatusBadRequest:
		return i18n.T(ctx, "error.invalid_form")
	case http.StatusUnauthorized:
		return i18n.T(ctx, "error.unauthorized")
	case http.StatusForbidden:
		return i18n.T(ctx, "error.forbidden_page")
	case http.StatusNotFound:
		return i18n.T(ctx, "error.not_found")
	case http.StatusInternalServerError:
		return i18n.T(ctx, "error.internal")
	case http.StatusBadGateway:
		return i18n.T(ctx, "error.bad_gateway")
	default:
		return http.StatusText(statusCode)
	}
}

// The helpers below answer the shared error page. The console never answers
// http.Error: its shell only swaps #content, which a plain-text body lacks, so
// the page would go blank.

// InternalError answers 500. The caller logs the error, which knows what it
// was doing.
func InternalError(w http.ResponseWriter, r *http.Request) {
	HandleError(w, r, NewHTTPError(http.StatusInternalServerError))
}

// BadGateway answers 502 when a service the page relies on does not respond.
func BadGateway(w http.ResponseWriter, r *http.Request) {
	HandleError(w, r, NewHTTPError(http.StatusBadGateway))
}

// Unauthorized answers 401.
func Unauthorized(w http.ResponseWriter, r *http.Request) {
	HandleError(w, r, NewHTTPError(http.StatusUnauthorized))
}

// NotFound answers 404, with the same message for a missing resource and for
// one of another organization.
func NotFound(w http.ResponseWriter, r *http.Request) {
	HandleError(w, r, NewHTTPError(http.StatusNotFound))
}

// Forbidden answers 403.
func Forbidden(w http.ResponseWriter, r *http.Request) {
	HandleError(w, r, NewHTTPError(http.StatusForbidden))
}

// InvalidForm answers 400 to a form the server cannot read, or holding a value
// its page never offers. A mistake the user can correct belongs on the form.
func InvalidForm(w http.ResponseWriter, r *http.Request) {
	HandleError(w, r, NewHTTPError(http.StatusBadRequest))
}
