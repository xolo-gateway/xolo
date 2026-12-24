package profile

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

// frozenPVMStore serves one personal virtual model and refuses its writes with
// port.ErrResourceDeleted, like a lifecycle freeze committed after the
// account check.
type frozenPVMStore struct {
	port.PersonalVirtualModelStore
	userID model.UserID
	vm     model.PersonalVirtualModel
}

func (s *frozenPVMStore) GetPersonalVirtualModelByName(context.Context, model.UserID, string) (model.PersonalVirtualModel, error) {
	return nil, port.ErrNotFound
}

func (s *frozenPVMStore) GetPersonalVirtualModelByID(_ context.Context, id model.PersonalVirtualModelID) (model.PersonalVirtualModel, error) {
	if s.vm != nil && s.vm.ID() == id {
		return s.vm, nil
	}
	return nil, port.ErrNotFound
}

func (s *frozenPVMStore) CreatePersonalVirtualModel(context.Context, model.PersonalVirtualModel) error {
	return port.ErrResourceDeleted
}

func (s *frozenPVMStore) SavePersonalVirtualModel(context.Context, model.PersonalVirtualModel) error {
	return port.ErrResourceDeleted
}

func (s *frozenPVMStore) DeletePersonalVirtualModel(context.Context, model.PersonalVirtualModelID) error {
	return port.ErrResourceDeleted
}

// TestPersonalModelWrite_FrozenAnswers403 pins issue #397: a personal virtual
// model write refused because the member's deletion freeze committed answers
// 403, not a 500 or a redirect, in the web UI too.
func TestPersonalModelWrite_FrozenAnswers403(t *testing.T) {
	tenant := model.NewTenant("test", "Tenant", "")
	user := model.NewUser(tenant.ID(), "test", "subject", "user@xolo.test", "Ada", true, model.PlatformRoleUser)
	vm := model.NewPersonalVirtualModel(user.ID(), "mine", "")

	for _, tc := range []struct {
		name   string
		method string
		path   string
		form   url.Values
		handle func(h *Handler, w http.ResponseWriter, r *http.Request)
	}{
		{
			name:   "create",
			method: http.MethodPost,
			path:   "/personal-models",
			form:   url.Values{"name": {"new"}},
			handle: func(h *Handler, w http.ResponseWriter, r *http.Request) { h.createPersonalModel(w, r) },
		},
		{
			name:   "update",
			method: http.MethodPost,
			path:   "/personal-models/" + string(vm.ID()) + "/edit",
			form:   url.Values{"name": {"mine"}, "description": {"d"}},
			handle: func(h *Handler, w http.ResponseWriter, r *http.Request) { h.updatePersonalModel(w, r) },
		},
		{
			name:   "delete",
			method: http.MethodDelete,
			path:   "/personal-models/" + string(vm.ID()),
			handle: func(h *Handler, w http.ResponseWriter, r *http.Request) { h.deletePersonalModel(w, r) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &frozenPVMStore{userID: user.ID(), vm: vm}
			h := NewHandler(nil, nil, nil, nil, store, nil, nil)

			body := ""
			if tc.form != nil {
				body = tc.form.Encode()
			}
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if tc.form == nil {
				req.Header.Del("Content-Type")
			}
			req.SetPathValue("vmID", string(vm.ID()))
			ctx := httpCtx.SetUser(req.Context(), user)
			ctx = httpCtx.SetTenant(ctx, tenant)
			ctx = httpCtx.SetBaseURL(ctx, "http://xolo.test")
			req = req.WithContext(ctx)

			rr := httptest.NewRecorder()
			tc.handle(h, rr, req)

			if rr.Code != http.StatusForbidden {
				t.Fatalf("expected 403, got %d: %s", rr.Code, rr.Body.String())
			}
		})
	}
}
