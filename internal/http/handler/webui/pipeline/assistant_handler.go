package pipeline

import (
	"bytes"
	"compress/gzip"
	"embed"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

// What the design assistant of the pipeline editor runs in the browser, built
// by `make assistant-assets`. It is absent from a server built without them.
//
//go:embed all:assets/assistant
var assistantFS embed.FS

const assistantDir = "assets/assistant"

var assistantVersion = sync.OnceValue(func() string {
	return digest(assistantFS)
})

// AssistantPath returns the path of the assistant's files, below the mount
// point of NewAssistantHandler, or an empty string when the server was built
// without them. It holds their version: the files refer to each other by
// relative URL, and so always load those of the same build.
func AssistantPath() string {
	return assistantPath(assistantFS)
}

func assistantPath(fsys fs.FS) string {
	if _, err := fs.Stat(fsys, assistantDir+"/hardness.wasm.gz"); err != nil {
		return ""
	}
	return assistantVersion() + "/"
}

// NewAssistantHandler returns an http.Handler serving the assistant's files
// under AssistantPath. Their URL changes with their content: they may be
// cached for good.
func NewAssistantHandler() http.Handler {
	return assistantHandler(assistantFS)
}

func assistantHandler(fsys fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		version, name, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if version != assistantVersion() || name == "" || name != path.Base(name) || strings.HasPrefix(name, ".") {
			http.NotFound(w, r)
			return
		}
		content, err := fs.ReadFile(fsys, assistantDir+"/"+name)
		if err != nil {
			// A module is stored compressed, and asked for by its own name.
			compressed, gzErr := fs.ReadFile(fsys, assistantDir+"/"+name+".gz")
			if gzErr != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/wasm")
			w.Header().Set("Vary", "Accept-Encoding")
			if acceptsGzip(r) {
				w.Header().Set("Content-Encoding", "gzip")
				content = compressed
			} else if content, err = gunzip(compressed); err != nil {
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				return
			}
		}
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(content))
	})
}

func acceptsGzip(r *http.Request) bool {
	for _, encoding := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(encoding), ";")
		if name == "gzip" && strings.ReplaceAll(params, " ", "") != "q=0" {
			return true
		}
	}
	return false
}

func gunzip(compressed []byte) ([]byte, error) {
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(reader)
}
