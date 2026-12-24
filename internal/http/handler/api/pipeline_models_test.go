package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/api"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authn"
)

// TestPersonalPipelineModelsFollowTheChargedTeam pins the picker of the
// personal pipeline editor on what the proxy accepts: a personal virtual
// model charging a team only reaches the models of that team's organization,
// and nothing while its owner is no longer in the team (see
// proxy.TeamScopeHook).
func TestPersonalPipelineModelsFollowTheChargedTeam(t *testing.T) {
	orgA := model.NewOrganization(testTenantID, "acme", "ACME", "")
	orgB := model.NewOrganization(testTenantID, "umbrella", "Umbrella", "")
	granted := model.NewLLMModel(model.NewProviderID(), orgA.ID(), "gpt-4o", "openai/gpt-4o", "", 100, 200)
	ungranted := model.NewLLMModel(model.NewProviderID(), orgA.ID(), "mistral", "mistral/large", "", 100, 200)
	other := model.NewLLMModel(model.NewProviderID(), orgB.ID(), "claude", "anthropic/claude", "", 100, 200)
	// A pipeline holds a conversation: the models of another kind are never
	// offered, however usable.
	jev := model.NewLLMModel(model.NewProviderID(), orgB.ID(), "jev", "jev-latest", "", 100, 200)
	jev.SetKind(model.ModelKindDecision)
	vectors := model.NewLLMModel(model.NewProviderID(), orgB.ID(), "vectors", "text-embedding-3-small", "", 100, 0)
	vectors.SetKind(model.ModelKindEmbeddings)
	team := model.NewTeam(orgA.ID(), "research", "Research", "")
	user := model.NewUser(testTenantID, "oidc", "human-1", "alice@example.com", "Alice", true, "user")

	vm := model.NewPersonalVirtualModel(user.ID(), "mine", "")
	vm.SetTeamID(team.ID())

	inTeam := []rbac.TeamAccess{{TeamID: string(team.ID()), Slug: team.Slug(), Grants: []rbac.ModelGrant{{ModelID: string(granted.ID()), Kind: rbac.ModelKindLLM}}}}

	cases := []struct {
		name   string
		vm     string
		teamsA []rbac.TeamAccess
		want   []string
	}{
		{
			name:   "without a virtual model every usable model is offered",
			teamsA: inTeam,
			want:   []string{"acme/gpt-4o", "umbrella/claude"},
		},
		{
			name:   "the charged team's organization alone offers models",
			vm:     string(vm.ID()),
			teamsA: inTeam,
			want:   []string{"acme/gpt-4o"},
		},
		{
			name: "a charged team the owner left offers nothing",
			vm:   string(vm.ID()),
			want: []string{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orgStore := &fakeOrgStoreForModels{
				orgsByID: map[string]model.Organization{
					string(orgA.ID()): orgA,
					string(orgB.ID()): orgB,
				},
				memberships: map[string][]model.Membership{
					string(user.ID()): {model.NewMembership(user.ID(), orgA.ID()), model.NewMembership(user.ID(), orgB.ID())},
				},
			}
			providerStore := &fakeProviderStoreForPicker{fakeProviderStoreForModels{
				enabledModels: map[string][]model.LLMModel{
					string(orgA.ID()): {granted, ungranted},
					string(orgB.ID()): {other, jev, vectors},
				},
			}}
			h := api.NewHandler(providerStore, orgStore,
				&fakeVirtualModelStoreForModels{models: map[string][]model.VirtualModel{}},
				&fakePersonalVMStore{vms: []model.PersonalVirtualModel{vm}},
				nil, nil, nil, nil)

			target := "/api/personal-models/pipeline-models"
			if tc.vm != "" {
				target += "?vm=" + tc.vm
			}
			req := httptest.NewRequest(http.MethodGet, target, nil)
			ctx := httpCtx.SetUser(req.Context(), user)
			ctx = httpCtx.SetPermissionResolver(ctx, func(ctx context.Context, orgID model.OrgID) (rbac.PermissionSet, error) {
				if orgID == orgA.ID() {
					return rbac.NewPermissionSet(nil, tc.teamsA), nil
				}
				// The organization-wide access of another organization does
				// not let it pay for a team it does not own.
				return rbac.NewPermissionSet([]string{string(rbac.PermModelUseOrg)}, nil), nil
			})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req.WithContext(ctx))

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			var options []struct {
				ProxyName string `json:"proxyName"`
				ID        string `json:"id"`
				Kind      string `json:"kind"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &options); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			ids := map[string]string{"~/" + vm.Name(): string(vm.ID())}
			for _, m := range []model.LLMModel{granted, ungranted} {
				ids["acme/"+m.ProxyName()] = string(m.ID())
			}
			got := []string{}
			for _, o := range options {
				if want, ok := ids[o.ProxyName]; o.ID == "" || ok && o.ID != want {
					t.Errorf("option %s has the ID %q, want %q", o.ProxyName, o.ID, want)
				}
				if o.Kind == "model" {
					got = append(got, o.ProxyName)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("unexpected models\nwant: %v\ngot:  %v", tc.want, got)
			}
		})
	}
}

// TestPersonalPipelineModelsFollowTheToken is the regression test for
// https://github.com/xolo-gateway/xolo/issues/84: the picker resolves its
// organizations as GET /api/v1/models does. An application's shadow user is
// no member, so before the fix its token was offered no model of its
// organization. A token offers the models of its organization alone, and a
// token bound to a team those of that team, which the proxy charges in place
// of the team the virtual model picked.
func TestPersonalPipelineModelsFollowTheToken(t *testing.T) {
	orgA := model.NewOrganization(testTenantID, "acme", "ACME", "")
	orgB := model.NewOrganization(testTenantID, "umbrella", "Umbrella", "")
	granted := model.NewLLMModel(model.NewProviderID(), orgA.ID(), "gpt-4o", "openai/gpt-4o", "", 100, 200)
	ungranted := model.NewLLMModel(model.NewProviderID(), orgA.ID(), "mistral", "mistral/large", "", 100, 200)
	other := model.NewLLMModel(model.NewProviderID(), orgB.ID(), "claude", "anthropic/claude", "", 100, 200)
	routerA := model.NewVirtualModel(orgA.ID(), "router", "")
	research := model.NewTeam(orgA.ID(), "research", "Research", "")
	sales := model.NewTeam(orgA.ID(), "sales", "Sales", "")

	suspended := model.UpdateOrganization(model.NewOrganization(testTenantID, "initech", "Initech", ""), model.WithOrgActive(false))
	suspendedModel := model.NewLLMModel(model.NewProviderID(), suspended.ID(), "gpt-4o", "openai/gpt-4o", "", 100, 200)

	app := model.NewUser(testTenantID, model.ApplicationProvider, "app-1", "", "CI", true, "user")
	human := model.NewUser(testTenantID, "oidc", "human-1", "alice@example.com", "Alice", true, "user")

	appVM := model.NewPersonalVirtualModel(app.ID(), "app-mine", "")
	chargesSales := model.NewPersonalVirtualModel(human.ID(), "sales-mine", "")
	chargesSales.SetTeamID(sales.ID())

	teams := []rbac.TeamAccess{
		{TeamID: string(research.ID()), Slug: research.Slug(), Grants: []rbac.ModelGrant{{ModelID: string(granted.ID()), Kind: rbac.ModelKindLLM}}},
		{TeamID: string(sales.ID()), Slug: sales.Slug()},
	}

	cases := []struct {
		name  string
		user  model.User
		authn *authn.User
		vm    string
		// orgWide grants the organization-wide model access in every
		// organization; otherwise acme grants through its teams only.
		orgWide bool
		want    []string
	}{
		{
			// The application is no member: only its token names its
			// organization.
			name:    "an application token is offered the models of its organization",
			user:    app,
			authn:   &authn.User{Provider: model.ApplicationProvider, Subject: "app-1", OrgID: string(orgA.ID())},
			orgWide: true,
			want:    []string{"model:acme/gpt-4o", "model:acme/mistral", "personal:~/app-mine", "virtual:acme/router"},
		},
		{
			name:    "a member's token is offered the models of its organization alone",
			user:    human,
			authn:   &authn.User{Provider: "oidc", Subject: "human-1", OrgID: string(orgA.ID())},
			orgWide: true,
			want:    []string{"model:acme/gpt-4o", "model:acme/mistral", "personal:~/sales-mine", "virtual:acme/router"},
		},
		{
			// An OIDC session carries no organization: every membership.
			name:    "a session is offered the models of every organization",
			user:    human,
			authn:   &authn.User{Provider: "oidc", Subject: "human-1"},
			orgWide: true,
			want:    []string{"model:acme/gpt-4o", "model:acme/mistral", "model:umbrella/claude", "personal:~/sales-mine", "virtual:acme/router"},
		},
		{
			name:  "a token bound to a team is offered the models of that team",
			user:  human,
			authn: &authn.User{Provider: "oidc", Subject: "human-1", OrgID: string(orgA.ID()), TeamID: string(research.ID())},
			want:  []string{"model:acme/gpt-4o", "personal:~/sales-mine"},
		},
		{
			// The proxy charges the bound team, not the one the virtual
			// model picked, which grants nothing here.
			name:  "a token bound to a team overrides the team the virtual model charges",
			user:  human,
			authn: &authn.User{Provider: "oidc", Subject: "human-1", OrgID: string(orgA.ID()), TeamID: string(research.ID())},
			vm:    string(chargesSales.ID()),
			want:  []string{"model:acme/gpt-4o", "personal:~/sales-mine"},
		},
		{
			// A user token is not refused when its organization is
			// suspended, and an owner set (a platform admin) still resolves
			// there: the picker skips it as the memberships did.
			name:    "a token of a suspended organization is offered none of its models",
			user:    human,
			authn:   &authn.User{Provider: "oidc", Subject: "human-1", OrgID: string(suspended.ID())},
			orgWide: true,
			want:    []string{"personal:~/sales-mine"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orgStore := &fakeOrgStoreForModels{
				orgsByID: map[string]model.Organization{
					string(orgA.ID()):      orgA,
					string(orgB.ID()):      orgB,
					string(suspended.ID()): suspended,
				},
				// The application has no membership, like its shadow user.
				memberships: map[string][]model.Membership{
					string(human.ID()): {model.NewMembership(human.ID(), orgA.ID()), model.NewMembership(human.ID(), orgB.ID())},
				},
			}
			providerStore := &fakeProviderStoreForPicker{fakeProviderStoreForModels{
				enabledModels: map[string][]model.LLMModel{
					string(orgA.ID()):      {granted, ungranted},
					string(orgB.ID()):      {other},
					string(suspended.ID()): {suspendedModel},
				},
			}}
			h := api.NewHandler(providerStore, orgStore,
				&fakeVirtualModelStoreForModels{models: map[string][]model.VirtualModel{string(orgA.ID()): {routerA}}},
				&fakePersonalVMStore{vms: []model.PersonalVirtualModel{appVM, chargesSales}},
				nil, nil, nil, nil)

			target := "/api/personal-models/pipeline-models"
			if tc.vm != "" {
				target += "?vm=" + tc.vm
			}
			req := httptest.NewRequest(http.MethodGet, target, nil)
			ctx := authn.SetContextUser(req.Context(), tc.authn)
			ctx = httpCtx.SetUser(ctx, tc.user)
			ctx = httpCtx.SetPermissionResolver(ctx, func(ctx context.Context, orgID model.OrgID) (rbac.PermissionSet, error) {
				if tc.orgWide {
					return rbac.NewPermissionSet([]string{string(rbac.PermModelUseOrg), string(rbac.PermModelUseVirtual)}, teams), nil
				}
				if orgID == orgA.ID() {
					return rbac.NewPermissionSet(nil, teams), nil
				}
				return rbac.NewPermissionSet(nil, nil), nil
			})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req.WithContext(ctx))

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			var options []struct {
				ProxyName string `json:"proxyName"`
				Kind      string `json:"kind"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &options); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			got := []string{}
			for _, o := range options {
				got = append(got, o.Kind+":"+o.ProxyName)
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("unexpected options\nwant: %v\ngot:  %v", tc.want, got)
			}
		})
	}
}

// A store error on the virtual model fails the picker: read as no virtual
// model, it would offer the models of every organization. An unknown one
// offers them, as without a virtual model.
func TestPersonalPipelineModelsReportStoreErrors(t *testing.T) {
	user := model.NewUser(testTenantID, "oidc", "human-1", "alice@example.com", "Alice", true, "user")
	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{"store error", errors.New("store unavailable"), http.StatusInternalServerError},
		{"unknown virtual model", port.ErrNotFound, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := api.NewHandler(&fakeProviderStoreForPicker{fakeProviderStoreForModels{}},
				&fakeOrgStoreForModels{orgsByID: map[string]model.Organization{}, memberships: map[string][]model.Membership{}},
				&fakeVirtualModelStoreForModels{models: map[string][]model.VirtualModel{}},
				&fakePersonalVMStore{err: tc.err},
				nil, nil, nil, nil)
			req := httptest.NewRequest(http.MethodGet, "/api/personal-models/pipeline-models?vm=some-id", nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req.WithContext(httpCtx.SetUser(req.Context(), user)))
			if rec.Code != tc.want {
				t.Fatalf("expected %d, got %d: %s", tc.want, rec.Code, rec.Body.String())
			}
		})
	}
}

// A store error on the organization fails the picker: read as a missing or
// suspended organization, it would answer a token, which has a single one, an
// empty list. An organization that no longer exists is skipped.
func TestPersonalPipelineModelsReportOrganizationErrors(t *testing.T) {
	user := model.NewUser(testTenantID, model.ApplicationProvider, "app-1", "", "CI", true, "user")
	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{"store error", errors.New("store unavailable"), http.StatusInternalServerError},
		{"unknown organization", port.ErrNotFound, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := api.NewHandler(&fakeProviderStoreForPicker{fakeProviderStoreForModels{}},
				&failingOrgStore{err: tc.err},
				&fakeVirtualModelStoreForModels{models: map[string][]model.VirtualModel{}},
				&fakePersonalVMStore{},
				nil, nil, nil, nil)
			req := httptest.NewRequest(http.MethodGet, "/api/personal-models/pipeline-models", nil)
			ctx := authn.SetContextUser(req.Context(), &authn.User{Provider: model.ApplicationProvider, Subject: "app-1", OrgID: "org-1"})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req.WithContext(httpCtx.SetUser(ctx, user)))
			if rec.Code != tc.want {
				t.Fatalf("expected %d, got %d: %s", tc.want, rec.Code, rec.Body.String())
			}
		})
	}
}

// failingOrgStore fails the organization lookup of the picker with err.
type failingOrgStore struct {
	port.OrgStore
	err error
}

func (s *failingOrgStore) GetOrgByID(ctx context.Context, id model.OrgID) (model.Organization, error) {
	return nil, s.err
}

// fakePersonalVMStore exposes the PersonalVirtualModelStore reads of the
// picker; the rest panic loudly.
type fakePersonalVMStore struct {
	port.PersonalVirtualModelStore
	vms []model.PersonalVirtualModel
	err error
}

func (s *fakePersonalVMStore) GetPersonalVirtualModelByID(ctx context.Context, id model.PersonalVirtualModelID) (model.PersonalVirtualModel, error) {
	if s.err != nil {
		return nil, s.err
	}
	for _, vm := range s.vms {
		if vm.ID() == id {
			return vm, nil
		}
	}
	return nil, port.ErrNotFound
}

func (s *fakePersonalVMStore) ListPersonalVirtualModels(ctx context.Context, userID model.UserID) ([]model.PersonalVirtualModel, error) {
	var vms []model.PersonalVirtualModel
	for _, vm := range s.vms {
		if vm.UserID() == userID {
			vms = append(vms, vm)
		}
	}
	return vms, nil
}

// fakeProviderStoreForPicker adds the provider lookup the picker groups its
// models with.
type fakeProviderStoreForPicker struct {
	fakeProviderStoreForModels
}

func (s *fakeProviderStoreForPicker) GetProviderByID(ctx context.Context, id model.ProviderID) (model.Provider, error) {
	return nil, port.ErrNotFound
}

// TestPipelineModelsOpenToEitherPipelineEditor pins the access to the model
// picker of the org pipelines on the editors that embed it: the virtual model
// editor and the middleware editor, each from its read permission.
func TestPipelineModelsOpenToEitherPipelineEditor(t *testing.T) {
	tenant := model.NewTenant("tenant", "Tenant", "")
	org := model.NewOrganization(tenant.ID(), "acme", "ACME", "")
	gpt := model.NewLLMModel(model.NewProviderID(), org.ID(), "gpt-4o", "openai/gpt-4o", "", 100, 200)
	user := model.NewUser(tenant.ID(), "oidc", "human-1", "alice@example.com", "Alice", true, "user")
	foreign := model.NewTenant("foreign", "Foreign", "")

	for _, tc := range []struct {
		name  string
		slug  string
		perms []rbac.Permission
		want  int
		// tenant is the request tenant; the organization's own by default.
		tenant model.Tenant
	}{
		{"virtual models reader", "acme", []rbac.Permission{rbac.PermVirtualModelsRead}, http.StatusOK, nil},
		{"virtual models editor", "acme", []rbac.Permission{rbac.PermVirtualModelsWrite}, http.StatusOK, nil},
		{"middlewares reader", "acme", []rbac.Permission{rbac.PermMiddlewaresRead}, http.StatusOK, nil},
		{"middlewares editor", "acme", []rbac.Permission{rbac.PermMiddlewaresWrite}, http.StatusOK, nil},
		{"neither editor", "acme", []rbac.Permission{rbac.PermModelUseOrg, rbac.PermProvidersRead}, http.StatusForbidden, nil},
		{"unknown organization", "umbrella", []rbac.Permission{rbac.PermMiddlewaresWrite}, http.StatusNotFound, nil},
		{"organization of another tenant", "acme", []rbac.Permission{rbac.PermMiddlewaresWrite}, http.StatusNotFound, foreign},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := api.NewHandler(
				&fakeProviderStoreForPicker{fakeProviderStoreForModels{
					enabledModels: map[string][]model.LLMModel{string(org.ID()): {gpt}},
				}},
				&fakeOrgStore{orgsBySlug: map[string]model.Organization{"acme": org}},
				&fakeVirtualModelStoreForModels{models: map[string][]model.VirtualModel{}},
				nil, nil, nil, nil, nil)

			req := httptest.NewRequest(http.MethodGet, "/api/orgs/"+tc.slug+"/pipeline-models", nil)
			reqTenant := tc.tenant
			if reqTenant == nil {
				reqTenant = tenant
			}
			ctx := httpCtx.SetTenant(req.Context(), reqTenant)
			ctx = httpCtx.SetUser(ctx, user)
			ctx = httpCtx.SetPermissionResolver(ctx, func(ctx context.Context, orgID model.OrgID) (rbac.PermissionSet, error) {
				granted := make([]string, len(tc.perms))
				for i, p := range tc.perms {
					granted[i] = string(p)
				}
				return rbac.NewPermissionSet(granted, nil), nil
			})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req.WithContext(ctx))

			if rec.Code != tc.want {
				t.Fatalf("expected %d, got %d: %s", tc.want, rec.Code, rec.Body.String())
			}
			if tc.want != http.StatusOK {
				return
			}
			var options []struct {
				ProxyName string `json:"proxyName"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &options); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if len(options) != 1 || options[0].ProxyName != "gpt-4o" {
				t.Fatalf("unexpected options: %s", rec.Body.String())
			}
		})
	}
}

// TestPipelineModelsGroupIsData pins the catalog contract with the picker:
// group carries data only, the provider name of a model, the organization name
// of a virtual model, nothing for a personal one. The picker writes the labels
// around it in the page language, which the API does not resolve.
func TestPipelineModelsGroupIsData(t *testing.T) {
	tenant := model.NewTenant("tenant", "Tenant", "")
	org := model.NewOrganization(tenant.ID(), "acme", "ACME", "")
	provider := model.NewProvider(org.ID(), "OpenAI", "openai", "https://api.openai.com/v1", "", "EUR")
	gpt := model.NewLLMModel(provider.ID(), org.ID(), "gpt-4o", "openai/gpt-4o", "", 100, 200)
	vm := model.NewVirtualModel(org.ID(), "router", "")
	user := model.NewUser(tenant.ID(), "oidc", "human-1", "alice@example.com", "Alice", true, "user")
	pvm := model.NewPersonalVirtualModel(user.ID(), "mine", "")

	h := api.NewHandler(
		&fakeProviderStoreWithProviders{
			fakeProviderStoreForModels: fakeProviderStoreForModels{
				enabledModels: map[string][]model.LLMModel{string(org.ID()): {gpt}},
			},
			providers: map[model.ProviderID]model.Provider{provider.ID(): provider},
		},
		&fakeOrgStoreWithSlugs{
			fakeOrgStoreForModels: fakeOrgStoreForModels{
				orgsByID:    map[string]model.Organization{string(org.ID()): org},
				memberships: map[string][]model.Membership{string(user.ID()): {model.NewMembership(user.ID(), org.ID())}},
			},
		},
		&fakeVirtualModelStoreForModels{models: map[string][]model.VirtualModel{string(org.ID()): {vm}}},
		&fakePersonalVMStore{vms: []model.PersonalVirtualModel{pvm}},
		nil, nil, nil, nil)

	for _, tc := range []struct {
		target string
		want   map[string]string // kind:proxyName → group
	}{
		{
			target: "/api/orgs/acme/pipeline-models",
			want: map[string]string{
				"model:gpt-4o":   "OpenAI",
				"virtual:router": "ACME",
			},
		},
		{
			target: "/api/personal-models/pipeline-models",
			want: map[string]string{
				"personal:~/mine":     "",
				"model:acme/gpt-4o":   "OpenAI",
				"virtual:acme/router": "ACME",
			},
		},
	} {
		t.Run(tc.target, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			ctx := httpCtx.SetTenant(req.Context(), tenant)
			ctx = httpCtx.SetUser(ctx, user)
			ctx = httpCtx.SetPermissionResolver(ctx, func(ctx context.Context, orgID model.OrgID) (rbac.PermissionSet, error) {
				return rbac.NewPermissionSet([]string{string(rbac.PermMiddlewaresRead), string(rbac.PermModelUseOrg), string(rbac.PermModelUseVirtual)}, nil), nil
			})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req.WithContext(ctx))
			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}

			var options []map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &options); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			got := map[string]string{}
			for _, o := range options {
				key := o["kind"].(string) + ":" + o["proxyName"].(string)
				group, present := o["group"]
				if present {
					got[key] = group.(string)
				} else {
					got[key] = ""
				}
				if present && group == "" {
					t.Errorf("%s: group sent empty instead of omitted", key)
				}
			}
			if !maps.Equal(got, tc.want) {
				t.Fatalf("unexpected groups\nwant: %v\ngot:  %v", tc.want, got)
			}
		})
	}
}

// fakeProviderStoreWithProviders resolves the providers the picker groups its
// models by.
type fakeProviderStoreWithProviders struct {
	fakeProviderStoreForModels
	providers map[model.ProviderID]model.Provider
}

func (s *fakeProviderStoreWithProviders) GetProviderByID(ctx context.Context, id model.ProviderID) (model.Provider, error) {
	if p, ok := s.providers[id]; ok {
		return p, nil
	}
	return nil, port.ErrNotFound
}

// fakeOrgStoreWithSlugs serves both the organization endpoint (by slug, in
// the organization's tenant) and the personal one (by membership).
type fakeOrgStoreWithSlugs struct {
	fakeOrgStoreForModels
}

func (s *fakeOrgStoreWithSlugs) GetOrgBySlug(ctx context.Context, tenantID model.TenantID, slug string) (model.Organization, error) {
	for _, org := range s.orgsByID {
		if org.Slug() == slug && org.TenantID() == tenantID {
			return org, nil
		}
	}
	return nil, port.ErrNotFound
}
