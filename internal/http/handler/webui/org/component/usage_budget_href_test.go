package component

import (
	"context"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
)

// TestUsageBudgetHrefKeepsTheBaseURLPathOnce: the team budget link comes
// already under the path of the base URL and must not get it twice (#381).
func TestUsageBudgetHrefKeepsTheBaseURLPathOnce(t *testing.T) {
	ctx := httpCtx.SetBaseURL(context.Background(), "https://host/xolo")
	org := model.NewOrganization("tenant", "acme", "Acme", "EUR")

	team := common.LocalURL(ctx, "/orgs/acme/admin/teams/t1")
	if got := usageBudgetHref(ctx, OrgUsagePageVModel{Org: org, BudgetHref: team}); got != "https://host/xolo/orgs/acme/admin/teams/t1" {
		t.Errorf("team budget href = %q", got)
	}
	if got := usageBudgetHref(ctx, OrgUsagePageVModel{Org: org}); got != "https://host/xolo/orgs/acme/admin/quota" {
		t.Errorf("organization budget href = %q", got)
	}
}
