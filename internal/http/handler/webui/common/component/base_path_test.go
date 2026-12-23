package component

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authz"
)

var urlAttribute = regexp.MustCompile(`\s(href|src|action|hx-get|hx-post|hx-put|hx-delete)="([^"]*)"`)

// TestAppLayoutKeepsTheBaseURLPath renders the shell behind a reverse proxy
// serving Xolo under /xolo: every link, asset and script it holds must stay
// under that path, or the proxy never routes it to Xolo (issue #381).
func TestAppLayoutKeepsTheBaseURLPath(t *testing.T) {
	user := model.NewUser(testTenantID, "test", "subject", "user@xolo.test", "Ada Lovelace", true, authz.RoleAdmin)
	ctx := httpCtx.SetBaseURL(testContext(user, nil, nil), "https://host/xolo")
	ctx = httpCtx.SetCurrentURL(ctx, &url.URL{Path: "/usage"})

	var out strings.Builder
	vmodel := AppLayoutVModel{
		SelectedItem: "usage",
		Breadcrumbs:  []BreadcrumbItem{{Label: "Espace personnel", Href: LocalURL(ctx, "/usage")}, {Label: "Usage"}},
	}
	if err := AppLayout(vmodel).Render(ctx, &out); err != nil {
		t.Fatalf("render: %v", err)
	}

	checked := 0
	for _, match := range urlAttribute.FindAllStringSubmatch(out.String(), -1) {
		attr, value := match[1], match[2]
		switch {
		case value == "" || strings.HasPrefix(value, "#") || strings.HasPrefix(value, "data:"):
			continue
		case strings.HasPrefix(value, "https://host/xolo/") || value == "https://host/xolo" || strings.HasPrefix(value, "/xolo/"):
			checked++
		default:
			t.Errorf("%s=%q leaves the path of the base URL", attr, value)
		}
	}
	if checked == 0 {
		t.Fatal("the layout rendered no URL to check")
	}
}

func TestCurrentURLKeepsTheBaseURLPath(t *testing.T) {
	ctx := httpCtx.SetBaseURL(context.Background(), "https://host/xolo")
	ctx = httpCtx.SetCurrentURL(ctx, &url.URL{Path: "/orgs/acme/models", RawQuery: "sort=name"})

	if got, want := string(CurrentURL(ctx, WithValues("page", "2"))), "/xolo/orgs/acme/models?page=2&sort=name"; got != want {
		t.Errorf("CurrentURL = %q, want %q", got, want)
	}
	if got, want := CurrentURLString(ctx), "/xolo/orgs/acme/models?sort=name"; got != want {
		t.Errorf("CurrentURLString = %q, want %q", got, want)
	}
	if got, want := MutateCurrentURL(ctx, WithValuesReset()), "/xolo/orgs/acme/models"; got != want {
		t.Errorf("MutateCurrentURL = %q, want %q", got, want)
	}
	// The path is matched against the routes the server handles, without it.
	if !MatchPath(ctx, "/orgs/acme/models") {
		t.Error("MatchPath must compare the path the server handled")
	}
}

func TestLocalURLWithoutABaseURLIsTheBarePath(t *testing.T) {
	if got := LocalURL(context.Background(), "/usage?x=1"); got != "/usage?x=1" {
		t.Errorf("LocalURL = %q, want the bare path", got)
	}
}
