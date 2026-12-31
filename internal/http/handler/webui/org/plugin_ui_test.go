package org

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/i18n"
	"github.com/xolo-gateway/xolo/internal/plugin"
	"golang.org/x/text/language"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

type pluginUIPorts struct {
	pluginManagerIface
	port   uint32
	grants *[]plugin.ScopeGrant
}

func (p pluginUIPorts) HTTPPort(string) uint32 { return p.port }

func (p pluginUIPorts) GrantUI(_ string, grant plugin.ScopeGrant) (uint32, string, func()) {
	*p.grants = append(*p.grants, grant)
	return p.port, "granted-capability", func() {}
}

type pluginUIOrgStore struct {
	port.OrgStore
	org model.Organization
	err error
}

func (s pluginUIOrgStore) GetOrgBySlug(_ context.Context, tenant model.TenantID, slug string) (model.Organization, error) {
	if s.err != nil {
		return nil, s.err
	}
	if s.org.TenantID() != tenant || s.org.Slug() != slug {
		return nil, port.ErrNotFound
	}
	return s.org, nil
}

func TestPluginUITrustedContext(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/config", r.URL.Path)
		_ = json.NewEncoder(w).Encode(r.Header)
	}))
	defer upstream.Close()
	_, portString, err := net.SplitHostPort(upstream.Listener.Addr().String())
	require.NoError(t, err)
	portNum, err := strconv.Atoi(portString)
	require.NoError(t, err)
	locales, err := i18n.Load()
	require.NoError(t, err)
	tenant := model.NewTenant("tenant", "Tenant", "")
	user := model.NewUser(tenant.ID(), "test", "user", "u@test", "User", true, "admin")
	organization := model.NewOrganization(tenant.ID(), "org", "Org", "")
	var grants []plugin.ScopeGrant
	h := &Handler{pluginManager: pluginUIPorts{port: uint32(portNum), grants: &grants}, orgStore: pluginUIOrgStore{org: organization}}
	for _, node := range []string{"", "unsaved-node"} {
		t.Run("node="+node, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/?nodeId="+node, nil)
			req.SetPathValue("pluginName", "pseudonymizer")
			req.SetPathValue("orgSlug", "org")
			req.SetPathValue("uiPath", "config")
			for _, key := range []string{"X-Xolo-Org-Id", "X-Xolo-Secret-Scope-Id", "X-Xolo-User-Id", "X-Xolo-Node-Id", "X-Xolo-Plugin-Base-Path", "X-Xolo-Public-Base-URL", "X-Xolo-Locale", "X-Xolo-Host-Capability", "X-Xolo-Untrusted"} {
				req.Header.Set(key, "forged")
			}
			// Rewrite must also survive malicious hop-by-hop header names.
			req.Header.Set("Connection", "X-Xolo-Secret-Scope-Id, X-Xolo-Node-Id")
			ctx := httpCtx.SetBaseURL(httpCtx.SetUser(httpCtx.SetTenant(req.Context(), tenant), user), "https://tenant.example.test")
			ctx = locales.WithLanguage(ctx, language.Spanish)
			rec := httptest.NewRecorder()
			h.servePluginUI(rec, req.WithContext(ctx))
			require.Equal(t, http.StatusOK, rec.Code)
			var headers http.Header
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &headers))
			require.Equal(t, string(organization.ID()), headers.Get("X-Xolo-Secret-Scope-Id"))
			require.Equal(t, string(organization.ID()), headers.Get("X-Xolo-Org-Id"))
			require.Equal(t, string(user.ID()), headers.Get("X-Xolo-User-Id"))
			require.Equal(t, node, headers.Get("X-Xolo-Node-Id"))
			require.Equal(t, "https://tenant.example.test", headers.Get("X-Xolo-Public-Base-URL"))
			require.Equal(t, "es", headers.Get("X-Xolo-Locale"))
			require.NotEqual(t, "forged", headers.Get("X-Xolo-Plugin-Base-Path"))
			require.Empty(t, headers.Get("X-Xolo-Untrusted"))
			// The plugin reaches the host for this organization and this
			// user only; a platform admin edits both pipeline families.
			require.Equal(t, "granted-capability", headers.Get("X-Xolo-Host-Capability"))
			require.Equal(t, plugin.ScopeGrant{
				OrgID:            string(organization.ID()),
				UserID:           string(user.ID()),
				SecretScopes:     []string{string(organization.ID()), "~:" + string(user.ID())},
				ConfigScopes:     []string{string(organization.ID())},
				PipelineFamilies: []string{model.FamilyVirtualModel, model.FamilyMiddleware},
			}, grants[len(grants)-1])
		})
	}
	// A platform admin from another tenant cannot configure a personal/org node.
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.SetPathValue("pluginName", "pseudonymizer")
	req.SetPathValue("orgSlug", "org")
	ctx := httpCtx.SetBaseURL(httpCtx.SetUser(httpCtx.SetTenant(req.Context(), model.NewTenant("other", "Other", "")), user), "https://tenant.example.test")
	rec := httptest.NewRecorder()
	h.servePluginUI(rec, req.WithContext(ctx))
	require.Equal(t, http.StatusNotFound, rec.Code)
}

// TestPluginUIRouteAcceptsEitherPipelineEditor pins the permission of the
// iframe route to the one of its config handoff (rbac.PluginUIPermissions):
// the editor of either pipeline kind opens it, a reader does not. The grant
// carries the pipeline families the member may edit, which the node secrets
// the UI writes are held to (#373).
func TestPluginUIRouteAcceptsEitherPipelineEditor(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer upstream.Close()
	_, portString, err := net.SplitHostPort(upstream.Listener.Addr().String())
	require.NoError(t, err)
	portNum, err := strconv.Atoi(portString)
	require.NoError(t, err)

	tenant := model.NewTenant("tenant", "Tenant", "")
	user := model.NewUser(tenant.ID(), "test", "member", "m@test", "Member", true, "user")
	organization := model.NewOrganization(tenant.ID(), "org", "Org", "")
	var grants []plugin.ScopeGrant
	h := NewHandler(pluginUIOrgStore{org: organization}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, "",
		pluginUIPorts{port: uint32(portNum), grants: &grants}, nil, nil, nil, nil, nil, 0, 0)

	both := []string{model.FamilyVirtualModel, model.FamilyMiddleware}
	for _, tc := range []struct {
		name     string
		set      rbac.PermissionSet
		status   int
		families []string
	}{
		{string(rbac.PermVirtualModelsWrite), rbac.NewPermissionSet([]string{string(rbac.PermVirtualModelsWrite)}, nil), http.StatusOK, []string{model.FamilyVirtualModel}},
		{string(rbac.PermMiddlewaresWrite), rbac.NewPermissionSet([]string{string(rbac.PermMiddlewaresWrite)}, nil), http.StatusOK, []string{model.FamilyMiddleware}},
		{"both editors", rbac.NewPermissionSet([]string{string(rbac.PermVirtualModelsWrite), string(rbac.PermMiddlewaresWrite)}, nil), http.StatusOK, both},
		{"owner", rbac.OwnerPermissionSet(), http.StatusOK, both},
		{string(rbac.PermVirtualModelsRead), rbac.NewPermissionSet([]string{string(rbac.PermVirtualModelsRead)}, nil), http.StatusForbidden, nil},
		{string(rbac.PermMiddlewaresRead), rbac.NewPermissionSet([]string{string(rbac.PermMiddlewaresRead)}, nil), http.StatusForbidden, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			granted := len(grants)
			req := httptest.NewRequest(http.MethodGet, "/org/plugins/pseudonymizer/ui/config", nil)
			ctx := httpCtx.SetBaseURL(httpCtx.SetUser(httpCtx.SetTenant(req.Context(), tenant), user), "https://tenant.example.test")
			ctx = httpCtx.SetPermissionResolver(ctx, func(context.Context, model.OrgID) (rbac.PermissionSet, error) {
				return tc.set, nil
			})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req.WithContext(ctx))
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			if tc.families == nil {
				require.Len(t, grants, granted, "no grant without a pipeline editor")
				return
			}
			require.Len(t, grants, granted+1)
			require.Equal(t, tc.families, grants[granted].PipelineFamilies)
		})
	}

	// Permissions that cannot be resolved answer 500, never a grant with
	// fewer families. The route guard resolves them first: the resolver
	// fails on its second call, the one that fills the grant.
	t.Run("permission lookup failure", func(t *testing.T) {
		granted, calls := len(grants), 0
		req := httptest.NewRequest(http.MethodGet, "/org/plugins/pseudonymizer/ui/config", nil)
		ctx := httpCtx.SetBaseURL(httpCtx.SetUser(httpCtx.SetTenant(req.Context(), tenant), user), "https://tenant.example.test")
		ctx = httpCtx.SetPermissionResolver(ctx, func(context.Context, model.OrgID) (rbac.PermissionSet, error) {
			calls++
			if calls > 1 {
				return rbac.PermissionSet{}, errors.New("store down")
			}
			return rbac.NewPermissionSet([]string{string(rbac.PermMiddlewaresWrite)}, nil), nil
		})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req.WithContext(ctx))
		require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
		require.Equal(t, 2, calls)
		require.Len(t, grants, granted, "no grant when the permissions are unknown")
	})

	// An unknown organization answers 404, as the other organization routes.
	t.Run("unknown organization", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/missing/plugins/pseudonymizer/ui/config", nil)
		ctx := httpCtx.SetBaseURL(httpCtx.SetUser(httpCtx.SetTenant(req.Context(), tenant), user), "https://tenant.example.test")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req.WithContext(ctx))
		require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	})
}
