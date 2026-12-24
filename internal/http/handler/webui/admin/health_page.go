package admin

import (
	"log/slog"
	"net/http"

	"github.com/a-h/templ"
	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/admin/component"
	webcommon "github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// getProxyHealthPage serves the proxy health screen of the tenant: its
// endpoints, the statuses its proxy API answered and its open incidents, as
// aggregates (#274).
func (h *Handler) getProxyHealthPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	tenantID := httpCtx.TenantID(ctx)
	orgs, _, err := h.orgStore.ListOrgs(ctx, port.ListOrgsOptions{TenantID: &tenantID})
	if err != nil {
		slog.ErrorContext(ctx, "could not list orgs", slogx.Error(err))
		webcommon.HandleError(w, r, errors.WithStack(err))
		return
	}
	orgIDs := make([]model.OrgID, 0, len(orgs))
	for _, org := range orgs {
		orgIDs = append(orgIDs, org.ID())
	}

	vmodel := component.ProxyHealthPageVModel{
		Health: h.platformHealth(ctx, orgIDs, tenantID),
		AppLayoutVModel: common.AppLayoutVModel{
			User:         httpCtx.User(ctx),
			IsAdmin:      true,
			SelectedItem: "health",
			Breadcrumbs: []common.BreadcrumbItem{
				{Label: i18n.T(ctx, "admin.breadcrumb.platform"), Href: common.LocalURL(ctx, "/admin/")},
				{Label: i18n.T(ctx, "admin.breadcrumb.health"), Href: ""},
			},
			Context: common.ContextPlatform,
		},
	}

	templ.Handler(component.ProxyHealthPage(vmodel)).ServeHTTP(w, r)
}
