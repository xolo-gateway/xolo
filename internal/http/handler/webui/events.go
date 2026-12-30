package webui

import (
	"log/slog"
	"net/http"

	"github.com/bornholm/go-x/slogx"

	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	webcommon "github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
)

// getPersonalEventsRedirect is the personal-menu entry point for events. It
// resolves the user's organization and redirects to that org's events explorer
// (which defaults to the user's own events). Users without an org land on the
// no-org page.
func (h *Handler) getPersonalEventsRedirect(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	baseURL := httpCtx.BaseURL(ctx)

	memberships := httpCtx.Memberships(ctx)
	if len(memberships) == 0 {
		http.Redirect(w, r, landingWithoutOrg(httpCtx.User(ctx), baseURL), http.StatusTemporaryRedirect)
		return
	}

	org, err := h.orgStore.GetOrgByID(ctx, memberships[0].OrgID())
	if err != nil {
		slog.ErrorContext(ctx, "could not load the organization of the personal events", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	http.Redirect(w, r, baseURL.JoinPath("/orgs/"+org.Slug()+"/events").String()+"?view=personal", http.StatusSeeOther)
}
