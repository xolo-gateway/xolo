package authn

import (
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/pkg/errors"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	"github.com/xolo-gateway/xolo/internal/metrics"
)

var (
	ErrSkipRequest = errors.New("skip request")
	// ErrUnavailable reports a credential an authenticator could not check,
	// what it relies on having failed: an identity provider that is
	// unreachable, slow or broken. The request is then neither authenticated
	// nor refused: when no other authenticator accepts it, the middleware
	// answers 503, so a client retries instead of discarding a credential
	// that may be valid (issue #342).
	ErrUnavailable = errors.New("authentication unavailable")
)

// defaultRetryAfter is the Retry-After of the 503 answered when a credential
// could not be checked, unless the authenticator tells another.
const defaultRetryAfter = 5 * time.Second

// UnavailableError is an ErrUnavailable that tells when a retry may succeed.
type UnavailableError struct {
	Err error
	// RetryAfter is how long a client should wait before retrying; zero
	// means defaultRetryAfter.
	RetryAfter time.Duration
}

func (e *UnavailableError) Error() string {
	return fmt.Sprintf("%s: %v", ErrUnavailable, e.Err)
}

func (e *UnavailableError) Unwrap() []error { return []error{ErrUnavailable, e.Err} }

// retryAfter is the Retry-After header value, in whole seconds, for err.
func retryAfter(err error) string {
	wait := defaultRetryAfter
	var unavailable *UnavailableError
	if errors.As(err, &unavailable) && unavailable.RetryAfter > 0 {
		wait = unavailable.RetryAfter
	}
	return strconv.Itoa(int(math.Ceil(wait.Seconds())))
}

type Authenticator interface {
	Authenticate(w http.ResponseWriter, r *http.Request) (*User, error)
}

func Middleware(onUnauthorized func(w http.ResponseWriter, r *http.Request), authenticators ...Authenticator) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return authenticate(next, func(w http.ResponseWriter, r *http.Request) {
			metrics.AuthFailures.Inc()
			onUnauthorized(w, r)
		}, authenticators, false)
	}
}

// Optional authenticates the request when one of the authenticators can and
// lets it reach signedOut otherwise, which is not an authentication failure.
// A credential an authenticator can not use, such as an expired token or a
// broken session, is logged and treated as no credential at all.
func Optional(signedOut http.Handler, authenticators ...Authenticator) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return authenticate(next, signedOut.ServeHTTP, authenticators, true)
	}
}

func authenticate(next http.Handler, onUnauthorized func(w http.ResponseWriter, r *http.Request), authenticators []Authenticator, optional bool) http.Handler {
	var fn http.HandlerFunc = func(w http.ResponseWriter, r *http.Request) {
		var unavailable error
		for i, authenticator := range authenticators {
			slog.Debug("authn middleware: trying", "index", i, "authenticator", fmt.Sprintf("%T", authenticator))
			user, err := authenticator.Authenticate(w, r)
			if err != nil {
				if errors.Is(err, ErrSkipRequest) {
					return
				}

				// Another authenticator may still accept the request: an
				// unreachable provider only matters when none does.
				if errors.Is(err, ErrUnavailable) {
					slog.WarnContext(r.Context(), "could not check credential", slog.Any("error", err))
					unavailable = err
					continue
				}

				if optional {
					slog.WarnContext(r.Context(), "ignoring unusable credential", slog.Any("error", errors.WithStack(err)))
					continue
				}

				slog.ErrorContext(r.Context(), "could not authenticate user", slog.Any("error", errors.WithStack(err)))
				common.HandleError(w, r, err)
				return
			}

			if user == nil {
				continue
			}

			ctx := r.Context()

			// An identity stamped with another tenant is treated as if the
			// authenticator had found nothing: a session cookie set on a
			// parent domain, or an API token issued elsewhere, must never
			// authenticate on this tenant. Checked once here rather than in
			// every authenticator, so a new one can not forget it.
			if tenant := httpCtx.Tenant(ctx); tenant != nil && user.TenantID != "" && user.TenantID != string(tenant.ID()) {
				slog.WarnContext(ctx, "rejecting identity authenticated on another tenant",
					slog.String("identityTenantID", user.TenantID),
					slog.String("requestTenantID", string(tenant.ID())))
				continue
			}

			ctx = SetContextUser(ctx, user)

			r = r.WithContext(ctx)

			next.ServeHTTP(w, r)
			return
		}

		// A request that may carry a valid credential is not refused: an
		// optional authentication still treats it as signed out.
		if unavailable != nil && !optional {
			metrics.AuthUnavailable.Inc()
			w.Header().Set("Retry-After", retryAfter(unavailable))
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}

		onUnauthorized(w, r)
	}

	return fn
}
