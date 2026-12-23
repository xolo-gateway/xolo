// Copyright The Xolo Authors
// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"regexp"
	"strings"
)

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
