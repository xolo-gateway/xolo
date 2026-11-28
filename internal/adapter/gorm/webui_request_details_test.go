package gorm_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/adapter/events"
	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui"
	"github.com/xolo-gateway/xolo/internal/http/middleware/memberships"
)

// TestWebUIRequestDetails asserts who may open the details of a request, and
// what each view shows of it: in the organization's log, its readers of the
// providers (owner, administrator) see every span, provider keys included,
// and its other usage readers the restricted view; the member who made the
// request sees, on their personal page, the provider, but neither the keys
// nor the attempts on them, and the organization's pipeline folded. A request someone may not read answers the
// same 404 as one that does not exist.
func TestWebUIRequestDetails(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		ctx := t.Context()
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		tenant := model.NewTenant("details", "Details", "")
		must(store.CreateTenant(ctx, tenant))
		own := model.NewOrganization(tenant.ID(), "own", "Own", "", "EUR")
		other := model.NewOrganization(tenant.ID(), "other", "Other", "", "EUR")
		must(store.CreateOrg(ctx, own))
		must(store.CreateOrg(ctx, other))

		owner := model.NewUser(tenant.ID(), "test", "owner", "owner@example.test", "Owner", true, model.PlatformRoleUser)
		member := model.NewUser(tenant.ID(), "test", "member", "member@example.test", "Member", true, model.PlatformRoleUser)
		admin := model.NewUser(tenant.ID(), "test", "admin", "admin@example.test", "Admin", true, model.PlatformRoleUser)
		for _, user := range []model.User{owner, member, admin} {
			must(store.SaveUser(ctx, user))
		}
		ownerMembership := model.NewMembership(owner.ID(), own.ID())
		memberMembership := model.NewMembership(member.ID(), own.ID())
		must(store.AddMember(ctx, ownerMembership))
		must(store.AddMember(ctx, memberMembership))
		adminMembership := model.NewMembership(admin.ID(), own.ID())
		must(store.AddMember(ctx, adminMembership))
		must(store.EnsureBuiltinRoles(ctx, own.ID()))
		roles, err := store.ListOrgRoles(ctx, own.ID())
		must(err)
		for _, role := range roles {
			switch role.BuiltinKind() {
			case model.BuiltinKindOwner:
				must(store.SetMembershipRoles(ctx, ownerMembership.ID(), []model.RoleID{role.ID()}))
			case model.BuiltinKindAdmin:
				// The administrator reads the providers through the role's
				// permissions, not through the owner's bypass.
				must(store.SetMembershipRoles(ctx, adminMembership.ID(), []model.RoleID{role.ID()}))
			case model.BuiltinKindMember:
				// The member role reads the organization's usage, not its
				// providers.
				must(store.SetMembershipRoles(ctx, memberMembership.ID(), []model.RoleID{role.ID()}))
			}
		}

		provider := model.NewProvider(own.ID(), "Anthropic plan", "anthropic", "http://example.test", "", "EUR")
		must(store.CreateProvider(ctx, provider))

		record := func(orgID model.OrgID, userID model.UserID) *model.BaseUsageRecord {
			r := model.NewUsageRecord(userID, "", orgID, "", provider.ID(), model.NewLLMModelID(),
				"org-router", "", 100, 0, 50, 1_000, "EUR", model.CostSourceComputed, "own/claude")
			routing, firstOutput, upstream := 5*time.Millisecond, 300*time.Millisecond, time.Second
			r.SetTiming(model.UsageTiming{Routing: &routing, FirstOutput: &firstOutput, Upstream: &upstream})
			r.SetStreamed(true)
			r.SetFinishReason("stop")
			r.SetProviderKeyID("key-secret-2")
			r.SetTrace(&model.UsageTrace{Spans: []model.TraceSpan{
				{Kind: model.TraceSpanPipelineNode, Name: "model", Parent: -1, Start: time.Millisecond, Duration: time.Millisecond,
					Status: model.TraceSpanOK, Attributes: map[string]string{"node_id": "llm", "node_type": "model", "phase": "forward"}},
				{Kind: model.TraceSpanModelCall, Name: "own/claude", Parent: 0, Start: 5 * time.Millisecond, Duration: time.Second, Status: model.TraceSpanOK},
				{Kind: model.TraceSpanUpstreamAttempt, Name: "key-secret-1", Parent: 1, Start: 5 * time.Millisecond, Duration: 40 * time.Millisecond,
					Status: model.TraceSpanError, HTTPStatus: 429, ErrorClass: "http_429"},
				{Kind: model.TraceSpanUpstreamAttempt, Name: "key-secret-2", Parent: 1, Start: 45 * time.Millisecond, Duration: 960 * time.Millisecond, Status: model.TraceSpanOK},
			}})
			must(store.RecordUsage(ctx, r))
			return r
		}
		mine := record(own.ID(), member.ID())
		foreign := record(other.ID(), owner.ID())

		failure := func(orgID model.OrgID, userID model.UserID) *model.RequestFailure {
			f := model.NewRequestFailure()
			f.UserID, f.OrgID, f.ProviderID = userID, orgID, provider.ID()
			f.ProxyModelName = "org-router"
			f.ProviderKeyID = "key-secret-2"
			f.HTTPStatus, f.ErrorClass = 503, "http_503"
			upstream := 800 * time.Millisecond
			f.Timing = model.UsageTiming{Upstream: &upstream}
			f.Trace = &model.UsageTrace{Spans: []model.TraceSpan{
				{Kind: model.TraceSpanUpstreamAttempt, Name: "key-secret-1", Parent: -1, Duration: 300 * time.Millisecond,
					Status: model.TraceSpanError, HTTPStatus: 429, ErrorClass: "http_429"},
				{Kind: model.TraceSpanUpstreamAttempt, Name: "key-secret-2", Parent: -1, Start: 300 * time.Millisecond, Duration: 500 * time.Millisecond,
					Status: model.TraceSpanError, HTTPStatus: 503, ErrorClass: "http_503"},
			}}
			must(store.RecordRequestFailure(ctx, f))
			return f
		}
		myFailure := failure(own.ID(), member.ID())
		foreignFailure := failure(other.ID(), owner.ID())

		observer := &scopeHTTPObserver{QuotaStore: store}
		handler := memberships.Middleware(store, store)(webui.NewHandler(
			nil, store, store, store, events.NewProviderStore(store, observer),
			events.NewVirtualModelStore(store, observer), events.NewMiddlewareStore(store, observer), store,
			store, events.NewInviteStore(store, observer), service.NewInvitationService(events.NewInvitationTransaction(store, observer)), store, observer, nil, nil, store, scopeTestSecretKey,
			nil, nil, nil, store, store, store, store, 100, 100,
		))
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

		t.Run("organization view shows every span", func(t *testing.T) {
			rr := get(owner, "/orgs/own/usage/requests/"+string(mine.ID()))
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
			}
			body := rr.Body.String()
			for _, want := range []string{"key-secret-1", "key-secret-2", "429", "Member"} {
				if !strings.Contains(body, want) {
					t.Errorf("the organization view does not show %q", want)
				}
			}
		})

		t.Run("member view hides the keys and folds the pipeline", func(t *testing.T) {
			rr := get(member, "/usage/requests/"+string(mine.ID()))
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
			}
			body := rr.Body.String()
			if strings.Contains(body, "key-secret") {
				t.Error("the member view shows a provider key or an attempt on it")
			}
			if !strings.Contains(body, "Anthropic plan") {
				t.Error("the member view does not name the provider that answered")
			}
		})

		t.Run("organization view of an administrator shows the keys", func(t *testing.T) {
			rr := get(admin, "/orgs/own/usage/requests/"+string(mine.ID()))
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
			}
			if !strings.Contains(rr.Body.String(), "key-secret-1") {
				t.Error("an administrator does not see the attempts on the provider keys")
			}
		})

		t.Run("organization view of a usage reader hides the keys", func(t *testing.T) {
			ownerRequest := record(own.ID(), owner.ID())
			for _, path := range []string{
				"/orgs/own/usage/requests/" + string(ownerRequest.ID()),
				"/orgs/own/usage/requests/" + string(mine.ID()),
				"/orgs/own/usage/failures/" + string(myFailure.ID),
			} {
				rr := get(member, path)
				if rr.Code != http.StatusOK {
					t.Fatalf("%s: status = %d: %s", path, rr.Code, rr.Body.String())
				}
				if strings.Contains(rr.Body.String(), "key-secret") {
					t.Errorf("%s: a reader of the usage only sees a provider key", path)
				}
			}
		})

		t.Run("organization view of a failure", func(t *testing.T) {
			rr := get(owner, "/orgs/own/usage/failures/"+string(myFailure.ID))
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
			}
			body := rr.Body.String()
			for _, want := range []string{"key-secret-1", "HTTP 503", "Member"} {
				if !strings.Contains(body, want) {
					t.Errorf("the organization view of the failure does not show %q", want)
				}
			}
		})

		t.Run("member view of a failure hides the keys", func(t *testing.T) {
			rr := get(member, "/usage/failures/"+string(myFailure.ID))
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
			}
			body := rr.Body.String()
			if strings.Contains(body, "key-secret") {
				t.Error("the member view of the failure shows a provider key")
			}
			if !strings.Contains(body, "HTTP 503") || !strings.Contains(body, "Anthropic plan") {
				t.Error("the member view of the failure does not say how and where it failed")
			}
		})

		for name, c := range map[string]struct {
			user model.User
			path string
		}{
			"another organization's request": {owner, "/orgs/own/usage/requests/" + string(foreign.ID())},
			"an unknown request":             {owner, "/orgs/own/usage/requests/unknown"},
			"someone else's request":         {member, "/usage/requests/" + string(foreign.ID())},
			"an unknown personal request":    {member, "/usage/requests/unknown"},
			"another organization's failure": {owner, "/orgs/own/usage/failures/" + string(foreignFailure.ID)},
			"someone else's failure":         {member, "/usage/failures/" + string(foreignFailure.ID)},
			"an unknown failure":             {member, "/usage/failures/unknown"},
		} {
			t.Run(name+" is not found", func(t *testing.T) {
				if rr := get(c.user, c.path); rr.Code != http.StatusNotFound {
					t.Errorf("status = %d, want 404", rr.Code)
				}
			})
		}
	})
}
