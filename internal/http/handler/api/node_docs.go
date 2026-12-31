package api

import (
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/xolo-gateway/xolo/internal/build"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// nodeDocsLanguage is the language of the node reference, the only one it is
// written in.
const nodeDocsLanguage = "fr"

// documentedPlugins are the bundled plugins with a page of their own in the
// node reference (docs/fr/reference/noeuds/plugins).
var documentedPlugins = []string{
	"budget-pressure", "complexity-scorer", "dummy-model", "energy-estimator", "fuzzy-evaluator", "llm-classifier",
	"mcp-bridge", "prompt-guard", "pseudonymizer", "request-inspector", "script-processor", "system-prompt",
	"text-classifier", "time-restriction",
}

// WithDocumentation links the node types to their page on the documentation
// site at baseURL. Without it, or with an empty one, no node type carries a
// link.
func (h *Handler) WithDocumentation(baseURL string) *Handler {
	h.docsURL = strings.TrimRight(baseURL, "/")
	return h
}

// setDocumentation gives a node type the link to its documentation: the page
// the plugin declares, else its page of the node reference.
func (h *Handler) setDocumentation(nodeType *nodeTypeDescriptor, plugin *proto.PluginDescriptor) {
	if h.docsURL == "" {
		return
	}
	if declared := plugin.GetDocumentationUrl(); declared != "" {
		// Shown as a link: a plugin must not run a script through it.
		if u, err := url.Parse(declared); err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") {
			nodeType.DocumentationURL = u.String()
		}
		return
	}
	var page string
	switch {
	case nodeType.Type != model.NodeTypePlugin:
		page = "noeuds-integres/#" + builtinAnchor(nodeType.Type)
	case slices.Contains(documentedPlugins, nodeType.PluginName):
		page = "plugins/" + nodeType.PluginName + "/"
	default:
		return
	}
	nodeType.DocumentationURL = h.docsURL + "/" + docsVersion(build.ShortVersion) + "/reference/noeuds/" + page
	nodeType.DocumentationLanguage = nodeDocsLanguage
}

// builtinAnchor is the section of a built-in node type in noeuds-integres.md.
func builtinAnchor(nodeType model.PipelineNodeType) string {
	switch nodeType {
	case model.NodeTypeGenerator, model.NodeTypeSink:
		return "generator-et-sink"
	default:
		return string(nodeType)
	}
}

var releaseVersion = regexp.MustCompile(`^v?(\d+\.\d+\.\d+)$`)

// docsVersion is the version of the site describing a build: its own for a
// release, the site publishing one per release, the latest otherwise.
func docsVersion(version string) string {
	if m := releaseVersion.FindStringSubmatch(version); m != nil {
		return m[1]
	}
	return "latest"
}
