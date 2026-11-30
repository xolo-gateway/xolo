package component

import (
	"context"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

func TestHeaderProxyStatus(t *testing.T) {
	t.Cleanup(func() { SetProxyStatusResolver(nil) })
	inOrg := AppLayoutVModel{ContextOrgID: "org-1"}

	SetProxyStatusResolver(nil)
	if _, shown := headerProxyStatus(context.Background(), inOrg); shown {
		t.Error("the badge is shown without a resolver")
	}

	SetProxyStatusResolver(func(context.Context, model.OrgID) (ProxyStatus, bool) { return ProxyStatusDegraded, true })
	if status, shown := headerProxyStatus(context.Background(), inOrg); !shown || status != ProxyStatusDegraded {
		t.Errorf("in an organization: %q, %v", status, shown)
	}
	if _, shown := headerProxyStatus(context.Background(), AppLayoutVModel{}); shown {
		t.Error("the badge is shown outside an organization")
	}
	if status, _ := headerProxyStatus(context.Background(), AppLayoutVModel{ContextOrgID: "org-1", ProxyStatus: ProxyStatusDown}); status != ProxyStatusDown {
		t.Error("the status a page set is not the one shown")
	}
	if ProxyStatusOf(model.ProviderHealthUnknown) != ProxyStatusUnknown || ProxyStatusOf(model.ProviderHealthDown) != ProxyStatusDown {
		t.Error("ProxyStatusOf maps the states wrongly")
	}
}
