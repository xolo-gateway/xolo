package profile

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/a-h/templ"
	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	webcommon "github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/profile/component"
	"github.com/xolo-gateway/xolo/internal/http/middleware/locale"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// SetEnrollment enables the page telling a member which organizations rules
// made them a member of, and letting them leave.
func (h *Handler) SetEnrollment(enrollment *service.EnrollmentService) {
	h.enrollment = enrollment
}

func (h *Handler) getEnrollmentsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.enrollment == nil {
		http.NotFound(w, r)
		return
	}
	user := httpCtx.User(ctx)
	notices, err := h.enrollment.Notices(ctx, user.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not list enrollment notices", slogx.Error(err))
		webcommon.HandleError(w, r, err)
		return
	}
	templ.Handler(component.EnrollmentsPage(component.EnrollmentsPageVModel{
		AppLayoutVModel: common.AppLayoutVModel{
			User:         user,
			SelectedItem: "enrollments",
			Breadcrumbs: []common.BreadcrumbItem{
				{Label: i18n.T(ctx, "profile.breadcrumb.personal_space"), Href: "/usage"},
				{Label: i18n.T(ctx, "profile.breadcrumb.profile"), Href: "/profile/"},
				{Label: i18n.T(ctx, "profile.enrollments.title"), Href: ""},
			},
			Context: common.ContextPersonal,
		},
		Notices:  notices,
		Success:  r.URL.Query().Get("success"),
		ReturnTo: r.URL.Query().Get("return_to"),
	})).ServeHTTP(w, r)
}

func (h *Handler) acknowledgeEnrollments(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.enrollment == nil {
		http.NotFound(w, r)
		return
	}
	if err := h.enrollment.AcknowledgeNotices(ctx, httpCtx.User(ctx).ID()); err != nil {
		slog.ErrorContext(ctx, "could not acknowledge enrollment notices", slogx.Error(err))
		webcommon.HandleError(w, r, err)
		return
	}
	target := "/usage"
	if returnTo := r.PostFormValue("return_to"); returnTo != "" {
		target = locale.LocalPath(returnTo)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (h *Handler) leaveEnrolledOrg(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.enrollment == nil {
		http.NotFound(w, r)
		return
	}
	err := h.enrollment.Leave(ctx, httpCtx.User(ctx), model.OrgID(r.PathValue("orgID")))
	switch {
	case err == nil:
		http.Redirect(w, r, "/profile/enrollments?success=left", http.StatusSeeOther)
	case webcommon.RejectLocked(w, r, err):
	case errors.Is(err, port.ErrNotAllowed):
		http.Redirect(w, r, "/profile/enrollments?success=owner", http.StatusSeeOther)
	case errors.Is(err, port.ErrNotFound):
		http.NotFound(w, r)
	default:
		slog.ErrorContext(ctx, "could not leave an organization", slogx.Error(err))
		webcommon.HandleError(w, r, err)
	}
}
