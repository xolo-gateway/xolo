package gorm_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/adapter/events"
	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui"
	webcomponent "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/http/middleware/memberships"
)

// TestWebUIProviderHealth asserts that the providers page shows the health
// and the 30-day figures of each provider, and that the topbar badge shows the
// worst health of the organization's providers to its readers of the
// providers only.
func TestWebUIProviderHealth(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		ctx := t.Context()
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		tenant := model.NewTenant("health", "Health", "")
		must(store.CreateTenant(ctx, tenant))
		org := model.NewOrganization(tenant.ID(), "health", "Health", "", "EUR")
		must(store.CreateOrg(ctx, org))
		owner := model.NewUser(tenant.ID(), "test", "owner", "owner@example.test", "Owner", true, model.PlatformRoleUser)
		member := model.NewUser(tenant.ID(), "test", "member", "member@example.test", "Member", true, model.PlatformRoleUser)
		must(store.SaveUser(ctx, owner))
		must(store.SaveUser(ctx, member))
		ownerMembership, memberMembership := model.NewMembership(owner.ID(), org.ID()), model.NewMembership(member.ID(), org.ID())
		must(store.AddMember(ctx, ownerMembership))
		must(store.AddMember(ctx, memberMembership))
		must(store.EnsureBuiltinRoles(ctx, org.ID()))
		roles, err := store.ListOrgRoles(ctx, org.ID())
		must(err)
		for _, role := range roles {
			switch role.BuiltinKind() {
			case model.BuiltinKindOwner:
				must(store.SetMembershipRoles(ctx, ownerMembership.ID(), []model.RoleID{role.ID()}))
			case model.BuiltinKindMember:
				must(store.SetMembershipRoles(ctx, memberMembership.ID(), []model.RoleID{role.ID()}))
			}
		}

		steady := model.NewProvider(org.ID(), "Steady", "openai", "http://example.test", "", "EUR")
		flaky := model.NewProvider(org.ID(), "Flaky", "openai", "http://example.test", "", "EUR")
		must(store.CreateProvider(ctx, steady))
		must(store.CreateProvider(ctx, flaky))
		record := func(p model.Provider, latency time.Duration) {
			r := model.NewUsageRecord(owner.ID(), "", org.ID(), "", p.ID(), model.NewLLMModelID(), "m", "", 10, 0, 10, 1_000_000, "EUR", model.CostSourceComputed, "")
			r.SetTiming(model.UsageTiming{Upstream: &latency})
			must(store.RecordUsage(ctx, r))
		}
		fail := func(p model.Provider) {
			f := model.NewRequestFailure()
			f.UserID, f.OrgID, f.ProviderID, f.ErrorClass, f.HTTPStatus = owner.ID(), org.ID(), p.ID(), "http_502", 502
			must(store.RecordRequestFailure(ctx, f))
		}
		for range 10 {
			record(steady, 400*time.Millisecond)
		}
		for range 6 {
			record(flaky, 2*time.Second)
		}
		for range 4 {
			fail(flaky)
		}

		health := service.NewProviderHealthService(store, store, model.DefaultProviderHealthThresholds())
		webcomponent.SetProxyStatusResolver(func(ctx context.Context, orgID model.OrgID) (webcomponent.ProxyStatus, bool) {
			if !webcomponent.HasPermission(ctx, orgID, rbac.PermProvidersRead) {
				return webcomponent.ProxyStatusUnknown, false
			}
			state, err := health.OrgState(ctx, orgID)
			if err != nil {
				return webcomponent.ProxyStatusUnknown, false
			}
			return webcomponent.ProxyStatusOf(state), true
		})
		t.Cleanup(func() { webcomponent.SetProxyStatusResolver(nil) })

		observer := &scopeHTTPObserver{QuotaStore: store}
		handler := memberships.Middleware(store, store)(webui.NewHandler(
			nil, store, store, store, events.NewProviderStore(store, observer),
			events.NewVirtualModelStore(store, observer), events.NewMiddlewareStore(store, observer), store,
			store, events.NewInviteStore(store, observer), service.NewInvitationService(events.NewInvitationTransaction(store, observer)), store, observer, nil, nil, store, scopeTestSecretKey,
			nil, nil, nil, store, store, store, store, 100, 100,
		).WithProviderHealth(health))
		get := func(user model.User, path string) *httptest.ResponseRecorder {
			t.Helper()
			request := httptest.NewRequest(http.MethodGet, path, nil)
			reqCtx := httpCtx.SetTenant(request.Context(), tenant)
			reqCtx = httpCtx.SetUser(reqCtx, user)
			reqCtx = httpCtx.SetBaseURL(reqCtx, "http://gateway.example.test")
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, request.WithContext(reqCtx))
			return rr
		}

		rr := get(owner, "/orgs/health/admin/providers")
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
		}
		body := rr.Body.String()
		// Steady: 10 calls, none failed. Flaky: 10 calls, 4 failed — 40 %,
		// degraded but not down.
		for _, want := range []string{"Opérationnel", "Dégradé", "40,0 %"} {
			if !strings.Contains(body, want) {
				t.Errorf("the providers page does not show %q", want)
			}
		}
		if !strings.Contains(body, "Fournisseurs dégradés") {
			t.Error("the topbar badge does not show the worst health of the providers")
		}
		if strings.Contains(get(member, "/orgs/health/usage").Body.String(), "Fournisseurs dégradés") {
			t.Error("a member who does not read the providers sees their health")
		}
	})
}
