// Package compress compresses the pages and the text assets for the clients
// that accept it, so that a deployment does not depend on its reverse proxy
// for it.
package compress

import (
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/klauspost/compress/gzhttp"
)

// jitter is the most random bytes added to a compressed response. Its size
// would otherwise tell an attacker able to reflect input in a page how much of
// it matches a secret of that page (BREACH).
const jitter = 32

var compressible = []string{
	"text/html",
	"text/css",
	"text/plain",
	"text/csv",
	"text/javascript",
	"application/javascript",
	"application/json",
	"image/svg+xml",
}

// Middleware compresses with gzip the responses of a text type. One that is
// already encoded is left as is. Paths under one of the excluded prefixes are
// not touched at all: the API streams its responses, whose every byte must
// leave as it is written.
func Middleware(excluded ...string) (func(http.Handler) http.Handler, error) {
	wrap, err := gzhttp.NewWrapper(
		gzhttp.EnableZstd(false),
		gzhttp.ContentTypeFilter(isCompressible),
		gzhttp.RandomJitter(jitter, 0, false),
	)
	if err != nil {
		return nil, err
	}
	return func(next http.Handler) http.Handler {
		compressed := wrap(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if slices.ContainsFunc(excluded, func(prefix string) bool { return strings.HasPrefix(r.URL.Path, prefix) }) {
				next.ServeHTTP(w, r)
				return
			}
			compressed.ServeHTTP(w, r)
		})
	}, nil
}

func isCompressible(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && slices.Contains(compressible, mediaType)
}
