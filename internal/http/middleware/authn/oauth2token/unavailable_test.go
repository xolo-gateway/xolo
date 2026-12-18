package oauth2token

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/http/middleware/authn"
)

// TestAuthenticate_ProviderFailureIsUnavailable pins issue #342: a provider
// that fails or does not answer in time leaves the token unchecked, which is
// not a refusal.
func TestAuthenticate_ProviderFailureIsUnavailable(t *testing.T) {
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(broken.Close)
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(release) })

	for _, tc := range []struct {
		name string
		url  string
	}{
		{"failing provider", broken.URL},
		{"provider past the timeout", slow.URL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewHandler([]Provider{{ID: "idp", IntrospectionURL: tc.url, ClientID: "xolo"}}, WithTimeout(100*time.Millisecond))
			start := time.Now()
			user, err := h.Authenticate(nil, requestWithToken("good"))
			if !errors.Is(err, authn.ErrUnavailable) {
				t.Fatalf("user=%v err=%v, want authn.ErrUnavailable", user, err)
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Errorf("validation took %s, want it bounded by the timeout", elapsed)
			}
			// Nothing is cached: the next request asks again.
			if _, ok := h.cache.Get(cacheKey("good")); ok {
				t.Error("an unchecked token must not be cached")
			}
		})
	}
}

// TestAuthenticate_AnotherProviderAccepts checks that a failing provider does
// not prevent another one from accepting the token.
func TestAuthenticate_AnotherProviderAccepts(t *testing.T) {
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(broken.Close)
	srv, _ := newIntrospectionServer(t, map[string]any{"active": true, "sub": "user-123"})

	h := NewHandler([]Provider{
		{ID: "down", IntrospectionURL: broken.URL, ClientID: "xolo"},
		{ID: "up", IntrospectionURL: srv.URL, ClientID: "xolo"},
	})
	user, err := h.Authenticate(nil, requestWithToken("good"))
	if err != nil || user == nil || user.Provider != "up" {
		t.Fatalf("user=%+v err=%v, want the identity of the provider that answered", user, err)
	}
}

// TestAuthenticate_CachesRefusal checks that a refused token is not
// introspected again on every request.
func TestAuthenticate_CachesRefusal(t *testing.T) {
	srv, calls := newIntrospectionServer(t, map[string]any{"active": true, "sub": "user-123"})
	h := NewHandler([]Provider{{ID: "idp", IntrospectionURL: srv.URL, ClientID: "xolo"}})

	for i := range 3 {
		if user, err := h.Authenticate(nil, requestWithToken("bad")); err != nil || user != nil {
			t.Fatalf("call %d: user=%v err=%v, want a refusal", i, user, err)
		}
	}
	if got := atomic.LoadInt32(calls); got != 1 {
		t.Errorf("expected a single introspection call for a refused token, got %d", got)
	}
}

// TestAuthenticate_SharesConcurrentValidations checks that concurrent
// requests carrying the same uncached token share one call to the provider.
func TestAuthenticate_SharesConcurrentValidations(t *testing.T) {
	var calls int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		<-release
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"active":true,"sub":"user-123"}`))
	}))
	t.Cleanup(srv.Close)
	h := NewHandler([]Provider{{ID: "idp", IntrospectionURL: srv.URL, ClientID: "xolo"}})

	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			user, err := h.Authenticate(nil, requestWithToken("good"))
			if err == nil && user == nil {
				err = errors.New("no user")
			}
			errs <- err
		}()
	}
	// Let every request reach the shared validation before it completes.
	for atomic.LoadInt32(&calls) == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("expected one introspection call for %d concurrent requests, got %d", n, got)
	}
}
