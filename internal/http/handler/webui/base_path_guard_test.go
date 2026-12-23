package webui

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// bareLocalURL matches a link or a redirection written as a bare path of the
// server. Behind a reverse proxy serving Xolo under the path of
// XOLO_HTTP_BASE_URL, the browser following it leaves that path (#381): it
// must go through common.LocalURL, common.BaseURL or the base URL itself.
var bareLocalURL = regexp.MustCompile(`http\.Redirect\(\w+, \w+, "/|Href:\s*"/|\s(href|src|action|hx-[a-z-]+)="/|"(href|src|action|hx-[a-z-]+)":\s*"/`)

func TestNoBareLocalURLInTheWebUI(t *testing.T) {
	checkNoBareLocalURL(t, filepath.Join("..", ".."), ".go", ".templ")
	// The pages of the bundled plugins too. Their handlers redirect to their
	// own paths ("/?saved=1"), which the plugin UI proxy puts under the plugin
	// base path: only their templates are checked.
	checkNoBareLocalURL(t, filepath.Join("..", "..", "..", "..", "plugins"), ".templ")
}

func checkNoBareLocalURL(t *testing.T, root string, extensions ...string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// The vendored templui components load their scripts through
			// utils.ScriptURL, overridden by the common components.
			if strings.HasSuffix(filepath.ToSlash(path), "templui/component") {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "_templ.go") ||
			!slices.Contains(extensions, filepath.Ext(name)) {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(content), "\n") {
			if bareLocalURL.MatchString(line) {
				t.Errorf("%s:%d: bare local URL, use common.LocalURL: %s", path, i+1, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
