package compress

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	middleware, err := Middleware("/api/v1/")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(middleware(handler))
	t.Cleanup(server.Close)
	return server
}

func get(t *testing.T, url, acceptEncoding string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Set by hand, it keeps the transport from decompressing.
	req.Header.Set("Accept-Encoding", acceptEncoding)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func TestMiddlewareCompressesTextOnly(t *testing.T) {
	page := strings.Repeat("<p>Xolo</p>", 20000)
	for name, tc := range map[string]struct {
		path, contentType, encoding, accept string
		body                                string
		want                                string
	}{
		"page":            {"/models", "text/html; charset=utf-8", "", "gzip, br", page, "gzip"},
		"script":          {"/assets/app.js", "text/javascript; charset=utf-8", "", "gzip", page, "gzip"},
		"client without":  {"/models", "text/html", "", "identity", page, ""},
		"client refusing": {"/models", "text/html", "", "gzip;q=0", page, ""},
		"font":            {"/assets/a.woff2", "font/woff2", "", "gzip", page, ""},
		"already encoded": {"/assets/a.wasm", "text/html", "br", "gzip", page, "br"},
		"short":           {"/", "text/html", "", "gzip", "ok", ""},
		"api":             {"/api/v1/models", "application/json", "", "gzip", page, ""},
	} {
		t.Run(name, func(t *testing.T) {
			server := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				if tc.encoding != "" {
					w.Header().Set("Content-Encoding", tc.encoding)
				}
				w.WriteHeader(http.StatusTeapot)
				_, _ = io.WriteString(w, tc.body)
			})
			res := get(t, server.URL+tc.path, tc.accept)
			if res.StatusCode != http.StatusTeapot {
				t.Errorf("status = %d", res.StatusCode)
			}
			if got := res.Header.Get("Content-Encoding"); got != tc.want {
				t.Fatalf("Content-Encoding = %q, want %q", got, tc.want)
			}
			reader := io.Reader(res.Body)
			if tc.want == "gzip" {
				if got := res.Header.Get("Vary"); got != "Accept-Encoding" {
					t.Errorf("Vary = %q", got)
				}
				var err error
				if reader, err = gzip.NewReader(res.Body); err != nil {
					t.Fatal(err)
				}
			}
			body, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			if string(body) != tc.body {
				t.Errorf("the body changed: %d bytes, want %d", len(body), len(tc.body))
			}
		})
	}
}

// The API answers event by event: what it flushes, headers included, must
// reach the client while the handler is still running.
func TestMiddlewareDoesNotHoldAStreamBack(t *testing.T) {
	read := make(chan struct{})
	server := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-read
		_, _ = io.WriteString(w, "data: one\n\n")
		w.(http.Flusher).Flush()
		<-read
	})
	// Only returns once the headers are received.
	res := get(t, server.URL+"/api/v1/chat/completions", "gzip")
	read <- struct{}{}
	buf := make([]byte, 64)
	n, err := res.Body.Read(buf)
	if err != nil || string(buf[:n]) != "data: one\n\n" {
		t.Errorf("read %q, %v", buf[:n], err)
	}
	read <- struct{}{}
}
