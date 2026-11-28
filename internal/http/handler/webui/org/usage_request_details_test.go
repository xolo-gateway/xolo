package org

import (
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// TestUsageScopeCoversTheTeamsOfATeamOnlyReader asserts that a reader holding
// usage:read on teams only opens the requests of those teams, and nothing
// else of the organization.
func TestUsageScopeCoversTheTeamsOfATeamOnlyReader(t *testing.T) {
	orgID := model.NewOrgID()
	readable := model.NewTeam(orgID, "readable", "Readable", "")
	everything := usageScope{}
	teamOnly := usageScope{teamOnly: true, teams: []model.Team{readable}}

	for name, c := range map[string]struct {
		scope  usageScope
		team   model.TeamID
		want   bool
	}{
		"organization reader, any team":   {everything, "another", true},
		"organization reader, no team":    {everything, "", true},
		"team reader, their team":         {teamOnly, readable.ID(), true},
		"team reader, another team":       {teamOnly, "another", false},
		"team reader, the organization's": {teamOnly, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := c.scope.covers(c.team); got != c.want {
				t.Errorf("covers = %v, want %v", got, c.want)
			}
		})
	}
}
