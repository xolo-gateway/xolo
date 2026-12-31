package config

import "testing"

const testSecretKey = "0000000000000000000000000000000000000000000000000000000000000000"

func TestParse_OIDCProvidersList(t *testing.T) {
	t.Setenv("XOLO_SECRET_KEY", testSecretKey)
	t.Setenv("XOLO_HTTP_AUTHN_OIDC_PROVIDERS", "auth0,keycloak")

	t.Setenv("XOLO_HTTP_AUTHN_OIDC_PROVIDER_AUTH0_KEY", "auth0-key")
	t.Setenv("XOLO_HTTP_AUTHN_OIDC_PROVIDER_AUTH0_SECRET", "auth0-secret")
	t.Setenv("XOLO_HTTP_AUTHN_OIDC_PROVIDER_AUTH0_DISCOVERY_URL", "https://tenant.eu.auth0.com/.well-known/openid-configuration")
	t.Setenv("XOLO_HTTP_AUTHN_OIDC_PROVIDER_AUTH0_LABEL", "Auth0")
	t.Setenv("XOLO_HTTP_AUTHN_OIDC_PROVIDER_AUTH0_REQUIRED_AUDIENCE", "https://api.xolo")

	t.Setenv("XOLO_HTTP_AUTHN_OIDC_PROVIDER_KEYCLOAK_KEY", "kc-key")
	t.Setenv("XOLO_HTTP_AUTHN_OIDC_PROVIDER_KEYCLOAK_SECRET", "kc-secret")
	t.Setenv("XOLO_HTTP_AUTHN_OIDC_PROVIDER_KEYCLOAK_DISCOVERY_URL", "https://kc.example.com/realms/x/.well-known/openid-configuration")
	t.Setenv("XOLO_HTTP_AUTHN_OIDC_PROVIDER_KEYCLOAK_LABEL", "Keycloak")

	conf, err := Parse()
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	got := conf.HTTP.Authn.OIDCProviders
	if len(got) != 2 {
		t.Fatalf("expected 2 OIDC providers, got %d", len(got))
	}

	if got[0].ID != "auth0" || string(got[0].Key) != "auth0-key" || got[0].Label != "Auth0" ||
		string(got[0].DiscoveryURL) != "https://tenant.eu.auth0.com/.well-known/openid-configuration" ||
		got[0].RequiredAudience != "https://api.xolo" {
		t.Errorf("unexpected auth0 provider: %+v", got[0])
	}

	if got[1].ID != "keycloak" || string(got[1].Key) != "kc-key" || got[1].Label != "Keycloak" {
		t.Errorf("unexpected keycloak provider: %+v", got[1])
	}
}

func TestParse_LegacyOIDCSlotBackwardCompat(t *testing.T) {
	t.Setenv("XOLO_SECRET_KEY", testSecretKey)
	// No OIDC_PROVIDERS list; legacy single slot only.
	t.Setenv("XOLO_HTTP_AUTHN_PROVIDERS_OIDC_KEY", "legacy-key")
	t.Setenv("XOLO_HTTP_AUTHN_PROVIDERS_OIDC_SECRET", "legacy-secret")
	t.Setenv("XOLO_HTTP_AUTHN_PROVIDERS_OIDC_DISCOVERY_URL", "https://legacy.example.com/.well-known/openid-configuration")

	conf, err := Parse()
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	got := conf.HTTP.Authn.OIDCProviders
	if len(got) != 1 {
		t.Fatalf("expected 1 synthesized provider, got %d", len(got))
	}
	if got[0].ID != "openid-connect" || string(got[0].Key) != "legacy-key" {
		t.Errorf("unexpected legacy provider: %+v", got[0])
	}
}

func TestParse_AutoCreateUsers(t *testing.T) {
	t.Run("enabled by default", func(t *testing.T) {
		t.Setenv("XOLO_SECRET_KEY", testSecretKey)

		conf, err := Parse()
		if err != nil {
			t.Fatalf("Parse failed: %v", err)
		}

		if !conf.HTTP.Authn.AutoCreateUsers {
			t.Error("auto creation of users should be enabled by default")
		}
	})

	t.Run("can be disabled", func(t *testing.T) {
		t.Setenv("XOLO_SECRET_KEY", testSecretKey)
		t.Setenv("XOLO_HTTP_AUTHN_AUTO_CREATE_USERS", "false")

		conf, err := Parse()
		if err != nil {
			t.Fatalf("Parse failed: %v", err)
		}

		if conf.HTTP.Authn.AutoCreateUsers {
			t.Error("auto creation of users should be disabled")
		}
	})
}

// TestValidate_SecretKey covers the key format: a short but valid hex string
// would silently downgrade AES-256 to a weaker cipher, and a malformed one
// would only fail at the first encryption instead of at start-up.
func TestValidate_SecretKey(t *testing.T) {
	for _, tc := range []struct {
		name    string
		key     string
		wantErr bool
	}{
		{"valid 32-byte key", testSecretKey, false},
		{"empty", "", true},
		{"not hex", "zzzz000000000000000000000000000000000000000000000000000000000000", true},
		{"16 bytes", "00000000000000000000000000000000", true},
		{"odd length", "000", true},
		{"64 bytes", testSecretKey + testSecretKey, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateSecretKey(tc.key)
			if tc.wantErr && err == nil {
				t.Errorf("key %q: expected an error, got none", tc.key)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("key %q: unexpected error: %v", tc.key, err)
			}
		})
	}
}

func TestParse_OIDCProviderAllowedAudiences(t *testing.T) {
	t.Setenv("XOLO_SECRET_KEY", testSecretKey)
	t.Setenv("XOLO_HTTP_AUTHN_OIDC_PROVIDERS", "dex")
	t.Setenv("XOLO_HTTP_AUTHN_OIDC_PROVIDER_DEX_KEY", "xolo")
	t.Setenv("XOLO_HTTP_AUTHN_OIDC_PROVIDER_DEX_SECRET", "secret")
	t.Setenv("XOLO_HTTP_AUTHN_OIDC_PROVIDER_DEX_DISCOVERY_URL", "https://dex.example.com/dex/.well-known/openid-configuration")
	t.Setenv("XOLO_HTTP_AUTHN_OIDC_PROVIDER_DEX_ALLOWED_AUDIENCES", " xolo, ,chat-demo ")

	conf, err := Parse()
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	got := conf.HTTP.Authn.OIDCProviders[0].AllowedAudiences
	if len(got) != 2 || got[0] != "xolo" || got[1] != "chat-demo" {
		t.Errorf("unexpected allowed audiences: %q", got)
	}
}

func TestValidateDefaultLocale(t *testing.T) {
	for value, valid := range map[string]bool{"fr": true, "en": true, "es": true, "": false, "de": false, "FR": false, "fr-CA": false} {
		if err := validateDefaultLocale(value); (err == nil) != valid {
			t.Errorf("locale %q: err=%v, want valid=%t", value, err, valid)
		}
	}
}

// TestValidate_PluginsMaxMessageSize asserts that an out-of-range bound fails
// at start-up rather than being silently replaced.
func TestValidate_PluginsMaxMessageSize(t *testing.T) {
	for _, tc := range []struct {
		size    int
		wantErr bool
	}{
		{64 << 20, false},
		{MinPluginMaxMessageSize, false},
		{MaxPluginMaxMessageSize, false},
		{0, true},
		{-1, true},
		{MinPluginMaxMessageSize - 1, true},
		{MaxPluginMaxMessageSize + 1, true},
	} {
		err := PluginsConfig{MaxMessageSize: tc.size}.Validate()
		if tc.wantErr && err == nil {
			t.Errorf("size %d: expected an error, got none", tc.size)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("size %d: unexpected error: %v", tc.size, err)
		}
	}
}

// TestValidate_PluginsHeaderAllowlist asserts that a name no HTTP header can
// carry fails at start-up rather than silently exposing nothing.
func TestValidate_PluginsHeaderAllowlist(t *testing.T) {
	for _, tc := range []struct {
		names   []string
		wantErr bool
	}{
		{nil, false},
		{[]string{"X-Xolo-Project"}, false},
		{[]string{" x-xolo-project ", "", "X-Request-Id"}, false},
		{[]string{"X Xolo"}, true},
		{[]string{"X-Xolo:Project"}, true},
	} {
		err := PluginsConfig{MaxMessageSize: 64 << 20, HeaderAllowlist: tc.names}.Validate()
		if (err != nil) != tc.wantErr {
			t.Errorf("names %q: err=%v, want error=%t", tc.names, err, tc.wantErr)
		}
	}
}

func TestParse_Documentation(t *testing.T) {
	for _, tc := range []struct {
		enabled, url string
		valid        bool
		want         string
	}{
		{"", "", true, "https://xolo-gateway.org"},
		{"", "http://docs.test/xolo", true, "http://docs.test/xolo"},
		{"false", "", true, ""},
		{"", "docs.test", false, ""},
		{"", "javascript:alert(1)", false, ""},
	} {
		t.Setenv("XOLO_SECRET_KEY", testSecretKey)
		t.Setenv("XOLO_DOCUMENTATION_ENABLED", tc.enabled)
		t.Setenv("XOLO_DOCUMENTATION_URL", tc.url)
		conf, err := Parse()
		if (err == nil) != tc.valid {
			t.Errorf("%+v: got %v", tc, err)
		}
		if err == nil && conf.Documentation.SiteURL() != tc.want {
			t.Errorf("%+v: got %q", tc, conf.Documentation.SiteURL())
		}
	}
}
