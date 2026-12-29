package common

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
)

// The version in the URLs a page carries is the one the handler knows: were
// they to differ, every asset would be revalidated on each page (#433).
func TestThePagesNameAssetsTheHandlerCachesForGood(t *testing.T) {
	base, _ := url.Parse("http://xolo.test")
	var page strings.Builder
	if err := component.Page().Render(httpCtx.SetBaseURL(context.Background(), base.String()), &page); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler()
	for _, path := range []string{"/templui.css", "/js/xolo.js", "/js/sidebar.min.js", "/htmx.min.js", "/favicon.png"} {
		_, after, found := strings.Cut(page.String(), "/assets"+path+"?")
		if !found {
			t.Errorf("the page does not name a version of %s", path)
			continue
		}
		query, _, _ := strings.Cut(after, `"`)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+"?"+query, nil))
		if got := rec.Header().Get("Cache-Control"); rec.Code != http.StatusOK || !strings.Contains(got, "immutable") {
			t.Errorf("%s: status %d, Cache-Control %q", path, rec.Code, got)
		}
	}
}
