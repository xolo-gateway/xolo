package static

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func TestDigestFollowsTheContent(t *testing.T) {
	a := Digest(fstest.MapFS{"app.js": {Data: []byte("one")}})
	b := Digest(fstest.MapFS{"app.js": {Data: []byte("two")}})
	c := Digest(fstest.MapFS{"other.js": {Data: []byte("one")}})
	if a == b || a == c || len(a) != 12 {
		t.Errorf("digests %q, %q and %q", a, b, c)
	}
	if again := Digest(fstest.MapFS{"app.js": {Data: []byte("one")}}); again != a {
		t.Errorf("the digest is not stable: %q then %q", a, again)
	}
}

func TestHandlerCachesTheCurrentVersionAndRevalidatesTheRest(t *testing.T) {
	handler := Handler(fstest.MapFS{
		"app.js":           {Data: []byte("one")},
		"fonts/Sans.woff2": {Data: []byte("font")},
	}, "abc")

	for name, tc := range map[string]struct {
		url, ifNoneMatch string
		status           int
		cacheControl     string
	}{
		"current version": {"/app.js?v=abc", "", http.StatusOK, "public, max-age=31536000, immutable"},
		"stale version":   {"/app.js?v=old", "", http.StatusOK, "no-cache"},
		"no version":      {"/app.js", "", http.StatusOK, "no-cache"},
		"unchanged":       {"/app.js", `W/"abc"`, http.StatusNotModified, "no-cache"},
		"changed":         {"/app.js", `W/"old"`, http.StatusOK, "no-cache"},
		"font":            {"/fonts/Sans.woff2", "", http.StatusOK, "public, max-age=604800"},
		// A missing file must not be remembered as such.
		"missing": {"/nope.js?v=abc", "", http.StatusNotFound, ""},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.url, nil)
			if tc.ifNoneMatch != "" {
				req.Header.Set("If-None-Match", tc.ifNoneMatch)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Errorf("status = %d, want %d", rec.Code, tc.status)
			}
			if got := rec.Header().Get("Cache-Control"); got != tc.cacheControl {
				t.Errorf("Cache-Control = %q, want %q", got, tc.cacheControl)
			}
		})
	}
}
