package webui

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// plainTextError matches an answer in plain text. The shell of the console
// swaps #content only, which such a body lacks: the page goes blank (#243).
var plainTextError = regexp.MustCompile(`\bhttp\.(Error|NotFound|NotFoundHandler)\(`)

func TestNoPlainTextErrorInTheConsole(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// The files of the pipeline editor: scripts load them, not pages.
			if path == "pipeline" {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(content), "\n") {
			if plainTextError.MatchString(line) {
				t.Errorf("%s:%d: plain-text error, answer the error page of webui/common (NotFound, InternalError, HandleError…): %s", path, i+1, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
