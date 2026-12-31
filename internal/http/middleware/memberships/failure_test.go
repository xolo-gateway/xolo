package memberships

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authz"
)

type stubOrgStore struct {
	port.OrgStore
	err error
}

func (s stubOrgStore) GetUserMemberships(_ context.Context, userID model.UserID) ([]model.Membership, error) {
	if s.err != nil {
		return nil, s.err
	}
	return []model.Membership{model.NewMembership(userID, "org-1")}, nil
}

// A failure to read the memberships reaches the handlers, which tell it from
// a user without an organization.
func TestMiddlewareKeepsTheFailure(t *testing.T) {
	boom := errors.New("boom")
	user := model.NewUser(testTenantID, "oidc", "u1", "u1@example.com", "U1", true, authz.RoleUser)
	for name, tc := range map[string]struct {
		user  model.User
		store error
		want  error
		count int
	}{
		"read":      {user: user, count: 1},
		"failure":   {user: user, store: boom, want: boom},
		"anonymous": {store: boom},
	} {
		t.Run(name, func(t *testing.T) {
			var ctx context.Context
			next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() })
			req := httptest.NewRequest("GET", "/", nil)
			if tc.user != nil {
				req = req.WithContext(httpCtx.SetUser(req.Context(), tc.user))
			}
			Middleware(stubOrgStore{err: tc.store}, &stubRoleStore{})(next).ServeHTTP(httptest.NewRecorder(), req)
			require.NotNil(t, ctx, "the request goes on")
			require.ErrorIs(t, httpCtx.MembershipsError(ctx), tc.want)
			require.Len(t, httpCtx.Memberships(ctx), tc.count)
		})
	}
}
