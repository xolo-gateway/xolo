package gorm

import (
	"strings"

	"github.com/google/uuid"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"gorm.io/gorm"
)

const teamEnvelopesMigrationID = "202612140001"

// migrateTeamEnvelopes prepares the reservation of the team envelopes (issue
// #299).
//
// A member budget was keyed by the user alone, so a budget set in one
// organization applied in every other organization of the member. It is now
// keyed by "<org id>:<user id>": a budget whose member belongs to several
// organizations is copied into each of them, which keeps the limits that
// applied, the first membership keeping the key of the budget and the feed
// announcing the others. A budget whose member belongs to no organization
// applied nowhere and is removed.
//
// The out-of-team counters, of the organizations and of their members, are
// then filled from the usage history.
func migrateTeamEnvelopes(tx *gorm.DB) error {
	var quotas []*Quota
	if err := tx.Where("scope = ? AND scope_id NOT LIKE ?", string(model.QuotaScopeUser), "%:%").Order("id").Find(&quotas).Error; err != nil {
		return errors.WithStack(err)
	}
	before := map[mutationKey][]byte{}
	var keys []mutationKey
	for _, quota := range quotas {
		key := mutationKey{"quota", quota.ID}
		raw, err := mutationSnapshot(tx, key)
		if err != nil {
			return errors.WithStack(err)
		}
		before[key] = raw
		keys = append(keys, key)

		var orgs []string
		if err := tx.Model(&Membership{}).Where("user_id = ?", quota.ScopeID).Order("created_at, id").Pluck("org_id", &orgs).Error; err != nil {
			return errors.WithStack(err)
		}
		if len(orgs) == 0 {
			if err := tx.Delete(&Quota{}, "id = ?", quota.ID).Error; err != nil {
				return errors.WithStack(err)
			}
			continue
		}
		userID := model.UserID(quota.ScopeID)
		if err := tx.Model(&Quota{}).Where("id = ?", quota.ID).
			UpdateColumn("scope_id", model.OrgMemberScopeID(model.OrgID(orgs[0]), userID)).Error; err != nil {
			return errors.WithStack(err)
		}
		for _, orgID := range orgs[1:] {
			copied := *quota
			copied.ID = uuid.NewString()
			copied.ScopeID = model.OrgMemberScopeID(model.OrgID(orgID), userID)
			if err := tx.Create(&copied).Error; err != nil {
				return errors.WithStack(err)
			}
			key := mutationKey{"quota", copied.ID}
			before[key] = []byte("null")
			keys = append(keys, key)
		}
	}
	if err := publishProjections(tx.Statement.Context, tx, nil, before, keys); err != nil {
		return err
	}
	return rebuildOutOfTeamCounters(tx)
}

// rebuildOutOfTeamCounters empties the out-of-team counters and fills them
// again from the usage history.
func rebuildOutOfTeamCounters(tx *gorm.DB) error {
	scopes := []string{string(model.QuotaScopeOrgUnteamed), string(model.QuotaScopeOrgMember)}
	if err := tx.Exec("DELETE FROM "+quotaUsageTable+" WHERE scope IN ?", scopes).Error; err != nil {
		return errors.WithStack(err)
	}
	return insertOutOfTeamCounters(tx, " AND team_id = ''")
}

// rollbackTeamEnvelopes keys the member budgets by the user again, keeping one
// per member, and drops the out-of-team counters. It does not bring back the
// budgets the migration removed, those of users who belonged to no
// organization: they applied to no request, and none of them is restored.
func rollbackTeamEnvelopes(tx *gorm.DB) error {
	if err := tx.Exec("DELETE FROM "+quotaUsageTable+" WHERE scope IN ?",
		[]string{string(model.QuotaScopeOrgUnteamed), string(model.QuotaScopeOrgMember)}).Error; err != nil {
		return errors.WithStack(err)
	}
	if err := tx.Where("scope = ?", string(model.QuotaScopeOrgMember)).Delete(&Quota{}).Error; err != nil {
		return errors.WithStack(err)
	}
	var quotas []*Quota
	if err := tx.Where("scope = ? AND scope_id LIKE ?", string(model.QuotaScopeUser), "%:%").Order("created_at, id").Find(&quotas).Error; err != nil {
		return errors.WithStack(err)
	}
	seen := map[string]bool{}
	for _, quota := range quotas {
		_, userID, _ := strings.Cut(quota.ScopeID, ":")
		if seen[userID] {
			if err := tx.Delete(&Quota{}, "id = ?", quota.ID).Error; err != nil {
				return errors.WithStack(err)
			}
			continue
		}
		seen[userID] = true
		if err := tx.Model(&Quota{}).Where("id = ?", quota.ID).UpdateColumn("scope_id", userID).Error; err != nil {
			return errors.WithStack(err)
		}
	}
	return nil
}
