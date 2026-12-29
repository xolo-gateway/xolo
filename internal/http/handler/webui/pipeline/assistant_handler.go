package pipeline

import (
	"bytes"
	"compress/gzip"
	"embed"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xolo-gateway/xolo/internal/http/static"
)

// What the design assistant of the pipeline editor runs in the browser, built
// by `make assistant-assets`. It is absent from a server built without them.
//
//go:embed all:assets/assistant
var assistantFS embed.FS

const assistantDir = "assets/assistant"

var assistantVersion = sync.OnceValue(func() string {
	return static.Digest(assistantFS)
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
	inflate := inflater()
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
			} else if content, err = inflate(name, compressed); err != nil {
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				return
			}
		}
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(content))
	})
}

// acceptsGzip reports whether the client takes gzip. One that does not say so
// gets the file uncompressed.
func acceptsGzip(r *http.Request) bool {
	for _, encoding := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(encoding, ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		for _, param := range strings.Split(params, ";") {
			key, value, _ := strings.Cut(param, "=")
			if strings.EqualFold(strings.TrimSpace(key), "q") {
				weight, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
				return err == nil && weight > 0
			}
		}
		return true
	}
	return false
}

// inflater returns a function that decompresses each file once: the files are
// public, and inflating one for each request would be costly.
func inflater() func(name string, compressed []byte) ([]byte, error) {
	var mu sync.Mutex
	inflated := map[string][]byte{}
	return func(name string, compressed []byte) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if content, ok := inflated[name]; ok {
			return content, nil
		}
		reader, err := gzip.NewReader(bytes.NewReader(compressed))
		if err != nil {
			return nil, err
		}
		content, err := io.ReadAll(reader)
		if err != nil {
			return nil, err
		}
		inflated[name] = content
		return content, nil
	}
}
