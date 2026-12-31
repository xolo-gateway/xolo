package webui

import (
	"context"
	"net/http"
	"slices"

	"github.com/xolo-gateway/xolo/internal/core/model"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authz"
	"github.com/pkg/errors"
)

// requireMemberships answers the error page when the memberships of the user
// could not be read: the pages would take them for someone without an
// organization. The memberships middleware logged the failure.
func requireMemberships(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if httpCtx.MembershipsError(r.Context()) != nil {
			common.InternalError(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// canAccessModelsPage returns an AssertFunc that allows access to /models if
// the user has PermModelUseOrg, PermModelUseVirtual, or any per-model grant in
// at least one of their org memberships.
func (h *Handler) canAccessModelsPage() authz.AssertFunc {
	return func(ctx context.Context, user model.User) (bool, error) {
		if user == nil {
			return false, nil
		}
		if slices.Contains(user.Roles(), authz.RoleAdmin) {
			return true, nil
		}
		for _, m := range httpCtx.Memberships(ctx) {
			set, err := h.roleStore.ResolveEffectivePermissions(ctx, user.ID(), m.OrgID())
			if err != nil {
				return false, errors.WithStack(err)
			}
			if set.HasAnyModelAccess("") {
				return true, nil
			}
		}
		return false, nil
	}
}

// assertModelAccess gates the models page on canAccessModelsPage. Permissions
// that cannot be resolved answer the error page: authz.Middleware would answer
// plain text, which the shell of the console does not show.
func (h *Handler) assertModelAccess(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		allowed, err := authz.Assert(ctx, httpCtx.User(ctx), h.canAccessModelsPage())
		if err != nil {
			common.HandleError(w, r, errors.WithStack(err))
			return
		}
		if !allowed {
			h.getForbiddenPage(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
