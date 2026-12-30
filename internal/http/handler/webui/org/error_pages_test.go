package org

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	_ "github.com/ncruces/go-sqlite3/embed"
	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

// console is the organization console on a real store, behind its own routes:
// the shell of its pages only swaps #content, so an error without it blanks
// the page.
type console struct {
	handler    *Handler
	store      *xologorm.Store
	tenant     model.Tenant
	owner      model.User
	org        model.Organization
	membership model.Membership
	role       model.Role
	team       model.Team
	app        model.Application
	invite     model.InviteToken
	perms      rbac.PermissionSet
	// broken makes every statement fail but the lookup of the organization.
	broken bool
}

func newConsole(t *testing.T) *console {
	t.Helper()
	ctx := context.Background()
	db, err := gorm.Open(gormlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	c := &console{store: xologorm.NewStore(db), perms: rbac.OwnerPermissionSet()}
	c.tenant = model.NewTenant("tenant", "Tenant", "")
	require.NoError(t, c.store.CreateTenant(ctx, c.tenant))
	c.owner, err = c.store.FindOrCreateUser(ctx, c.tenant.ID(), "test", "owner")
	require.NoError(t, err)

	c.org, c.membership, c.role, c.team, c.app, c.invite = c.createOrg(t, "acme")

	fail := func(tx *gorm.DB) {
		if c.broken && tx.Statement.Table != "organizations" {
			_ = tx.AddError(errors.New("store down"))
		}
	}
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:broken", fail))
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:broken", fail))
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:broken", fail))
	require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register("test:broken", fail))

	s := c.store
	c.handler = NewHandler(s, s, s, s, s, s, s, service.NewInvitationService(s), s, s, nil, s, s, "",
		nil, nil, s, s, s, s, 0, 0)
	c.handler.SetTeams(s)
	c.handler.SetBudgetTransactions(s)
	return c
}

func (c *console) createOrg(t *testing.T, slug string) (model.Organization, model.Membership, model.Role, model.Team, model.Application, model.InviteToken) {
	t.Helper()
	ctx := context.Background()
	org := model.NewOrganization(c.tenant.ID(), slug, slug, "")
	require.NoError(t, c.store.CreateOrg(ctx, org))
	require.NoError(t, c.store.EnsureBuiltinRoles(ctx, org.ID()))
	membership := model.NewMembership(c.owner.ID(), org.ID())
	require.NoError(t, c.store.AddMember(ctx, membership))
	require.NoError(t, c.store.SetMembershipRoles(ctx, membership.ID(), []model.RoleID{c.builtinRole(t, org, model.BuiltinKindOwner).ID()}))
	role := model.NewRole(org.ID(), "Custom", "")
	require.NoError(t, c.store.CreateRole(ctx, role))
	team := model.NewTeam(org.ID(), "team", "Team", "")
	require.NoError(t, c.store.CreateTeam(ctx, team))
	app := model.NewApplication(org.ID(), "App", "", true)
	require.NoError(t, c.store.CreateApplication(ctx, app))
	invite := model.NewInviteToken(org.ID(), model.RoleMember, nil, nil, nil, c.owner.ID())
	require.NoError(t, c.store.CreateInvite(ctx, invite))
	return org, membership, role, team, app, invite
}

func (c *console) builtinRole(t *testing.T, org model.Organization, kind string) model.Role {
	t.Helper()
	roles, err := c.store.ListOrgRoles(context.Background(), org.ID())
	require.NoError(t, err)
	for _, role := range roles {
		if role.BuiltinKind() == kind {
			return role
		}
	}
	t.Fatalf("no builtin role %q", kind)
	return nil
}

func (c *console) do(method, target string, form url.Values) *httptest.ResponseRecorder {
	return c.doRaw(method, target, form.Encode())
}

func (c *console) doRaw(method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ctx := httpCtx.SetBaseURL(httpCtx.SetTenant(req.Context(), c.tenant), "http://xolo.test")
	ctx = httpCtx.SetUser(ctx, c.owner)
	ctx = httpCtx.SetPermissionResolver(ctx, func(context.Context, model.OrgID) (rbac.PermissionSet, error) {
		return c.perms, nil
	})
	rec := httptest.NewRecorder()
	c.handler.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

func requireErrorPage(t *testing.T, rec *httptest.ResponseRecorder, status int, message string) {
	t.Helper()
	require.Equal(t, status, rec.Code, rec.Body.String())
	require.Contains(t, rec.Header().Get("Content-Type"), "text/html")
	require.Contains(t, rec.Body.String(), `id="content"`)
	require.Contains(t, rec.Body.String(), message)
}

const (
	messageNotFound  = "Cette page ou cette ressource n&#39;existe pas"
	messageForbidden = "Vous n&#39;avez pas les permissions nécessaires"
	messageInternal  = "Une erreur interne est survenue"
	messageInvalid   = "Le formulaire n&#39;a pas pu être lu"
)

func TestConsoleErrorsCarryTheContent(t *testing.T) {
	c := newConsole(t)
	_, foreignMembership, foreignRole, foreignTeam, foreignApp, foreignInvite := c.createOrg(t, "other")

	type route struct{ method, path string }
	form := url.Values{
		"name": {"Name"}, "slug": {"slug"}, "label": {"Key"}, "status": {"suspended"},
		"permission": {string(rbac.PermUsageRead)}, "role": {model.RoleMember},
		"membership_id": {string(c.membership.ID())},
	}
	org := []route{
		{"GET", "roles"}, {"GET", "roles/new"}, {"POST", "roles"},
		{"GET", "members"},
		{"GET", "teams"}, {"GET", "teams/new"}, {"POST", "teams"},
		{"GET", "invites"}, {"GET", "invites/new"}, {"POST", "invites"},
		{"GET", "applications"}, {"GET", "applications/new"}, {"POST", "applications"},
	}
	resources := func(role model.Role, membership model.Membership, team model.Team, app model.Application, invite model.InviteToken) []route {
		r, m, tm, a, i := string(role.ID()), string(membership.ID()), string(team.ID()), string(app.ID()), string(invite.ID())
		return []route{
			{"GET", "roles/" + r + "/edit"}, {"POST", "roles/" + r + "/edit"},
			{"POST", "roles/" + r + "/permissions"}, {"DELETE", "roles/" + r},
			{"GET", "members/" + m + "/edit"}, {"POST", "members/" + m + "/edit"}, {"DELETE", "members/" + m},
			{"GET", "teams/" + tm}, {"POST", "teams/" + tm + "/edit"}, {"POST", "teams/" + tm + "/delete"},
			{"POST", "teams/" + tm + "/status"}, {"POST", "teams/" + tm + "/budget"}, {"POST", "teams/" + tm + "/members"},
			{"GET", "teams/" + tm + "/members/" + m}, {"POST", "teams/" + tm + "/members/" + m},
			{"POST", "teams/" + tm + "/members/" + m + "/budget"}, {"POST", "teams/" + tm + "/members/" + m + "/status"},
			{"DELETE", "teams/" + tm + "/members/" + m},
			{"DELETE", "invites/" + i}, {"DELETE", "invites/" + i + "/delete"},
			{"GET", "applications/" + a + "/edit"}, {"POST", "applications/" + a + "/edit"},
			{"POST", "applications/" + a + "/delete"}, {"POST", "applications/" + a + "/tokens"},
			{"POST", "applications/" + a + "/tokens/unknown/delete"},
		}
	}
	own := resources(c.role, c.membership, c.team, c.app, c.invite)
	all := append(append([]route{}, org...), own...)

	for _, r := range all {
		t.Run("unknown organization "+r.method+" "+r.path, func(t *testing.T) {
			requireErrorPage(t, c.do(r.method, "/missing/admin/"+r.path, form), http.StatusNotFound, messageNotFound)
		})
	}
	for _, r := range resources(foreignRole, foreignMembership, foreignTeam, foreignApp, foreignInvite) {
		t.Run("foreign resource "+r.method+" "+r.path, func(t *testing.T) {
			requireErrorPage(t, c.do(r.method, "/acme/admin/"+r.path, form), http.StatusNotFound, messageNotFound)
		})
	}
	t.Run("refused", func(t *testing.T) {
		c.perms = rbac.NewPermissionSet(nil, nil)
		defer func() { c.perms = rbac.OwnerPermissionSet() }()
		for _, r := range all {
			t.Run(r.method+" "+r.path, func(t *testing.T) {
				requireErrorPage(t, c.do(r.method, "/acme/admin/"+r.path, form), http.StatusForbidden, messageForbidden)
			})
		}
	})
	t.Run("store down", func(t *testing.T) {
		c.broken = true
		defer func() { c.broken = false }()
		for _, r := range all {
			switch r.path {
			case "roles/new", "teams/new": // they read nothing but the organization
				continue
			}
			t.Run(r.method+" "+r.path, func(t *testing.T) {
				requireErrorPage(t, c.do(r.method, "/acme/admin/"+r.path, form), http.StatusInternalServerError, messageInternal)
			})
		}
	})
	t.Run("unknown organization of a provider import", func(t *testing.T) {
		requireErrorPage(t, c.do("GET", "/missing/admin/providers/import", nil), http.StatusNotFound, messageNotFound)
	})
	t.Run("unknown token", func(t *testing.T) {
		requireErrorPage(t, c.do("POST", "/acme/admin/applications/"+string(c.app.ID())+"/tokens/unknown/delete", nil), http.StatusNotFound, messageNotFound)
	})
	t.Run("value no page offers", func(t *testing.T) {
		for path, form := range map[string]url.Values{
			"roles/" + string(c.role.ID()) + "/permissions": {"permission": {"unknown"}},
			"teams/" + string(c.team.ID()) + "/status":      {"status": {"unknown"}},
			"teams/" + string(c.team.ID()) + "/budget":      {"cascade": {"unknown"}},
		} {
			requireErrorPage(t, c.do("POST", "/acme/admin/"+path, form), http.StatusBadRequest, messageInvalid)
		}
	})
}

// A lookup of the organization that fails is not an unknown organization.
func TestConsoleOrganizationLookupFailureAnswers500(t *testing.T) {
	c := newConsole(t)
	c.handler.orgStore = brokenOrgStore{c.store}
	for _, path := range []string{"roles", "members", "teams", "invites", "applications", "providers/import"} {
		requireErrorPage(t, c.do("GET", "/acme/admin/"+path, nil), http.StatusInternalServerError, messageInternal)
	}
	requireErrorPage(t, c.do("GET", "/acme/events", nil), http.StatusInternalServerError, messageInternal)
}

type brokenOrgStore struct{ port.OrgStore }

func (brokenOrgStore) GetOrgBySlug(context.Context, model.TenantID, string) (model.Organization, error) {
	return nil, errors.New("store down")
}

func TestApplicationFormKeepsWhatWasTyped(t *testing.T) {
	c := newConsole(t)
	form := url.Values{"description": {"Nightly batch"}, "roles": {string(c.role.ID())}, "team_id": {string(c.team.ID())}}

	rec := c.do("POST", "/acme/admin/applications", form)
	requireErrorPage(t, rec, http.StatusUnprocessableEntity, "Le nom de l&#39;application est requis.")
	require.Contains(t, rec.Body.String(), `value="Nightly batch"`)
	require.Regexp(t, `(?s)<input[^>]*value="`+string(c.role.ID())+`"[^>]*checked`, rec.Body.String())

	form.Set("name", "Batch")
	form.Set("team_id", "unknown")
	rec = c.do("POST", "/acme/admin/applications", form)
	requireErrorPage(t, rec, http.StatusUnprocessableEntity, "L&#39;équipe sélectionnée n&#39;existe plus")
	require.Contains(t, rec.Body.String(), `value="Batch"`)

	apps, err := c.store.QueryApplications(context.Background(), c.org.ID())
	require.NoError(t, err)
	require.Len(t, apps, 1, "a refused form creates nothing")

	edit := "/acme/admin/applications/" + string(c.app.ID())
	requireErrorPage(t, c.do("POST", edit+"/edit", form), http.StatusUnprocessableEntity, "L&#39;équipe sélectionnée n&#39;existe plus")
	requireErrorPage(t, c.do("POST", edit+"/tokens", nil), http.StatusUnprocessableEntity, "Le libellé de la clé est requis.")
	require.Equal(t, http.StatusOK, c.do("GET", edit+"/edit", nil).Code)
	require.Equal(t, http.StatusOK, c.do("GET", "/acme/admin/applications/new", nil).Code)
}

func TestLastOwnerIsRefusedOnTheMemberForm(t *testing.T) {
	c := newConsole(t)
	path := "/acme/admin/members/" + string(c.membership.ID()) + "/edit"
	rec := c.do("POST", path, url.Values{"roles": {string(c.role.ID())}})
	requireErrorPage(t, rec, http.StatusUnprocessableEntity, "Impossible de retirer le dernier propriétaire")
	require.Contains(t, rec.Body.String(), "/acme/admin/members")
	require.Regexp(t, `(?s)<input[^>]*value="`+string(c.role.ID())+`"[^>]*checked`, rec.Body.String())
	require.Equal(t, http.StatusOK, c.do("GET", path, nil).Code)
}

func TestProtectedRoleIsRefusedWithTheWayBack(t *testing.T) {
	c := newConsole(t)
	owner := "/acme/admin/roles/" + string(c.builtinRole(t, c.org, model.BuiltinKindOwner).ID())
	for _, r := range []struct{ method, path, message string }{
		{"POST", owner + "/edit", "Ce rôle ne peut pas être modifié"},
		{"POST", owner + "/permissions", "Ce rôle ne peut pas être modifié"},
		{"DELETE", owner, "Ce rôle ne peut pas être supprimé"},
	} {
		rec := c.do(r.method, r.path, nil)
		requireErrorPage(t, rec, http.StatusBadRequest, r.message)
		require.Contains(t, rec.Body.String(), `/orgs/acme/admin/roles"`)
	}
}

func TestInvitationMistakesStayOnTheForm(t *testing.T) {
	c := newConsole(t)
	valid := url.Values{
		"invitee_email": {"guest@example.test"}, "max_uses": {"3"},
		"role": {string(c.role.ID())}, "team_id": {string(c.team.ID())},
	}
	for field, tc := range map[string]struct{ value, message string }{
		"invitee_email": {"not-an-address", "L&#39;adresse email de l&#39;invité n&#39;est pas valide."},
		"expires_at":    {"2000-01-01", "La date d&#39;expiration doit être une date à venir."},
		"max_uses":      {"0", "doit être un nombre entier supérieur à zéro."},
		"role":          {"unknown", "Le rôle sélectionné n&#39;existe plus"},
		"team_id":       {"unknown", "L&#39;équipe sélectionnée n&#39;existe plus"},
	} {
		t.Run(field, func(t *testing.T) {
			form := url.Values{}
			for name, values := range valid {
				form[name] = values
			}
			form.Set(field, tc.value)
			rec := c.do("POST", "/acme/admin/invites", form)
			requireErrorPage(t, rec, http.StatusUnprocessableEntity, tc.message)
			if field != "invitee_email" {
				require.Contains(t, rec.Body.String(), `value="guest@example.test"`)
			}
			if field != "role" {
				require.Regexp(t, `data-tui-selectbox-value="`+string(c.role.ID())+`"[^>]*data-tui-selectbox-selected="true"`, rec.Body.String())
			}
		})
	}
	require.Equal(t, http.StatusOK, c.do("GET", "/acme/admin/invites/new", nil).Code)
	require.Equal(t, http.StatusSeeOther, c.do("POST", "/acme/admin/invites", valid).Code)
}

// The refusal names the organization, not the role that was selected.
func TestInvitationToAnInactiveOrganization(t *testing.T) {
	c := newConsole(t)
	org := model.UpdateOrganization(model.NewOrganization(c.tenant.ID(), "closed", "Closed", ""), model.WithOrgActive(false))
	require.NoError(t, c.store.CreateOrg(context.Background(), org))
	require.NoError(t, c.store.EnsureBuiltinRoles(context.Background(), org.ID()))
	rec := c.do("POST", "/closed/admin/invites", url.Values{"role": {model.RoleMember}})
	requireErrorPage(t, rec, http.StatusUnprocessableEntity, "L&#39;organisation est inactive")
}
