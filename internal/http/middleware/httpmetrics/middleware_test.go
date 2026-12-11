package httpmetrics

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMiddlewareForwardsFlush(t *testing.T) {
	recorder := httptest.NewRecorder()
	handler := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte("data: first\n\n")); err != nil {
			t.Fatalf("write: %v", err)
		}
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Fatalf("expected the response controller to flush, got %v", err)
		}
	}))

	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/chat/completions", nil))

	if !recorder.Flushed {
		t.Fatal("expected the flush to reach the wrapped writer")
	}
}
