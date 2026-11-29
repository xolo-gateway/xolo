package pipeline

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"sort"
	"sync"
)

//go:embed assets/dist
var distFS embed.FS

// NewAssetsHandler returns an http.Handler serving the compiled React Flow
// bundle. A request for the current version of the bundle (see AssetsURL)
// may be cached for good: its URL changes with its content. Any other is
// revalidated, so that a browser never keeps a bundle the server no longer
// serves.
func NewAssetsHandler() http.Handler {
	sub, err := fs.Sub(distFS, "assets/dist")
	if err != nil {
		panic(err)
	}
	files := http.FileServer(http.FS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("v") == AssetsVersion() {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
}

var (
	versionOnce sync.Once
	version     string
)

// AssetsVersion returns a digest of the embedded bundle, which changes with
// any of its files.
func AssetsVersion() string {
	versionOnce.Do(func() {
		version = digest(distFS)
	})
	return version
}

func digest(fsys fs.FS) string {
	var paths []string
	_ = fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			paths = append(paths, path)
		}
		return nil
	})
	sort.Strings(paths)
	h := sha256.New()
	for _, path := range paths {
		content, err := fs.ReadFile(fsys, path)
		if err != nil {
			continue
		}
		h.Write([]byte(path))
		h.Write([]byte{0})
		h.Write(content)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// AssetsURL returns the query of a bundle file's URL naming the bundle's
// version, to append to its path.
func AssetsURL(path string) string {
	return path + "?v=" + AssetsVersion()
}
