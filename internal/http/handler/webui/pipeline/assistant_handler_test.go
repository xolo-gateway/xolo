package pipeline

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestAssistantHandler(t *testing.T) {
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, _ = writer.Write([]byte("\x00asm module"))
	_ = writer.Close()
	fsys := fstest.MapFS{
		assistantDir + "/hardness.wasm.gz": {Data: compressed.Bytes()},
		assistantDir + "/hardness.js":      {Data: []byte("export {}")},
		assistantDir + "/LICENSES.txt":     {Data: []byte("MIT")},
		assistantDir + "/.gitignore":       {Data: []byte("*")},
	}
	base := "/" + assistantPath(fsys)

	for name, tc := range map[string]struct {
		path, accept string
		status       int
		contentType  string
		encoding     string
		body         string
	}{
		"module, compressed":     {base + "hardness.wasm", "br, gzip", http.StatusOK, "application/wasm", "gzip", compressed.String()},
		"module, not compressed": {base + "hardness.wasm", "gzip;q=0", http.StatusOK, "application/wasm", "", "\x00asm module"},
		"script":                 {base + "hardness.js", "gzip", http.StatusOK, "text/javascript", "", "export {}"},
		"notices":                {base + "LICENSES.txt", "", http.StatusOK, "text/plain", "", "MIT"},
		"another version":        {"/000000000000/hardness.js", "", http.StatusNotFound, "", "", ""},
		"missing file":           {base + "nope.js", "", http.StatusNotFound, "", "", ""},
		"hidden file":            {base + ".gitignore", "", http.StatusNotFound, "", "", ""},
		"outside":                {base + "../dist/pipeline-editor.js", "", http.StatusNotFound, "", "", ""},
		"directory":              {base, "", http.StatusNotFound, "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("Accept-Encoding", tc.accept)
			rec := httptest.NewRecorder()
			assistantHandler(fsys).ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d", rec.Code, tc.status)
			}
			if tc.status != http.StatusOK {
				return
			}
			if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, tc.contentType) {
				t.Errorf("content type %q, want %q", got, tc.contentType)
			}
			if got := rec.Header().Get("Content-Encoding"); got != tc.encoding {
				t.Errorf("content encoding %q, want %q", got, tc.encoding)
			}
			if rec.Body.String() != tc.body {
				t.Errorf("body %q, want %q", rec.Body.String(), tc.body)
			}
			if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, "immutable") {
				t.Errorf("cache control %q", got)
			}
		})
	}
}

// A server built without the assistant's files says so, and the editor then
// offers no assistant.
func TestAssistantPathWithoutTheFiles(t *testing.T) {
	if got := assistantPath(fstest.MapFS{assistantDir + "/.gitignore": {}}); got != "" {
		t.Errorf("path %q, want none", got)
	}
}

func TestAcceptsGzip(t *testing.T) {
	for header, want := range map[string]bool{
		"":                      false,
		"br":                    false,
		"gzip":                  true,
		"br;q=1.0, GZIP ; q=.5": true,
		"gzip;q=0":              false,
		"gzip; q=0.000":         false,
		"gzip;Q=0.0, br":        false,
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept-Encoding", header)
		if got := acceptsGzip(req); got != want {
			t.Errorf("acceptsGzip(%q) = %t, want %t", header, got, want)
		}
	}
}
