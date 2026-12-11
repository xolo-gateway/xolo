package gorm

import (
	"context"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (s *Store) CreateMiddleware(ctx context.Context, mw model.Middleware) error {
	return s.recorded(ctx, tracking("middleware", string(mw.ID())), func(ctx context.Context, db *gorm.DB) error {
		row := fromMiddleware(mw)
		if err := lockMiddlewareWrite(db, row, mw.Targets(), false); err != nil {
			return err
		}
		if err := db.Create(row).Error; err != nil {
			// gorm.ErrDuplicatedKey is only produced when
			// db.Config.TranslateError is true, which we do not set;
			// inspect the driver error directly via the local
			// isUniqueViolation helper to translate a collision on
			// idx_mw_org_name into port.ErrAlreadyExists.
			if isUniqueViolation(err, "org_id", "name") {
				return errors.WithStack(port.ErrAlreadyExists)
			}
			return errors.WithStack(err)
		}
		return nil
	})
}

func (s *Store) GetMiddlewareByID(ctx context.Context, id model.MiddlewareID) (model.Middleware, error) {
	var mw Middleware
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		if err := db.First(&mw, "id = ?", string(id)).Error; err != nil {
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
	return &wrappedMiddleware{&mw}, nil
}

func (s *Store) ListMiddlewares(ctx context.Context, orgID model.OrgID) ([]model.Middleware, error) {
	return s.queryMiddlewares(ctx, func(db *gorm.DB) *gorm.DB {
		return db.Where("org_id = ?", string(orgID)).Order("priority ASC").Order("name ASC")
	})
}

func (s *Store) ListEnabledMiddlewares(ctx context.Context, orgID model.OrgID) ([]model.Middleware, error) {
	return s.queryMiddlewares(ctx, func(db *gorm.DB) *gorm.DB {
		return db.Where("org_id = ? AND enabled = ?", string(orgID), true).Order("priority ASC").Order("name ASC")
	})
}

func (s *Store) queryMiddlewares(ctx context.Context, scope func(*gorm.DB) *gorm.DB) ([]model.Middleware, error) {
	var mws []*Middleware
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(scope(db).Find(&mws).Error)
	})
	if err != nil {
		return nil, err
	}
	result := make([]model.Middleware, 0, len(mws))
	for _, mw := range mws {
		result = append(result, &wrappedMiddleware{mw})
	}
	return result, nil
}

// SaveMiddleware updates an existing middleware, port.ErrNotFound when it was
// deleted.
func (s *Store) SaveMiddleware(ctx context.Context, mw model.Middleware) error {
	return s.recorded(ctx, tracking("middleware", string(mw.ID())), func(ctx context.Context, db *gorm.DB) error {
		row := fromMiddleware(mw)
		if err := lockMiddlewareWrite(db, row, mw.Targets(), true); err != nil {
			return err
		}
		return errors.WithStack(db.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "id"}},
			UpdateAll: true,
		}).Create(row).Error)
	})
}

func (s *Store) DeleteMiddleware(ctx context.Context, id model.MiddlewareID) error {
	return s.recorded(ctx, trackingPipelineDeletion("middleware", string(id)), func(ctx context.Context, db *gorm.DB) error {
		// Already locked by the tracking step, which a transaction-bound
		// store without a recorder skips: locking twice is free.
		if err := lockForDeletion(db, "middlewares", string(id)); err != nil {
			return err
		}
		if err := removeMiddlewareReferences(db, string(id)); err != nil {
			return err
		}
		result := db.Delete(&Middleware{}, "id = ?", string(id))
		if result.Error != nil {
			return errors.WithStack(result.Error)
		}
		if result.RowsAffected == 0 {
			return errors.WithStack(port.ErrNotFound)
		}
		return nil
	})
}

var _ port.MiddlewareStore = &Store{}
