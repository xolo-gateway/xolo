package gorm

import (
	"encoding/json"
	"slices"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"gorm.io/gorm"
)

// The rows designating a virtual model or a middleware go with it (#164):
// the team grants of a virtual model, the middleware targets naming it, and
// the team attachments of a middleware. They are tracked before the
// deletion, so that the settings of the teams and the middlewares they
// change are published in the same transaction, and refused, the deletion
// with them, when another write authority owns one of them.

// teamsGrantingVirtualModel returns the teams holding a grant on the virtual
// model.
func teamsGrantingVirtualModel(db *gorm.DB, id string) ([]string, error) {
	var teams []string
	err := db.Model(&TeamModelGrant{}).Where("model_kind = ? AND model_id = ?", rbac.ModelKindVirtual, id).
		Order("team_id").Pluck("team_id", &teams).Error
	return teams, errors.WithStack(err)
}

// teamsAttachingMiddleware returns the teams the middleware is attached to.
func teamsAttachingMiddleware(db *gorm.DB, id string) ([]string, error) {
	var teams []string
	err := db.Model(&TeamMiddleware{}).Where("middleware_id = ?", id).Order("team_id").Pluck("team_id", &teams).Error
	return teams, errors.WithStack(err)
}

// targetingMiddleware is a middleware whose targets name virtual models
// outside of a set, with the targets it keeps.
type targetingMiddleware struct {
	id   string
	kept []model.ModelRef
}

// middlewaresTargeting returns the middlewares whose targets name a virtual
// model drop reports true for, with the targets left once those are removed.
// Only the rows mentioning a virtual target are decoded; a row that does not
// decode is left alone, as the runtime ignores it.
func middlewaresTargeting(db *gorm.DB, like string, drop func(id string) bool) ([]targetingMiddleware, error) {
	var rows []Middleware
	if err := db.Model(&Middleware{}).Select("id", "targets_json").Where("targets_json LIKE ?", like).Order("id").Find(&rows).Error; err != nil {
		return nil, errors.WithStack(err)
	}
	var found []targetingMiddleware
	for _, row := range rows {
		var targets []model.ModelRef
		if json.Unmarshal([]byte(row.TargetsJSON), &targets) != nil {
			continue
		}
		kept := slices.DeleteFunc(slices.Clone(targets), func(ref model.ModelRef) bool {
			return ref.Kind == model.ModelRefKindVirtual && drop(ref.ID)
		})
		if len(kept) != len(targets) {
			found = append(found, targetingMiddleware{id: row.ID, kept: kept})
		}
	}
	return found, nil
}

// middlewaresTargetingVirtualModel returns the middlewares whose targets
// name the virtual model.
func middlewaresTargetingVirtualModel(db *gorm.DB, id string) ([]targetingMiddleware, error) {
	return middlewaresTargeting(db, "%"+id+"%", func(target string) bool { return target == id })
}

// setMiddlewareTargets stores the targets a middleware keeps.
func setMiddlewareTargets(db *gorm.DB, mw targetingMiddleware) error {
	raw := "[]"
	if len(mw.kept) > 0 {
		data, err := json.Marshal(mw.kept)
		if err != nil {
			return errors.WithStack(err)
		}
		raw = string(data)
	}
	return errors.WithStack(db.Model(&Middleware{}).Where("id = ?", mw.id).Update("targets_json", raw).Error)
}

// trackVirtualModelReferrers designates the settings of the teams granting
// the virtual model and the middlewares targeting it.
func (r *mutationRecorder) trackVirtualModelReferrers(id string) error {
	teams, err := teamsGrantingVirtualModel(r.db, id)
	if err != nil {
		return err
	}
	for _, team := range teams {
		if err := r.track("team_settings", team); err != nil {
			return err
		}
	}
	middlewares, err := middlewaresTargetingVirtualModel(r.db, id)
	if err != nil {
		return err
	}
	for _, mw := range middlewares {
		if err := r.track("middleware", mw.id); err != nil {
			return err
		}
	}
	return nil
}

// trackMiddlewareReferrers designates the settings of the teams the
// middleware is attached to.
func (r *mutationRecorder) trackMiddlewareReferrers(id string) error {
	teams, err := teamsAttachingMiddleware(r.db, id)
	if err != nil {
		return err
	}
	for _, team := range teams {
		if err := r.track("team_settings", team); err != nil {
			return err
		}
	}
	return nil
}

// removeVirtualModelReferences deletes the team grants of the virtual model
// and removes it from the targets of the middlewares.
func removeVirtualModelReferences(db *gorm.DB, id string) error {
	if err := db.Where("model_kind = ? AND model_id = ?", rbac.ModelKindVirtual, id).Delete(&TeamModelGrant{}).Error; err != nil {
		return errors.WithStack(err)
	}
	middlewares, err := middlewaresTargetingVirtualModel(db, id)
	if err != nil {
		return err
	}
	for _, mw := range middlewares {
		if err := setMiddlewareTargets(db, mw); err != nil {
			return err
		}
	}
	return nil
}

// removeMiddlewareReferences deletes the team attachments of the middleware.
func removeMiddlewareReferences(db *gorm.DB, id string) error {
	return errors.WithStack(db.Where("middleware_id = ?", id).Delete(&TeamMiddleware{}).Error)
}
