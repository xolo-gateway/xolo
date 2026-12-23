package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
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

// refusingHostClient refuses the secret with code, the way the host does
// when the control plane owns the pipeline that places the node
// (PermissionDenied) or when the value is out of bounds (InvalidArgument),
// and records whether the configuration was saved.
type refusingHostClient struct {
	*fakeHostClient
	code  codes.Code
	saved *bool
}

func (c refusingHostClient) SaveConfig(context.Context, string, string, string) error {
	*c.saved = true
	return nil
}

func (c refusingHostClient) SetSecret(context.Context, string, string, string, string, string) error {
	return fmt.Errorf("SetSecret gRPC: %w", status.Error(c.code, "refused by the host"))
}

// A credential the host refuses is answered as a refusal the member can
// read, and leaves the configuration as it was.
func TestSaveConfigRefusedSecret(t *testing.T) {
	for code, want := range map[codes.Code]int{
		codes.PermissionDenied: http.StatusForbidden,
		codes.InvalidArgument:  http.StatusBadRequest,
	} {
		t.Run(code.String(), func(t *testing.T) {
			_, ui, hc := newOAuthPlugin(t)
			saved := false
			form := url.Values{"endpoint": {"https://mcp.example.net/mcp"}, "auth_value": {"s3cr3t"}}
			req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("X-Xolo-Org-Id", "org-1")
			req.Header.Set("X-Xolo-Secret-Scope-Id", "org-1")
			req.Header.Set("X-Xolo-Node-Id", "node-1")
			ctx := pluginsdk.ContextWithHostClientForTest(req.Context(), refusingHostClient{hc, code, &saved})
			ctx = pluginsdk.ContextWithPluginNameForTest(ctx, "mcp-bridge")
			rec := httptest.NewRecorder()
			ui.ServeHTTP(rec, req.WithContext(ctx))

			if rec.Code != want {
				t.Fatalf("expected %d, got %d (%s)", want, rec.Code, rec.Body)
			}
			if body := rec.Body.String(); strings.Contains(body, "gRPC") || strings.Contains(body, "plugin.mcp_bridge") {
				t.Errorf("expected a translated message, got %q", body)
			}
			if saved {
				t.Error("the configuration was saved without its credential")
			}
		})
	}
}

// failingConfigHostClient stores the secret, then fails to save the
// configuration.
type failingConfigHostClient struct{ *fakeHostClient }

func (c failingConfigHostClient) SaveConfig(context.Context, string, string, string) error {
	return fmt.Errorf("SaveConfig gRPC: %w", status.Error(codes.Unavailable, "config store down"))
}

// The other half of the non-atomicity: the credential is stored, the
// configuration is not, and the member is told the credential changed.
func TestSaveConfigFailsAfterSecret(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	_, ui, hc := newOAuthPlugin(t)
	form := url.Values{"endpoint": {"https://mcp.example.net/mcp"}, "auth_value": {"s3cr3t"}}
	req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Xolo-Org-Id", "org-1")
	req.Header.Set("X-Xolo-Secret-Scope-Id", "org-1")
	req.Header.Set("X-Xolo-Node-Id", "node-1")
	ctx := pluginsdk.ContextWithHostClientForTest(req.Context(), failingConfigHostClient{hc})
	ctx = pluginsdk.ContextWithPluginNameForTest(ctx, "mcp-bridge")
	rec := httptest.NewRecorder()
	ui.ServeHTTP(rec, req.WithContext(ctx))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d (%s)", rec.Code, rec.Body)
	}
	if body := rec.Body.String(); strings.Contains(body, "gRPC") || strings.Contains(body, "plugin.mcp_bridge") {
		t.Errorf("expected a translated message, got %q", body)
	}
	if value, ok, err := hc.GetSecret(context.Background(), "org-1", "mcp-bridge", "node-1", secretKeyAuthValue); err != nil || !ok || value != "s3cr3t" {
		t.Errorf("expected the credential stored, got %q %v %v", value, ok, err)
	}
	// The cause the member does not see is left to the operator.
	logged := logs.String()
	for _, want := range []string{`"level":"ERROR"`, "config store down", `"org_id":"org-1"`, `"node_id":"node-1"`, `"credential_stored":true`} {
		if !strings.Contains(logged, want) {
			t.Errorf("expected %s in the log, got %s", want, logged)
		}
	}
	if strings.Contains(logged, "s3cr3t") {
		t.Errorf("the credential was logged: %s", logged)
	}
}
