package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/api"
	"github.com/xolo-gateway/xolo/internal/plugin"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// fakeHostPluginManager exposes a real in-memory host service, so the tests
// see exactly what the plugin UI of an organization would load.
type fakeHostPluginManager struct {
	host *plugin.XoloHostService
}

func (m *fakeHostPluginManager) List() []*proto.PluginDescriptor      { return nil }
func (m *fakeHostPluginManager) HTTPPort(string) uint32               { return 0 }
func (m *fakeHostPluginManager) HostService() *plugin.XoloHostService { return m.host }

// pluginUIConfigFixture sets up a tenant holding two organizations, a second
// tenant holding a third one, and a host service where each organization
// already has a plugin UI config.
type pluginUIConfigFixture struct {
	tenant     model.Tenant
	orgA, orgB model.Organization
	foreignOrg model.Organization
	user       model.User
	host       *plugin.XoloHostService
	handler    http.Handler
	// perms is what the caller holds in each organization; an organization
	// missing from it resolves to an empty set.
	perms map[model.OrgID]rbac.PermissionSet
}

const pluginUIConfigTestPlugin = "pseudonymizer"

func newPluginUIConfigFixture(t *testing.T) *pluginUIConfigFixture {
	t.Helper()
	tenant := model.NewTenant("tenant", "Tenant", "")
	other := model.NewTenant("other", "Other", "")
	f := &pluginUIConfigFixture{
		tenant:     tenant,
		orgA:       model.NewOrganization(tenant.ID(), "org-a", "Org A", ""),
		orgB:       model.NewOrganization(tenant.ID(), "org-b", "Org B", ""),
		foreignOrg: model.NewOrganization(other.ID(), "org-c", "Org C", ""),
		user:       model.NewUser(tenant.ID(), "test", "editor", "editor@example.com", "Editor", true, "user"),
		host:       plugin.NewXoloHostService(nil, nil, nil, nil, ""),
	}
	// The user can edit the pipelines of org A only.
	f.perms = map[model.OrgID]rbac.PermissionSet{
		f.orgA.ID(): rbac.NewPermissionSet([]string{string(rbac.PermVirtualModelsWrite)}, nil),
	}

	for _, org := range []model.Organization{f.orgA, f.orgB, f.foreignOrg} {
		if err := f.host.SeedConfig(context.Background(), string(org.ID()), pluginUIConfigTestPlugin, `{"owner":"`+org.Slug()+`"}`); err != nil {
			t.Fatalf("seed %s: %v", org.Slug(), err)
		}
	}

	orgStore := &fakeOrgStore{orgsBySlug: map[string]model.Organization{
		"org-a": f.orgA,
		"org-b": f.orgB,
		"org-c": f.foreignOrg,
	}}
	f.handler = api.NewHandler(nil, orgStore, nil, nil, nil, nil, nil, &fakeHostPluginManager{host: f.host})
	return f
}

func (f *pluginUIConfigFixture) do(t *testing.T, method, orgSlug, body string) *httptest.ResponseRecorder {
	t.Helper()
	return f.doURL(t, method, "/api/orgs/"+orgSlug+"/plugin-ui-config?plugin="+pluginUIConfigTestPlugin, body)
}

func (f *pluginUIConfigFixture) doURL(t *testing.T, method, url, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	ctx := httpCtx.SetUser(httpCtx.SetTenant(req.Context(), f.tenant), f.user)
	ctx = httpCtx.SetPermissionResolver(ctx, func(ctx context.Context, orgID model.OrgID) (rbac.PermissionSet, error) {
		if set, ok := f.perms[orgID]; ok {
			return set, nil
		}
		return rbac.NewPermissionSet(nil, nil), nil
	})
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

func (f *pluginUIConfigFixture) stored(t *testing.T, org model.Organization) string {
	t.Helper()
	cfg, err := f.host.ReadConfig(context.Background(), string(org.ID()), pluginUIConfigTestPlugin)
	if err != nil {
		t.Fatalf("read %s: %v", org.Slug(), err)
	}
	return cfg
}

func TestPluginUIConfig_RefusesAnOrganizationTheCallerCannotEdit(t *testing.T) {
	f := newPluginUIConfigFixture(t)

	for _, tc := range []struct {
		name   string
		org    model.Organization
		status int
	}{
		{"same tenant without permission", f.orgB, http.StatusForbidden},
		{"other tenant", f.foreignOrg, http.StatusNotFound},
		{"unknown organization", nil, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slug := "missing"
			if tc.org != nil {
				slug = tc.org.Slug()
			}

			rec := f.do(t, http.MethodGet, slug, "")
			if rec.Code != tc.status {
				t.Fatalf("GET: expected %d, got %d: %s", tc.status, rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "owner") {
				t.Fatalf("GET leaked the stored config: %s", rec.Body.String())
			}

			rec = f.do(t, http.MethodPut, slug, `{"configJson":"{\"owner\":\"attacker\"}"}`)
			if rec.Code != tc.status {
				t.Fatalf("PUT: expected %d, got %d: %s", tc.status, rec.Code, rec.Body.String())
			}
			if tc.org != nil {
				if got, want := f.stored(t, tc.org), `{"owner":"`+tc.org.Slug()+`"}`; got != want {
					t.Fatalf("PUT overwrote the config of %s: got %s, want %s", tc.org.Slug(), got, want)
				}
			}
		})
	}
}

func TestPluginUIConfig_SeedsAndReadsBackForAnEditor(t *testing.T) {
	f := newPluginUIConfigFixture(t)

	rec := f.do(t, http.MethodPut, f.orgA.Slug(), `{"configJson":"{\"threshold\":3}"}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("PUT: expected 204, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = f.do(t, http.MethodGet, f.orgA.Slug(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		ConfigJSON string `json:"configJson"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.ConfigJSON != `{"threshold":3}` {
		t.Fatalf("expected the seeded config, got %s", body.ConfigJSON)
	}
	if got := f.stored(t, f.orgB); got != `{"owner":"org-b"}` {
		t.Fatalf("seeding org A touched org B: %s", got)
	}
}

// assertEditsOrgB seeds then reads back org B's config, which the default
// fixture user cannot edit, and fails unless both succeed.
func (f *pluginUIConfigFixture) assertEditsOrgB(t *testing.T) {
	t.Helper()
	rec := f.do(t, http.MethodPut, f.orgB.Slug(), `{"configJson":"{\"threshold\":5}"}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("PUT: expected 204, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = f.do(t, http.MethodGet, f.orgB.Slug(), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `threshold`) {
		t.Fatalf("GET: expected the seeded config, got %s", rec.Body.String())
	}
}

func TestPluginUIConfig_MiddlewareEditorSeedsAndReadsBack(t *testing.T) {
	// The middleware pipeline editor embeds the same plugin UI.
	f := newPluginUIConfigFixture(t)
	f.perms[f.orgB.ID()] = rbac.NewPermissionSet([]string{string(rbac.PermMiddlewaresWrite)}, nil)

	f.assertEditsOrgB(t)
}

func TestPluginUIConfig_RefusesAReader(t *testing.T) {
	for _, perm := range []rbac.Permission{rbac.PermMiddlewaresRead, rbac.PermVirtualModelsRead} {
		t.Run(string(perm), func(t *testing.T) {
			f := newPluginUIConfigFixture(t)
			f.perms[f.orgB.ID()] = rbac.NewPermissionSet([]string{string(perm)}, nil)

			if rec := f.do(t, http.MethodGet, f.orgB.Slug(), ""); rec.Code != http.StatusForbidden {
				t.Fatalf("GET: expected 403, got %d: %s", rec.Code, rec.Body.String())
			}
			if rec := f.do(t, http.MethodPut, f.orgB.Slug(), `{"configJson":"{}"}`); rec.Code != http.StatusForbidden {
				t.Fatalf("PUT: expected 403, got %d: %s", rec.Code, rec.Body.String())
			}
			if got := f.stored(t, f.orgB); got != `{"owner":"org-b"}` {
				t.Fatalf("a reader overwrote the config: %s", got)
			}
		})
	}
}

func TestPluginUIConfig_OrganizationOwnerBypassesThePermission(t *testing.T) {
	f := newPluginUIConfigFixture(t)
	f.perms[f.orgB.ID()] = rbac.OwnerPermissionSet()

	f.assertEditsOrgB(t)
}

func TestPluginUIConfig_PlatformAdminBypassesThePermission(t *testing.T) {
	f := newPluginUIConfigFixture(t)
	f.user = model.NewUser(f.tenant.ID(), "test", "admin", "admin@example.com", "Admin", true, model.PlatformRoleAdmin)

	f.assertEditsOrgB(t)
}

func TestPluginUIConfig_MissingPluginParamIsRejected(t *testing.T) {
	f := newPluginUIConfigFixture(t)

	for _, method := range []string{http.MethodGet, http.MethodPut} {
		rec := f.doURL(t, method, "/api/orgs/"+f.orgA.Slug()+"/plugin-ui-config", `{"configJson":"{}"}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400, got %d: %s", method, rec.Code, rec.Body.String())
		}
	}
	if got := f.stored(t, f.orgA); got != `{"owner":"org-a"}` {
		t.Fatalf("a request without plugin touched the stored config: %s", got)
	}
}
