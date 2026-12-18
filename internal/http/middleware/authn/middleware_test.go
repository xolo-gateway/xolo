package authn

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type fixedAuthenticator struct{ user *User }

func (a fixedAuthenticator) Authenticate(http.ResponseWriter, *http.Request) (*User, error) {
	return a.user, nil
}

type failingAuthenticator struct{}

func (failingAuthenticator) Authenticate(http.ResponseWriter, *http.Request) (*User, error) {
	return nil, errors.New("token expired")
}

func TestOptionalLetsSignedOutRequestsThrough(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first Authenticator
		user  *User
		want  string
	}{
		{"signed in", fixedAuthenticator{nil}, &User{Provider: "oidc", Subject: "jane"}, "signed in jane"},
		{"signed out", fixedAuthenticator{nil}, nil, "signed out"},
		{"unusable credential, signed out", failingAuthenticator{}, nil, "signed out"},
		{"unusable credential, signed in otherwise", failingAuthenticator{}, &User{Provider: "oidc", Subject: "jane"}, "signed in jane"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			signedOut := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = "signed out"
			})
			signedIn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = "signed in " + ContextUser(r.Context()).Subject
			})
			Optional(signedOut, tc.first, fixedAuthenticator{tc.user})(signedIn).
				ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/locale", nil))
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// refusingAuthenticator answers the refusal itself, as an authenticator
// rejecting a credential with its own response does.
type refusingAuthenticator struct{}

func (refusingAuthenticator) Authenticate(w http.ResponseWriter, _ *http.Request) (*User, error) {
	http.Error(w, "forbidden", http.StatusForbidden)
	return nil, ErrSkipRequest
}

type unavailableAuthenticator struct{}

func (unavailableAuthenticator) Authenticate(http.ResponseWriter, *http.Request) (*User, error) {
	return nil, fmt.Errorf("provider down: %w", ErrUnavailable)
}

// TestMiddlewareTellsUnavailableFromRefused pins issue #342: a credential that
// could not be checked answers 503, not the 401 of a refused one, unless
// another authenticator accepts the request.
func TestMiddlewareTellsUnavailableFromRefused(t *testing.T) {
	jane := &User{Provider: "oidc", Subject: "jane"}
	for _, tc := range []struct {
		name           string
		authenticators []Authenticator
		want           int
	}{
		{"refused", []Authenticator{fixedAuthenticator{nil}}, http.StatusUnauthorized},
		{"unavailable", []Authenticator{unavailableAuthenticator{}, fixedAuthenticator{nil}}, http.StatusServiceUnavailable},
		{"unavailable, accepted otherwise", []Authenticator{unavailableAuthenticator{}, fixedAuthenticator{jane}}, http.StatusOK},
		// A refusal a later authenticator answers itself is not masked by
		// the 503.
		{"unavailable, refused otherwise", []Authenticator{unavailableAuthenticator{}, refusingAuthenticator{}}, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			onUnauthorized := func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			}
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
			rec := httptest.NewRecorder()
			Middleware(onUnauthorized, tc.authenticators...)(next).
				ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/models", nil))
			if rec.Code != tc.want {
				t.Fatalf("got %d, want %d", rec.Code, tc.want)
			}
			if tc.want == http.StatusServiceUnavailable && rec.Header().Get("Retry-After") != "5" {
				t.Errorf("Retry-After = %q, want the default 5", rec.Header().Get("Retry-After"))
			}
		})
	}

	// An optional authentication still treats the request as signed out.
	var got string
	signedOut := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = "signed out" })
	Optional(signedOut, unavailableAuthenticator{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if got != "signed out" {
		t.Fatalf("optional authentication: got %q, want signed out", got)
	}
}

func TestRetryAfterFollowsTheAuthenticator(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{ErrUnavailable, "5"},
		{&UnavailableError{Err: errors.New("down"), RetryAfter: 1500 * time.Millisecond}, "2"},
		{fmt.Errorf("wrapped: %w", &UnavailableError{Err: errors.New("down"), RetryAfter: 30 * time.Second}), "30"},
	} {
		if got := retryAfter(tc.err); got != tc.want {
			t.Errorf("retryAfter(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
	if !errors.Is(&UnavailableError{Err: errors.New("down")}, ErrUnavailable) {
		t.Error("an UnavailableError must be an ErrUnavailable")
	}
}
