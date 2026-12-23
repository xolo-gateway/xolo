package setup

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/bornholm/genai/proxy"
	"github.com/xolo-gateway/xolo/internal/http/handler/apidocs"
)

// documentedOperations lists the operations of the OpenAPI description, as
// "METHOD /path" patterns.
func documentedOperations(t *testing.T) []string {
	t.Helper()
	spec, err := apidocs.Spec()
	if err != nil {
		t.Fatal(err)
	}
	paths, ok := spec["paths"].(map[string]any)
	if !ok {
		t.Fatal("the description has no paths")
	}
	var ops []string
	for path, item := range paths {
		operations, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("path %s is not an object", path)
		}
		for method := range operations {
			switch method {
			case "get", "put", "post", "delete", "patch", "head", "options", "trace":
				ops = append(ops, strings.ToUpper(method)+" "+path)
			}
		}
	}
	slices.Sort(ops)
	return ops
}

// The OpenAPI description documents every route the server exposes on the
// API, and only those: the API handler's, the proxy's and its own.
func TestTheOpenAPIDescriptionCoversEveryRouteOfTheAPI(t *testing.T) {
	routes := append(newAPIHandler(apiHandlerDeps{}).Routes(), proxyRoutes...)
	routes = append(routes, apidocs.SpecRoute)
	slices.Sort(routes)
	documented := documentedOperations(t)

	for _, r := range routes {
		if !slices.Contains(documented, r) {
			t.Errorf("route %s is not documented", r)
		}
	}
	for _, op := range documented {
		if !slices.Contains(routes, op) {
			t.Errorf("operation %s documents no route of the server", op)
		}
	}
}

// The proxy routes listed are routes of the proxy: a route it no longer
// serves is answered by its mux, 404 or 405.
func TestTheProxyServesTheProxyRoutes(t *testing.T) {
	server := proxy.NewServer()
	for _, route := range proxyRoutes {
		method, path, _ := strings.Cut(route, " ")
		req := httptest.NewRequest(method, strings.TrimPrefix(path, "/api/v1"), strings.NewReader("{"))
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code == http.StatusNotFound || rec.Code == http.StatusMethodNotAllowed {
			t.Errorf("%s: %d, the proxy does not serve it", route, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/no-such-route", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown route answers %d: the check above proves nothing", rec.Code)
	}
}
