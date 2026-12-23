package component

import (
	"context"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
)

// The change of a rule is an instant, which the browser shows in the viewer's
// time zone (#309).
func TestEnrollmentRulesPage_HandsTheChangeToTheBrowser(t *testing.T) {
	const tenantID model.TenantID = "test-tenant"
	user := model.NewUser(tenantID, "test", "subject", "admin@xolo.test", "Ada", true, model.PlatformRoleAdmin)
	org := model.NewOrganization(tenantID, "acme", "Acme", "")
	rule := model.NewEnrollmentRule(org.ID(), "Staff", model.EnrollmentKindClaim, "groups", "staff", model.RoleMember, true)

	ctx := httpCtx.SetBaseURL(context.Background(), "http://xolo.test")
	ctx = httpCtx.SetUser(ctx, user)
	ctx = httpCtx.SetMemberships(ctx, nil)

	var out strings.Builder
	if err := EnrollmentRulesPage(EnrollmentRulesPageVModel{
		AppLayoutVModel: common.AppLayoutVModel{User: user},
		Rules:           []model.EnrollmentRule{rule},
		Orgs:            map[model.OrgID]model.Organization{org.ID(): org},
		RoleName:        func(model.EnrollmentRule) string { return "Member" },
	}).Render(ctx, &out); err != nil {
		t.Fatal(err)
	}
	want := `<time datetime="` + rule.UpdatedAt().UTC().Format("2006-01-02T15:04:05Z") + `" data-xolo-time="02/01/2006">`
	if !strings.Contains(out.String(), want) {
		t.Errorf("the page does not hand the browser the instant to convert: %s", want)
	}
}
