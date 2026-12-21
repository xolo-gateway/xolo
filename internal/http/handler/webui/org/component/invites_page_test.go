package component

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
)

// An invitation expiry is a calendar day stored as midnight UTC: a server west
// of UTC must still show the day picked, and the browser must not convert it
// (#309).
func TestInvitesPage_ShowsTheExpiryDayPickedWestOfUTC(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("zone unavailable: %v", err)
	}
	previous := time.Local
	time.Local = zone
	t.Cleanup(func() { time.Local = previous })

	const tenantID model.TenantID = "test-tenant"
	user := model.NewUser(tenantID, "test", "subject", "user@xolo.test", "Ada", true, model.PlatformRoleUser)
	org := model.NewOrganization(tenantID, "acme", "Acme", "Acme corp")

	expiry, err := time.Parse("2006-01-02", "2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	// PostgreSQL hands the value back in the server's zone.
	expiry = expiry.Local()

	ctx := httpCtx.SetBaseURL(context.Background(), "http://xolo.test")
	ctx = httpCtx.SetUser(ctx, user)
	ctx = httpCtx.SetMemberships(ctx, nil)

	vmodel := InvitesPageVModel{
		Org:          org,
		Invites:      []model.InviteToken{model.NewInviteToken(org.ID(), "member", nil, &expiry, nil, user.ID())},
		CanManageAll: true,
		AppLayoutVModel: common.AppLayoutVModel{
			User: user,
		},
	}

	var out strings.Builder
	if err := InvitesPage(vmodel).Render(ctx, &out); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	if !strings.Contains(html, "2026-12-31") {
		t.Errorf("the page does not show the day picked, 2026-12-31")
	}
	if strings.Contains(html, "2026-12-30") {
		t.Errorf("the page shows the day before the one picked")
	}
	if strings.Contains(html, "data-xolo-time") {
		t.Errorf("the page asks the browser to convert a calendar day")
	}
}
