package join

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSignInURLComesBackToTheInvitation(t *testing.T) {
	for base, want := range map[string]string{
		"https://xolo.example":       "https://xolo.example/auth/oidc/login?next=%2Fjoin%2Ftok",
		"https://xolo.example/xolo/": "https://xolo.example/xolo/auth/oidc/login?next=%2Fxolo%2Fjoin%2Ftok",
	} {
		u, err := url.Parse(base)
		require.NoError(t, err)
		require.Equal(t, want, SignInURL(u, "tok"))
	}
}

func TestSwitchAccountURLComesBackToTheInvitation(t *testing.T) {
	u, err := url.Parse("https://xolo.example")
	require.NoError(t, err)
	require.Equal(t, "https://xolo.example/auth/oidc/logout?next=%2Fjoin%2Ftok", switchAccountURL(u, "tok"))
}
