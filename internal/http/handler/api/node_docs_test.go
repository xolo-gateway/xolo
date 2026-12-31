package api

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/descriptortest"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

const nodeReference = "../../../../docs/fr/reference/noeuds"

// Every built-in node type links to a section of the reference that exists.
func TestBuiltinNodesLinkToTheirSection(t *testing.T) {
	page, err := os.ReadFile(filepath.Join(nodeReference, "noeuds-integres.md"))
	require.NoError(t, err)
	anchors := map[string]bool{}
	for line := range strings.Lines(string(page)) {
		if title, ok := strings.CutPrefix(strings.TrimSpace(line), "## "); ok {
			anchors[strings.ReplaceAll(strings.ToLower(title), " ", "-")] = true
		}
	}

	rec := httptest.NewRecorder()
	(&Handler{}).WithDocumentation("https://docs.test/").handlePipelineNodeTypes(rec, nil)
	var types []nodeTypeDescriptor
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &types))
	require.NotEmpty(t, types)
	for _, nodeType := range types {
		anchor, ok := strings.CutPrefix(nodeType.DocumentationURL, "https://docs.test/latest/reference/noeuds/noeuds-integres/#")
		require.True(t, ok, nodeType.DocumentationURL)
		require.True(t, anchors[anchor], "%s has no section %q", nodeType.Type, anchor)
		require.Equal(t, "fr", nodeType.DocumentationLanguage)
	}
}

// The design assistant of the editor knows the built-in nodes by these texts.
func TestBuiltinNodesExplainThemselves(t *testing.T) {
	rec := httptest.NewRecorder()
	(&Handler{}).handlePipelineNodeTypes(rec, nil)
	var types []nodeTypeDescriptor
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &types))
	require.NotEmpty(t, types)
	for _, nodeType := range types {
		descriptortest.Check(t, string(nodeType.Type), nodeType.Description, nodeType.InputPorts, nodeType.OutputPorts, nodeType.ConfigSchema)
	}
}

// The plugins with a link are those with a page.
func TestDocumentedPluginsHaveAPage(t *testing.T) {
	pages, err := filepath.Glob(filepath.Join(nodeReference, "plugins", "*.md"))
	require.NoError(t, err)
	var names []string
	for _, page := range pages {
		names = append(names, strings.TrimSuffix(filepath.Base(page), ".md"))
	}
	slices.Sort(names)
	require.Equal(t, names, documentedPlugins)
}

func TestPluginDocumentation(t *testing.T) {
	const bundled = "https://docs.test/latest/reference/noeuds/plugins/pseudonymizer/"
	for name, tc := range map[string]struct {
		site, plugin, declared, want, language string
	}{
		"bundled":                      {"https://docs.test", "pseudonymizer", "", bundled, "fr"},
		"third party":                  {"https://docs.test", "acme", "", "", ""},
		"third party with a page":      {"https://docs.test", "acme", "https://acme.test/docs?a=b#c", "https://acme.test/docs?a=b#c", ""},
		"declared over the bundled":    {"https://docs.test", "pseudonymizer", "https://acme.test/", "https://acme.test/", ""},
		"script":                       {"https://docs.test", "acme", "javascript:alert(1)", "", ""},
		"relative":                     {"https://docs.test", "acme", "//acme.test/docs", "", ""},
		"no site, no link":             {"", "pseudonymizer", "", "", ""},
		"no site, declared page aside": {"", "acme", "https://acme.test/", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			nodeType := nodeTypeDescriptor{Type: model.NodeTypePlugin, PluginName: tc.plugin}
			(&Handler{}).WithDocumentation(tc.site).setDocumentation(&nodeType, &proto.PluginDescriptor{Name: tc.plugin, DocumentationUrl: tc.declared})
			require.Equal(t, tc.want, nodeType.DocumentationURL)
			require.Equal(t, tc.language, nodeType.DocumentationLanguage)
		})
	}
}

func TestDocsVersion(t *testing.T) {
	for version, want := range map[string]string{
		"0.119.0": "0.119.0", "v0.119.0": "0.119.0", "unknown": "latest", "0.120.0-next": "latest", "2026.12.31-main.2400.abc": "latest", "": "latest",
	} {
		require.Equal(t, want, docsVersion(version), version)
	}
}
