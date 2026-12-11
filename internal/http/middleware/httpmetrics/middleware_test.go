package httpmetrics

import (
	"errors"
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

// unwrapOnly hides the capabilities of the writer it wraps but lets
// http.ResponseController reach it through Unwrap.
type unwrapOnly struct{ w http.ResponseWriter }

func (u unwrapOnly) Header() http.Header         { return u.w.Header() }
func (u unwrapOnly) Write(b []byte) (int, error) { return u.w.Write(b) }
func (u unwrapOnly) WriteHeader(code int)        { u.w.WriteHeader(code) }
func (u unwrapOnly) Unwrap() http.ResponseWriter { return u.w }

// noFlush can not flush and does not unwrap to a writer that can.
type noFlush struct{ w http.ResponseWriter }

func (n noFlush) Header() http.Header         { return n.w.Header() }
func (n noFlush) Write(b []byte) (int, error) { return n.w.Write(b) }
func (n noFlush) WriteHeader(code int)        { n.w.WriteHeader(code) }

func TestMiddlewareFlushesThroughUnwrap(t *testing.T) {
	recorder := httptest.NewRecorder()
	handler := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A wrapper that asserts http.Flusher, as sloghttp does.
		w.(http.Flusher).Flush()
	}))

	handler.ServeHTTP(unwrapOnly{recorder}, httptest.NewRequest(http.MethodGet, "/", nil))

	if !recorder.Flushed {
		t.Fatal("expected the flush to reach the writer behind Unwrap")
	}
}

func TestMiddlewareReportsFlushNotSupported(t *testing.T) {
	handler := Middleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).Flush(); !errors.Is(err, http.ErrNotSupported) {
			t.Fatalf("expected http.ErrNotSupported, got %v", err)
		}
	}))

	handler.ServeHTTP(noFlush{httptest.NewRecorder()}, httptest.NewRequest(http.MethodGet, "/", nil))
}
