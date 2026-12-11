package component

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authz"
)

// assertDownloadLink checks that the link to href downloads its file: under
// the boosted body, a link htmx follows would swap the page with the file
// instead (#308).
func assertDownloadLink(t *testing.T, html, href string) {
	t.Helper()
	tag := regexp.MustCompile(`<a[^>]*href="[^"]*` + regexp.QuoteMeta(href) + `[^"]*"[^>]*>`).FindString(html)
	if tag == "" {
		t.Fatalf("no link to %s", href)
	}
	if !strings.Contains(tag, ` download`) || !strings.Contains(tag, `hx-boost="false"`) {
		t.Errorf("the link to %s is boosted: %s", href, tag)
	}
}

func TestDownloadLinksAreNotBoosted(t *testing.T) {
	user := model.NewUser(testTenantID, "test", "subject", "user@xolo.test", "Ada Lovelace", true, authz.RoleUser)
	ctx := httpCtx.SetBaseURL(context.Background(), "http://xolo.test")
	ctx = httpCtx.SetUser(ctx, user)
	ctx = httpCtx.SetMemberships(ctx, nil)

	vm := model.NewPersonalVirtualModel(user.ID(), "router", "")
	var out strings.Builder
	if err := personalModelDetail(PersonalModelsPageVModel{VirtualModels: []model.PersonalVirtualModel{vm}, Selected: vm}).Render(ctx, &out); err != nil {
		t.Fatalf("render: %v", err)
	}
	assertDownloadLink(t, out.String(), "/personal-models/"+string(vm.ID())+"/export")

	out.Reset()
	if err := DashboardPage(DashboardPageVModel{Range: "30d"}).Render(ctx, &out); err != nil {
		t.Fatalf("render: %v", err)
	}
	assertDownloadLink(t, out.String(), "format=csv")
}
