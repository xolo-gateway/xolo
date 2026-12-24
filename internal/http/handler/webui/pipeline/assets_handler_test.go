package pipeline

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestAssetsVersionFollowsTheContent(t *testing.T) {
	a := digest(fstest.MapFS{"pipeline-editor.js": {Data: []byte("one")}})
	b := digest(fstest.MapFS{"pipeline-editor.js": {Data: []byte("two")}})
	if a == b || len(a) != 12 {
		t.Errorf("digests %q and %q", a, b)
	}
	version := AssetsVersion()
	if version == "" || version != AssetsVersion() {
		t.Error("the version of the embedded bundle is not stable")
	}
}

func TestAssetsHandlerCachesTheCurrentVersionOnly(t *testing.T) {
	handler := NewAssetsHandler()
	for url, want := range map[string]string{
		AssetsURL("/pipeline-editor.js"): "public, max-age=31536000, immutable",
		"/pipeline-editor.js?v=stale":    "no-cache",
		"/pipeline-editor.js":            "no-cache",
	} {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, url, nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: status %d", url, rr.Code)
		}
		if got := rr.Header().Get("Cache-Control"); got != want {
			t.Errorf("%s: Cache-Control = %q, want %q", url, got, want)
		}
	}
}
