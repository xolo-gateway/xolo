package gorm

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// CreateEnrollmentRule implements port.EnrollmentStore.
func (s *Store) CreateEnrollmentRule(ctx context.Context, rule model.EnrollmentRule) error {
	return s.recorded(ctx, tracking("enrollment_rule", string(rule.ID())), func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Create(fromEnrollmentRule(rule)).Error)
	})
}

// UpdateEnrollmentRule implements port.EnrollmentStore.
func (s *Store) UpdateEnrollmentRule(ctx context.Context, rule model.EnrollmentRule) error {
	return s.recorded(ctx, tracking("enrollment_rule", string(rule.ID())), func(ctx context.Context, db *gorm.DB) error {
		result := db.Model(&EnrollmentRule{}).Where("id = ?", string(rule.ID())).Save(fromEnrollmentRule(rule))
		return errors.WithStack(result.Error)
	})
}

// DeleteEnrollmentRule implements port.EnrollmentStore.
func (s *Store) DeleteEnrollmentRule(ctx context.Context, id model.EnrollmentRuleID) error {
	// The applications of the rule stay: they remember which accounts the
	// organization already enrolled.
	return s.recorded(ctx, tracking("enrollment_rule", string(id)), func(ctx context.Context, db *gorm.DB) error {
		result := db.Delete(&EnrollmentRule{}, "id = ?", string(id))
		if result.Error != nil {
			return errors.WithStack(result.Error)
		}
		if result.RowsAffected == 0 {
			return errors.WithStack(port.ErrNotFound)
		}
		return nil
	})
}

// GetEnrollmentRuleByID implements port.EnrollmentStore.
func (s *Store) GetEnrollmentRuleByID(ctx context.Context, id model.EnrollmentRuleID) (model.EnrollmentRule, error) {
	var r EnrollmentRule
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		if err := db.First(&r, "id = ?", string(id)).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errors.WithStack(port.ErrNotFound)
			}
			return errors.WithStack(err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &wrappedEnrollmentRule{&r}, nil
}

// ListEnrollmentRules implements port.EnrollmentStore.
func (s *Store) ListEnrollmentRules(ctx context.Context, orgID model.OrgID) ([]model.EnrollmentRule, error) {
	var rows []*EnrollmentRule
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Where("org_id = ?", string(orgID)).Order("created_at, id").Find(&rows).Error)
	})
	if err != nil {
		return nil, err
	}
	return wrapEnrollmentRules(rows), nil
}

// ListActiveEnrollmentRules implements port.EnrollmentStore.
func (s *Store) ListActiveEnrollmentRules(ctx context.Context, tenantID model.TenantID) ([]model.EnrollmentRule, error) {
	var rows []*EnrollmentRule
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		active := db.Session(&gorm.Session{NewDB: true}).Model(&Organization{}).Select("id").
			Where("tenant_id = ? AND active <> 0", string(tenantID))
		return errors.WithStack(db.Where("enabled = ? AND approved = ? AND org_id IN (?)", true, true, active).
			Where(notFrozen("enrollment_rules", "enrollment_rules")).
			Order("created_at, id").Find(&rows).Error)
	})
	if err != nil {
		return nil, err
	}
	return wrapEnrollmentRules(rows), nil
}

// ListPendingEnrollmentRules implements port.EnrollmentStore.
func (s *Store) ListPendingEnrollmentRules(ctx context.Context, tenantID model.TenantID) ([]model.EnrollmentRule, error) {
	var rows []*EnrollmentRule
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		active := db.Session(&gorm.Session{NewDB: true}).Model(&Organization{}).Select("id").
			Where("tenant_id = ? AND active <> 0", string(tenantID))
		return errors.WithStack(db.Where("approved = ? AND org_id IN (?)", false, active).
			Where(notFrozen("enrollment_rules", "enrollment_rules")).
			Order("created_at, id").Find(&rows).Error)
	})
	if err != nil {
		return nil, err
	}
	return wrapEnrollmentRules(rows), nil
}

// ListAppliedEnrollmentRules implements port.EnrollmentStore.
func (s *Store) ListAppliedEnrollmentRules(ctx context.Context, userID model.UserID) ([]model.EnrollmentRuleID, error) {
	var ids []model.EnrollmentRuleID
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Model(&EnrollmentApplication{}).Where("user_id = ?", string(userID)).Pluck("rule_id", &ids).Error)
	})
	return ids, err
}

// RecordEnrollmentApplication implements port.EnrollmentStore.
func (s *Store) RecordEnrollmentApplication(ctx context.Context, rule model.EnrollmentRule, userID model.UserID) (bool, error) {
	recorded := false
	err := s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		result := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&EnrollmentApplication{
			RuleID: string(rule.ID()), UserID: string(userID), OrgID: string(rule.OrgID()),
		})
		recorded = result.RowsAffected == 1
		return errors.WithStack(result.Error)
	})
	return recorded, err
}

// CountEnrollmentApplications implements port.EnrollmentStore.
func (s *Store) CountEnrollmentApplications(ctx context.Context, orgID model.OrgID, userID model.UserID) (int64, error) {
	var count int64
	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Model(&EnrollmentApplication{}).
			Where("org_id = ? AND user_id = ?", string(orgID), string(userID)).Count(&count).Error)
	})
	return count, err
}

// AttachEnrollmentMembership implements port.EnrollmentStore.
func (s *Store) AttachEnrollmentMembership(ctx context.Context, ruleID model.EnrollmentRuleID, userID model.UserID, membershipID model.MembershipID) error {
	return s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Model(&EnrollmentApplication{}).
			Where("rule_id = ? AND user_id = ?", string(ruleID), string(userID)).
			Update("membership_id", string(membershipID)).Error)
	})
}

// GetEnrolledMembership implements port.EnrollmentStore.
func (s *Store) GetEnrolledMembership(ctx context.Context, orgID model.OrgID, userID model.UserID) (model.MembershipID, error) {
	var ids []string
	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Model(&EnrollmentApplication{}).
			Joins("JOIN memberships ON memberships.id = enrollment_applications.membership_id").
			Where("enrollment_applications.org_id = ? AND enrollment_applications.user_id = ?", string(orgID), string(userID)).
			Limit(1).Pluck("enrollment_applications.membership_id", &ids).Error)
	})
	if err != nil {
		return "", err
	}
	if len(ids) == 0 {
		return "", errors.WithStack(port.ErrNotFound)
	}
	return model.MembershipID(ids[0]), nil
}

// ListEnrollmentNotices implements port.EnrollmentStore.
func (s *Store) ListEnrollmentNotices(ctx context.Context, userID model.UserID) ([]model.EnrollmentNotice, error) {
	var rows []struct {
		OrgID          string
		OrgName        string
		OrgSlug        string
		RuleName       *string
		CreatedAt      time.Time
		AcknowledgedAt *time.Time
	}
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Model(&EnrollmentApplication{}).
			Select("enrollment_applications.org_id, organizations.name AS org_name, organizations.slug AS org_slug, "+
				"enrollment_rules.name AS rule_name, enrollment_applications.created_at, enrollment_applications.acknowledged_at").
			Joins("JOIN memberships ON memberships.id = enrollment_applications.membership_id AND memberships.user_id = enrollment_applications.user_id").
			Joins("JOIN organizations ON organizations.id = enrollment_applications.org_id").
			Joins("LEFT JOIN enrollment_rules ON enrollment_rules.id = enrollment_applications.rule_id").
			Where("enrollment_applications.user_id = ?", string(userID)).
			Order("enrollment_applications.created_at DESC, enrollment_applications.rule_id").
			Scan(&rows).Error)
	})
	if err != nil {
		return nil, err
	}
	notices := make([]model.EnrollmentNotice, 0, len(rows))
	for _, row := range rows {
		notice := model.EnrollmentNotice{
			OrgID: model.OrgID(row.OrgID), OrgName: row.OrgName, OrgSlug: row.OrgSlug,
			EnrolledAt: row.CreatedAt, Acknowledged: row.AcknowledgedAt != nil,
		}
		if row.RuleName != nil {
			notice.RuleName = *row.RuleName
		}
		notices = append(notices, notice)
	}
	return notices, nil
}

// HasUnacknowledgedEnrollment implements port.EnrollmentStore.
func (s *Store) HasUnacknowledgedEnrollment(ctx context.Context, userID model.UserID) (bool, error) {
	var found []int
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Model(&EnrollmentApplication{}).Select("1").
			Joins("JOIN memberships ON memberships.id = enrollment_applications.membership_id AND memberships.user_id = enrollment_applications.user_id").
			Where("enrollment_applications.user_id = ? AND enrollment_applications.acknowledged_at IS NULL", string(userID)).
			Limit(1).Scan(&found).Error)
	})
	return len(found) > 0, err
}

// AcknowledgeEnrollments implements port.EnrollmentStore.
func (s *Store) AcknowledgeEnrollments(ctx context.Context, userID model.UserID) error {
	return s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Model(&EnrollmentApplication{}).
			Where("user_id = ? AND membership_id <> '' AND acknowledged_at IS NULL", string(userID)).
			Update("acknowledged_at", time.Now()).Error)
	})
}

// MarkEnrollmentActivationPending implements port.EnrollmentStore.
func (s *Store) MarkEnrollmentActivationPending(ctx context.Context, userID model.UserID) error {
	return s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Clauses(clause.OnConflict{DoNothing: true}).Create(&EnrollmentPendingActivation{UserID: string(userID)}).Error)
	})
}

// IsEnrollmentActivationPending implements port.EnrollmentStore.
func (s *Store) IsEnrollmentActivationPending(ctx context.Context, userID model.UserID, since time.Time) (bool, error) {
	var count int64
	err := s.withRetry(ctx, false, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Model(&EnrollmentPendingActivation{}).
			Where("user_id = ? AND created_at >= ?", string(userID), since).Count(&count).Error)
	})
	return count > 0, err
}

// ClearEnrollmentActivationPending implements port.EnrollmentStore.
func (s *Store) ClearEnrollmentActivationPending(ctx context.Context, userID model.UserID) error {
	return s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Delete(&EnrollmentPendingActivation{}, "user_id = ?", string(userID)).Error)
	})
}

// PurgeEnrollmentActivationsPending implements port.EnrollmentStore.
func (s *Store) PurgeEnrollmentActivationsPending(ctx context.Context, before time.Time) (int64, error) {
	var purged int64
	err := s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		result := db.Where("created_at < ?", before).
			Where(notFrozen("enrollment_pending_activations", "enrollment_pending_activations")).
			Delete(&EnrollmentPendingActivation{})
		purged = result.RowsAffected
		return errors.WithStack(result.Error)
	})
	return purged, err
}

func wrapEnrollmentRules(rows []*EnrollmentRule) []model.EnrollmentRule {
	rules := make([]model.EnrollmentRule, 0, len(rows))
	for _, r := range rows {
		rules = append(rules, &wrappedEnrollmentRule{r})
	}
	return rules
}

var _ port.EnrollmentStore = (*Store)(nil)
