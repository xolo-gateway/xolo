package gorm_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	gormpkg "gorm.io/gorm"

	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui"
	"github.com/xolo-gateway/xolo/internal/http/middleware/memberships"
)

// With the teams owned by the control plane, their settings stay shared: the
// web form changes a team's models and middlewares, and leaves its name and
// slug, read-only, as they are. Locking the settings too locks the whole
// form.
func TestWebUITeamOwnership(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		base := newSeededStore(t, db)
		fixture := newOwnershipFixture(t, base)
		tenant, err := base.GetTenantByID(ctx, testTenantID)
		require.NoError(t, err)
		operator := model.NewUser(testTenantID, "oidc", "operator", "operator@example.test", "Operator", true, model.PlatformRoleUser, model.PlatformRoleAdmin)
		require.NoError(t, base.SaveUser(ctx, operator))
		org, err := base.GetOrgByID(ctx, fixture.org)
		require.NoError(t, err)
		provider := model.NewProvider(fixture.org, "OpenAI", "openai", "https://llm.example.test/v1", "ciphertext", "EUR")
		require.NoError(t, base.CreateProvider(ctx, provider))
		llm := model.NewLLMModel(provider.ID(), fixture.org, "gpt", "gpt", "", 0, 0)
		require.NoError(t, base.CreateLLMModel(ctx, llm))

		managed := model.OwnershipPolicy{
			model.FamilyTeam:           model.OwnerControlPlane,
			model.FamilyTeamMembership: model.OwnerControlPlane,
		}
		store := ownedStore(t, db, managed)
		// The control plane creates the team: its settings come with it,
		// whoever owns them.
		team := model.NewTeam(fixture.org, "support", "Support", "")
		require.NoError(t, store.CreateTeam(model.WithWriteAuthority(ctx, model.OwnerControlPlane), team))

		serve := func(store *xologorm.Store, policy model.OwnershipPolicy, method, path string, form url.Values) *httptest.ResponseRecorder {
			t.Helper()
			handler := memberships.Middleware(store, store)(webui.NewHandler(
				nil, store, store, store, store, store, store, store, store, store, service.NewInvitationService(store), store, store, nil, nil, store, scopeTestSecretKey,
				nil, nil, nil, store, store, store, store, 100, 100,
			).WithTeams(store).WithOwnership(policy))
			r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rctx := httpCtx.SetTenant(r.Context(), tenant)
			rctx = httpCtx.SetUser(rctx, operator)
			rctx = httpCtx.SetBaseURL(rctx, "https://gateway.test")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r.WithContext(rctx))
			return w
		}
		teamPath := "/orgs/" + org.Slug() + "/admin/teams/" + string(team.ID())

		// The page leaves the name read-only and says why.
		page := serve(store, managed, http.MethodGet, teamPath, nil)
		require.Equal(t, http.StatusOK, page.Code)
		require.Contains(t, page.Body.String(), "Géré par le système de pilotage, en lecture seule ici : le nom, l&#39;identifiant, le statut et la suppression de l&#39;équipe ; l&#39;ajout et la suspension de ses membres.")
		require.Regexp(t, `id="name"[^>]*disabled`, page.Body.String())

		// A browser does not send the disabled fields; a forged name is
		// ignored all the same.
		saved := serve(store, managed, http.MethodPost, teamPath+"/edit", url.Values{
			"name": {"Hijacked"}, "slug": {"hijacked"}, "description": {"Support desk"},
			"models": {"llm:" + string(llm.ID())},
		})
		require.Equal(t, http.StatusSeeOther, saved.Code, saved.Body.String())
		got, err := base.GetTeamByID(ctx, team.ID())
		require.NoError(t, err)
		require.Equal(t, "Support", got.Name())
		require.Equal(t, "support", got.Slug())
		require.Equal(t, "Support desk", got.Description())
		require.Equal(t, []model.ModelGrant{{ModelID: string(llm.ID()), Kind: "llm"}}, got.ModelGrants())

		// The members are the control plane's: a forged "add" of a member
		// already on the team is refused, their team roles kept.
		lead := model.NewRole(fixture.org, "Lead", "")
		lead.SetPermissions([]string{string(rbac.PermMembersWrite)})
		require.NoError(t, base.CreateRole(ctx, lead))
		orgMembers, _, err := base.ListOrgMembers(ctx, fixture.org, port.ListOrgMembersOptions{})
		require.NoError(t, err)
		require.NoError(t, store.SetTeamMember(model.WithWriteAuthority(ctx, model.OwnerControlPlane), team.ID(), orgMembers[0].ID(), []model.RoleID{lead.ID()}))
		readded := serve(store, managed, http.MethodPost, teamPath+"/members", url.Values{"membership_id": {string(orgMembers[0].ID())}})
		require.Equal(t, http.StatusForbidden, readded.Code)
		teamMembers, err := base.ListTeamMembers(ctx, team.ID())
		require.NoError(t, err)
		require.Len(t, teamMembers, 1)
		require.Equal(t, []model.RoleID{lead.ID()}, teamMembers[0].RoleIDs())

		// The settings locked, the team local: the name changes, a forged
		// description and grant are ignored.
		settingsOnly := model.OwnershipPolicy{model.FamilyTeamSettings: model.OwnerControlPlane}
		renamed := serve(ownedStore(t, db, settingsOnly), settingsOnly, http.MethodPost, teamPath+"/edit", url.Values{
			"name": {"Helpdesk"}, "slug": {"support"}, "description": {"Forged"}, "models": {},
		})
		require.Equal(t, http.StatusSeeOther, renamed.Code, renamed.Body.String())
		got, err = base.GetTeamByID(ctx, team.ID())
		require.NoError(t, err)
		require.Equal(t, "Helpdesk", got.Name())
		require.Equal(t, "Support desk", got.Description())
		require.Len(t, got.ModelGrants(), 1)

		// The settings locked too: the whole form is the control plane's.
		locked := model.OwnershipPolicy{
			model.FamilyTeam:           model.OwnerControlPlane,
			model.FamilyTeamSettings:   model.OwnerControlPlane,
			model.FamilyTeamMembership: model.OwnerControlPlane,
		}
		lockedStore := ownedStore(t, db, locked)
		refused := serve(lockedStore, locked, http.MethodPost, teamPath+"/edit", url.Values{"description": {"Changed"}})
		require.Equal(t, http.StatusForbidden, refused.Code)
		got, err = base.GetTeamByID(ctx, team.ID())
		require.NoError(t, err)
		require.Equal(t, "Support desk", got.Description())

		// The team is the control plane's to delete, its settings with it,
		// even when the web UI owns them; the web UI may not.
		deleted := serve(store, managed, http.MethodPost, teamPath+"/delete", nil)
		require.Equal(t, http.StatusForbidden, deleted.Code)
		require.NoError(t, store.DeleteTeam(model.WithWriteAuthority(ctx, model.OwnerControlPlane), team.ID()))
		_, err = base.GetTeamByID(ctx, team.ID())
		require.ErrorIs(t, err, port.ErrNotFound)
	})
}

// Under a policy splitting a team's families, the team's settings still come
// and go with it, and a member's roles with the member: the control plane
// owning the teams and their members creates a team, adds, removes a member
// holding team roles and deletes the team while the settings are the web
// UI's; the web UI changes the roles alone.
func TestTeamSettingsFollowTheirTeamAndMembers(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		base := newSeededStore(t, db)
		fixture := newOwnershipFixture(t, base)
		lead := model.NewRole(fixture.org, "Lead", "")
		lead.SetPermissions([]string{string(rbac.PermMembersWrite)})
		require.NoError(t, base.CreateRole(ctx, lead))
		memberships, _, err := base.ListOrgMembers(ctx, fixture.org, port.ListOrgMembersOptions{})
		require.NoError(t, err)
		require.NotEmpty(t, memberships)
		membership := memberships[0]

		split := model.OwnershipPolicy{
			model.FamilyTeam:           model.OwnerControlPlane,
			model.FamilyTeamMembership: model.OwnerControlPlane,
			model.FamilyTeamSettings:   model.OwnerLocal,
		}
		store := ownedStore(t, db, split)
		plane := model.WithWriteAuthority(ctx, model.OwnerControlPlane)
		local := model.WithWriteAuthority(ctx, model.OwnerLocal)

		team := model.NewTeam(fixture.org, "ops", "Ops", "")
		require.NoError(t, store.CreateTeam(plane, team))
		// The member arrives with a team role: the roles follow the member.
		require.NoError(t, store.SetTeamMember(plane, team.ID(), membership.ID(), []model.RoleID{lead.ID()}))
		// The roles alone are the web UI's, not the control plane's.
		require.ErrorIs(t, store.SetTeamMember(plane, team.ID(), membership.ID(), nil), port.ErrOwnershipDenied)
		require.NoError(t, store.SetTeamMember(local, team.ID(), membership.ID(), []model.RoleID{lead.ID()}))
		// The member leaves with their roles.
		require.NoError(t, store.RemoveTeamMember(plane, team.ID(), membership.ID()))
		require.ErrorIs(t, store.DeleteTeam(local, team.ID()), port.ErrOwnershipDenied)
		require.NoError(t, store.DeleteTeam(plane, team.ID()))
	})
}

// The mirror split: the settings are the control plane's, the members
// shared. The web UI adds a member with a team role, their roles coming with
// them, but may not change the roles of a member staying on the team.
func TestTeamMemberRolesFollowOnlyTheirMember(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		base := newSeededStore(t, db)
		fixture := newOwnershipFixture(t, base)
		other := model.NewUser(testTenantID, "oidc", "other", "other@example.test", "Other", true, model.PlatformRoleUser)
		require.NoError(t, base.SaveUser(ctx, other))
		require.NoError(t, base.AddMember(ctx, model.NewMembership(other.ID(), fixture.org)))
		lead := model.NewRole(fixture.org, "Lead", "")
		lead.SetPermissions([]string{string(rbac.PermMembersWrite)})
		require.NoError(t, base.CreateRole(ctx, lead))
		memberships, _, err := base.ListOrgMembers(ctx, fixture.org, port.ListOrgMembersOptions{})
		require.NoError(t, err)
		require.Len(t, memberships, 2)

		mirror := model.OwnershipPolicy{model.FamilyTeamSettings: model.OwnerControlPlane}
		store := ownedStore(t, db, mirror)
		local := model.WithWriteAuthority(ctx, model.OwnerLocal)
		team := model.NewTeam(fixture.org, "ops", "Ops", "")
		require.NoError(t, store.CreateTeam(local, team))

		require.NoError(t, store.SetTeamMember(local, team.ID(), memberships[0].ID(), []model.RoleID{lead.ID()}))
		require.ErrorIs(t, store.SetTeamMember(local, team.ID(), memberships[0].ID(), nil), port.ErrOwnershipDenied)
		require.NoError(t, store.SetTeamMember(local, team.ID(), memberships[1].ID(), nil))
		require.NoError(t, store.RemoveTeamMember(local, team.ID(), memberships[0].ID()))
	})
}
