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

// An enrollment is an instant, which the browser shows in the viewer's time
// zone (#309).
func TestEnrollmentsPage_HandsTheEnrollmentToTheBrowser(t *testing.T) {
	const tenantID model.TenantID = "test-tenant"
	user := model.NewUser(tenantID, "test", "subject", "user@xolo.test", "Ada", true, model.PlatformRoleUser)

	ctx := httpCtx.SetBaseURL(context.Background(), "http://xolo.test")
	ctx = httpCtx.SetUser(ctx, user)
	ctx = httpCtx.SetMemberships(ctx, nil)

	var out strings.Builder
	if err := EnrollmentsPage(EnrollmentsPageVModel{
		AppLayoutVModel: common.AppLayoutVModel{User: user},
		Notices: []model.EnrollmentNotice{{
			OrgID: "acme", OrgName: "Acme", OrgSlug: "acme", RuleName: "Staff",
			EnrolledAt: time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC),
		}},
	}).Render(ctx, &out); err != nil {
		t.Fatal(err)
	}
	const want = `<time datetime="2026-12-31T23:30:00Z" data-xolo-time="02/01/2006">`
	if !strings.Contains(out.String(), want) {
		t.Errorf("the page does not hand the browser the instant to convert: %s", want)
	}
}
