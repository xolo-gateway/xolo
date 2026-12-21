package api_test

import (
	"context"
	"encoding/json"
	"errors"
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

// TestHandleModels_ScopeResolution exercises every branch of the scope
// resolution in GET /api/v1/models so a future refactor that swaps the order
// or drops the membership fallback is caught by CI. The three branches are:
//
//  1. Token-authenticated principal (application OR user): authn.User.OrgID
//     is set. The catalogue is scoped to that single org — mirroring the
//     proxy path's behaviour. This is the regression case from
//     https://github.com/xolo-gateway/xolo/issues/48: an application's shadow
//     user has no memberships, so without the authn-OrgID fast path the
//     catalogue comes back empty even though the same token successfully
//     proxies against those very models.
//
//  2. OIDC session principal: authn.User.OrgID is empty by design (a human
//     authenticated through a browser session can belong to many orgs and
//     picks the active one in the UI). The catalogue falls back to the
//     union of memberships.
//
//  3. User token authenticated against an org the user also belongs to by
//     membership: the authn-OrgID fast path still wins. The other memberships
//     are intentionally ignored — the proxy path has always behaved that way.
func TestHandleModels_ScopeResolution(t *testing.T) {
	orgA := model.NewOrganization(testTenantID, "acme", "ACME", "")
	orgB := model.NewOrganization(testTenantID, "umbrella", "Umbrella", "")

	// proxyName is what clients send in the API request (e.g. "<org>/gpt-4o").
	// It must NOT contain a slash: the proxy splits qualified model names at
	// the first "/" into <orgSlug>/<proxyName> (see
	// internal/adapter/proxy/org_model_router.go). realModel is just metadata.
	modelA := model.NewLLMModel(model.NewProviderID(), orgA.ID(), "gpt-4o", "openai/gpt-4o", "", 100, 200)
	modelB := model.NewLLMModel(model.NewProviderID(), orgB.ID(), "claude", "anthropic/claude", "", 100, 200)

	// permissionResolver is installed by each sub-test with its own calls
	// map so sub-tests do not leak observations into each other. In
	// production the resolver is installed by the memberships middleware
	// and dispatches to roleStore.ResolveApplicationPermissions when the
	// principal is an application (see memberships/middleware.go), so
	// seeing the application's org here is what tells us the production
	// path was taken end-to-end.

	type membershipRef struct {
		orgID model.OrgID
	}

	cases := []struct {
		name string

		// Principal shape
		subject     string
		authnOrgID  string // empty for OIDC sessions
		xoloUser    model.User
		memberships []membershipRef

		// Expected model IDs in the response
		wantModelIDs []string
		// Expected orgs the permission resolver was asked about. Empty means
		// the resolver is not expected to fire at all (no org to scope to).
		wantResolverOrgs []model.OrgID
		// wantResolverProvider is the provider that the resolver is expected
		// to see on the user in the request context. The memberships
		// middleware in production dispatches to either
		// roleStore.ResolveApplicationPermissions or
		// roleStore.ResolveEffectivePermissions based on this; the test's
		// resolver records the provider it observed at call time so a
		// regression in how the handler looks up the principal is caught.
		wantResolverProvider string
	}{
		{
			// Branch 1: application token. Regression case for #48.
			name:       "application token scopes by authn OrgID even with no memberships",
			subject:    "app-1",
			authnOrgID: string(orgA.ID()),
			xoloUser: model.NewUser(
				testTenantID,
				model.ApplicationProvider,
				"app-1",
				"", "CI",
				true, "user",
			),
			memberships:  nil, // shadow user has no membership
			wantModelIDs: []string{orgA.Slug() + "/" + modelA.ProxyName()},
			// The application's resolver must be asked about its own org.
			// In production this is the roleStore.ResolveApplicationPermissions
			// branch of memberships/middleware.go; the resolver installed by
			// the test stands in for it.
			wantResolverOrgs:     []model.OrgID{orgA.ID()},
			wantResolverProvider: model.ApplicationProvider,
		},
		{
			// Branch 2: OIDC session (no OrgID). Memberships drive the scope.
			name:       "OIDC session user sees the union of their memberships",
			subject:    "human-1",
			authnOrgID: "", // OIDC sessions leave OrgID empty
			xoloUser: model.NewUser(
				testTenantID,
				"oidc",
				"human-1",
				"alice@example.com", "Alice",
				true, "user",
			),
			memberships: []membershipRef{
				{orgID: orgA.ID()},
				{orgID: orgB.ID()},
			},
			wantModelIDs: []string{
				orgA.Slug() + "/" + modelA.ProxyName(),
				orgB.Slug() + "/" + modelB.ProxyName(),
			},
			wantResolverOrgs:     []model.OrgID{orgA.ID(), orgB.ID()},
			wantResolverProvider: "oidc",
		},
		{
			// Branch 3: user token with memberships in additional orgs.
			// The token's OrgID wins — matches the proxy path's behaviour.
			name:       "user token scopes by authn OrgID even when the user has other memberships",
			subject:    "human-2",
			authnOrgID: string(orgA.ID()),
			xoloUser: model.NewUser(
				testTenantID,
				"oidc",
				"human-2",
				"bob@example.com", "Bob",
				true, "user",
			),
			memberships: []membershipRef{
				{orgID: orgA.ID()},
				{orgID: orgB.ID()}, // would leak if the membership fallback ran
			},
			wantModelIDs:         []string{orgA.Slug() + "/" + modelA.ProxyName()},
			wantResolverOrgs:     []model.OrgID{orgA.ID()},
			wantResolverProvider: "oidc",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Build per-test memberships keyed by userID so the resolver
			// returns exactly what the case declares.
			membershipsByUser := map[string][]model.Membership{}
			if len(tc.memberships) > 0 {
				var ms []model.Membership
				for _, m := range tc.memberships {
					ms = append(ms, model.NewMembership(tc.xoloUser.ID(), m.orgID))
				}
				membershipsByUser[string(tc.xoloUser.ID())] = ms
			}

			orgStore := &fakeOrgStoreForModels{
				orgsByID: map[string]model.Organization{
					string(orgA.ID()): orgA,
					string(orgB.ID()): orgB,
				},
				memberships: membershipsByUser,
			}
			providerStore := &fakeProviderStoreForModels{
				enabledModels: map[string][]model.LLMModel{
					string(orgA.ID()): {modelA},
					string(orgB.ID()): {modelB},
				},
			}
			virtualModelStore := &fakeVirtualModelStoreForModels{
				models: map[string][]model.VirtualModel{},
			}

			h := api.NewHandler(providerStore, orgStore, virtualModelStore, nil, nil, nil, nil, nil)

			req := httptest.NewRequest(http.MethodGet, "/api/v1/models", nil)
			ctx := req.Context()

			// Authn middleware stamps authn.User from the token / OIDC session.
			// The Provider mirrors what the xoloUser was created with — a real
			// authenticator would do the same.
			ctx = authn.SetContextUser(ctx, &authn.User{
				Provider: tc.xoloUser.Provider(),
				Subject:  tc.subject,
				OrgID:    tc.authnOrgID,
				TokenID:  "tok",
				TenantID: string(testTenantID),
			})
			ctx = httpCtx.SetUser(ctx, tc.xoloUser)
			// The resolver records every org it is asked about so the test can
			// assert which orgs the handler actually consulted. Each sub-test
			// gets its own calls map (local to this closure) so sub-tests do
			// not leak observations into each other. In production the resolver
			// is installed by the memberships middleware and dispatches to
			// roleStore.ResolveApplicationPermissions when the principal is an
			// application (see memberships/middleware.go); resolverProviderSeen
			// captures the provider seen in the request context to prove that
			// dispatch key was read.
			resolverCalls := map[model.OrgID]int{}
			resolverProviderSeen := ""
			permissionResolver := func(ctx context.Context, orgID model.OrgID) (rbac.PermissionSet, error) {
				resolverCalls[orgID]++
				if u := httpCtx.User(ctx); u != nil {
					resolverProviderSeen = u.Provider()
				}
				return rbac.NewPermissionSet([]string{string(rbac.PermModelUseOrg)}, nil), nil
			}
			ctx = httpCtx.SetPermissionResolver(ctx, permissionResolver)
			req = req.WithContext(ctx)

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}

			var resp struct {
				Data []struct {
					ID   string `json:"id"`
					Xolo struct {
						CapabilitiesDeclared bool   `json:"capabilities_declared"`
						Currency             string `json:"currency"`
					} `json:"xolo"`
				} `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}

			got := make([]string, 0, len(resp.Data))
			for _, m := range resp.Data {
				got = append(got, m.ID)
				// Real models declare their capabilities and the currency of
				// their provider.
				if !m.Xolo.CapabilitiesDeclared || m.Xolo.Currency == "" {
					t.Errorf("model %s: xolo = %+v, want declared capabilities and a currency", m.ID, m.Xolo)
				}
			}
			slices.Sort(got)
			want := slices.Clone(tc.wantModelIDs)
			slices.Sort(want)

			if !slices.Equal(got, want) {
				t.Fatalf("unexpected model set\nwant: %v\ngot:  %v", want, got)
			}

			// Assert the permission resolver was consulted exactly for the
			// orgs the scope resolution landed on. This catches a regression
			// where the handler skips ResolvePermissions entirely (e.g. if a
			// future refactor stops calling httpCtx.ResolvePermissions in the
			// per-org loop), and pins that the application's resolver path is
			// exercised for application tokens.
			gotOrgs := make([]model.OrgID, 0, len(resolverCalls))
			for orgID := range resolverCalls {
				gotOrgs = append(gotOrgs, orgID)
			}
			slices.Sort(gotOrgs)
			wantOrgs := slices.Clone(tc.wantResolverOrgs)
			slices.Sort(wantOrgs)

			if !slices.Equal(gotOrgs, wantOrgs) {
				t.Fatalf("unexpected resolver orgs\nwant: %v\ngot:  %v", wantOrgs, gotOrgs)
			}

			// Assert the resolver saw the xoloUser whose provider matches
			// the case. The memberships middleware dispatches to
			// ResolveApplicationPermissions vs ResolveEffectivePermissions
			// based on this provider; capturing it here proves the handler
			// looks up the right principal, not a stale one.
			if tc.wantResolverProvider != "" {
				if resolverProviderSeen != tc.wantResolverProvider {
					t.Fatalf("resolver saw wrong provider\nwant: %q\ngot:  %q", tc.wantResolverProvider, resolverProviderSeen)
				}
			}
		})
	}
}

// TestHandleModels_UnauthenticatedReturns401 pins the defensive nil-user
// branch of handleModels. The apiAuthn middleware would normally 401 a
// request before it reaches the handler, but handleModels has its own
// `user == nil -> 401` check in the membership-fallback path. This test
// exercises that path so a future refactor that removes the nil check
// fails CI rather than panicking.
func TestHandleModels_UnauthenticatedReturns401(t *testing.T) {
	h := api.NewHandler(
		&fakeProviderStoreForModels{enabledModels: map[string][]model.LLMModel{}},
		&fakeOrgStoreForModels{
			orgsByID:    map[string]model.Organization{},
			memberships: map[string][]model.Membership{},
		},
		&fakeVirtualModelStoreForModels{models: map[string][]model.VirtualModel{}},
		nil, nil, nil, nil, nil,
	)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/models", nil)
	// No authn.SetContextUser, no httpCtx.SetUser: the principal is
	// genuinely unauthenticated.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestHandleModels_OrganizationErrors pins how GET /api/v1/models reads the
// organization of a token (issue #337), as the personal pipeline picker does:
// a suspended or missing organization lists nothing, the proxy refusing it,
// and a store error answers 500 instead of an empty list.
func TestHandleModels_OrganizationErrors(t *testing.T) {
	org := model.NewOrganization(testTenantID, "acme", "ACME", "")
	llm := model.NewLLMModel(model.NewProviderID(), org.ID(), "gpt-4o", "openai/gpt-4o", "", 100, 200)
	for _, tc := range []struct {
		name     string
		orgStore port.OrgStore
		want     int
	}{
		{"suspended organization", &fakeOrgStoreForModels{orgsByID: map[string]model.Organization{string(org.ID()): suspendedOrg{org}}}, http.StatusOK},
		{"unknown organization", &failingOrgStore{err: port.ErrNotFound}, http.StatusOK},
		{"store error", &failingOrgStore{err: errors.New("store unavailable")}, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := api.NewHandler(
				&fakeProviderStoreForModels{enabledModels: map[string][]model.LLMModel{string(org.ID()): {llm}}},
				tc.orgStore,
				&fakeVirtualModelStoreForModels{models: map[string][]model.VirtualModel{}},
				nil, nil, nil, nil, nil,
			)
			req := httptest.NewRequest(http.MethodGet, "/api/v1/models", nil)
			ctx := authn.SetContextUser(req.Context(), &authn.User{Provider: model.ApplicationProvider, Subject: "app-1", OrgID: string(org.ID())})
			ctx = httpCtx.SetPermissionResolver(ctx, func(context.Context, model.OrgID) (rbac.PermissionSet, error) {
				t.Error("permissions resolved for an organization that must be left out")
				return rbac.NewPermissionSet([]string{string(rbac.PermModelUseOrg)}, nil), nil
			})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req.WithContext(ctx))
			if rec.Code != tc.want {
				t.Fatalf("expected %d, got %d: %s", tc.want, rec.Code, rec.Body.String())
			}
			if tc.want != http.StatusOK {
				return
			}
			var resp struct {
				Data []struct {
					ID string `json:"id"`
				} `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if len(resp.Data) != 0 {
				t.Fatalf("expected no model, got %+v", resp.Data)
			}
		})
	}
}

// TestHandleModels_ListingErrors pins that a store error after the
// organization was read answers 500 too: read as an empty part, it would
// answer a token an empty list the proxy contradicts (issue #337).
func TestHandleModels_ListingErrors(t *testing.T) {
	org := model.NewOrganization(testTenantID, "acme", "ACME", "")
	h := api.NewHandler(
		&fakeProviderStoreForModels{enabledErr: errors.New("store unavailable")},
		&fakeOrgStoreForModels{orgsByID: map[string]model.Organization{string(org.ID()): org}},
		&fakeVirtualModelStoreForModels{models: map[string][]model.VirtualModel{}},
		nil, nil, nil, nil, nil,
	)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/models", nil)
	ctx := authn.SetContextUser(req.Context(), &authn.User{Provider: model.ApplicationProvider, Subject: "app-1", OrgID: string(org.ID())})
	ctx = httpCtx.SetPermissionResolver(ctx, func(context.Context, model.OrgID) (rbac.PermissionSet, error) {
		return rbac.NewPermissionSet([]string{string(rbac.PermModelUseOrg)}, nil), nil
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(ctx))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
}

// suspendedOrg is an organization a platform administrator suspended.
type suspendedOrg struct {
	model.Organization
}

func (suspendedOrg) Active() bool { return false }

// fakeOrgStoreForModels implements the OrgStore methods handleModels calls:
// GetOrgByID and GetUserMemberships. Other OrgStore methods panic loudly if
// accidentally reached.
type fakeOrgStoreForModels struct {
	port.OrgStore
	orgsByID    map[string]model.Organization
	memberships map[string][]model.Membership
}

func (s *fakeOrgStoreForModels) GetOrgByID(ctx context.Context, id model.OrgID) (model.Organization, error) {
	org, ok := s.orgsByID[string(id)]
	if !ok {
		return nil, port.ErrNotFound
	}
	return org, nil
}

func (s *fakeOrgStoreForModels) GetUserMemberships(ctx context.Context, userID model.UserID) ([]model.Membership, error) {
	return s.memberships[string(userID)], nil
}

// fakeProviderStoreForModels exposes only the ProviderStore methods used by
// handleModels. The rest panic loudly.
type fakeProviderStoreForModels struct {
	port.ProviderStore
	enabledModels map[string][]model.LLMModel
	// enabledErr fails ListEnabledLLMModels.
	enabledErr error
	// currencies prices the providers of the enabled models; EUR by default.
	currencies   map[model.ProviderID]string
	providersErr error
	// listProvidersCalls counts the calls to ListProviders.
	listProvidersCalls int
}

func (s *fakeProviderStoreForModels) ListEnabledLLMModels(ctx context.Context, orgID model.OrgID) ([]model.LLMModel, error) {
	if s.enabledErr != nil {
		return nil, s.enabledErr
	}
	return s.enabledModels[string(orgID)], nil
}

// ListProviders returns one provider per provider of the enabled models.
func (s *fakeProviderStoreForModels) ListProviders(ctx context.Context, orgID model.OrgID) ([]model.Provider, error) {
	s.listProvidersCalls++
	if s.providersErr != nil {
		return nil, s.providersErr
	}
	var providers []model.Provider
	for _, m := range s.enabledModels[string(orgID)] {
		currency, ok := s.currencies[m.ProviderID()]
		if !ok {
			currency = "EUR"
		}
		p := model.NewProvider(orgID, "p", "openai", "", "", currency)
		p.SetID(m.ProviderID())
		providers = append(providers, p)
	}
	return providers, nil
}

// fakeVirtualModelStoreForModels exposes only ListVirtualModels; the rest
// panic loudly.
type fakeVirtualModelStoreForModels struct {
	port.VirtualModelStore
	models map[string][]model.VirtualModel
}

func (s *fakeVirtualModelStoreForModels) ListVirtualModels(ctx context.Context, orgID model.OrgID) ([]model.VirtualModel, error) {
	return s.models[string(orgID)], nil
}

// TestHandleModels_LeavesOutUnpublishedModels pins that a model off the API,
// LLM or virtual, is not listed, even to a caller who may use every model
// (#329).
func TestHandleModels_LeavesOutUnpublishedModels(t *testing.T) {
	org := model.NewOrganization(testTenantID, "acme", "ACME", "")
	shown := model.NewLLMModel(model.NewProviderID(), org.ID(), "gpt-4o", "openai/gpt-4o", "", 100, 200)
	hidden := model.NewLLMModel(model.NewProviderID(), org.ID(), "raw", "openai/raw", "", 100, 200)
	hidden.SetPublished(false)
	shownVM := model.NewVirtualModel(org.ID(), "assistant", "")
	hiddenVM := model.NewVirtualModel(org.ID(), "building-block", "")
	hiddenVM.SetPublished(false)

	h := api.NewHandler(
		&fakeProviderStoreForModels{enabledModels: map[string][]model.LLMModel{string(org.ID()): {shown, hidden}}},
		&fakeOrgStoreForModels{orgsByID: map[string]model.Organization{string(org.ID()): org}},
		&fakeVirtualModelStoreForModels{models: map[string][]model.VirtualModel{string(org.ID()): {shownVM, hiddenVM}}},
		nil, nil, nil, nil, nil)

	user := model.NewUser(testTenantID, "oidc", "alice", "alice@example.com", "Alice", true, "user")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/models", nil)
	ctx := authn.SetContextUser(req.Context(), &authn.User{Provider: "oidc", Subject: "alice", OrgID: string(org.ID()), TokenID: "tok", TenantID: string(testTenantID)})
	ctx = httpCtx.SetUser(ctx, user)
	ctx = httpCtx.SetPermissionResolver(ctx, func(context.Context, model.OrgID) (rbac.PermissionSet, error) {
		return rbac.NewPermissionSet([]string{string(rbac.PermModelUseOrg), string(rbac.PermModelUseVirtual)}, nil), nil
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(ctx))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	got := make([]string, 0, len(resp.Data))
	for _, m := range resp.Data {
		got = append(got, m.ID)
	}
	slices.Sort(got)
	if want := []string{"acme/assistant", "acme/gpt-4o"}; !slices.Equal(got, want) {
		t.Fatalf("unexpected model set\nwant: %v\ngot:  %v", want, got)
	}
}

// TestHandleModels_VirtualModelsOnly pins that a tenant exposing only its
// virtual models lists none of its LLM models (#328).
func TestHandleModels_VirtualModelsOnly(t *testing.T) {
	org := model.NewOrganization(testTenantID, "acme", "ACME", "")
	llm := model.NewLLMModel(model.NewProviderID(), org.ID(), "gpt-4o", "openai/gpt-4o", "", 100, 200)
	vm := model.NewVirtualModel(org.ID(), "assistant", "")

	h := api.NewHandler(
		&fakeProviderStoreForModels{enabledModels: map[string][]model.LLMModel{string(org.ID()): {llm}}},
		&fakeOrgStoreForModels{orgsByID: map[string]model.Organization{string(org.ID()): org}},
		&fakeVirtualModelStoreForModels{models: map[string][]model.VirtualModel{string(org.ID()): {vm}}},
		nil, nil, nil, nil, nil)

	user := model.NewUser(testTenantID, "oidc", "alice", "alice@example.com", "Alice", true, "user")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/models", nil)
	ctx := authn.SetContextUser(req.Context(), &authn.User{Provider: "oidc", Subject: "alice", OrgID: string(org.ID()), TokenID: "tok", TenantID: string(testTenantID)})
	ctx = httpCtx.SetUser(ctx, user)
	ctx = httpCtx.SetPermissionResolver(ctx, func(context.Context, model.OrgID) (rbac.PermissionSet, error) {
		return rbac.NewPermissionSet([]string{string(rbac.PermModelUseOrg), string(rbac.PermModelUseVirtual)}, nil), nil
	})
	ctx = httpCtx.SetTenantSettingsResolver(ctx, func(context.Context) (model.TenantSettings, error) {
		return model.TenantSettings{VirtualModelsOnly: true}, nil
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(ctx))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Data) != 1 || resp.Data[0].ID != "acme/assistant" {
		t.Fatalf("models = %+v, want the virtual model only", resp.Data)
	}
}
