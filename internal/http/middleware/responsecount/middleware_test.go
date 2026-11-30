package responsecount

import (
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

type recorded struct {
	tenant model.TenantID
	status int
}

type recorderStub struct{ got []recorded }

func (r *recorderStub) Record(tenant model.TenantID, status int) {
	r.got = append(r.got, recorded{tenant, status})
}

func TestMiddleware(t *testing.T) {
	tenant := model.NewTenant("acme", "Acme", "")
	for name, c := range map[string]struct {
		handler http.HandlerFunc
		want    int
	}{
		"explicit status": {func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusUnauthorized) }, 401},
		"write only":      {func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }, 200},
		"nothing written": {func(w http.ResponseWriter, r *http.Request) {}, 200},
		"streamed": {func(w http.ResponseWriter, r *http.Request) {
			// A streamed response flushes through the controller, which
			// must reach the writer underneath.
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("flush: %v", err)
			}
			_, _ = w.Write([]byte("data: x\n\n"))
		}, 200},
		"status written twice": {func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			w.WriteHeader(http.StatusOK)
		}, 502},
	} {
		t.Run(name, func(t *testing.T) {
			recorder := &recorderStub{}
			request := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", nil)
			request = request.WithContext(httpCtx.SetTenant(request.Context(), tenant))
			rr := httptest.NewRecorder()
			Middleware(recorder)(c.handler).ServeHTTP(rr, request)
			if len(recorder.got) != 1 || recorder.got[0].status != c.want || recorder.got[0].tenant != tenant.ID() {
				t.Errorf("recorded %v, want one %d for the tenant", recorder.got, c.want)
			}
		})
	}
}

// A panicking handler is counted as the 500 the recovery above answers, and
// the panic goes on up to it.
func TestMiddlewareCountsAPanicAs500(t *testing.T) {
	recorder := &recorderStub{}
	tenant := model.NewTenant("acme", "Acme", "")
	request := httptest.NewRequest(http.MethodPost, "/api/v1/chat/completions", nil)
	request = request.WithContext(httpCtx.SetTenant(request.Context(), tenant))
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not go on up")
			}
		}()
		Middleware(recorder)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })).ServeHTTP(httptest.NewRecorder(), request)
	}()
	if len(recorder.got) != 1 || recorder.got[0].status != http.StatusInternalServerError {
		t.Errorf("recorded %v, want one 500", recorder.got)
	}
}

type hijackableRecorder struct {
	*httptest.ResponseRecorder
	hijacked bool
}

func (h *hijackableRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.hijacked = true
	return nil, nil, nil
}

// A writer wrapping the counter's asserts http.Hijacker directly: the
// counter forwards it.
func TestMiddlewareForwardsHijack(t *testing.T) {
	inner := &hijackableRecorder{ResponseRecorder: httptest.NewRecorder()}
	Middleware(&recorderStub{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Fatal("the counter's writer is not an http.Hijacker")
		}
		_, _, _ = hijacker.Hijack()
	})).ServeHTTP(inner, httptest.NewRequest(http.MethodGet, "/api/v1/", nil))
	if !inner.hijacked {
		t.Error("Hijack did not reach the writer underneath")
	}
}
