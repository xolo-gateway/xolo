package setup

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/gorilla/sessions"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/config"
)

var getSessionStoreFromConfig = createFromConfigOnce(func(ctx context.Context, conf *config.Config) (sessions.Store, error) {
	keyPairs, err := sessionKeyPairs(conf.HTTP.Session.Keys)
	if err != nil {
		return nil, err
	}
	if !encryptsNewCookies(keyPairs) {
		// The cookie carries the identity, email and enrollment claims
		// included: without a block key it is signed, not encrypted.
		slog.WarnContext(ctx, "session cookies are signed but not encrypted: give XOLO_HTTP_SESSION_KEYS a second key of 16, 24 or 32 bytes")
	}

	sessionStore := sessions.NewCookieStore(keyPairs...)

	sessionStore.MaxAge(int(conf.HTTP.Session.Cookie.MaxAge.Seconds()))
	sessionStore.Options.Path = string(conf.HTTP.Session.Cookie.Path)
	sessionStore.Options.HttpOnly = bool(conf.HTTP.Session.Cookie.HTTPOnly)
	sessionStore.Options.Secure = conf.HTTP.Session.Cookie.Secure
	sessionStore.Options.SameSite = http.SameSiteLaxMode

	return sessionStore, nil
})

// encryptsNewCookies tells whether the first pair, the one sealing new
// cookies, has an encryption key: an old signing key left after it does not
// matter.
func encryptsNewCookies(keyPairs [][]byte) bool {
	return len(keyPairs) > 1
}

// sessionKeyPairs reads the keys as gorilla/sessions pairs: a signing key,
// then the key encrypting the cookie. Without keys, a random pair serves this
// process only.
func sessionKeyPairs(keys []string) ([][]byte, error) {
	if len(keys) == 0 {
		hashKey, err := getRandomBytes(32)
		if err != nil {
			return nil, errors.Wrap(err, "could not generate cookie signing key")
		}
		blockKey, err := getRandomBytes(32)
		if err != nil {
			return nil, errors.Wrap(err, "could not generate cookie encryption key")
		}
		return [][]byte{hashKey, blockKey}, nil
	}
	keyPairs := make([][]byte, 0, len(keys))
	for i, k := range keys {
		if i%2 == 1 {
			switch len(k) {
			case 16, 24, 32:
			default:
				return nil, errors.Errorf("XOLO_HTTP_SESSION_KEYS: the encryption key at position %d must be 16, 24 or 32 bytes long", i+1)
			}
		}
		keyPairs = append(keyPairs, []byte(k))
	}
	return keyPairs, nil
}
