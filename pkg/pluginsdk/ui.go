// Copyright The Xolo Authors
// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"context"
	"regexp"
	"strings"
)

// PluginBasePathHeader is the header the host sets on every plugin UI request:
// the path under which the browser reaches the plugin UI.
const PluginBasePathHeader = "X-Xolo-Plugin-Base-Path"

// pluginMount is the end of a plugin UI base path: the route Xolo mounts the
// plugin UI on, for an organization or for the signed-in person.
var pluginMount = regexp.MustCompile(`/(orgs/[^/]+|profile)/plugins/[^/]+/ui/?$`)

// HostPath is the path the browser follows to reach path on the Xolo host,
// such as its stylesheet "/assets/templui.css", from a plugin UI whose base
// path is basePath (the X-Xolo-Plugin-Base-Path header). Behind a reverse
// proxy serving Xolo under a path, basePath starts with that path, and so does
// the result. A basePath that is not a plugin UI mount gives path unchanged.
func HostPath(basePath, path string) string {
	if loc := pluginMount.FindStringIndex(basePath); loc != nil {
		return strings.TrimSuffix(basePath[:loc[0]], "/") + path
	}
	return path
}

// HostScriptURL is HostPath from the base path of the plugin UI request ctx
// belongs to (PluginBasePathFromContext). It fits the templui ScriptURL hook,
// so the component scripts a plugin page loads come from the host assets under
// the base URL path.
func HostScriptURL(ctx context.Context, path string) string {
	return HostPath(PluginBasePathFromContext(ctx), path)
}
