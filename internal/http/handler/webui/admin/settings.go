package admin

import (
	"net/http"
	"slices"

	"github.com/a-h/templ"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/admin/component"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	commonComp "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authz"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// getSettingsPage shows the settings of the current tenant.
func (h *Handler) getSettingsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.tenantSettingsStore == nil {
		common.HandleError(w, r, common.NewHTTPError(http.StatusNotFound))
		return
	}
	user := httpCtx.User(ctx)
	if user == nil {
		common.HandleError(w, r, errors.New("could not retrieve user from context"))
		return
	}
	settings, err := h.tenantSettingsStore.GetTenantSettings(ctx, httpCtx.TenantID(ctx))
	if err != nil {
		common.HandleError(w, r, errors.WithStack(err))
		return
	}
	vmodel := component.SettingsPageVModel{
		AppLayoutVModel: commonComp.AppLayoutVModel{
			User:         user,
			IsAdmin:      slices.Contains(user.Roles(), authz.RoleAdmin),
			SelectedItem: "settings",
			Breadcrumbs: []commonComp.BreadcrumbItem{
				{Label: i18n.T(ctx, "admin.breadcrumb.platform"), Href: commonComp.LocalURL(ctx, "/admin/")},
				{Label: i18n.T(ctx, "admin.breadcrumb.settings"), Href: ""},
			},
			Context: commonComp.ContextPlatform,
		},
		Settings: settings,
		Saved:    r.URL.Query().Get("saved") == "1",
	}
	templ.Handler(component.SettingsPage(vmodel)).ServeHTTP(w, r)
}

// postSettings saves the settings of the current tenant.
func (h *Handler) postSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.tenantSettingsStore == nil {
		common.HandleError(w, r, common.NewHTTPError(http.StatusNotFound))
		return
	}
	if err := r.ParseForm(); err != nil {
		common.HandleError(w, r, common.NewHTTPError(http.StatusBadRequest))
		return
	}
	settings := model.TenantSettings{VirtualModelsOnly: r.PostForm.Get("virtual_models_only") == "on"}
	if err := h.tenantSettingsStore.SaveTenantSettings(ctx, httpCtx.TenantID(ctx), settings); err != nil {
		common.HandleError(w, r, errors.WithStack(err))
		return
	}
	http.Redirect(w, r, commonComp.BaseURLString(ctx, commonComp.WithPath("/admin/settings"))+"?saved=1", http.StatusSeeOther)
}
