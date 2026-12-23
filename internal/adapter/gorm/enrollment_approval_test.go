package gorm_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	gormpkg "gorm.io/gorm"
)

// An organization administrator can not enroll on their own the accounts of a
// domain or an issuer: a rule applies once a platform administrator approved
// it, and again only after a change of its condition is approved.
func TestEnrollmentRulesNeedAnApproval(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		ctx := t.Context()
		f := newEnrollmentFixture(t, store)
		rule := model.NewEnrollmentRule(f.org.ID(), "rule", model.EnrollmentKindClaim, "iss", enrollmentIssuer, model.RoleMember, true)
		require.NoError(t, f.service.SaveRule(ctx, f.tenant.ID(), rule, true, false))

		saved, err := f.service.GetRule(ctx, f.org.ID(), rule.ID())
		require.NoError(t, err)
		require.False(t, saved.Approved())
		pending, err := f.service.ListPendingRules(ctx, f.tenant.ID())
		require.NoError(t, err)
		require.Len(t, pending, 1)
		user := f.user(t, true)
		enrollments, _, err := f.service.Enroll(ctx, f.tenant.ID(), user, fromIssuer(enrollmentIssuer))
		require.NoError(t, err)
		require.Empty(t, enrollments)
		require.Nil(t, f.membership(t, user))

		require.ErrorIs(t, f.service.ApproveRule(ctx, model.NewTenantID(), f.org.ID(), rule.ID()), port.ErrNotFound)
		require.NoError(t, f.service.ApproveRule(ctx, f.tenant.ID(), f.org.ID(), rule.ID()))
		pending, err = f.service.ListPendingRules(ctx, f.tenant.ID())
		require.NoError(t, err)
		require.Empty(t, pending)
		enrollments, _, err = f.service.Enroll(ctx, f.tenant.ID(), user, fromIssuer(enrollmentIssuer))
		require.NoError(t, err)
		require.Len(t, enrollments, 1)

		renamed := model.UpdateEnrollmentRule(saved, model.WithEnrollmentRuleName("renamed"), model.WithEnrollmentRuleEnabled(true))
		require.NoError(t, f.service.SaveRule(ctx, f.tenant.ID(), renamed, false, false))
		saved, err = f.service.GetRule(ctx, f.org.ID(), rule.ID())
		require.NoError(t, err)
		require.True(t, saved.Approved(), "a change of name keeps the approval")

		raised := model.UpdateEnrollmentRule(saved, model.WithEnrollmentRuleRole(model.RoleOrgAdmin))
		require.NoError(t, f.service.SaveRule(ctx, f.tenant.ID(), raised, false, false))
		saved, err = f.service.GetRule(ctx, f.org.ID(), rule.ID())
		require.NoError(t, err)
		require.False(t, saved.Approved(), "a change of role needs a new approval")
		promoted := f.user(t, true)
		enrollments, _, err = f.service.Enroll(ctx, f.tenant.ID(), promoted, fromIssuer(enrollmentIssuer))
		require.NoError(t, err)
		require.Empty(t, enrollments)
		require.NoError(t, f.service.ApproveRule(ctx, f.tenant.ID(), f.org.ID(), rule.ID()))
		saved, err = f.service.GetRule(ctx, f.org.ID(), rule.ID())
		require.NoError(t, err)

		retargeted := model.UpdateEnrollmentRule(saved, model.WithEnrollmentRuleValue("https://other.example.test/"))
		require.NoError(t, f.service.SaveRule(ctx, f.tenant.ID(), retargeted, false, false))
		saved, err = f.service.GetRule(ctx, f.org.ID(), rule.ID())
		require.NoError(t, err)
		require.False(t, saved.Approved(), "a change of condition needs a new approval")
		other := f.user(t, true)
		enrollments, _, err = f.service.Enroll(ctx, f.tenant.ID(), other, fromIssuer("https://other.example.test/"))
		require.NoError(t, err)
		require.Empty(t, enrollments)

		require.NoError(t, f.service.SaveRule(ctx, f.tenant.ID(), saved, false, true))
		saved, err = f.service.GetRule(ctx, f.org.ID(), rule.ID())
		require.NoError(t, err)
		require.True(t, saved.Approved(), "a rule an approver saves is approved")
	})
}

// The provisioning API may name a builtin role by its value where the form
// posts its ID: the same role keeps the approval, another one does not.
func TestEnrollmentApprovalComparesResolvedRoles(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		ctx := t.Context()
		for _, c := range []struct{ value, kind, otherKind string }{
			{model.RoleMember, model.BuiltinKindMember, model.BuiltinKindAdmin},
			{model.RoleOrgAdmin, model.BuiltinKindAdmin, model.BuiltinKindMember},
		} {
			t.Run(c.value, func(t *testing.T) {
				f := newEnrollmentFixture(t, store)
				roles, err := store.ListOrgRoles(ctx, f.org.ID())
				require.NoError(t, err)
				ids := map[string]string{}
				for _, role := range roles {
					ids[role.BuiltinKind()] = string(role.ID())
				}
				save := func(rule model.EnrollmentRule) model.EnrollmentRule {
					t.Helper()
					require.NoError(t, f.service.SaveRule(ctx, f.tenant.ID(), rule, false, false))
					saved, err := f.service.GetRule(ctx, f.org.ID(), rule.ID())
					require.NoError(t, err)
					return saved
				}

				rule := f.rule(t, model.EnrollmentKindClaim, "iss", enrollmentIssuer, c.value)
				require.Equal(t, c.value, rule.Role())
				renamed := save(model.UpdateEnrollmentRule(rule,
					model.WithEnrollmentRuleName("renamed"), model.WithEnrollmentRuleRole(ids[c.kind])))
				require.True(t, renamed.Approved(), "the same role keeps the approval")

				changed := save(model.UpdateEnrollmentRule(renamed, model.WithEnrollmentRuleRole(ids[c.otherKind])))
				require.False(t, changed.Approved(), "another role needs a new approval")
			})
		}
	})
}

// An approved rule withdrawn before it applies does not enroll: the
// transaction replays the approval.
func TestEnrollmentReplaysTheApproval(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		ctx := t.Context()
		f := newEnrollmentFixture(t, store)
		rule := f.rule(t, model.EnrollmentKindClaim, "iss", enrollmentIssuer, model.RoleMember)
		replica := service.NewEnrollmentService(store, store)
		_, err := replica.ComparedClaims(ctx, f.tenant.ID())
		require.NoError(t, err)

		retargeted := model.UpdateEnrollmentRule(rule, model.WithEnrollmentRuleValue("https://other.example.test/"))
		require.NoError(t, f.service.SaveRule(ctx, f.tenant.ID(), retargeted, false, false))
		back := model.UpdateEnrollmentRule(retargeted, model.WithEnrollmentRuleValue(enrollmentIssuer))
		require.NoError(t, f.service.SaveRule(ctx, f.tenant.ID(), back, false, false))

		user := f.user(t, true)
		enrollments, _, err := replica.Enroll(ctx, f.tenant.ID(), user, fromIssuer(enrollmentIssuer))
		require.NoError(t, err)
		require.Empty(t, enrollments)
		require.Nil(t, f.membership(t, user))
	})
}

func TestEnrollmentRefusesPublicEmailDomains(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		f := newEnrollmentFixture(t, store)
		for _, domain := range []string{"gmail.com", "@Outlook.com", " proton.me "} {
			rule := model.NewEnrollmentRule(f.org.ID(), "r", model.EnrollmentKindEmailDomain, "", domain, model.RoleMember, true)
			err := f.service.SaveRule(t.Context(), f.tenant.ID(), rule, true, true)
			require.ErrorIs(t, err, port.ErrPublicEmailDomain, domain)
			require.ErrorIs(t, err, port.ErrInvalid, domain)
		}
		f.rule(t, model.EnrollmentKindEmailDomain, "", "example.org", model.RoleMember)
	})
}

// A member a rule enrolled is told so, and can leave the organization; no rule
// of it enrolls them again.
func TestEnrollmentNoticesAndLeave(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		ctx := t.Context()
		f := newEnrollmentFixture(t, store)
		f.rule(t, model.EnrollmentKindClaim, "iss", enrollmentIssuer, model.RoleMember)

		user := f.user(t, true)
		_, _, err := f.service.Enroll(ctx, f.tenant.ID(), user, fromIssuer(enrollmentIssuer))
		require.NoError(t, err)
		notices, err := f.service.Notices(ctx, user.ID())
		require.NoError(t, err)
		require.Len(t, notices, 1)
		require.Equal(t, f.org.ID(), notices[0].OrgID)
		require.Equal(t, f.org.Name(), notices[0].OrgName)
		require.Equal(t, "rule", notices[0].RuleName)
		require.False(t, notices[0].Acknowledged)
		unacknowledged, err := f.service.HasUnacknowledgedNotice(ctx, user.ID())
		require.NoError(t, err)
		require.True(t, unacknowledged)

		require.NoError(t, f.service.AcknowledgeNotices(ctx, user.ID()))
		unacknowledged, err = f.service.HasUnacknowledgedNotice(ctx, user.ID())
		require.NoError(t, err)
		require.False(t, unacknowledged)
		notices, err = f.service.Notices(ctx, user.ID())
		require.NoError(t, err)
		require.Len(t, notices, 1)
		require.True(t, notices[0].Acknowledged)

		require.NoError(t, f.service.Leave(ctx, user, f.org.ID()))
		require.Nil(t, f.membership(t, user))
		notices, err = f.service.Notices(ctx, user.ID())
		require.NoError(t, err)
		require.Empty(t, notices)
		_, _, err = service.NewEnrollmentService(store, store).Enroll(ctx, f.tenant.ID(), user, fromIssuer(enrollmentIssuer))
		require.NoError(t, err)
		require.Nil(t, f.membership(t, user), "a rule does not enroll again a member who left")
		require.ErrorIs(t, f.service.Leave(ctx, user, f.org.ID()), port.ErrNotFound)
	})
}

// Only a membership a rule created gives a notice and can be left this way.
func TestEnrollmentLeaveIsLimitedToEnrolledMemberships(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		ctx := t.Context()
		f := newEnrollmentFixture(t, store)
		f.rule(t, model.EnrollmentKindClaim, "iss", enrollmentIssuer, model.RoleMember)

		invited := f.user(t, true)
		require.NoError(t, store.AddMember(ctx, model.NewMembership(invited.ID(), f.org.ID())))
		_, _, err := f.service.Enroll(ctx, f.tenant.ID(), invited, fromIssuer(enrollmentIssuer))
		require.NoError(t, err)
		notices, err := f.service.Notices(ctx, invited.ID())
		require.NoError(t, err)
		require.Empty(t, notices)
		require.ErrorIs(t, f.service.Leave(ctx, invited, f.org.ID()), port.ErrNotFound)
		require.NotNil(t, f.membership(t, invited))

		promoted := f.user(t, true)
		_, _, err = f.service.Enroll(ctx, f.tenant.ID(), promoted, fromIssuer(enrollmentIssuer))
		require.NoError(t, err)
		membership := f.membership(t, promoted)
		require.NotNil(t, membership)
		roles, err := store.ListOrgRoles(ctx, f.org.ID())
		require.NoError(t, err)
		for _, role := range roles {
			if role.BuiltinKind() == model.BuiltinKindOwner {
				require.NoError(t, store.SetMembershipRoles(ctx, membership.ID(), []model.RoleID{role.ID()}))
			}
		}
		require.ErrorIs(t, f.service.Leave(ctx, promoted, f.org.ID()), port.ErrNotAllowed)
		require.NotNil(t, f.membership(t, promoted))
	})
}

// A rule of an inactive organization or of a frozen scope never applies: it
// waits for no approval and can not get one.
func TestEnrollmentApprovalSkipsInactiveAndFrozenOrganizations(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := lifecycleStore(t, db)
		f := newEnrollmentFixture(t, store)
		rule := model.NewEnrollmentRule(f.org.ID(), "rule", model.EnrollmentKindClaim, "iss", enrollmentIssuer, model.RoleMember, true)
		require.NoError(t, f.service.SaveRule(ctx, f.tenant.ID(), rule, true, false))
		pendingCount := func() int {
			pending, err := f.service.ListPendingRules(ctx, f.tenant.ID())
			require.NoError(t, err)
			return len(pending)
		}
		require.Equal(t, 1, pendingCount())

		require.NoError(t, store.SaveOrg(ctx, model.UpdateOrganization(f.org, model.WithOrgActive(false))))
		require.Zero(t, pendingCount(), "a rule of an inactive organization is not listed")
		require.ErrorIs(t, f.service.ApproveRule(ctx, f.tenant.ID(), f.org.ID(), rule.ID()), port.ErrInvalid)

		require.NoError(t, store.SaveOrg(ctx, model.UpdateOrganization(f.org, model.WithOrgActive(true))))
		require.Equal(t, 1, pendingCount())
		_, err := store.FreezeResource(ctx, tenantScope, string(f.tenant.ID()), model.MatchCondition{})
		require.NoError(t, err)
		require.Zero(t, pendingCount(), "a rule of a frozen scope is not listed")
		require.ErrorIs(t, f.service.ApproveRule(ctx, f.tenant.ID(), f.org.ID(), rule.ID()), port.ErrResourceDeleted)

		saved, err := f.service.GetRule(ctx, f.org.ID(), rule.ID())
		require.NoError(t, err)
		require.False(t, saved.Approved())
	})
}

// A replica that answered there was nothing to tell sends to the notice as
// soon as another replica enrolled the member.
func TestEnrollmentNoticeReachesEveryReplica(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		ctx := t.Context()
		f := newEnrollmentFixture(t, store)
		f.rule(t, model.EnrollmentKindClaim, "iss", enrollmentIssuer, model.RoleMember)
		user := f.user(t, true)
		replica := service.NewEnrollmentService(store, store)
		unacknowledged, err := replica.HasUnacknowledgedNotice(ctx, user.ID())
		require.NoError(t, err)
		require.False(t, unacknowledged)

		enrollments, _, err := f.service.Enroll(ctx, f.tenant.ID(), user, fromIssuer(enrollmentIssuer))
		require.NoError(t, err)
		require.Len(t, enrollments, 1)
		unacknowledged, err = replica.HasUnacknowledgedNotice(ctx, user.ID())
		require.NoError(t, err)
		require.True(t, unacknowledged)

		require.NoError(t, f.service.Leave(ctx, user, f.org.ID()))
		unacknowledged, err = replica.HasUnacknowledgedNotice(ctx, user.ID())
		require.NoError(t, err)
		require.False(t, unacknowledged, "a membership that is gone is nothing to tell")
	})
}
