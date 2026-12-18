package oauth2token

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/xolo-gateway/xolo/internal/http/middleware/authn"
)

// newRejectingIntrospectionServer returns an introspection endpoint that
// answers every request with status: with 401, as a Gitea whose web
// authentication stops the request before the introspection does.
func newRejectingIntrospectionServer(t *testing.T, status int) (*httptest.Server, *int32) {
	t.Helper()
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		http.Error(w, "Failed to authenticate user", status)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

// An introspection endpoint that refuses Xolo says nothing of the token: the
// UserInfo endpoint, which the token itself authenticates, then gives the
// verdict, so an expired token is refused rather than left unchecked.
func TestAuthenticate_UserInfoReplacesARejectingIntrospection(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			introspection, introspections := newRejectingIntrospectionServer(t, status)
			userInfo, userInfos := newUserInfoServer(t, map[string]any{"sub": "3", "email": "jane@example.com", "preferred_username": "jane"})
			h := NewHandler([]Provider{{ID: "gitea", Issuer: "https://forge.example.com/", IntrospectionURL: introspection.URL, UserInfoURL: userInfo.URL, ClientID: "xolo"}})

			user, err := h.Authenticate(nil, requestWithToken("good"))
			if err != nil || user == nil {
				t.Fatalf("user=%v err=%v, want the user UserInfo gives", user, err)
			}
			if user.Subject != "3" || user.Provider != "gitea" || user.Email != "jane@example.com" || user.DisplayName != "jane" {
				t.Errorf("unexpected user: %+v", user)
			}

			user, err = h.Authenticate(nil, requestWithToken("expired"))
			if err != nil || user != nil {
				t.Fatalf("user=%v err=%v, want a refusal", user, err)
			}
			if *introspections != 2 || *userInfos != 2 {
				t.Errorf("%d introspections and %d userinfo calls, want one each per token", *introspections, *userInfos)
			}
			// The refusal is cached: the expired token asks nothing more.
			if user, err := h.Authenticate(nil, requestWithToken("expired")); err != nil || user != nil {
				t.Fatalf("user=%v err=%v, want a refusal", user, err)
			}
			if *introspections != 2 || *userInfos != 2 {
				t.Errorf("%d introspections and %d userinfo calls, want the refusal served from the cache", *introspections, *userInfos)
			}
		})
	}
}

// Without a UserInfo endpoint, or when the provider requires a scope or an
// audience UserInfo does not expose, a token the introspection could not
// check stays unchecked. So does a token whose introspection failed for
// another reason than refusing the client: the provider may be down.
func TestAuthenticate_RejectingIntrospectionWithoutReplacementIsUnavailable(t *testing.T) {
	introspection, _ := newRejectingIntrospectionServer(t, http.StatusUnauthorized)
	failing, _ := newRejectingIntrospectionServer(t, http.StatusInternalServerError)
	userInfo, userInfos := newUserInfoServer(t, map[string]any{"sub": "3"})
	for name, provider := range map[string]Provider{
		"failing introspection": {ID: "gitea", IntrospectionURL: failing.URL, UserInfoURL: userInfo.URL, ClientID: "xolo"},
		"no userinfo":           {ID: "gitea", IntrospectionURL: introspection.URL, ClientID: "xolo"},
		"required scope":        {ID: "gitea", IntrospectionURL: introspection.URL, UserInfoURL: userInfo.URL, ClientID: "xolo", RequiredScope: "xolo"},
		"required audience":     {ID: "gitea", IntrospectionURL: introspection.URL, UserInfoURL: userInfo.URL, ClientID: "xolo", RequiredAudience: "xolo"},
	} {
		t.Run(name, func(t *testing.T) {
			h := NewHandler([]Provider{provider})
			if user, err := h.Authenticate(nil, requestWithToken("good")); !errors.Is(err, authn.ErrUnavailable) {
				t.Fatalf("user=%v err=%v, want authn.ErrUnavailable", user, err)
			}
		})
	}
	if *userInfos != 0 {
		t.Errorf("%d userinfo calls, want none", *userInfos)
	}
}
