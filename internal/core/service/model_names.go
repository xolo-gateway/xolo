package service

import (
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
)

// ListedModelName is one name under which a principal sees a model, with the
// team it goes through: the zero TeamRef for the organization-wide form. A
// caller describing where a name comes from reads Team and Name, and never
// parses the name back: a local name may contain slashes.
type ListedModelName struct {
	Name model.ModelName
	Team rbac.TeamRef
}

// ListedModelNames returns the names under which a principal sees a model of
// its organization in a model list, one per way to reach it: the short form
// "<org>/<model>" for the organization-wide access, and "<org>/<team>/<model>"
// for each of its teams granting the model. A token bound to a team sees the
// team form only, the only one it may use. Names stay stable when a member
// joins another team.
func ListedModelNames(perms rbac.PermissionSet, bound model.TeamID, orgSlug, local, modelID, kind string) []ListedModelName {
	if bound != "" {
		if !perms.InTeam(string(bound)) || !perms.CanUseModel(string(bound), modelID, kind) {
			return nil
		}
		team := teamRefOf(perms, string(bound))
		return []ListedModelName{{Name: model.ModelName{Org: orgSlug, Team: team.Slug, Local: local}, Team: team}}
	}
	var names []ListedModelName
	if perms.HasOrgWideModelAccess(kind) {
		names = append(names, ListedModelName{Name: model.ModelName{Org: orgSlug, Local: local}})
	}
	for _, t := range perms.TeamsGranting(modelID, kind) {
		names = append(names, ListedModelName{Name: model.ModelName{Org: orgSlug, Team: t.Slug, Local: local}, Team: t})
	}
	return names
}

// ListedModelNameStrings returns the names of entries, in order, as callers
// that only need the name to call use them.
func ListedModelNameStrings(entries []ListedModelName) []string {
	if len(entries) == 0 {
		return nil
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name.String()
	}
	return names
}

func teamRefOf(perms rbac.PermissionSet, teamID string) rbac.TeamRef {
	for _, t := range perms.Teams() {
		if t.ID == teamID {
			return t
		}
	}
	return rbac.TeamRef{ID: teamID}
}
