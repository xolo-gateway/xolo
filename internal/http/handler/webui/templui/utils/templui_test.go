package utils

import (
	"context"
	"testing"

	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
)

// TestScriptURLInAPluginPage: a plugin page loads the component scripts from
// the host assets under the path of the base URL (#381).
func TestScriptURLInAPluginPage(t *testing.T) {
	ctx := pluginsdk.ContextWithPluginBasePathForTest(context.Background(), "/xolo/orgs/acme/plugins/mcp-bridge/ui/")
	if got, want := ScriptURL(ctx, "/assets/js/dialog.min.js"), "/xolo/assets/js/dialog.min.js?v="+ScriptVersion; got != want {
		t.Errorf("ScriptURL = %q, want %q", got, want)
	}
	if got, want := ScriptURL(context.Background(), "/assets/js/dialog.min.js"), "/assets/js/dialog.min.js?v="+ScriptVersion; got != want {
		t.Errorf("ScriptURL outside a plugin page = %q, want %q", got, want)
	}
}
