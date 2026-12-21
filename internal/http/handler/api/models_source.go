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

// personalCharge is where the requests of a personal virtual model are
// charged: the organization of the request (service.RequestOrgID), the only
// one the proxy serves a personal virtual model in, with the permissions of
// the principal there.
type personalCharge struct {
	org   model.Organization
	perms rbac.PermissionSet
	// bound is the team the token is bound to, empty when none.
	bound model.TeamID
}

// team returns the team pvm's requests are charged to, false when they are
// charged to the organization alone or refused. It applies the rules the
// proxy applies: service.CanUsePersonalVirtualModels, then
// service.ResolvePersonalCharge.
func (c *personalCharge) team(pvm model.PersonalVirtualModel) (rbac.TeamRef, bool) {
	if !service.CanUsePersonalVirtualModels(c.perms) {
		return rbac.TeamRef{}, false
	}
	charge := service.ResolvePersonalCharge(c.perms, c.bound, pvm.TeamID())
	if charge.Refusal != service.PersonalChargeAccepted || charge.Team.ID == "" {
		return rbac.TeamRef{}, false
	}
	return charge.Team, true
}

// personalSource returns the source of a personal card. It names the team the
// model's requests are charged to, with its organization, when a team is.
// charge is nil when the request would be attributed to no organization of
// the listing: the caller has none, or it is not active. The proxy then
// refuses a personal virtual model, and no team is charged. The team is taken
// from the permissions of the principal, so it is always one of its teams in
// the organization of the request, and its slug is known even when its
// display name cannot be read.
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
