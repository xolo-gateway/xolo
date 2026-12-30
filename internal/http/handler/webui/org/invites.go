package org

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/a-h/templ"
	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	webcommon "github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/org/component"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

func (h *Handler) getInvitesPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := httpCtx.User(ctx)
	orgSlug := r.PathValue("orgSlug")

	org, err := h.orgFromSlug(ctx, orgSlug)
	if err != nil {
		writeResourceLookupError(w, r, err)
		return
	}
	scope, ok := h.inviteScope(w, r, org)
	if !ok {
		return
	}
	if !scope.readAll && len(scope.readTeams) == 0 {
		webcommon.Forbidden(w, r)
		return
	}

	all, err := h.inviteStore.ListInvites(ctx, org.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not list invites", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}
	var invites []model.InviteToken
	for _, inv := range all {
		if scope.readAll || scope.readTeams[inv.TeamID()] != nil {
			invites = append(invites, inv)
		}
	}
	teamNames := map[model.TeamID]string{}
	for _, team := range scope.teams {
		teamNames[team.ID()] = team.Name()
	}
	writable := map[model.TeamID]bool{}
	for id := range scope.writeTeams {
		writable[id] = true
	}

	orgRoles, err := h.roleStore.ListOrgRoles(ctx, org.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not list org roles", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	roleNames := make(map[string]string, len(orgRoles))
	for _, r := range orgRoles {
		roleNames[string(r.ID())] = r.Name()
		if r.Builtin() {
			switch r.BuiltinKind() {
			case model.BuiltinKindMember:
				roleNames[model.RoleMember] = r.Name()
			case model.BuiltinKindAdmin:
				roleNames[model.RoleOrgAdmin] = r.Name()
			case model.BuiltinKindOwner:
				roleNames[model.RoleOrgOwner] = r.Name()
			}
		}
	}

	baseURL := httpCtx.BaseURL(ctx)

	vmodel := component.InvitesPageVModel{
		Org:           org,
		Invites:       invites,
		RoleNames:     roleNames,
		TeamNames:     teamNames,
		CanCreate:     scope.writeAll || len(scope.writeTeams) > 0,
		CanManageAll:  scope.writeAll,
		WritableTeams: writable,
		BaseURL:       baseURL.String(),
		Success:       r.URL.Query().Get("success"),
		NewURL:        r.URL.Query().Get("new_url"),
		AppLayoutVModel: common.AppLayoutVModel{
			User:         user,
			SelectedItem: "org-" + orgSlug + "-invites",
			Context:      common.ContextOrg,
			ContextName:  org.Name(),
			ContextSlug:  org.Slug(),
			ContextOrgID: org.ID(),
			Breadcrumbs: []common.BreadcrumbItem{
				{Label: org.Name(), Href: common.LocalURL(ctx, "/orgs/"+orgSlug+"/usage")},
				{Label: i18n.T(ctx, "org.nav.invitations"), Href: ""},
			},
		},
	}

	templ.Handler(component.InvitesPage(vmodel)).ServeHTTP(w, r)
}

func (h *Handler) getNewInvitePage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")

	org, err := h.orgFromSlug(ctx, orgSlug)
	if err != nil {
		writeResourceLookupError(w, r, err)
		return
	}
	scope, ok := h.inviteScope(w, r, org)
	if !ok {
		return
	}
	if !scope.writeAll && len(scope.writeTeams) == 0 {
		webcommon.Forbidden(w, r)
		return
	}
	h.renderInviteForm(w, r, org, scope, service.CreateInvitationInput{}, "")
}

// renderInviteForm renders the invitation form. input holds what was submitted
// and formErr why it was refused.
func (h *Handler) renderInviteForm(w http.ResponseWriter, r *http.Request, org model.Organization, scope inviteScopeOf, input service.CreateInvitationInput, formErr string) {
	ctx := r.Context()
	orgSlug := org.Slug()

	orgRoles, err := h.roleStore.ListOrgRoles(ctx, org.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not list org roles", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}
	var teams []model.Team
	for _, team := range scope.teams {
		if scope.writeAll || scope.writeTeams[team.ID()] != nil {
			teams = append(teams, team)
		}
	}

	vmodel := component.InviteFormVModel{
		Org:      org,
		OrgRoles: orgRoles,
		Teams:    teams,
		TeamOnly: !scope.writeAll,
		Input:    input,
		Error:    formErr,
		AppLayoutVModel: common.AppLayoutVModel{
			User:         httpCtx.User(ctx),
			SelectedItem: "org-" + orgSlug + "-invites",
			Context:      common.ContextOrg,
			ContextName:  org.Name(),
			ContextSlug:  org.Slug(),
			ContextOrgID: org.ID(),
			Breadcrumbs: []common.BreadcrumbItem{
				{Label: org.Name(), Href: common.LocalURL(ctx, "/orgs/"+orgSlug+"/usage")},
				{Label: i18n.T(ctx, "org.nav.invitations"), Href: common.LocalURL(ctx, "/orgs/"+orgSlug+"/admin/invites")},
			},
		},
	}

	templ.Handler(component.InviteForm(vmodel), templ.WithStatus(formStatusCode(formErr))).ServeHTTP(w, r)
}

func (h *Handler) createInvite(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")
	user := httpCtx.User(ctx)

	org, err := h.orgFromSlug(ctx, orgSlug)
	if err != nil {
		writeResourceLookupError(w, r, err)
		return
	}

	if err := r.ParseForm(); err != nil {
		webcommon.InvalidForm(w, r)
		return
	}
	scope, ok := h.inviteScope(w, r, org)
	if !ok {
		return
	}
	teamID := model.TeamID(r.FormValue("team_id"))
	role := r.FormValue("role")
	if !scope.writeAll {
		// On its teams only: a team is required, and the invitee joins as a
		// member, never with a role the inviter could not grant itself.
		if scope.writeTeams[teamID] == nil {
			webcommon.Forbidden(w, r)
			return
		}
		role = model.RoleMember
	}

	input := service.CreateInvitationInput{
		Role: role, Email: r.FormValue("invitee_email"),
		ExpiresAt: r.FormValue("expires_at"), MaxUses: r.FormValue("max_uses"),
		TeamID: teamID, Perms: scope.perms,
	}
	invite, err := h.invitationService.Create(ctx, httpCtx.TenantID(ctx), org.ID(), user.ID(), input)
	if err != nil {
		if webcommon.RejectLocked(w, r, err) {
			return
		}
		if msg := invitationInputError(ctx, err); msg != "" {
			h.renderInviteForm(w, r, org, scope, input, msg)
			return
		}
		webcommon.WriteInvitationError(w, r, err)
		return
	}

	baseURL := httpCtx.BaseURL(ctx)
	joinURL := baseURL.JoinPath("/join/" + string(invite.ID())).String()

	http.Redirect(w, r, common.LocalURL(r.Context(), "/orgs/"+orgSlug+"/admin/invites?success=created&new_url="+joinURL), http.StatusSeeOther)
}

// invitationInputError words why an invitation was refused, empty for
// an error the form has nothing to say about.
func invitationInputError(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, service.ErrInvitationEmail):
		return i18n.T(ctx, "org.errors.invites.email")
	case errors.Is(err, service.ErrInvitationExpiration):
		return i18n.T(ctx, "org.errors.invites.expires_at")
	case errors.Is(err, service.ErrInvitationLimit):
		return i18n.T(ctx, "org.errors.invites.max_uses")
	case errors.Is(err, service.ErrInvitationTeam):
		return i18n.T(ctx, "org.errors.invites.team_not_found")
	case errors.Is(err, service.ErrInvitationRole):
		return i18n.T(ctx, "org.errors.invites.role_not_found")
	case errors.Is(err, service.ErrInvitationOrganization):
		return i18n.T(ctx, "org.errors.invites.org_inactive")
	default:
		return ""
	}
}

func (h *Handler) deleteInvite(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")
	inviteID := r.PathValue("inviteID")

	if !h.canManageInvite(w, r, orgSlug, inviteID) {
		return
	}

	if err := h.inviteStore.DeleteInvite(ctx, model.InviteTokenID(inviteID)); err != nil {
		if webcommon.RejectLocked(w, r, err) {
			return
		}
		if errors.Is(err, port.ErrNotFound) {
			webcommon.NotFound(w, r)
			return
		}
		slog.ErrorContext(ctx, "could not delete invite", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	http.Redirect(w, r, common.LocalURL(r.Context(), "/orgs/"+orgSlug+"/admin/invites?success=deleted"), http.StatusSeeOther)
}

func (h *Handler) revokeInvite(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")
	inviteID := r.PathValue("inviteID")

	if !h.canManageInvite(w, r, orgSlug, inviteID) {
		return
	}

	if err := h.inviteStore.RevokeInvite(ctx, model.InviteTokenID(inviteID)); err != nil {
		if webcommon.RejectLocked(w, r, err) {
			return
		}
		if errors.Is(err, port.ErrNotFound) {
			webcommon.NotFound(w, r)
			return
		}
		slog.ErrorContext(ctx, "could not revoke invite", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	http.Redirect(w, r, common.LocalURL(r.Context(), "/orgs/"+orgSlug+"/admin/invites?success=revoked"), http.StatusSeeOther)
}

// inviteScopeOf is what the current user may do with the invitations of an
// organization: all of them with the permissions on the organization, those
// of the teams it holds them on otherwise.
type inviteScopeOf struct {
	perms                 rbac.PermissionSet
	readAll, writeAll     bool
	teams                 []model.Team
	readTeams, writeTeams map[model.TeamID]model.Team
}

// inviteScope resolves the invitation permissions of the current user. It
// writes the response and returns false on failure.
func (h *Handler) inviteScope(w http.ResponseWriter, r *http.Request, org model.Organization) (inviteScopeOf, bool) {
	ctx := r.Context()
	perms, err := httpCtx.ResolvePermissions(ctx, org.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not resolve permissions", slogx.Error(err))
		webcommon.InternalError(w, r)
		return inviteScopeOf{}, false
	}
	scope := inviteScopeOf{
		perms:      perms,
		readAll:    perms.Has(rbac.PermInvitesRead),
		writeAll:   perms.Has(rbac.PermInvitesWrite),
		readTeams:  map[model.TeamID]model.Team{},
		writeTeams: map[model.TeamID]model.Team{},
	}
	if h.teamStore == nil {
		return scope, true
	}
	teams, err := h.teamStore.ListOrgTeams(ctx, org.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not list teams", slogx.Error(err))
		webcommon.InternalError(w, r)
		return inviteScopeOf{}, false
	}
	scope.teams = teams
	for _, team := range teams {
		if perms.HasInTeam(string(team.ID()), rbac.PermInvitesRead) {
			scope.readTeams[team.ID()] = team
		}
		if perms.HasInTeam(string(team.ID()), rbac.PermInvitesWrite) {
			scope.writeTeams[team.ID()] = team
		}
	}
	return scope, true
}

// canManageInvite resolves the invitation of the URL, which must belong to the
// organization, and checks the user may revoke or delete it. It writes the
// response and returns false otherwise.
func (h *Handler) canManageInvite(w http.ResponseWriter, r *http.Request, orgSlug, inviteID string) bool {
	ctx := r.Context()
	org, invite, err := h.resolveOrgAndInvite(ctx, orgSlug, inviteID)
	if err != nil {
		writeResourceLookupError(w, r, err)
		return false
	}
	scope, ok := h.inviteScope(w, r, org)
	if !ok {
		return false
	}
	if !scope.writeAll && (invite.TeamID() == "" || scope.writeTeams[invite.TeamID()] == nil) {
		webcommon.Forbidden(w, r)
		return false
	}
	return true
}
