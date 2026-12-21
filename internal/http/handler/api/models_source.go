package api

import (
	"context"
	"log/slog"

	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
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

// personalSource returns the source of a personal card. It names the team the
// model's requests are charged to, with its organization: the team of the
// token when it is bound to one, else the team the model configures. The
// latter is given only when its organization is one of the listing, so that a
// team read by its global ID is never published outside the scope of the
// caller, and when it can be read.
func personalSource(ctx context.Context, pvm model.PersonalVirtualModel, bound *tokenTeam, listed map[model.OrgID]model.Organization, labels *teamLabels) *modelSource {
	source := &modelSource{Scope: sourceScopePersonal, Model: pvm.Name()}
	if bound != nil {
		if bound.org != nil {
			source.Org = &sourceRef{Slug: bound.org.Slug(), Name: bound.org.Name()}
			source.Team = &sourceRef{Slug: bound.team.Slug, Name: labels.name(ctx, bound.org.ID(), model.TeamID(bound.team.ID))}
		}
		return source
	}
	if pvm.TeamID() == "" {
		return source
	}
	team := labels.team(ctx, pvm.TeamID())
	if team == nil {
		return source
	}
	org, ok := listed[team.OrgID()]
	if !ok {
		return source
	}
	source.Org = &sourceRef{Slug: org.Slug(), Name: org.Name()}
	source.Team = &sourceRef{Slug: team.Slug(), Name: team.Name()}
	return source
}

// teamLabels reads the teams a listing names, at most once per organization
// and once per team. A team that cannot be read has no display name: the
// listing does not fail for it.
type teamLabels struct {
	store port.TeamStore
	// byOrg holds the teams of each organization read, nil for an
	// organization whose teams could not be read.
	byOrg map[model.OrgID]map[model.TeamID]model.Team
	// byID holds the teams read by ID, nil for one that could not be read.
	byID map[model.TeamID]model.Team
}

func newTeamLabels(store port.TeamStore) *teamLabels {
	return &teamLabels{
		store: store,
		byOrg: map[model.OrgID]map[model.TeamID]model.Team{},
		byID:  map[model.TeamID]model.Team{},
	}
}

// name returns the display name of the team teamID of the organization orgID,
// empty when it cannot be read.
func (l *teamLabels) name(ctx context.Context, orgID model.OrgID, teamID model.TeamID) string {
	teams, read := l.byOrg[orgID]
	if !read {
		teams = l.readOrg(ctx, orgID)
		l.byOrg[orgID] = teams
	}
	if t, ok := teams[teamID]; ok {
		return t.Name()
	}
	return ""
}

func (l *teamLabels) readOrg(ctx context.Context, orgID model.OrgID) map[model.TeamID]model.Team {
	if l.store == nil {
		return nil
	}
	teams, err := l.store.ListOrgTeams(ctx, orgID)
	if err != nil {
		slog.WarnContext(ctx, "could not list teams for models listing", slogx.Error(err), slog.String("orgID", string(orgID)))
		return nil
	}
	byID := make(map[model.TeamID]model.Team, len(teams))
	for _, t := range teams {
		byID[t.ID()] = t
	}
	return byID
}

// team returns the team id, nil when it does not exist or cannot be read. A
// team of an organization already read is not read again.
func (l *teamLabels) team(ctx context.Context, id model.TeamID) model.Team {
	if t, read := l.byID[id]; read {
		return t
	}
	for _, teams := range l.byOrg {
		if t, ok := teams[id]; ok {
			return t
		}
	}
	var team model.Team
	if l.store != nil {
		t, err := l.store.GetTeamByID(ctx, id)
		switch {
		case err == nil:
			team = t
		case errors.Is(err, port.ErrNotFound):
		default:
			slog.WarnContext(ctx, "could not get team for models listing", slogx.Error(err), slog.String("teamID", string(id)))
		}
	}
	l.byID[id] = team
	return team
}
