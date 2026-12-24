package apidocs

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

func serve(t *testing.T, path, baseURL string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if baseURL != "" {
		req = req.WithContext(httpCtx.SetBaseURL(req.Context(), baseURL))
	}
	rec := httptest.NewRecorder()
	NewHandler().ServeHTTP(rec, req)
	return rec
}

func TestServeSpec_GivesTheBaseURLOfTheRequestAsServer(t *testing.T) {
	cases := map[string]struct {
		baseURL string
		want    string
	}{
		"at the root of the host":       {"/", ""},
		"under a path":                  {"/xolo/", "/xolo"},
		"a tenant at its own host":      {"https://acme.xolo.example/", "https://acme.xolo.example"},
		"a tenant at a host and a path": {"https://xolo.example/acme/", "https://xolo.example/acme"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			rec := serve(t, "/api/openapi.json", c.baseURL)
			if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
				t.Fatalf("%d %s", rec.Code, rec.Header().Get("Content-Type"))
			}
			var spec struct {
				OpenAPI string `json:"openapi"`
				Servers []struct {
					URL string `json:"url"`
				} `json:"servers"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
				t.Fatal(err)
			}
			if spec.OpenAPI != "3.1.0" {
				t.Errorf("openapi %q", spec.OpenAPI)
			}
			switch {
			case c.want == "" && len(spec.Servers) != 0:
				t.Errorf("servers %+v, want none: the document's own origin", spec.Servers)
			case c.want != "" && (len(spec.Servers) != 1 || spec.Servers[0].URL != c.want):
				t.Errorf("servers %+v, want %s", spec.Servers, c.want)
			}
		})
	}
}

func TestServePage_LinksRelativelyToItsOwnPath(t *testing.T) {
	rec := serve(t, "/api/docs", "/xolo/")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	body := rec.Body.String()
	for _, link := range []string{`href="docs/assets/swagger-ui/swagger-ui.css"`, `src="docs/assets/swagger-ui/swagger-ui-bundle.js"`, `src="docs/assets/init.js"`, `data-spec="openapi.json"`} {
		if !strings.Contains(body, link) {
			t.Errorf("the page lacks %s", link)
		}
	}
}

func TestServeAssets_ServesTheSwaggerUIFiles(t *testing.T) {
	for _, path := range []string{"/api/docs/assets/swagger-ui/swagger-ui.css", "/api/docs/assets/swagger-ui/swagger-ui-bundle.js", "/api/docs/assets/init.js"} {
		if rec := serve(t, path, "/"); rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	if rec := serve(t, "/api/docs/assets/../openapi.yaml", "/"); rec.Code == http.StatusOK {
		t.Error("the description's source is served as an asset")
	}
}
