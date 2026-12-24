// Package apidocs serves the OpenAPI description of Xolo's HTTP API and a
// Swagger UI page to browse it.
package apidocs

import (
	"embed"
	"encoding/json"
	"io/fs"
	"maps"
	"net/http"
	"strings"
	"sync"

	"github.com/pkg/errors"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"gopkg.in/yaml.v3"
)

// The routes of the handler.
const (
	SpecRoute   = "GET /api/openapi.json"
	PageRoute   = "GET /api/docs"
	AssetsMount = "/api/docs/assets/"
)

//go:embed assets
var assets embed.FS

// Handler serves the description, the page and the page's assets.
type Handler struct {
	mux *http.ServeMux
	// spec is the description decoded once, its servers left to each
	// request.
	spec    map[string]any
	specErr error
	once    sync.Once
}

// NewHandler serves SpecRoute, PageRoute and the assets under AssetsMount.
func NewHandler() *Handler {
	h := &Handler{mux: http.NewServeMux()}
	h.mux.HandleFunc(SpecRoute, h.serveSpec)
	h.mux.HandleFunc(PageRoute, h.servePage)
	static, err := fs.Sub(assets, "assets")
	if err != nil {
		panic(errors.Wrap(err, "apidocs: embedded assets"))
	}
	h.mux.Handle("GET "+AssetsMount, http.StripPrefix(AssetsMount, http.FileServerFS(static)))
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

// Spec decodes the description.
func Spec() (map[string]any, error) {
	var spec map[string]any
	if err := yaml.Unmarshal(specYAML, &spec); err != nil {
		return nil, errors.Wrap(err, "could not decode the OpenAPI description")
	}
	return spec, nil
}

// serveSpec answers with the description in JSON, its server the base URL
// of the request: the instance, or the tenant, at its own path.
func (h *Handler) serveSpec(w http.ResponseWriter, r *http.Request) {
	h.once.Do(func() { h.spec, h.specErr = Spec() })
	if h.specErr != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	// A shallow copy: only a top-level key changes per request, the nested
	// values stay shared with every other request and must not be changed.
	spec := maps.Clone(h.spec)
	delete(spec, "servers")
	// At the root of a host, the server is the document's own origin, the
	// default of a description without servers.
	if server := serverURL(r); server != "" {
		spec["servers"] = []map[string]string{{"url": server}}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	_ = json.NewEncoder(w).Encode(spec)
}

// serverURL is the base URL of the request, with no trailing slash: the
// paths of the description start with one. It is relative, a bare path,
// when the base URL is: empty at the root.
func serverURL(r *http.Request) string {
	base, ok := httpCtx.LookupBaseURL(r.Context())
	if !ok {
		return ""
	}
	u := *base
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery, u.Fragment = "", ""
	return u.String()
}

// The page links to the description and its assets relatively to its own
// path, so that it works under any base path.
const page = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Xolo API</title>
<link rel="stylesheet" href="docs/assets/swagger-ui/swagger-ui.css">
</head>
<body>
<div id="swagger-ui" data-spec="openapi.json"></div>
<script src="docs/assets/swagger-ui/swagger-ui-bundle.js"></script>
<script src="docs/assets/init.js"></script>
</body>
</html>
`

func (h *Handler) servePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(page))
}
