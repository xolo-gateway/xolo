package common

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

func TestHandleErrorFitsWhatHTMXSwaps(t *testing.T) {
	for _, tc := range []struct {
		name    string
		headers map[string]string
		page    bool
	}{
		{"plain navigation", nil, true},
		{"boosted navigation", map[string]string{"HX-Request": "true", "HX-Boosted": "true", "HX-Target": "content"}, true},
		{"deletion in the page", map[string]string{"HX-Request": "true", "HX-Target": "content"}, true},
		{"history restoration", map[string]string{"HX-Request": "true", "HX-History-Restore-Request": "true"}, true},
		{"fragment", map[string]string{"HX-Request": "true", "HX-Target": "request-details-body"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			for name, value := range tc.headers {
				req.Header.Set(name, value)
			}
			req = req.WithContext(httpCtx.SetBaseURL(req.Context(), "http://xolo.test"))
			rec := httptest.NewRecorder()
			HandleError(rec, req, errors.New("SECRET cause"))

			require.Equal(t, http.StatusInternalServerError, rec.Code)
			require.Contains(t, rec.Header().Get("Content-Type"), "text/html")
			body := rec.Body.String()
			require.Contains(t, body, "Une erreur interne est survenue")
			require.NotContains(t, body, "SECRET")
			if tc.page {
				require.Contains(t, body, `id="content"`)
				require.Empty(t, rec.Header().Get("HX-Reselect"))
				require.Empty(t, rec.Header().Get("HX-Reswap"))
			} else {
				require.NotContains(t, body, `id="content"`)
				require.NotContains(t, body, "<html")
				require.Contains(t, body, "data-xolo-error")
				require.Equal(t, "[data-xolo-error]", rec.Header().Get("HX-Reselect"))
				require.Equal(t, "innerHTML", rec.Header().Get("HX-Reswap"))
			}
		})
	}
}
