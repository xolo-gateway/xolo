package component

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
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
	org := model.NewOrganization("test-tenant", "acme", "Acme", "")
	ctx := httpCtx.SetBaseURL(context.Background(), "http://xolo.test")
	ctx = httpCtx.SetPermissionResolver(ctx, func(context.Context, model.OrgID) (rbac.PermissionSet, error) {
		return rbac.OwnerPermissionSet(), nil
	})

	vm := model.NewVirtualModel(org.ID(), "router", "")
	var out strings.Builder
	if err := virtualModelDetail(VirtualModelsPageVModel{Org: org, VirtualModels: []model.VirtualModel{vm}, Selected: vm}).Render(ctx, &out); err != nil {
		t.Fatalf("render: %v", err)
	}
	assertDownloadLink(t, out.String(), "/virtual-models/"+string(vm.ID())+"/export")

	out.Reset()
	if err := OrgUsagePage(OrgUsagePageVModel{Org: org, Range: "30d"}).Render(ctx, &out); err != nil {
		t.Fatalf("render: %v", err)
	}
	assertDownloadLink(t, out.String(), "format=csv")
}
