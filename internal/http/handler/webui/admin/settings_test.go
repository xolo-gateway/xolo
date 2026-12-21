package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

type memoryTenantSettings map[model.TenantID]model.TenantSettings

func (s memoryTenantSettings) GetTenantSettings(_ context.Context, id model.TenantID) (model.TenantSettings, error) {
	return s[id], nil
}

func (s memoryTenantSettings) SaveTenantSettings(_ context.Context, id model.TenantID, settings model.TenantSettings) error {
	s[id] = settings
	return nil
}

// The settings page shows and saves the settings of the request tenant, and
// of no other (#328).
func TestSettingsPage_SavesTheTenantSettings(t *testing.T) {
	store := memoryTenantSettings{"other": {VirtualModelsOnly: true}}
	h := (&Handler{}).WithTenantSettings(store)

	req := newOrgRequest(t, "/admin/settings", "virtual_models_only=on")
	tenantID := httpCtx.TenantID(req.Context())
	rec := httptest.NewRecorder()
	h.postSettings(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if !store[tenantID].VirtualModelsOnly {
		t.Fatal("the option was not saved")
	}

	req = newOrgRequest(t, "/admin/settings", "")
	tenantID = httpCtx.TenantID(req.Context())
	store[tenantID] = model.TenantSettings{VirtualModelsOnly: true}
	rec = httptest.NewRecorder()
	h.postSettings(rec, req)
	if store[tenantID].VirtualModelsOnly {
		t.Fatal("a switch posted off must turn the option off")
	}
	if !store["other"].VirtualModelsOnly {
		t.Fatal("another tenant's settings changed")
	}

	req = newOrgRequest(t, "/admin/settings?saved=1", "")
	req.Method = http.MethodGet
	store[httpCtx.TenantID(req.Context())] = model.TenantSettings{VirtualModelsOnly: true}
	rec = httptest.NewRecorder()
	h.getSettingsPage(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, body)
	}
	i := strings.Index(body, `name="virtual_models_only"`)
	if i < 0 {
		t.Fatal("the page must offer the option")
	}
	start := strings.LastIndex(body[:i], "<")
	if tag := body[start : i+strings.Index(body[i:], ">")]; !strings.Contains(tag, "checked") {
		t.Errorf("switch = %s, want checked", tag)
	}
}
