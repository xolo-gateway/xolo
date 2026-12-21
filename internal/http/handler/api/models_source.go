package api

import (
	"context"
	"log/slog"

	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/core/service"
)

// named gives card the listed name and its source, both from the same entry,
// so that the id and the source never disagree.
func named(ctx context.Context, card *openRouterModel, org model.Organization, name service.ListedModelName, labels *teamLabels) {
	card.ID = name.Name.String()
	source := &modelSource{
		Scope: sourceScopeOrg,
		Org:   &sourceRef{Slug: org.Slug(), Name: org.Name()},
		Model: name.Name.Local,
	}
	if name.Team.ID != "" {
		source.Scope = sourceScopeTeam
		source.Team = &sourceRef{Slug: name.Team.Slug, Name: labels.name(ctx, org.ID(), model.TeamID(name.Team.ID))}
	}
	card.Xolo.Source = source
}

// tokenTeam is the team a token bound to a team charges every request to,
// whatever team a personal virtual model configures (see
// TeamScopeHook.personalTeam).
type tokenTeam struct {
	// org is the token's organization, nil when the team is no longer one of
	// the principal's there: the proxy then refuses the token's requests, and
	// no team is charged.
	org  model.Organization
	team rbac.TeamRef
}

// teamOfPerms returns the team id among those of perms, false when the
// principal is not in it.
func teamOfPerms(perms rbac.PermissionSet, id model.TeamID) (rbac.TeamRef, bool) {
	for _, t := range perms.Teams() {
		if t.ID == string(id) {
			return t, true
		}
	}
	return rbac.TeamRef{}, false
}

// personalCharge is where the requests of a personal virtual model are
// charged: the organization of the token, the only one the proxy serves a
// personal virtual model in, with the permissions of the principal there.
type personalCharge struct {
	org   model.Organization
	perms rbac.PermissionSet
	// bound is the team the token is bound to, empty when none.
	bound model.TeamID
}

// team returns the team pvm's requests are charged to, false when they are
// charged to the organization alone or refused. It follows
// TeamScopeHook.personalTeam: the bound team, else the team the model
// configures, else, when the model configures none, the principal's single
// team. A bound or configured team the principal is not in is refused by the
// proxy, and so is a model that configures no team when the principal is in
// several teams and has no organization-wide access.
func (c *personalCharge) team(pvm model.PersonalVirtualModel) (rbac.TeamRef, bool) {
	if c.bound != "" {
		return teamOfPerms(c.perms, c.bound)
	}
	if pvm.TeamID() != "" {
		return teamOfPerms(c.perms, pvm.TeamID())
	}
	if c.perms.HasOrgWideModelAccess(rbac.ModelKindLLM) {
		return rbac.TeamRef{}, false
	}
	if teams := c.perms.Teams(); len(teams) == 1 {
		return teams[0], true
	}
	return rbac.TeamRef{}, false
}

// personalSource returns the source of a personal card. It names the team the
// model's requests are charged to, with its organization, when a team is.
// charge is nil when the listing has no token organization: the proxy then
// refuses a personal virtual model, and no team is charged. The team is taken
// from the permissions of the principal, so it is always one of its teams in
// the token's organization, and its slug is known even when its display name
// cannot be read.
func personalSource(ctx context.Context, pvm model.PersonalVirtualModel, charge *personalCharge, labels *teamLabels) *modelSource {
	source := &modelSource{Scope: sourceScopePersonal, Model: pvm.Name()}
	if charge == nil {
		return source
	}
	team, ok := charge.team(pvm)
	if !ok {
		return source
	}
	source.Org = &sourceRef{Slug: charge.org.Slug(), Name: charge.org.Name()}
	source.Team = &sourceRef{Slug: team.Slug, Name: labels.name(ctx, charge.org.ID(), model.TeamID(team.ID))}
	return source
}

// teamLabels reads the display names of the teams a listing names, at most
// once per organization. A team that cannot be read has no display name: the
// listing does not fail for it.
type teamLabels struct {
	store port.TeamStore
	// byOrg holds the display names of the teams of each organization read,
	// nil for an organization whose teams could not be read.
	byOrg map[model.OrgID]map[model.TeamID]string
}

func newTeamLabels(store port.TeamStore) *teamLabels {
	return &teamLabels{
		store: store,
		byOrg: map[model.OrgID]map[model.TeamID]string{},
	}
}

// name returns the display name of the team teamID of the organization orgID,
// empty when it cannot be read.
func (l *teamLabels) name(ctx context.Context, orgID model.OrgID, teamID model.TeamID) string {
	names, read := l.byOrg[orgID]
	if !read {
		names = l.readOrg(ctx, orgID)
		l.byOrg[orgID] = names
	}
	return names[teamID]
}

func (l *teamLabels) readOrg(ctx context.Context, orgID model.OrgID) map[model.TeamID]string {
	if l.store == nil {
		return nil
	}
	teams, err := l.store.ListOrgTeams(ctx, orgID)
	if err != nil {
		slog.WarnContext(ctx, "could not list teams for models listing", slogx.Error(err), slog.String("orgID", string(orgID)))
		return nil
	}
	names := make(map[model.TeamID]string, len(teams))
	for _, t := range teams {
		names[t.ID()] = t.Name()
	}
	return names
}
