package admin

import (
	"log/slog"
	"net/http"

	"github.com/a-h/templ"
	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/admin/component"
	webcommon "github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// SetEnrollment enables the page approving the enrollment rules.
func (h *Handler) SetEnrollment(enrollment *service.EnrollmentService) {
	h.enrollment = enrollment
}

func (h *Handler) getEnrollmentRulesPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.enrollment == nil {
		http.NotFound(w, r)
		return
	}
	tenantID := httpCtx.TenantID(ctx)
	rules, err := h.enrollment.ListPendingRules(ctx, tenantID)
	if err != nil {
		slog.ErrorContext(ctx, "could not list pending enrollment rules", slogx.Error(err))
		webcommon.HandleError(w, r, errors.WithStack(err))
		return
	}
	orgs := make(map[model.OrgID]model.Organization)
	roleNames := make(map[model.OrgID]map[string]string)
	for _, rule := range rules {
		if _, known := orgs[rule.OrgID()]; known {
			continue
		}
		org, err := h.orgStore.GetOrgByID(ctx, rule.OrgID())
		if err != nil {
			webcommon.HandleError(w, r, errors.WithStack(err))
			return
		}
		orgs[rule.OrgID()] = org
		roles, err := h.roleStore.ListOrgRoles(ctx, rule.OrgID())
		if err != nil {
			webcommon.HandleError(w, r, errors.WithStack(err))
			return
		}
		roleNames[rule.OrgID()] = common.EnrollmentRoleNames(ctx, roles)
	}
	templ.Handler(component.EnrollmentRulesPage(component.EnrollmentRulesPageVModel{
		AppLayoutVModel: common.AppLayoutVModel{
			User:         httpCtx.User(ctx),
			IsAdmin:      true,
			SelectedItem: "enrollment-rules",
			Breadcrumbs: []common.BreadcrumbItem{
				{Label: i18n.T(ctx, "admin.breadcrumb.platform"), Href: "/admin/"},
				{Label: i18n.T(ctx, "admin.enrollment.title"), Href: ""},
			},
			Context: common.ContextPlatform,
		},
		Rules: rules,
		Orgs:  orgs,
		RoleName: func(rule model.EnrollmentRule) string {
			return roleNames[rule.OrgID()][rule.Role()]
		},
		Success: r.URL.Query().Get("success"),
	})).ServeHTTP(w, r)
}

func (h *Handler) approveEnrollmentRule(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.enrollment == nil {
		http.NotFound(w, r)
		return
	}
	err := h.enrollment.ApproveRule(ctx, httpCtx.TenantID(ctx), model.OrgID(r.PathValue("orgID")), model.EnrollmentRuleID(r.PathValue("ruleID")))
	switch {
	case err == nil:
		http.Redirect(w, r, "/admin/enrollment-rules?success=approved", http.StatusSeeOther)
	case webcommon.RejectLocked(w, r, err):
	case errors.Is(err, port.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, port.ErrInvalid):
		webcommon.HandleError(w, r, webcommon.NewError(err.Error(), i18n.T(ctx, "error.enrollment_org_inactive"), http.StatusConflict))
	default:
		webcommon.HandleError(w, r, errors.WithStack(err))
	}
}
