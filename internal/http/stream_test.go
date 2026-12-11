package http

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A streamed response reaches the client as it is flushed, through the
// default chain the server wraps each route with: the proxy streams
// completions this way. Neither the middlewares passed with WithMiddleware
// nor those the proxy is mounted behind are part of this chain.
func TestServerFlushesStreamedResponses(t *testing.T) {
	release := make(chan struct{})
	stream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte("data: first\n\n")); err != nil {
			return
		}
		if _, ok := w.(http.Flusher); !ok {
			t.Error("expected the response writer to be an http.Flusher")
		}
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("expected the response controller to flush, got %v", err)
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})

	server := httptest.NewServer(NewServer(WithRoute("GET /stream", stream)).handler())
	defer server.Close()
	defer close(release)

	// Without a flush even the headers stay buffered: the request waits too.
	line := make(chan string, 1)
	go func() {
		response, err := server.Client().Get(server.URL + "/stream")
		if err != nil {
			line <- err.Error()
			return
		}
		defer response.Body.Close()
		text, _ := bufio.NewReader(response.Body).ReadString('\n')
		line <- text
	}()
	select {
	case text := <-line:
		if text != "data: first\n" {
			t.Fatalf("expected the first event, got %q", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("expected the first event before the handler returns")
	}
}
