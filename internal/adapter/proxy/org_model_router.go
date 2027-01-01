package proxy

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"sync"
	"time"

	"github.com/bornholm/genai/llm"
	"github.com/bornholm/genai/llm/provider"
	llmratelimit "github.com/bornholm/genai/llm/ratelimit"
	llmretry "github.com/bornholm/genai/llm/retry"
	"github.com/bornholm/genai/llm/tokenlimit"
	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/pkg/errors"
	xologenai "github.com/xolo-gateway/xolo/internal/adapter/genai"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/core/service"
	"github.com/xolo-gateway/xolo/internal/crypto"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"

	_ "github.com/bornholm/genai/llm/provider/anthropic"
	_ "github.com/bornholm/genai/llm/provider/gemini"
	_ "github.com/bornholm/genai/llm/provider/mistral"
	_ "github.com/bornholm/genai/llm/provider/openai"
	_ "github.com/bornholm/genai/llm/provider/openrouter"
	_ "github.com/bornholm/genai/llm/provider/responses"
)

// OrgModelRouter resolves the requested model name to an LLM client.
// Clients must use the qualified format "<org-slug>/<model-name>" to avoid
// ambiguity between models belonging to different organizations or having the
// same local name within an organization.
type OrgModelRouter struct {
	providerStore port.ProviderStore
	orgStore      port.OrgStore
	secretKey     string

	// clients caches the wrapped LLM clients per model so that stateful
	// wrappers (rate limiters, token buckets) are shared across requests
	// instead of being recreated — and thus reset — on every call.
	clientsMu sync.Mutex
	clients   *expirable.LRU[clientKey, *cachedClient]

	// upstreamTimeout bounds each provider call; zero leaves it unbounded.
	upstreamTimeout time.Duration

	// drainTimeout bounds abandoned streams inside resilience clients.
	drainTimeout time.Duration

	// keyExhausted is told of the keys a request moved away from after an
	// upstream exhaustion, see keyFailoverClient.
	keyExhausted KeyExhaustionHandler

	// keyRefused is told of the keys held at fault for a refusal of the
	// provider, see keyFailoverClient.
	keyRefused KeyRefusalHandler
}

// clientKey identifies a cached client: a model, through one API key of its
// provider.
type clientKey struct {
	model model.LLMModelID
	key   model.ProviderKeyID
}

// cachedClient associates a built client with a fingerprint of the model and
// provider configuration it was built from; a stale fingerprint triggers a rebuild.
type cachedClient struct {
	client      llm.Client
	fingerprint string
}

// OrgModelRouterOption tunes an OrgModelRouter at construction.
type OrgModelRouterOption func(r *OrgModelRouter)

// WithUpstreamTimeout bounds every call to an upstream provider (see
// timeoutClient); zero disables the bound.
func WithUpstreamTimeout(timeout time.Duration) OrgModelRouterOption {
	return func(r *OrgModelRouter) {
		r.upstreamTimeout = timeout
	}
}

// WithDrainTimeout bounds cleanup of abandoned provider streams, including
// streams abandoned by a retry client. Zero or less leaves them unbounded.
func WithDrainTimeout(timeout time.Duration) OrgModelRouterOption {
	return func(r *OrgModelRouter) {
		r.drainTimeout = timeout
	}
}

// WithKeyExhaustionHandler sets what is told of the API keys a request moved
// away from after an upstream exhaustion.
func WithKeyExhaustionHandler(handler KeyExhaustionHandler) OrgModelRouterOption {
	return func(r *OrgModelRouter) {
		r.keyExhausted = handler
	}
}

// WithKeyRefusalHandler sets what is told of the API keys held at fault for a
// refusal of the provider.
func WithKeyRefusalHandler(handler KeyRefusalHandler) OrgModelRouterOption {
	return func(r *OrgModelRouter) {
		r.keyRefused = handler
	}
}

func NewOrgModelRouter(providerStore port.ProviderStore, orgStore port.OrgStore, secretKey string, funcs ...OrgModelRouterOption) *OrgModelRouter {
	r := &OrgModelRouter{
		providerStore: providerStore,
		orgStore:      orgStore,
		secretKey:     secretKey,
		clients:       expirable.NewLRU[clientKey, *cachedClient](256, nil, time.Hour),
		drainTimeout:  llmretry.DefaultDrainTimeout,
	}
	for _, fn := range funcs {
		fn(r)
	}
	return r
}

func (r *OrgModelRouter) Name() string  { return "xolo.org-model-router" }
func (r *OrgModelRouter) Priority() int { return 10 }

// ResolveModel implements proxy.ModelResolverHook.
// The request model field must be in the format "<org-slug>/<model-name>".
func (r *OrgModelRouter) ResolveModel(ctx context.Context, req *genaiProxy.ProxyRequest) (llm.Client, string, error) {
	PopulateMetaFromContext(ctx, req.Metadata)

	tokenOrgID := OrgIDFromMeta(req.Metadata)
	if tokenOrgID == "" {
		return nil, "", organizationRequired()
	}

	// A personal virtual model the pipeline did not resolve is unknown: its
	// name is well formed all the same.
	if name, ok := model.ParseModelName(req.Model, nil); ok && name.Personal() {
		return nil, "", modelNotFound(req)
	}

	orgSlug, proxyName, err := parseQualifiedModelName(req.Model)
	if err != nil {
		return nil, "", genaiProxy.NewBadRequestError(fmt.Sprintf("invalid model name %q: expected format \"<org-slug>/<model-name>\"", req.Model))
	}

	org, err := r.orgStore.GetOrgBySlug(ctx, httpCtx.TenantID(ctx), orgSlug)
	if err != nil {
		if errors.Is(err, port.ErrNotFound) {
			return nil, "", modelNotFound(req)
		}
		return nil, "", errors.WithStack(err)
	}
	// A suspended or deleted organization serves nothing, platform admins
	// included.
	if !org.Active() {
		return nil, "", modelNotFound(req)
	}

	// The token must be scoped to the same organization as the requested model.
	if org.ID() != tokenOrgID {
		return nil, "", modelNotFound(req)
	}

	llmModel, err := r.providerStore.GetLLMModelByProxyName(ctx, org.ID(), proxyName)
	if err != nil {
		if errors.Is(err, port.ErrNotFound) {
			return nil, "", modelNotFound(req)
		}
		return nil, "", errors.WithStack(err)
	}
	// An unpublished model, or any LLM model of a tenant exposing only its
	// virtual models, is reached through the organization's virtual models
	// only. The answer is the one for an unknown model, which does not
	// confirm the name.
	settings, err := httpCtx.TenantSettings(ctx)
	if err != nil {
		return nil, "", errors.WithStack(err)
	}
	if !settings.LLMModelPublished(llmModel) {
		return nil, "", modelNotFound(req)
	}

	// Enforce RBAC: the user must be allowed to use this model, either through
	// the organization-wide model access or the team the request is
	// attributed to.
	perms, err := httpCtx.ResolvePermissions(ctx, org.ID())
	if err != nil {
		return nil, "", errors.WithStack(err)
	}
	if !perms.CanUseModel(string(TeamIDFromMeta(req.Metadata)), string(llmModel.ID()), rbac.ModelKindLLM) {
		return nil, "", modelNotFound(req)
	}

	p, err := r.providerStore.GetProviderByID(ctx, llmModel.ProviderID())
	if err != nil {
		return nil, "", errors.WithStack(err)
	}

	// A model answers the routes of its kind only. The refusal is the
	// client's mistake, so it says which route the model answers.
	if err := checkRequestKind(req, llmModel); err != nil {
		return nil, "", err
	}

	if req.Type == genaiProxy.RequestTypeEmbedding {
		// An embeddings model whose provider changed type may sit on an API
		// with no embeddings client (anthropic): say so to the client
		// instead of letting genai fail with a generic error.
		if apiType := model.ModelAPIType(llmModel, p); provider.NewEmbeddingsProviderOptions(provider.Name(apiType)) == nil {
			return nil, "", genaiProxy.NewBadRequestError(fmt.Sprintf("model '%s' cannot serve embeddings: API type '%s' has no embeddings client", req.Model, apiType))
		}
	}

	// Store model ID in metadata for UsageTracker
	req.Metadata[MetaModelID] = string(llmModel.ID())

	client, err := r.keyedClient(ctx, req, llmModel, p)
	if err != nil {
		return nil, "", errors.WithStack(err)
	}

	return client, llmModel.RealModel(), nil
}

// keyedClient returns the client of the API key the subscription enforcer
// chose for the request, failing over to the other keys it allowed. A request
// the enforcer chose no key for goes through the provider's own.
func (r *OrgModelRouter) keyedClient(ctx context.Context, req *genaiProxy.ProxyRequest, llmModel model.LLMModel, p model.Provider) (llm.Client, error) {
	chosen, _ := req.Metadata[MetaProviderKey].(model.ProviderKeyID)
	fallbacks, _ := req.Metadata[metaProviderKeyFallbacks].([]model.ProviderKeyID)
	closed, _ := req.Metadata[metaProviderKeyClosed].(string)
	req.Metadata[MetaProviderKeyUsed] = chosen

	clients := make([]keyedClient, 0, 1+len(fallbacks))
	for _, key := range append([]model.ProviderKeyID{chosen}, fallbacks...) {
		client, err := r.clientForProvider(ctx, llmModel, p, key)
		if err != nil {
			if len(clients) == 0 {
				return nil, errors.WithStack(err)
			}
			// A fallback that cannot be built is skipped: the chosen key can
			// still serve the request.
			slog.WarnContext(ctx, "could not build the client of a fallback provider key", slog.Any("error", err))
			continue
		}
		clients = append(clients, keyedClient{key: key, client: client})
	}
	// A decision model answers through its own client, which offers no
	// completion to fail over: it stays on the chosen key, and its refusal is
	// answered as is.
	if llmModel.Kind() == model.ModelKindDecision {
		return clients[0].client, nil
	}
	return newKeyFailoverClient(clients, req.Metadata, keyFailoverOptions{
		closed:       closed,
		exhausted:    r.keyExhausted,
		refused:      r.keyRefused,
		drainTimeout: r.drainTimeout,
	}), nil
}

// clientForModel returns the wrapped LLM client for the given model, building
// it on first use and caching it afterwards. The cache entry is invalidated
// whenever the model or its provider is updated (fingerprint mismatch) so that
// configuration changes are picked up without restarting the server.
func (r *OrgModelRouter) clientForModel(ctx context.Context, llmModel model.LLMModel) (llm.Client, error) {
	p, err := r.providerStore.GetProviderByID(ctx, llmModel.ProviderID())
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return r.clientForProvider(ctx, llmModel, p, model.PrimaryProviderKey)
}

// clientForProvider is clientForModel for a caller that already holds the
// model's provider, sparing a second lookup per request, through one API key
// of the provider.
func (r *OrgModelRouter) clientForProvider(ctx context.Context, llmModel model.LLMModel, p model.Provider, keyID model.ProviderKeyID) (llm.Client, error) {
	if !p.Active() {
		return nil, errors.Errorf("provider '%s' is not active", p.Name())
	}
	key, ok := model.ProviderKeyByID(p, keyID)
	if !ok {
		return nil, errors.Errorf("provider '%s' has no such API key", p.Name())
	}

	fingerprint := fmt.Sprintf("%d/%d", llmModel.UpdatedAt().UnixNano(), p.UpdatedAt().UnixNano())
	cacheKey := clientKey{model: llmModel.ID(), key: keyID}

	r.clientsMu.Lock()
	defer r.clientsMu.Unlock()

	if cached, ok := r.clients.Get(cacheKey); ok && cached.fingerprint == fingerprint {
		return cached.client, nil
	}

	// Decrypt the API key
	decryptedKey, err := crypto.Decrypt(r.secretKey, key.APIKey)
	if err != nil {
		slog.ErrorContext(ctx, "could not decrypt provider API key", slog.Any("error", err))
		return nil, errors.New("provider configuration error")
	}

	// The model may be served through another API, or at another URL, than
	// its provider's (see LLMModel.APIType).
	apiType := model.ModelAPIType(llmModel, p)
	baseURL := model.ModelBaseURL(llmModel, p)
	providerName := provider.Name(apiType)

	if llmModel.Kind() == model.ModelKindDecision {
		client, err := r.decisionClient(ctx, llmModel, p, providerName, baseURL, decryptedKey)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		r.clients.Add(cacheKey, &cachedClient{client: client, fingerprint: fingerprint})
		return client, nil
	}

	// A model answers the routes of its kind only, so its client holds the
	// one capability it is called for.
	providerOpts := []provider.OptionFunc{
		withDynamicChatCompletion(providerName, baseURL, decryptedKey, llmModel.RealModel(), defaultMaxTokensFor(llmModel), p.RequestHeaders()),
	}
	if llmModel.Kind() == model.ModelKindEmbeddings {
		if provider.NewEmbeddingsProviderOptions(providerName) == nil {
			return nil, genaiProxy.NewBadRequestError(fmt.Sprintf("model '%s' cannot serve embeddings: API type '%s' has no embeddings client", llmModel.ProxyName(), apiType))
		}
		providerOpts = []provider.OptionFunc{
			withDynamicEmbeddings(providerName, baseURL, decryptedKey, llmModel.RealModel(), p.RequestHeaders()),
		}
	}

	client, err := provider.Create(ctx, providerOpts...)
	if err != nil {
		return nil, errors.Wrapf(err, "could not create LLM client for provider '%s'", p.Name())
	}

	// Inject the model's configured extra body fields (e.g. provider-specific
	// flags) into every request. Wrapped closest to the provider so the fields
	// are always present regardless of the resilience wrappers layered on top.
	client = newExtraFieldsClient(client, llmModel.ExtraBody())

	// A model without the Reasoning capability does not receive the client's
	// reasoning instructions, which its provider may reject. Wrapped over the
	// extra fields so that the operator's ExtraBody is kept.
	client = newReasoningFilterClient(client, llmModel.ProxyName(), llmModel.Capabilities().Reasoning)

	// Token limit (innermost — applied first, closest to the provider).
	// Always pass WithChatCompletionLimit explicitly to avoid the 500k TPM
	// silent default from tokenlimit.NewClient called bare.
	if cfg := llmModel.TokenLimitConfig(); cfg != nil && cfg.Enabled {
		client = tokenlimit.NewClient(client,
			tokenlimit.WithChatCompletionLimit(cfg.MaxTokens, cfg.Interval),
			tokenlimit.WithDrainTimeout(r.drainTimeout),
		)
	}

	// Rate limit wraps token limit: token-bucket (minInterval between requests,
	// burst = MaxBurst). The provider limit applies to both chat and embeddings;
	// without WithEmbeddingsLimit the embeddings limiter would silently default
	// to 1 req/s with burst 1.
	if cfg := p.RateLimitConfig(); cfg != nil && cfg.Enabled {
		client = llmratelimit.NewClient(client,
			llmratelimit.WithChatLimit(cfg.Interval, cfg.MaxBurst),
			llmratelimit.WithEmbeddingsLimit(cfg.Interval, cfg.MaxBurst),
		)
	}

	// Retry wraps everything (outermost): each retry attempt goes through
	// rate-limit and token-limit, preventing burst hammering during retries.
	if cfg := p.RetryConfig(); cfg != nil && cfg.Enabled {
		client = llmretry.NewClient(client, cfg.Delay, cfg.MaxAttempts, llmretry.WithDrainTimeout(r.drainTimeout))
	}

	// Timeout wraps the whole chain so the bound covers retries too and a
	// timeout is never retried.
	client = newTimeoutClient(client, r.upstreamTimeout)

	r.clients.Add(cacheKey, &cachedClient{client: client, fingerprint: fingerprint})

	return client, nil
}

// ListModels implements proxy.ModelListerHook.
// Returns models in the qualified "<org-slug>/<model-name>" format.
func (r *OrgModelRouter) ListModels(ctx context.Context) ([]genaiProxy.ModelInfo, error) {
	orgID := OrgIDFromContext(ctx)
	if orgID == "" {
		return nil, nil
	}

	org, err := r.orgStore.GetOrgByID(ctx, model.OrgID(orgID))
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if !org.Active() {
		return nil, nil
	}

	models, err := r.providerStore.ListEnabledLLMModels(ctx, model.OrgID(orgID))
	if err != nil {
		return nil, errors.WithStack(err)
	}

	perms, err := httpCtx.ResolvePermissions(ctx, model.OrgID(orgID))
	if err != nil {
		return nil, errors.WithStack(err)
	}

	settings, err := httpCtx.TenantSettings(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	bound := BoundTeamIDFromContext(ctx)
	infos := make([]genaiProxy.ModelInfo, 0, len(models))
	for _, m := range models {
		if !settings.LLMModelPublished(m) {
			continue
		}
		for _, name := range service.ListedModelNameStrings(service.ListedModelNames(perms, bound, org.Slug(), m.ProxyName(), string(m.ID()), rbac.ModelKindLLM)) {
			infos = append(infos, genaiProxy.ModelInfo{ID: name, OwnedBy: "xolo"})
		}
	}
	return infos, nil
}

// ResolveRealModel implements pipeline.ModelResolver.
// proxyName may be local ("mistral-small") or qualified ("cadoles/mistral-small"),
// without team segment: the pipeline strips it. When qualified, the org slug in
// the name takes precedence over the orgID parameter, allowing personal virtual
// models to reference models from any org by full name. A first segment that
// names no organization is first read as part of a local name holding a slash
// ("meta/llama-3"), then dropped. Access to the model is the pipeline's to
// check.
func (r *OrgModelRouter) ResolveRealModel(ctx context.Context, orgID model.OrgID, proxyName string) (llm.Client, string, model.LLMModelID, error) {
	_, llmModel, localName, err := r.resolveModelName(ctx, orgID, proxyName)
	if err != nil {
		return nil, "", "", err
	}
	// Pipelines and plugins hold conversations: a model of another kind has
	// no chat client to give them.
	if llmModel.Kind() != model.ModelKindCompletion {
		return nil, "", "", errors.WithStack(&conversationKindError{name: localName, kind: llmModel.Kind()})
	}

	client, err := r.clientForModel(ctx, llmModel)
	if err != nil {
		return nil, "", "", errors.WithStack(err)
	}

	return client, llmModel.RealModel(), llmModel.ID(), nil
}

// ResolveNamedModel returns the LLM model a proxy name designates in orgID,
// read as ResolveRealModel reads it: a qualified name whose first segment is
// an organization of the tenant resolves in that organization, any other name
// is a local name of orgID (it may itself hold a slash). It builds no client
// and checks no access: it serves the model_fallback admission, which reads
// the billing mode and cost of a candidate before the node resolves it. A
// name of another organization the user does not belong to resolves to no
// model, as in ResolveRealModel.
func (r *OrgModelRouter) ResolveNamedModel(ctx context.Context, orgID model.OrgID, proxyName string) (model.LLMModel, error) {
	_, llmModel, _, err := r.resolveModelName(ctx, orgID, proxyName)
	if err != nil {
		return nil, err
	}
	return llmModel, nil
}

// resolveModelName resolves a model name to the model it designates, the
// organization it was found in, and the local name the lookup used. A
// qualified name whose first segment names an organization of the tenant is
// resolved in that organization, after checking the requesting user is a
// member of it; otherwise it is read as a local name of orgID, holding a
// slash when the segment named no organization.
func (r *OrgModelRouter) resolveModelName(ctx context.Context, orgID model.OrgID, proxyName string) (model.OrgID, model.LLMModel, string, error) {
	name, ok := model.ParseModelName(proxyName, nil)
	if !ok || name.Personal() {
		return "", nil, "", unavailableError(proxyName, "not available in organization")
	}
	if name.Qualified() {
		org, err := r.orgStore.GetOrgBySlug(ctx, httpCtx.TenantID(ctx), name.Org)
		switch {
		case errors.Is(err, port.ErrNotFound):
			// Not an organization: a local name holding a slash, read below.
		case err != nil:
			// Never fall back to a model of orgID: the access check read the
			// name as one of the organization it names.
			return "", nil, "", errors.WithStack(err)
		default:
			// The referenced org differs from the token's org: verify the
			// requesting user belongs to it before looking the model up, so the
			// answer does not say whether the other org holds that model name.
			if org.ID() != orgID {
				if err := r.assertOrgMembership(ctx, org.ID()); err != nil {
					if isModelAccessRefusal(err) {
						return "", nil, "", unavailableError(proxyName, "not available in your organizations")
					}
					return "", nil, "", err
				}
			}
			orgID = org.ID()
			proxyName = name.Local
		}
	}

	llmModel, err := r.providerStore.GetLLMModelByProxyName(ctx, orgID, proxyName)
	if errors.Is(err, port.ErrNotFound) && name.Qualified() && proxyName != name.Local {
		// The first segment named no organization reachable from this
		// context (a plugin calling the host carries no tenant): read it as
		// the organization of orgID, as the name of a model of orgID.
		proxyName = name.Local
		llmModel, err = r.providerStore.GetLLMModelByProxyName(ctx, orgID, proxyName)
	}
	if err != nil {
		if errors.Is(err, port.ErrNotFound) {
			return "", nil, "", unavailableError(proxyName, "not available in organization")
		}
		return "", nil, "", errors.WithStack(err)
	}
	return orgID, llmModel, proxyName, nil
}

// modelUnavailableError is the refusal of a name designating no model reachable
// from the request. It unwraps to model.ErrModelNotAvailable so a pipeline
// fallback chain tells it from a store failure and moves to its next
// candidate; the message keeps the wording the clients already saw.
type modelUnavailableError struct {
	message string
}

func (e *modelUnavailableError) Error() string { return e.message }

func (e *modelUnavailableError) Unwrap() error { return model.ErrModelNotAvailable }

func unavailableError(proxyName, reason string) error {
	return errors.WithStack(&modelUnavailableError{
		message: fmt.Sprintf("model '%s' %s", proxyName, reason),
	})
}

// refusalError is the denial of the organization membership check, as opposed
// to the technical error of the store that could not answer it.
type refusalError struct {
	message string
}

func (e *refusalError) Error() string { return e.message }

// isModelAccessRefusal reports whether err denies the requesting user access to
// the model, as opposed to a failure to answer the question: only the former
// may be told to the client as "not available".
func isModelAccessRefusal(err error) bool {
	if errors.Is(err, model.ErrModelNotAvailable) {
		return true
	}
	var refusal *refusalError
	return errors.As(err, &refusal)
}

// assertOrgMembership returns nil if the requesting user (from HTTP context) is
// a member of the given org, or an error otherwise.
func (r *OrgModelRouter) assertOrgMembership(ctx context.Context, orgID model.OrgID) error {
	u := httpCtx.User(ctx)
	if u == nil {
		// Not a denial of membership: the request carries no identity to
		// judge, a context-propagation failure told as the technical error
		// it is.
		return errors.WithStack(errors.New("no authenticated user in context"))
	}
	memberships, err := r.orgStore.GetUserMemberships(ctx, u.ID())
	if err != nil {
		return errors.Wrap(err, "could not fetch memberships")
	}
	for _, m := range memberships {
		if m.OrgID() == orgID {
			return nil
		}
	}
	return errors.WithStack(&refusalError{message: "not a member of this organization"})
}

// parseQualifiedModelName splits "org-slug/model-name" into its two parts. The
// name reaching the hooks has lost its team segment (see TeamScopeHook).
func parseQualifiedModelName(name string) (orgSlug, proxyName string, err error) {
	n, ok := model.ParseModelName(name, nil)
	if !ok || !n.Qualified() || n.Personal() {
		return "", "", errors.New("expected format \"<org-slug>/<model-name>\"")
	}
	return n.Org, n.Local, nil
}

var _ genaiProxy.ModelResolverHook = &OrgModelRouter{}
var _ genaiProxy.ModelListerHook = &OrgModelRouter{}

// withDynamicEmbeddings crée une OptionFunc d'embeddings pour un provider identifié à runtime.
func withDynamicEmbeddings(name provider.Name, baseURL, apiKey, model string, headers *model.ProviderRequestHeaders) provider.OptionFunc {
	return func(o *provider.Options) error {
		opts := provider.NewEmbeddingsProviderOptions(name)
		if opts == nil {
			return errors.Errorf("unknown embeddings provider %q", name)
		}
		xologenai.SetCommonOptions(opts, baseURL, apiKey, model, headers)
		o.Embeddings = &provider.ResolvedClientOptions{
			Provider: name,
			Specific: opts,
		}
		return nil
	}
}

// maxTokensProviders lists the provider types whose options carry a
// MaxTokens field meaning "default when the client sets none". The field is
// matched by name through reflection, so the allowlist keeps a future
// provider with a MaxTokens field of another meaning (a hard ceiling, say)
// from silently inheriting the output window.
var maxTokensProviders = map[provider.Name]bool{
	"anthropic": true,
}

// maxDefaultMaxTokens caps the max_tokens sent on behalf of a client that
// set none. The model's output window is the natural default, but on the
// Messages API max_tokens counts against the context window, so a 64k
// window would reject long prompts that used to pass. On models without
// adaptive thinking it also sizes the reasoning budget (a share of
// max_tokens), which a 64k window would turn into a 32k-token thinking
// budget; adaptive-thinking models get an effort level instead. 16k keeps
// long answers possible without either effect getting out of hand; a client
// wanting more sets max_tokens.
const maxDefaultMaxTokens int64 = 16_384

// defaultMaxTokensFor returns the max_tokens to use when the client sets
// none: the model's output window, capped.
func defaultMaxTokensFor(m model.LLMModel) int64 {
	window := m.OutputWindow()
	if window <= 0 {
		return 0
	}
	return min(window, maxDefaultMaxTokens)
}

// withDynamicChatCompletion crée une OptionFunc pour un provider identifié à runtime.
// Tous les providers enregistrés embarquent provider.CommonOptions, on utilise
// la réflexion pour définir BaseURL, APIKey et Model sans type connu à la compilation.
//
// maxTokens renseigne le champ MaxTokens des providers listés dans
// maxTokensProviders (anthropic, dont l'API exige max_tokens) : c'est la
// fenêtre de sortie du modèle, à défaut de quoi le provider applique son
// propre défaut. Le champ est lu comme un défaut, jamais comme un plafond.
func withDynamicChatCompletion(name provider.Name, baseURL, apiKey, model string, maxTokens int64, headers *model.ProviderRequestHeaders) provider.OptionFunc {
	return func(o *provider.Options) error {
		opts := provider.NewChatCompletionProviderOptions(name)
		if opts == nil {
			return errors.Errorf("unknown provider %q", name)
		}
		xologenai.SetCommonOptions(opts, baseURL, apiKey, model, headers)
		v := reflect.ValueOf(opts).Elem()
		if maxTokensProviders[name] && maxTokens > 0 {
			if field := v.FieldByName("MaxTokens"); field.IsValid() && field.CanSet() && field.Kind() == reflect.Int64 {
				field.SetInt(maxTokens)
			}
		}
		o.ChatCompletion = &provider.ResolvedClientOptions{
			Provider: name,
			Specific: opts,
		}
		return nil
	}
}
