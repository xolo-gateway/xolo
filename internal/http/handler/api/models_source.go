package api

import (
	"context"
	"log/slog"

	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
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

// personalSource returns the source of a personal card. The team the model is
// charged to is given, with its organization, only when that organization is
// one of the listing: a team read by its global ID is never published outside
// the scope of the caller.
func personalSource(ctx context.Context, pvm model.PersonalVirtualModel, listed map[model.OrgID]model.Organization, labels *teamLabels) *modelSource {
	source := &modelSource{Scope: sourceScopePersonal, Model: pvm.Name()}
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
	// byOrg holds the display names of the teams of each organization read,
	// nil for an organization whose teams could not be read.
	byOrg map[model.OrgID]map[model.TeamID]string
	// byID holds the teams read by ID, nil for one that could not be read.
	byID map[model.TeamID]model.Team
}

func newTeamLabels(store port.TeamStore) *teamLabels {
	return &teamLabels{
		store: store,
		byOrg: map[model.OrgID]map[model.TeamID]string{},
		byID:  map[model.TeamID]model.Team{},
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

// team returns the team id, nil when it does not exist or cannot be read.
func (l *teamLabels) team(ctx context.Context, id model.TeamID) model.Team {
	if t, read := l.byID[id]; read {
		return t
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
