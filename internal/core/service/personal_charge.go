package service

import (
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
)

// RequestOrgID returns the organization a request of a principal is
// attributed to: the organization of its token, else that of its first
// membership, empty when it has neither. Memberships come oldest first (see
// port.OrgStore.GetUserMemberships), so the first is the same on every read.
// The proxy charges a request to it (see proxy.XoloAuthExtractor), unless the
// principal has no token organization and the model name designates another of
// its organizations (see proxy.OrgScopeHook). A listing that describes how a
// personal model, whose name designates none, would be charged reads the same
// one.
func RequestOrgID(tokenOrg model.OrgID, memberships []model.Membership) model.OrgID {
	if tokenOrg != "" {
		return tokenOrg
	}
	if len(memberships) > 0 {
		return memberships[0].OrgID()
	}
	return ""
}

// CanUsePersonalVirtualModels reports whether perms, the permissions of a
// principal in the organization of a request, let it call its personal
// virtual models there.
func CanUsePersonalVirtualModels(perms rbac.PermissionSet) bool {
	return perms.Has(rbac.PermPersonalVMCreate)
}

// PersonalChargeRefusal tells why a request to a personal virtual model is
// refused before it is charged.
type PersonalChargeRefusal int

const (
	// PersonalChargeAccepted is no refusal: the request is charged.
	PersonalChargeAccepted PersonalChargeRefusal = iota
	// PersonalChargeBoundTeamLeft refuses a token bound to a team its
	// principal is no longer in.
	PersonalChargeBoundTeamLeft
	// PersonalChargeConfiguredTeamUnavailable refuses a model whose
	// configured team is not one of the principal's teams in the organization
	// of the request: the principal left it, it was deleted, or it belongs to
	// another organization. The team the owner designated to pay is never
	// swapped for another payer behind its back.
	PersonalChargeConfiguredTeamUnavailable
	// PersonalChargeTeamRequired refuses a model that configures no team when
	// the principal has no organization-wide access and is in several teams:
	// none of them is the obvious payer.
	PersonalChargeTeamRequired
)

// PersonalCharge is how a request to a personal virtual model is charged in
// the organization of the request.
type PersonalCharge struct {
	// Team is the team charged, the zero TeamRef when the organization alone
	// is, or when the request is refused.
	Team rbac.TeamRef
	// Refusal is why the request is refused, PersonalChargeAccepted when it
	// is charged.
	Refusal PersonalChargeRefusal
}

// ResolvePersonalCharge returns how a request to a personal virtual model is
// charged, from the permissions of the principal in the organization of the
// request, the team its token is bound to and the team the model configures,
// either empty when there is none.
//
// The bound team comes first, then the configured team; only a model that
// configures no team falls back on the path left: the organization alone with
// the organization-wide access or when the principal is in no team, its single
// team, else a refusal.
//
// It is the one rule the proxy charges by and the model listing describes:
// both call it, so that they cannot disagree.
func ResolvePersonalCharge(perms rbac.PermissionSet, bound, configured model.TeamID) PersonalCharge {
	if bound != "" {
		if team, ok := teamOfPerms(perms, string(bound)); ok {
			return PersonalCharge{Team: team}
		}
		return PersonalCharge{Refusal: PersonalChargeBoundTeamLeft}
	}
	if configured != "" {
		if team, ok := teamOfPerms(perms, string(configured)); ok {
			return PersonalCharge{Team: team}
		}
		return PersonalCharge{Refusal: PersonalChargeConfiguredTeamUnavailable}
	}
	if perms.HasOrgWideModelAccess(rbac.ModelKindLLM) {
		return PersonalCharge{}
	}
	teams := perms.Teams()
	switch len(teams) {
	case 0:
		return PersonalCharge{}
	case 1:
		return PersonalCharge{Team: teams[0]}
	}
	return PersonalCharge{Refusal: PersonalChargeTeamRequired}
}

// teamOfPerms returns the team id among those of perms, false when the
// principal is not in it.
func teamOfPerms(perms rbac.PermissionSet, id string) (rbac.TeamRef, bool) {
	for _, t := range perms.Teams() {
		if t.ID == id {
			return t, true
		}
	}
	return rbac.TeamRef{}, false
}
