package pipeline

import (
	"embed"
	"io/fs"
	"net/http"
	"sync"

	"github.com/xolo-gateway/xolo/internal/http/static"
)

//go:embed assets/dist
var distFS embed.FS

// NewAssetsHandler returns an http.Handler serving the compiled React Flow
// bundle, cached for good under the URLs AssetsURL gives.
func NewAssetsHandler() http.Handler {
	sub, err := fs.Sub(distFS, "assets/dist")
	if err != nil {
		panic(err)
	}
	return static.Handler(sub, AssetsVersion())
}

var (
	versionOnce sync.Once
	version     string
)

// AssetsVersion returns a digest of the embedded bundle, which changes with
// any of its files.
func AssetsVersion() string {
	versionOnce.Do(func() {
		version = static.Digest(distFS)
	})
	return version
}

// AssetsURL returns the query of a bundle file's URL naming the bundle's
// version, to append to its path.
func AssetsURL(path string) string {
	return path + "?v=" + AssetsVersion()
}
