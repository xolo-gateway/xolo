// Package responsecount counts the statuses the proxy API answers (#274).
package responsecount

import (
	"bufio"
	"errors"
	"net"
	"net/http"

	"github.com/xolo-gateway/xolo/internal/core/model"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

// Recorder counts one response of a tenant.
type Recorder interface {
	Record(tenant model.TenantID, status int)
}

// Middleware counts the status of every response of next, for the tenant of
// the request. Mounted outside the authentication and the rate limits, it
// counts their refusals too.
func Middleware(recorder Recorder) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sw := &statusWriter{ResponseWriter: w}
			defer func() {
				status := sw.statusOr200()
				if v := recover(); v != nil {
					// The recovery above answers 500 once this unwinds, unless
					// the handler had answered already.
					if sw.status == 0 {
						status = http.StatusInternalServerError
					}
					recorder.Record(httpCtx.TenantID(r.Context()), status)
					panic(v)
				}
				recorder.Record(httpCtx.TenantID(r.Context()), status)
			}()
			next.ServeHTTP(sw, r)
		})
	}
}

// statusWriter keeps the status a handler answered. It forwards Flush, the
// streamed responses depend on it, and exposes the writer it wraps to
// http.ResponseController.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Hijack forwards to the writer underneath: the writers wrapping this one
// assert http.Hijacker directly.
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("the response does not support hijacking")
	}
	if w.status == 0 {
		w.status = http.StatusSwitchingProtocols
	}
	return hijacker.Hijack()
}

// statusOr200 is the status answered: a handler that wrote nothing answered
// 200.
func (w *statusWriter) statusOr200() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}
