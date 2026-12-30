package org

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xolo-gateway/xolo/internal/catalog"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/crypto"
)

// gateway is what an organization serves: a provider, a model, a virtual
// model, a middleware, and an alert on them.
type gateway struct {
	provider   model.Provider
	llm        model.LLMModel
	virtual    model.VirtualModel
	middleware model.Middleware
	alert      model.Alert
}

const gatewaySecretKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func (c *console) createGateway(t *testing.T, org model.Organization) gateway {
	t.Helper()
	ctx := context.Background()
	key, err := crypto.Encrypt(gatewaySecretKey, "key")
	require.NoError(t, err)
	g := gateway{provider: model.NewProvider(org.ID(), "Provider", "openai", "http://127.0.0.1:1", key, "EUR")}
	require.NoError(t, c.store.CreateProvider(ctx, g.provider))
	g.llm = model.NewLLMModel(g.provider.ID(), org.ID(), org.Slug()+"/model", "real", "", 0, 0)
	require.NoError(t, c.store.CreateLLMModel(ctx, g.llm))
	g.virtual = model.NewVirtualModel(org.ID(), "virtual", "")
	require.NoError(t, c.store.CreateVirtualModel(ctx, g.virtual))
	g.middleware = model.NewMiddleware(org.ID(), "Middleware", "")
	require.NoError(t, c.store.CreateMiddleware(ctx, g.middleware))
	g.alert = model.NewAlert(org.ID(), c.owner.ID(), "Alert", model.WithAlertScope(model.AlertScopeOrg))
	require.NoError(t, c.store.CreateAlert(ctx, g.alert))
	return g
}

func TestGatewayErrorsCarryTheContent(t *testing.T) {
	c := newConsole(t)
	c.handler.secretKey = gatewaySecretKey
	c.handler.SetCatalogOrigins(c.store)
	otherOrg, otherMembership, _, _, otherApp, _ := c.createOrg(t, "other")
	own, foreign := c.createGateway(t, c.org), c.createGateway(t, otherOrg)

	type route struct{ method, path string }
	form := url.Values{"name": {"Name"}, "api_key": {"key"}, "provider_type": {"openai"}, "currency": {"EUR"},
		"proxy_name": {"acme/new"}, "real_model": {"real"}, "query": {""}, "window": {"1h"}, "comparator": {string(model.ComparatorGT)}, "threshold": {"1"}}
	org := []route{
		{"GET", "admin/providers"}, {"GET", "admin/providers/new"}, {"POST", "admin/providers"},
		{"GET", "admin/providers/import"}, {"POST", "admin/providers/import"},
		{"GET", "admin/providers/catalog"}, {"POST", "admin/providers/catalog"},
		{"GET", "admin/quota"}, {"POST", "admin/quota"},
		{"GET", "admin/settings"}, {"POST", "admin/settings"},
		{"GET", "admin/virtual-models"}, {"GET", "admin/virtual-models/new"}, {"POST", "admin/virtual-models"},
		{"GET", "admin/middlewares"}, {"GET", "admin/middlewares/new"}, {"POST", "admin/middlewares"},
		{"GET", "events/alerts"}, {"GET", "events/alerts/new"}, {"POST", "events/alerts"},
	}
	resources := func(g gateway, membership model.Membership, app model.Application) []route {
		p, v := "admin/providers/"+string(g.provider.ID()), "admin/virtual-models/"+string(g.virtual.ID())
		m, mw := p+"/models/"+string(g.llm.ID()), "admin/middlewares/"+string(g.middleware.ID())
		member, alert := "admin/members/"+string(membership.ID())+"/quota", "events/alerts/"+string(g.alert.ID())
		quota := "admin/applications/" + string(app.ID()) + "/quota"
		return []route{
			{"GET", p + "/edit"}, {"POST", p + "/edit"}, {"DELETE", p}, {"POST", p + "/test"}, {"GET", p + "/export"},
			{"GET", p + "/import"}, {"POST", p + "/import"}, {"GET", p + "/catalog"}, {"POST", p + "/catalog"},
			{"GET", p + "/models"}, {"GET", p + "/models/new"}, {"POST", p + "/models"},
			{"GET", p + "/models/import"}, {"POST", p + "/models/import"}, {"POST", p + "/models/import/preview"},
			{"GET", m + "/edit"}, {"POST", m + "/edit"}, {"DELETE", m},
			{"POST", m + "/catalog/accept"}, {"POST", m + "/catalog/detach"},
			{"GET", v + "/edit"}, {"POST", v + "/edit"}, {"DELETE", v}, {"GET", v + "/pipeline"},
			{"GET", mw + "/edit"}, {"POST", mw + "/edit"}, {"POST", mw + "/toggle"}, {"DELETE", mw}, {"GET", mw + "/pipeline"},
			{"GET", member}, {"POST", member}, {"GET", member + "/out-of-team"}, {"POST", member + "/out-of-team"},
			{"GET", quota}, {"POST", quota},
			{"GET", alert + "/edit"}, {"POST", alert + "/edit"}, {"POST", alert + "/delete"},
		}
	}
	ownRoutes := resources(own, c.membership, c.app)
	all := append(append([]route{}, org...), ownRoutes...)

	for _, r := range all {
		t.Run("unknown organization "+r.method+" "+r.path, func(t *testing.T) {
			requireErrorPage(t, c.do(r.method, "/missing/"+r.path, form), http.StatusNotFound, messageNotFound)
		})
	}
	for _, r := range resources(foreign, otherMembership, otherApp) {
		t.Run("foreign resource "+r.method+" "+r.path, func(t *testing.T) {
			requireErrorPage(t, c.do(r.method, "/acme/"+r.path, form), http.StatusNotFound, messageNotFound)
		})
	}
	t.Run("refused", func(t *testing.T) {
		c.perms = rbac.NewPermissionSet(nil, nil)
		defer func() { c.perms = rbac.OwnerPermissionSet() }()
		for _, r := range all {
			t.Run(r.method+" "+r.path, func(t *testing.T) {
				requireErrorPage(t, c.do(r.method, "/acme/"+r.path, form), http.StatusForbidden, messageForbidden)
			})
		}
	})
	t.Run("store down", func(t *testing.T) {
		c.broken = true
		defer func() { c.broken = false }()
		for _, r := range ownRoutes {
			t.Run(r.method+" "+r.path, func(t *testing.T) {
				requireErrorPage(t, c.do(r.method, "/acme/"+r.path, form), http.StatusInternalServerError, messageInternal)
			})
		}
		for _, r := range []route{
			{"GET", "admin/providers"}, {"POST", "admin/providers"}, {"POST", "admin/quota"}, {"POST", "admin/settings"},
			{"GET", "admin/virtual-models"}, {"GET", "admin/middlewares"}, {"GET", "events/alerts"}, {"POST", "events/alerts"},
		} {
			t.Run(r.method+" "+r.path, func(t *testing.T) {
				requireErrorPage(t, c.do(r.method, "/acme/"+r.path, form), http.StatusInternalServerError, messageInternal)
			})
		}
	})
	t.Run("value no page offers", func(t *testing.T) {
		requireErrorPage(t, c.do("POST", "/acme/admin/quota", url.Values{"cascade": {"unknown"}}), http.StatusBadRequest, messageInvalid)
	})
}

func TestUnreadableFormsCarryTheContent(t *testing.T) {
	c := newConsole(t)
	c.handler.SetCatalog(catalog.NewStaticSource(testCatalogRelease(t)))
	g := c.createGateway(t, c.org)
	provider := "admin/providers/" + string(g.provider.ID())
	for _, path := range []string{
		"admin/providers", provider + "/edit", provider + "/models", provider + "/models/" + string(g.llm.ID()) + "/edit",
		provider + "/models/import", provider + "/models/import/preview", "admin/providers/catalog", provider + "/catalog",
		"admin/virtual-models", "admin/virtual-models/" + string(g.virtual.ID()) + "/edit",
		"admin/middlewares", "admin/middlewares/" + string(g.middleware.ID()) + "/edit", "admin/middlewares/" + string(g.middleware.ID()) + "/toggle",
		"admin/quota", "admin/members/" + string(c.membership.ID()) + "/quota", "admin/members/" + string(c.membership.ID()) + "/quota/out-of-team",
		"admin/applications/" + string(c.app.ID()) + "/quota", "admin/settings",
		"events/alerts", "events/alerts/" + string(g.alert.ID()) + "/edit",
	} {
		t.Run(path, func(t *testing.T) {
			requireErrorPage(t, c.doRaw("POST", "/acme/"+path, "name=%zz"), http.StatusBadRequest, messageInvalid)
		})
	}
}

func TestBlankNamesAreRefusedOnTheForm(t *testing.T) {
	c := newConsole(t)
	g := c.createGateway(t, c.org)
	ctx := context.Background()
	for _, name := range []string{"", "  "} {
		rec := c.do("POST", "/acme/admin/middlewares", url.Values{"name": {name}, "description": {"Masks names"}})
		requireErrorPage(t, rec, http.StatusUnprocessableEntity, "Le nom est obligatoire.")
		require.Contains(t, rec.Body.String(), "Masks names")

		rec = c.do("POST", "/acme/admin/middlewares/"+string(g.middleware.ID())+"/edit", url.Values{
			"name": {name}, "description": {"Masks names"}, "priority": {"42"}})
		requireErrorPage(t, rec, http.StatusUnprocessableEntity, "Le nom est obligatoire.")
		require.Contains(t, rec.Body.String(), "Masks names")
		require.Contains(t, rec.Body.String(), `value="42"`)

		requireErrorPage(t, c.do("POST", "/acme/admin/applications/"+string(c.app.ID())+"/edit", url.Values{"name": {name}}),
			http.StatusUnprocessableEntity, "Le nom de l&#39;application est requis.")

		alert := url.Values{"name": {name}, "description": {"Too slow"}, "window": {"1h"}, "comparator": {string(model.ComparatorGT)}, "threshold": {"1"}}
		for _, path := range []string{"/acme/events/alerts", "/acme/events/alerts/" + string(g.alert.ID()) + "/edit"} {
			rec = c.do("POST", path, alert)
			requireErrorPage(t, rec, http.StatusUnprocessableEntity, "Le nom est obligatoire.")
			require.Contains(t, rec.Body.String(), "Too slow")
		}

		// These two come back through a redirect to the page that shows the error.
		for _, path := range []string{"/acme/admin/virtual-models", "/acme/admin/virtual-models/" + string(g.virtual.ID()) + "/edit"} {
			rec = c.do("POST", path, url.Values{"name": {name}})
			require.Equal(t, http.StatusSeeOther, rec.Code)
			require.Contains(t, rec.Header().Get("Location"), "error=name_required")
		}
	}
	alerts, err := c.store.ListAlerts(ctx, c.org.ID())
	require.NoError(t, err)
	require.Len(t, alerts, 1)
	require.Equal(t, "Alert", alerts[0].Name())
	virtuals, err := c.store.ListVirtualModels(ctx, c.org.ID())
	require.NoError(t, err)
	require.Len(t, virtuals, 1)
	require.Equal(t, "virtual", virtuals[0].Name())
	mws, err := c.store.ListMiddlewares(ctx, c.org.ID())
	require.NoError(t, err)
	require.Len(t, mws, 1)
	require.Equal(t, "Middleware", mws[0].Name())
	require.Empty(t, mws[0].Description())
	app, err := c.store.GetApplication(ctx, c.app.ID())
	require.NoError(t, err)
	require.Equal(t, "App", app.Name())

	rec := c.do("POST", "/acme/admin/middlewares/"+string(g.middleware.ID())+"/edit", url.Values{"name": {"Renamed"}, "priority": {"3"}})
	require.Equal(t, http.StatusSeeOther, rec.Code)
	stored, err := c.store.GetMiddlewareByID(ctx, g.middleware.ID())
	require.NoError(t, err)
	require.Equal(t, "Renamed", stored.Name())
	require.Equal(t, 3, stored.Priority())
}

func TestUsageAndEventsErrorsCarryTheContent(t *testing.T) {
	c := newConsole(t)
	paths := []string{"usage", "usage?format=csv", "usage/requests/unknown", "usage/failures/unknown",
		"usage/requests/unknown/graph", "usage/failures/unknown/graph", "events", "events/incidents"}
	for _, path := range paths {
		t.Run("unknown organization "+path, func(t *testing.T) {
			requireErrorPage(t, c.do("GET", "/missing/"+path, nil), http.StatusNotFound, messageNotFound)
		})
	}
	for _, path := range paths[2:6] {
		t.Run("unknown request "+path, func(t *testing.T) {
			requireErrorPage(t, c.do("GET", "/acme/"+path, nil), http.StatusNotFound, messageNotFound)
		})
	}
	c.perms = rbac.NewPermissionSet(nil, nil)
	for _, path := range paths[:6] {
		t.Run("refused "+path, func(t *testing.T) {
			requireErrorPage(t, c.do("GET", "/acme/"+path, nil), http.StatusForbidden, messageForbidden)
		})
	}
	c.perms = rbac.OwnerPermissionSet()
	c.broken = true
	for _, path := range paths {
		t.Run("store down "+path, func(t *testing.T) {
			requireErrorPage(t, c.do("GET", "/acme/"+path, nil), http.StatusInternalServerError, messageInternal)
		})
	}
}
