// Copyright The Xolo Authors
// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import "testing"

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
