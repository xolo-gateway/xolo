package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The plugin page loads no input.min.js: a password toggle on it would POST the
// configuration form without toggling anything.
func TestPluginPageHasNoPasswordToggle(t *testing.T) {
	_, ui, _ := newOAuthPlugin(t)
	rec := uiRequest(t, ui, http.MethodGet, "/", "user-1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /: %d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `name="auth_value"`) {
		t.Fatalf("auth_value must render for the test to mean anything: %s", body)
	}
	if strings.Contains(body, `data-tui-input-toggle-password`) {
		t.Error("password toggle rendered, but the page loads no input.min.js: clicking would POST the form")
	}
}

// refusingHostClient refuses the secret the way the host does when the
// control plane owns the pipeline that places the node, and records whether
// the configuration was saved.
type refusingHostClient struct {
	*fakeHostClient
	saved *bool
}

func (c refusingHostClient) SaveConfig(context.Context, string, string, string) error {
	*c.saved = true
	return nil
}

func (c refusingHostClient) SetSecret(context.Context, string, string, string, string, string) error {
	return fmt.Errorf("SetSecret gRPC: %w", status.Error(codes.PermissionDenied, "the secrets of this pipeline are managed by the control plane"))
}

// A credential the host refuses is answered as a refusal the member can
// read, and leaves the configuration as it was.
func TestSaveConfigRefusedSecret(t *testing.T) {
	_, ui, hc := newOAuthPlugin(t)
	saved := false
	form := url.Values{"endpoint": {"https://mcp.example.net/mcp"}, "auth_value": {"s3cr3t"}}
	req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Xolo-Org-Id", "org-1")
	req.Header.Set("X-Xolo-Secret-Scope-Id", "org-1")
	req.Header.Set("X-Xolo-Node-Id", "node-1")
	ctx := pluginsdk.ContextWithHostClientForTest(req.Context(), refusingHostClient{hc, &saved})
	ctx = pluginsdk.ContextWithPluginNameForTest(ctx, "mcp-bridge")
	rec := httptest.NewRecorder()
	ui.ServeHTTP(rec, req.WithContext(ctx))

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d (%s)", rec.Code, rec.Body)
	}
	if body := rec.Body.String(); strings.Contains(body, "gRPC") || strings.Contains(body, "plugin.mcp_bridge") {
		t.Errorf("expected a translated message, got %q", body)
	}
	if saved {
		t.Error("the configuration was saved without its credential")
	}
}
