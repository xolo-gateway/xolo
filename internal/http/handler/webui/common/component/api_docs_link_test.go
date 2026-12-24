package component

import (
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authz"
)

// The sidebar footer links to the API documentation page, under the base
// path, when the instance serves it, and only then.
func TestAppLayoutLinksToTheAPIDocsWhenServed(t *testing.T) {
	for _, served := range []bool{true, false} {
		user := model.NewUser(testTenantID, "test", "subject", "user@xolo.test", "Ada Lovelace", true, authz.RoleAdmin)
		ctx := httpCtx.SetBaseURL(testContext(user, nil, nil), "https://host/xolo")
		ctx = httpCtx.SetCurrentURL(ctx, &url.URL{Path: "/usage"})
		ctx = httpCtx.SetAPIDocs(ctx, served)

		var out strings.Builder
		if err := AppLayout(AppLayoutVModel{SelectedItem: "usage"}).Render(ctx, &out); err != nil {
			t.Fatalf("render: %v", err)
		}
		link := apiDocsLink.FindString(out.String())
		if (link != "") != served {
			t.Errorf("served %v: link %q", served, link)
		}
	}
}

var apiDocsLink = regexp.MustCompile(`href="(https://host)?/xolo/api/docs"`)
