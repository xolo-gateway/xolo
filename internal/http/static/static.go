// Package static serves the files embedded in the binary so that a browser
// downloads each of them once per version.
package static

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"sort"
)

const (
	cacheForGood = "public, max-age=31536000, immutable"
	revalidate   = "no-cache"
	// A stylesheet names its fonts without a version, and a stale font is
	// harmless: a week spares a request per font on each page.
	cacheFont = "public, max-age=604800"
)

// Digest returns a digest of the files of fsys, which changes with any of
// them. Every replica of a build has the same.
func Digest(fsys fs.FS) string {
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

// Handler returns an http.Handler serving fsys. A request naming the current
// version (?v=) may be cached for good: the URL changes with the content. Any
// other is revalidated, so that a browser never keeps a file the server no
// longer serves; the version is its ETag, as an embedded file has no
// modification time to answer with.
func Handler(fsys fs.FS, version string) http.Handler {
	files := http.FileServerFS(fsys)
	// Weak: the same tag stands for the compressed and the plain body.
	etag := `W/"` + version + `"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Query().Get("v") == version:
			w.Header().Set("Cache-Control", cacheForGood)
		case path.Ext(r.URL.Path) == ".woff2":
			w.Header().Set("Cache-Control", cacheFont)
		default:
			w.Header().Set("Cache-Control", revalidate)
		}
		w.Header().Set("ETag", etag)
		files.ServeHTTP(w, r)
	})
}
