package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

// lockedPVMStore answers the personal virtual model reads and refuses every
// write with the error of the test, simulating a lifecycle freeze that
// committed after the caller's active-account check.
type lockedPVMStore struct {
	port.OrgStore
	port.VirtualModelStore
	port.MiddlewareStore
	port.PersonalVirtualModelStore
	port.SecretStore
	pvm      model.PersonalVirtualModel
	writeErr error
}

func (s *lockedPVMStore) GetPersonalVirtualModelByID(context.Context, model.PersonalVirtualModelID) (model.PersonalVirtualModel, error) {
	return s.pvm, nil
}
func (s *lockedPVMStore) CreatePersonalVirtualModel(context.Context, model.PersonalVirtualModel) error {
	return s.writeErr
}
func (s *lockedPVMStore) SavePersonalVirtualModel(context.Context, model.PersonalVirtualModel) error {
	return s.writeErr
}
func (s *lockedPVMStore) DeletePersonalVirtualModel(context.Context, model.PersonalVirtualModelID) error {
	return s.writeErr
}
func (s *lockedPVMStore) ListPersonalVirtualModels(context.Context, model.UserID) ([]model.PersonalVirtualModel, error) {
	return nil, nil
}
func (s *lockedPVMStore) ListVirtualModels(context.Context, model.OrgID) ([]model.VirtualModel, error) {
	return nil, nil
}
func (s *lockedPVMStore) ListMiddlewares(context.Context, model.OrgID) ([]model.Middleware, error) {
	return nil, nil
}

// A write refused because the member's lifecycle freeze commits answers 403,
// as the organization virtual model and middleware writes do, not 500.
func TestPersonalVMWriteRefusedByLifecycleFreezeAnswers403(t *testing.T) {
	tenant := model.NewTenant("tenant", "Tenant", "")
	user := model.NewUser(tenant.ID(), "test", "user", "u@test", "User", true, "user")
	pvm := model.NewPersonalVirtualModel(user.ID(), "mine", "")

	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodPost, "/api/personal-models", `{"name":"new"}`},
		{http.MethodPost, "/api/personal-models/import", `{"name":"imported"}`},
		{http.MethodPut, "/api/personal-models/" + string(pvm.ID()), `{"description":"d"}`},
		{http.MethodDelete, "/api/personal-models/" + string(pvm.ID()), ``},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			store := &lockedPVMStore{pvm: pvm, writeErr: port.ErrResourceDeleted}
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			ctx := httpCtx.SetTenant(httpCtx.SetUser(req.Context(), user), tenant)
			ctx = httpCtx.SetPermissionResolver(ctx, func(context.Context, model.OrgID) (rbac.PermissionSet, error) {
				return rbac.NewPermissionSet([]string{string(rbac.PermVirtualModelsWrite), string(rbac.PermMiddlewaresWrite)}, nil), nil
			})
			rec := httptest.NewRecorder()
			h := NewHandler(nil, store, store, store, store, store, nil, nil)
			h.ServeHTTP(rec, req.WithContext(ctx))
			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		})
	}
}
