// Copyright The Xolo Authors
// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHostPath(t *testing.T) {
	for _, tc := range []struct{ base, want string }{
		{"/orgs/acme/plugins/mcp-bridge/ui/", "/assets/templui.css"},
		{"/profile/plugins/mcp-bridge/ui/", "/assets/templui.css"},
		{"/xolo/orgs/acme/plugins/mcp-bridge/ui/", "/xolo/assets/templui.css"},
		{"/a/b/profile/plugins/system-prompt/ui", "/a/b/assets/templui.css"},
		{"", "/assets/templui.css"},
		{"/somewhere/else/", "/assets/templui.css"},
	} {
		if got := HostPath(tc.base, "/assets/templui.css"); got != tc.want {
			t.Errorf("HostPath(%q) = %q, want %q", tc.base, got, tc.want)
		}
	}
}

func TestUIRequestContextCarriesThePluginBasePath(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set(PluginBasePathHeader, "/xolo/profile/plugins/mcp-bridge/ui/")
	ctx := uiRequestContext(r, nil, "mcp-bridge")
	if got := PluginBasePathFromContext(ctx); got != "/xolo/profile/plugins/mcp-bridge/ui/" {
		t.Errorf("PluginBasePathFromContext = %q", got)
	}
	if got := HostScriptURL(ctx, "/assets/js/tabs.min.js"); got != "/xolo/assets/js/tabs.min.js" {
		t.Errorf("HostScriptURL = %q", got)
	}
	if got := HostScriptURL(context.Background(), "/assets/js/tabs.min.js"); got != "/assets/js/tabs.min.js" {
		t.Errorf("HostScriptURL outside a plugin UI request = %q", got)
	}
}
