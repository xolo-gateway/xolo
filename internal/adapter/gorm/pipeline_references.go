package gorm

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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

// middlewaresTargeting returns the middlewares selected by query whose
// targets name a virtual model drop reports true for, with the targets left
// once those are removed. Only the rows mentioning a virtual target are
// decoded; a row that does not decode is left alone, as the runtime ignores
// it.
func middlewaresTargeting(query *gorm.DB, drop func(id string) bool) ([]targetingMiddleware, error) {
	var rows []Middleware
	if err := query.Select("id", "targets_json").Order("id").Find(&rows).Error; err != nil {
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

// middlewaresTargetingVirtualModel returns the middlewares of the virtual
// model's organization whose targets name it, the only ones a target may
// name.
//
// On PostgreSQL the rows are locked, in id order, until the end of the
// transaction, before they are read: the targets are rewritten from what is
// read here, and two deletions of virtual models a middleware targets would
// otherwise both rewrite them from the same value, the second one restoring
// the target the first one removed. SQLite needs no lock, as for
// lockTeamMiddlewares.
func middlewaresTargetingVirtualModel(db *gorm.DB, id string) ([]targetingMiddleware, error) {
	var orgs []string
	if err := db.Model(&VirtualModel{}).Where("id = ?", id).Pluck("org_id", &orgs).Error; err != nil {
		return nil, errors.WithStack(err)
	}
	if len(orgs) == 0 {
		return nil, nil
	}
	query := db.Model(&Middleware{}).Where("org_id = ? AND targets_json LIKE ?", orgs[0], "%"+id+"%")
	if isPostgres(db) {
		query = query.Clauses(clause.Locking{Strength: "NO KEY UPDATE"})
	}
	return middlewaresTargeting(query, func(target string) bool { return target == id })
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

// The writers adding a reference lock the pipelines it names (#305): a
// deletion locks its row before it reads the referrers it removes, so either
// the writer waits and sees the pipeline gone, or the deletion waits and
// removes the reference the writer committed. Every writer locks the virtual
// models before the middlewares, as a deletion of a virtual model locks its
// row before the middlewares targeting it, so that they never wait on each
// other in opposite orders across the two tables. Within a table, the rows a
// writer names are locked one by one in id order. The multi-row locks of
// lockTeamMiddlewares and middlewaresTargetingVirtualModel do not order their
// acquisitions: a deadlock between them is detected by PostgreSQL and the
// transaction replayed (40P01 is retryable), never committed half-done.

// lockForDeletion locks, on PostgreSQL, the row of a virtual model or a
// middleware about to be deleted, before its referrers are read. SQLite needs
// no lock, as for lockTeamMiddlewares.
func lockForDeletion(db *gorm.DB, table, id string) error {
	if !isPostgres(db) {
		return nil
	}
	var ids []string
	err := db.Table(table).Where("id = ?", id).Clauses(clause.Locking{Strength: "UPDATE"}).Pluck("id", &ids).Error
	return errors.WithStack(err)
}

// lockForUpdate locks, on PostgreSQL, the row of a virtual model or a
// middleware about to be updated, FOR NO KEY UPDATE, which waits for a
// deletion holding it, and returns port.ErrNotFound when it is gone.
func lockForUpdate(db *gorm.DB, table, id string) error {
	query := db.Table(table).Where("id = ?", id)
	if isPostgres(db) {
		query = query.Clauses(clause.Locking{Strength: "NO KEY UPDATE"})
	}
	var ids []string
	if err := query.Pluck("id", &ids).Error; err != nil {
		return errors.WithStack(err)
	}
	if len(ids) == 0 {
		return errors.Wrapf(port.ErrNotFound, "%s %q not found", table, id)
	}
	return nil
}

// trackingPipelineDeletion designates a virtual model or a middleware and
// everything removed with it, its row locked first.
func trackingPipelineDeletion(kind, id string) func(*mutationRecorder) error {
	return func(r *mutationRecorder) error {
		if err := lockForDeletion(r.db, resourceTables[kind], id); err != nil {
			return err
		}
		return trackingTree(kind, id)(r)
	}
}

// lockReferenced locks, on PostgreSQL, the rows of table the ids name in the
// organization, FOR KEY SHARE, and returns those found: a deletion waits for
// the writer, or the writer finds the row gone. The rows are locked one by
// one in id order: a single statement locks them in the order of its scan,
// whatever its ORDER BY. That is one statement per pipeline the write names,
// bounded by what one team or middleware references.
func lockReferenced(db *gorm.DB, table, orgID string, ids []string) (map[string]bool, error) {
	found := map[string]bool{}
	if len(ids) == 0 {
		return found, nil
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if !isPostgres(db) {
		var rows []string
		if err := db.Table(table).Where("org_id = ? AND id IN ?", orgID, ids).Pluck("id", &rows).Error; err != nil {
			return nil, errors.WithStack(err)
		}
		for _, id := range rows {
			found[id] = true
		}
		return found, nil
	}
	for _, id := range ids {
		var rows []string
		err := db.Table(table).Where("org_id = ? AND id = ?", orgID, id).
			Clauses(clause.Locking{Strength: "KEY SHARE"}).Pluck("id", &rows).Error
		if err != nil {
			return nil, errors.WithStack(err)
		}
		if len(rows) > 0 {
			found[id] = true
		}
	}
	return found, nil
}

// refuseMissing returns port.ErrParentNotFound for the first of the added
// references not found. A reference the referrer already holds is left
// alone: it matches nothing at run time, and refusing it would make the
// referrer unwritable.
func refuseMissing(what string, added []string, found map[string]bool) error {
	for _, id := range added {
		if !found[id] {
			return errors.Wrapf(port.ErrParentNotFound, "%s %q not found", what, id)
		}
	}
	return nil
}

// addedTo returns the ids of wanted that held lacks.
func addedTo(wanted, held []string) []string {
	var added []string
	for _, id := range wanted {
		if !slices.Contains(held, id) {
			added = append(added, id)
		}
	}
	return added
}

// virtualTargets returns the virtual models the targets name.
func virtualTargets(targets []model.ModelRef) []string {
	var ids []string
	for _, ref := range targets {
		if ref.Kind == model.ModelRefKindVirtual {
			ids = append(ids, ref.ID)
		}
	}
	return ids
}

// lockMiddlewareWrite locks the virtual models the middleware targets, then,
// for an update, the middleware's own row, and refuses a target added that is
// not a virtual model of its organization.
//
// An update of a middleware deleted meanwhile is refused with
// port.ErrNotFound rather than inserting it again: the upsert would otherwise
// bring it back without its team attachments, running for the whole
// organization, after its deletion was published.
func lockMiddlewareWrite(db *gorm.DB, row *Middleware, targets []model.ModelRef, update bool) error {
	wanted := virtualTargets(targets)
	found, err := lockReferenced(db, "virtual_models", row.OrgID, wanted)
	if err != nil {
		return err
	}
	var held []string
	if update {
		query := db.Model(&Middleware{}).Select("targets_json").Where("id = ?", row.ID)
		if isPostgres(db) {
			query = query.Clauses(clause.Locking{Strength: "NO KEY UPDATE"})
		}
		var current []Middleware
		if err := query.Find(&current).Error; err != nil {
			return errors.WithStack(err)
		}
		if len(current) == 0 {
			return errors.Wrapf(port.ErrNotFound, "middleware %q not found", row.ID)
		}
		held = heldVirtualTargets(current[0].TargetsJSON, wanted)
	}
	return refuseMissing("virtual model", addedTo(wanted, held), found)
}

// heldVirtualTargets returns the virtual models the stored targets name. A
// value that does not decode, which the runtime ignores, holds the ids of
// wanted it mentions: refusing them would make the middleware unwritable.
func heldVirtualTargets(raw string, wanted []string) []string {
	var targets []model.ModelRef
	if raw == "" {
		return nil
	}
	if json.Unmarshal([]byte(raw), &targets) == nil {
		return virtualTargets(targets)
	}
	var held []string
	for _, id := range wanted {
		// The id as a JSON string, so that "vm-1" does not hold "vm-10".
		if strings.Contains(raw, `"`+id+`"`) {
			held = append(held, id)
		}
	}
	return held
}

// lockTeamReferences locks the virtual models the team grants and the
// middlewares attached to it, and refuses a reference added that is not one
// of its organization.
func lockTeamReferences(db *gorm.DB, row *Team) error {
	var wantedModels, wantedMiddlewares []string
	for _, g := range row.ModelGrants {
		if g.ModelKind == rbac.ModelKindVirtual {
			wantedModels = append(wantedModels, g.ModelID)
		}
	}
	for _, m := range row.Middlewares {
		wantedMiddlewares = append(wantedMiddlewares, m.MiddlewareID)
	}
	models, err := lockReferenced(db, "virtual_models", row.OrgID, wantedModels)
	if err != nil {
		return err
	}
	middlewares, err := lockReferenced(db, "middlewares", row.OrgID, wantedMiddlewares)
	if err != nil {
		return err
	}
	if len(wantedModels) == 0 && len(wantedMiddlewares) == 0 {
		return nil
	}
	var heldModels, heldMiddlewares []string
	if err := db.Model(&TeamModelGrant{}).Where("team_id = ? AND model_kind = ?", row.ID, rbac.ModelKindVirtual).
		Pluck("model_id", &heldModels).Error; err != nil {
		return errors.WithStack(err)
	}
	if err := db.Model(&TeamMiddleware{}).Where("team_id = ?", row.ID).Pluck("middleware_id", &heldMiddlewares).Error; err != nil {
		return errors.WithStack(err)
	}
	if err := refuseMissing("virtual model", addedTo(wantedModels, heldModels), models); err != nil {
		return err
	}
	return refuseMissing("middleware", addedTo(wantedMiddlewares, heldMiddlewares), middlewares)
}
