package proxy

import (
	"context"
	"log/slog"
	"net/http"

	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpx "github.com/xolo-gateway/xolo/internal/http/context"
	authn "github.com/xolo-gateway/xolo/internal/http/middleware/authn"
)

type contextKey string

const (
	contextKeyAuthTokenID   contextKey = "authTokenID"
	contextKeyOrgID         contextKey = "orgID"
	contextKeyApplicationID contextKey = "applicationID"
)

const contextKeyAlreadyExtracted contextKey = "alreadyExtracted"

// XoloAuthExtractor reads user identity and org/token metadata exclusively from the
// HTTP context populated by the authn + bridge + memberships middleware chain.
// It never reads the Authorization header directly.
func XoloAuthExtractor() func(r *http.Request) (string, error) {
	return func(r *http.Request) (string, error) {
		ctx := r.Context()

		if ctx.Value(contextKeyAlreadyExtracted) != nil {
			slog.Debug("XoloAuthExtractor: already extracted, skipping")
			return "", nil
		}

		slog.Debug("XoloAuthExtractor: checking", "hasHttpUser", httpx.User(ctx) != nil, "hasAuthnUser", authn.ContextUser(ctx) != nil, "path", r.URL.Path)

		if user := httpx.User(ctx); user != nil {
			// The token's organization, else the first membership's, until
			// OrgScopeHook reads the one the model names: the model listing describes the charge of a request from the same
			// organization (service.RequestOrgID).
			var tokenOrg model.OrgID
			authTokenID := ""
			if authnUser := authn.ContextUser(ctx); authnUser != nil && authnUser.OrgID != "" {
				tokenOrg = model.OrgID(authnUser.OrgID)
				authTokenID = authnUser.TokenID
			}
			orgID := string(service.RequestOrgID(tokenOrg, httpx.Memberships(ctx)))
			slog.Debug("XoloAuthExtractor: request organization", "orgID", orgID, "fromToken", tokenOrg != "", "tokenID", authTokenID)
			// An application authenticates through a shadow user whose subject is
			// the ApplicationID; surface it so usage is attributed to the
			// application and not only to its shadow user.
			applicationID := ""
			if user.Provider() == model.ApplicationProvider {
				applicationID = user.Subject()
			}

			slog.Debug("XoloAuthExtractor: using httpx.User", "userID", user.ID(), "orgID", orgID, "applicationID", applicationID)
			newCtx := context.WithValue(ctx, contextKeyAuthTokenID, authTokenID)
			newCtx = context.WithValue(newCtx, contextKeyOrgID, orgID)
			newCtx = context.WithValue(newCtx, contextKeyApplicationID, applicationID)
			newCtx = context.WithValue(newCtx, contextKeyAlreadyExtracted, true)
			*r = *r.WithContext(newCtx)
			return string(user.ID()), nil
		}

		return "", nil
	}
}

// AuthTokenIDFromContext retrieves the auth token ID stored by XoloAuthExtractor.
func AuthTokenIDFromContext(ctx context.Context) string {
	v, _ := ctx.Value(contextKeyAuthTokenID).(string)
	return v
}

// ApplicationIDFromContext retrieves the application ID stored by XoloAuthExtractor.
func ApplicationIDFromContext(ctx context.Context) string {
	v, _ := ctx.Value(contextKeyApplicationID).(string)
	return v
}

// OrgIDFromContext retrieves the org ID stored by XoloAuthExtractor.
func OrgIDFromContext(ctx context.Context) string {
	v, _ := ctx.Value(contextKeyOrgID).(string)
	return v
}

// MetaAuthTokenID and MetaOrgID are the req.Metadata keys used by hooks.
const (
	MetaAuthTokenID   = "authTokenID"
	MetaOrgID         = "orgID"
	MetaApplicationID = "applicationID"
	MetaModelID       = "modelID"
	MetaOriginalModel = "originalModel" // requested model before plugin resolution
	MetaResolvedModel = "resolvedModel" // actual model after plugin resolution
)

// SetRequestMeta is a PreRequestHook (priority 0) that copies context values
// into req.Metadata so all subsequent hooks can read them without importing
// the http package.
type SetRequestMetaHook struct{}

func (h *SetRequestMetaHook) Name() string  { return "xolo.set-request-meta" }
func (h *SetRequestMetaHook) Priority() int { return 0 }

func (h *SetRequestMetaHook) PreRequest(ctx context.Context, req interface {
	GetMetadata() map[string]any
	GetHeaders() http.Header
}) (interface{}, error) {
	return nil, nil
}

// PopulateMetaFromContext populates Metadata from context; called by OrgModelRouter and UsageTracker
// using helpers instead of a hook to avoid circular dependency. The organization OrgScopeHook read
// from the model name is kept: the one of the context is only the caller's first.
func PopulateMetaFromContext(ctx context.Context, meta map[string]any) {
	if id := AuthTokenIDFromContext(ctx); id != "" {
		meta[MetaAuthTokenID] = id
	}
	if named, _ := meta[metaNamedOrg].(bool); !named {
		if id := OrgIDFromContext(ctx); id != "" {
			meta[MetaOrgID] = id
		}
	}
	if id := ApplicationIDFromContext(ctx); id != "" {
		meta[MetaApplicationID] = id
	}
}

// OrgIDFromMeta reads orgID from the proxy request Metadata.
func OrgIDFromMeta(meta map[string]any) model.OrgID {
	v, _ := meta[MetaOrgID].(string)
	return model.OrgID(v)
}

// AuthTokenIDFromMeta reads authTokenID from the proxy request Metadata.
func AuthTokenIDFromMeta(meta map[string]any) string {
	v, _ := meta[MetaAuthTokenID].(string)
	return v
}

// ModelIDFromMeta reads modelID from the proxy request Metadata.
func ModelIDFromMeta(meta map[string]any) model.LLMModelID {
	v, _ := meta[MetaModelID].(string)
	return model.LLMModelID(v)
}

// ApplicationIDFromMeta reads applicationID from the proxy request Metadata.
func ApplicationIDFromMeta(meta map[string]any) model.ApplicationID {
	v, _ := meta[MetaApplicationID].(string)
	return model.ApplicationID(v)
}

// populateMetaFromContext reads orgID, authTokenID and applicationID from the
// request context and copies them into req.Metadata.
//
// It tries two sources in order:
//  1. The explicit context keys set by XoloAuthExtractor (the normal path).
//  2. authn.ContextUser (set by the authn middleware before the proxy server),
//     which carries OrgID/TokenID for API key tokens — useful for hooks that
//     capture a context before XoloAuthExtractor runs (usage_tracker,
//     event_emitter, metrics_hook). XoloQuotaEnforcer itself reaches this
//     branch only on misconfigured routes where XoloAuthExtractor produced no
//     context keys, which today would also fail the early-return on
//     userID == ""; the branch exists primarily as defensive coding for the
//     downstream hooks that share this helper.
//
// applicationID is derived from each source's own conventions: the explicit
// context key is set by XoloAuthExtractor when the authenticated principal is
// an application; for authn.ContextUser the equivalent is "Subject on the
// 'application' provider" — the same shape the bridge middleware uses to
// resolve the shadow user. Without the authn.ContextUser copy, a hook
// capturing a pre-extractor context would see an empty MetaApplicationID for
// an application token, and any downstream consumer that keys off it would
// silently miss the application principal (issue #64).
func populateMetaFromContext(ctx context.Context, req *genaiProxy.ProxyRequest) {
	if OrgIDFromMeta(req.Metadata) != "" {
		return
	}
	if orgID := OrgIDFromContext(ctx); orgID != "" {
		req.Metadata[MetaOrgID] = orgID
		if authTokenID := AuthTokenIDFromContext(ctx); authTokenID != "" {
			req.Metadata[MetaAuthTokenID] = authTokenID
		}
		if appID := ApplicationIDFromContext(ctx); appID != "" {
			req.Metadata[MetaApplicationID] = appID
		}
		return
	}
	authnUser := authn.OptionalContextUser(ctx)
	if authnUser == nil {
		return
	}
	if authnUser.OrgID != "" {
		req.Metadata[MetaOrgID] = authnUser.OrgID
		if authnUser.TokenID != "" {
			req.Metadata[MetaAuthTokenID] = authnUser.TokenID
		}
		if authnUser.Provider == model.ApplicationProvider && authnUser.Subject != "" {
			// Store as string: ApplicationIDFromMeta's type assertion expects
			// a string, and the explicit-context branch (XoloAuthExtractor)
			// stores strings throughout.
			req.Metadata[MetaApplicationID] = authnUser.Subject
		}
	}
}
