package service

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
)

func TestRequestOrgID(t *testing.T) {
	user := model.NewUserID()
	first := model.NewMembership(user, model.NewOrgID())
	second := model.NewMembership(user, model.NewOrgID())
	token := model.NewOrgID()

	assert.Equal(t, token, RequestOrgID(token, []model.Membership{first, second}), "the token's organization first")
	assert.Equal(t, first.OrgID(), RequestOrgID("", []model.Membership{first, second}), "else the first membership's")
	assert.Empty(t, RequestOrgID("", nil), "else none")
}

func TestResolvePersonalCharge(t *testing.T) {
	legal := rbac.TeamRef{ID: "legal-id", Slug: "legal"}
	sales := rbac.TeamRef{ID: "sales-id", Slug: "sales"}
	perms := func(orgWide bool, teams ...rbac.TeamRef) rbac.PermissionSet {
		var codes []string
		if orgWide {
			codes = append(codes, string(rbac.PermModelUseOrg))
		}
		var access []rbac.TeamAccess
		for _, team := range teams {
			access = append(access, rbac.TeamAccess{TeamID: team.ID, Slug: team.Slug})
		}
		return rbac.NewPermissionSet(codes, access)
	}

	for _, tc := range []struct {
		name       string
		perms      rbac.PermissionSet
		bound      model.TeamID
		configured model.TeamID
		want       PersonalCharge
	}{
		{name: "bound team", perms: perms(true, legal, sales), bound: "legal-id", configured: "sales-id", want: PersonalCharge{Team: legal}},
		{name: "bound team left", perms: perms(true, sales), bound: "legal-id", want: PersonalCharge{Refusal: PersonalChargeBoundTeamLeft}},
		{name: "configured team", perms: perms(true, legal, sales), configured: "sales-id", want: PersonalCharge{Team: sales}},
		{name: "configured team left", perms: perms(false, legal), configured: "sales-id", want: PersonalCharge{Refusal: PersonalChargeConfiguredTeamUnavailable}},
		{name: "organization-wide access", perms: perms(true, legal), want: PersonalCharge{}},
		{name: "no team", perms: perms(false), want: PersonalCharge{}},
		{name: "single team", perms: perms(false, legal), want: PersonalCharge{Team: legal}},
		{name: "several teams", perms: perms(false, legal, sales), want: PersonalCharge{Refusal: PersonalChargeTeamRequired}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ResolvePersonalCharge(tc.perms, tc.bound, tc.configured))
		})
	}
}
