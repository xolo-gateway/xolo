package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/catalog"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/plugin"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

type openRouterModel struct {
	ID                string            `json:"id"`
	Object            string            `json:"object"`
	Created           int               `json:"created"`
	OwnedBy           string            `json:"owned_by"`
	Name              string            `json:"name"`
	Description       string            `json:"description"`
	ContextLength     *int              `json:"context_length,omitempty"`
	Architecture      modelArchitecture `json:"architecture"`
	DefaultParameters *struct{}         `json:"default_parameters"`
	Pricing           modelPricing      `json:"pricing"`
	PerRequestLimits  *perRequestLimits `json:"per_request_limits,omitempty"`
	TopProvider       *topProvider      `json:"top_provider,omitempty"`
	SupportedParams   []string          `json:"supported_parameters"`
	Xolo              modelDeclarations `json:"xolo"`
}

// modelDeclarations is what the OpenRouter card cannot tell: whether its
// capabilities are declared, since an undeclared card reads as text only, and
// the currency of its pricing, empty when the price is unknown.
type modelDeclarations struct {
	CapabilitiesDeclared bool   `json:"capabilities_declared"`
	Currency             string `json:"currency,omitempty"`
	// Kind tells the routes the model answers: "completion", "embeddings" for
	// /embeddings, or "decision" for /decisions only.
	Kind model.ModelKind `json:"kind"`
	// Source tells where the name of the card comes from, built from the
	// access that produced the name, so that a client never parses the id: a
	// local name may contain slashes.
	Source *modelSource `json:"source,omitempty"`
}

// The scopes of a model source, one per form of listed name.
const (
	// sourceScopeOrg is the organization-wide name "<org>/<model>".
	sourceScopeOrg = "org"
	// sourceScopeTeam is the name "<org>/<team>/<model>", reached through a
	// team.
	sourceScopeTeam = "team"
	// sourceScopePersonal is a personal virtual model, "~/<model>".
	sourceScopePersonal = "personal"
)

// modelSource is where a listed name comes from. Org and Model group the
// cards of one model across its names.
type modelSource struct {
	Scope string `json:"scope"`
	// Org is set for the org and team scopes. On a personal card, it is the
	// organization of Team, given with it.
	Org *sourceRef `json:"org,omitempty"`
	// Team is the team of a team-scoped name. On a personal card, it is the
	// team the model's requests are charged to in the organization of the
	// request, as the proxy picks it (see personalCharge.team). It is left
	// out, with Org, when no team is charged: the organization alone is, or
	// the proxy refuses the model.
	Team *sourceRef `json:"team,omitempty"`
	// Model is the local name of the model.
	Model string `json:"model"`
}

// sourceRef designates an organization or a team. Name is the display name,
// empty when it could not be read.
type sourceRef struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
}

type modelArchitecture struct {
	InputModalities  []string `json:"input_modalities"`
	OutputModalities []string `json:"output_modalities"`
	Modality         string   `json:"modality"`
	InstructType     *string  `json:"instruct_type,omitempty"`
	Tokenizer        *string  `json:"tokenizer,omitempty"`
}

type modelPricing struct {
	Prompt     float64 `json:"prompt"`
	Completion float64 `json:"completion"`
	// InputCacheRead is the price of the prompt tokens the provider serves
	// from its cache, under OpenRouter's name: the prompt price when the
	// model sets none.
	InputCacheRead  float64 `json:"input_cache_read"`
	InputCacheWrite float64 `json:"input_cache_write"`
}

type perRequestLimits struct {
	PromptTokens     int `json:"prompt_tokens,omitempty"`
	CompletionTokens int `json:"completion_tokens,omitempty"`
}

// topProvider holds the windows of the model, as OpenRouter publishes them
// for the provider it routes to first: what a client sizes max_tokens with.
// An unknown window is left out.
type topProvider struct {
	ContextLength       int `json:"context_length,omitempty"`
	MaxCompletionTokens int `json:"max_completion_tokens,omitempty"`
}

type pluginManagerIface interface {
	List() []*proto.PluginDescriptor
	HTTPPort(pluginName string) uint32
}

type Handler struct {
	providerStore       port.ProviderStore
	orgStore            port.OrgStore
	virtualModelStore   port.VirtualModelStore
	personalVMStore     port.PersonalVirtualModelStore
	middlewareStore     port.MiddlewareStore
	secretStore         port.SecretStore
	exchangeRateService *service.ExchangeRateService
	pluginManager       pluginManagerIface
	modelCards          *service.ModelCardService
	// catalog pre-fills the model form, see WithCatalog.
	catalog *catalog.Source
	// teamStore keeps team slugs and model names apart, see WithTeams.
	teamStore port.TeamStore
	// docsURL is the documentation site, see WithDocumentation.
	docsURL string
	// userQuotas, quotaSpend and now serve the caller's quota, see WithUserQuota.
	userQuotas userQuotaResolver
	quotaSpend quotaSpendReader
	now        func() time.Time
	// subscriptionUsage reports the caller's subscription shares, see
	// WithSubscriptionUsage.
	subscriptionUsage *cachedSubscriptionUsage
	mux               *http.ServeMux
	// routes are the patterns registered on mux, see Routes.
	routes []string
}

// Permission checks resolve through the request context (see authz.go), so the
// handler does not need a RoleStore of its own.
func NewHandler(providerStore port.ProviderStore, orgStore port.OrgStore, virtualModelStore port.VirtualModelStore, personalVMStore port.PersonalVirtualModelStore, middlewareStore port.MiddlewareStore, secretStore port.SecretStore, exchangeRateService *service.ExchangeRateService, pluginManager pluginManagerIface) *Handler {
	h := &Handler{
		providerStore:       providerStore,
		orgStore:            orgStore,
		virtualModelStore:   virtualModelStore,
		personalVMStore:     personalVMStore,
		middlewareStore:     middlewareStore,
		secretStore:         secretStore,
		exchangeRateService: exchangeRateService,
		pluginManager:       pluginManager,
		mux:                 http.NewServeMux(),
	}
	h.modelCards = service.NewModelCardService(orgStore, providerStore, virtualModelStore, personalVMStore, plugin.ModelResolvers(pluginManager))
	h.handle("GET /api/v1/models", h.handleModels)
	h.handle("GET /api/catalog/lookup", h.handleCatalogLookup)
	h.handle("GET /api/exchange-rate", h.handleExchangeRate)
	// Plugin UI config sync (seed before iframe open, read back after close)
	h.handle("PUT /api/orgs/{orgSlug}/plugin-ui-config", h.handleSeedPluginUIConfig)
	h.handle("GET /api/orgs/{orgSlug}/plugin-ui-config", h.handleReadPluginUIConfig)
	// Personal context plugin UI config (no org required)
	h.handle("PUT /api/personal-plugin-ui-config", h.handleSeedPersonalPluginUIConfig)
	h.handle("GET /api/personal-plugin-ui-config", h.handleReadPersonalPluginUIConfig)
	// Org virtual model pipeline CRUD
	h.handle("GET /api/orgs/{orgSlug}/virtual-models", h.handleListVirtualModels)
	h.handle("POST /api/orgs/{orgSlug}/virtual-models", h.handleCreateVirtualModel)
	h.handle("POST /api/orgs/{orgSlug}/virtual-models/import", h.handleImportVirtualModel)
	h.handle("GET /api/orgs/{orgSlug}/virtual-models/{vmID}", h.handleGetVirtualModel)
	h.handle("GET /api/orgs/{orgSlug}/virtual-models/{vmID}/export", h.handleExportVirtualModel)
	h.handle("PUT /api/orgs/{orgSlug}/virtual-models/{vmID}", h.handleUpdateVirtualModel)
	h.handle("DELETE /api/orgs/{orgSlug}/virtual-models/{vmID}", h.handleDeleteVirtualModel)
	h.handle("GET /api/orgs/{orgSlug}/pipeline-node-types", h.handlePipelineNodeTypes)
	h.handle("GET /api/orgs/{orgSlug}/pipeline-models", h.handlePipelineModels)
	// Org middleware pipeline CRUD (shares the generic graph handlers)
	h.handle("GET /api/orgs/{orgSlug}/middlewares", h.handleListMiddlewares)
	h.handle("POST /api/orgs/{orgSlug}/middlewares", h.handleCreateMiddleware)
	h.handle("GET /api/orgs/{orgSlug}/middlewares/{mwID}", h.handleGetMiddleware)
	h.handle("PUT /api/orgs/{orgSlug}/middlewares/{mwID}", h.handleUpdateMiddleware)
	h.handle("PUT /api/orgs/{orgSlug}/middlewares/{mwID}/settings", h.handleUpdateMiddlewareSettings)
	h.handle("DELETE /api/orgs/{orgSlug}/middlewares/{mwID}", h.handleDeleteMiddleware)
	// Personal virtual model pipeline CRUD
	h.handle("GET /api/personal-models", h.handleListPersonalVMs)
	h.handle("POST /api/personal-models", h.handleCreatePersonalVM)
	h.handle("POST /api/personal-models/import", h.handleImportPersonalVM)
	h.handle("GET /api/personal-models/{vmID}", h.handleGetPersonalVM)
	h.handle("GET /api/personal-models/{vmID}/export", h.handleExportPersonalVM)
	h.handle("PUT /api/personal-models/{vmID}", h.handleUpdatePersonalVM)
	h.handle("DELETE /api/personal-models/{vmID}", h.handleDeletePersonalVM)
	h.handle("GET /api/personal-models/pipeline-node-types", h.handlePersonalPipelineNodeTypes)
	h.handle("GET /api/personal-models/pipeline-models", h.handlePersonalPipelineModels)
	return h
}

type exchangeRateResponse struct {
	From string  `json:"from"`
	To   string  `json:"to"`
	Rate float64 `json:"rate"`
}

func (h *Handler) handleExchangeRate(w http.ResponseWriter, r *http.Request) {
	from := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("from")))
	to := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("to")))
	if from == "" || to == "" {
		writeError(w, http.StatusBadRequest, "missing from or to parameter")
		return
	}
	if from == to {
		writeJSON(w, http.StatusOK, exchangeRateResponse{From: from, To: to, Rate: 1})
		return
	}
	// Convert 1_000_000 microcents to get the rate as a float64.
	converted, err := h.exchangeRateService.Convert(r.Context(), 1_000_000, from, to)
	if err != nil {
		slog.WarnContext(r.Context(), "exchange rate unavailable", slog.String("from", from), slog.String("to", to), slog.Any("error", err))
		writeError(w, http.StatusServiceUnavailable, "exchange rate unavailable")
		return
	}
	writeJSON(w, http.StatusOK, exchangeRateResponse{From: from, To: to, Rate: float64(converted) / 1_000_000})
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

// handle registers the handler of a route of the API, as Routes lists it.
func (h *Handler) handle(pattern string, handler http.HandlerFunc) {
	h.routes = append(h.routes, pattern)
	h.mux.HandleFunc(pattern, handler)
}

// Routes lists the patterns of the routes the handler serves, in the order
// they were registered: the server exposes each of them, and the OpenAPI
// description of the API documents each of them.
func (h *Handler) Routes() []string {
	return slices.Clone(h.routes)
}

type modelsResponse struct {
	Object string            `json:"object"`
	Data   []openRouterModel `json:"data"`
}

func (h *Handler) handleModels(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	filterParams := r.URL.Query().Get("supported_parameters")
	filterModalities := r.URL.Query().Get("output_modalities")

	// The token's organization, else every organization of the member (see
	// callerScope). A token bound to a team only sees the names qualified
	// with that team.
	scope, err := h.resolveCallerScope(ctx)
	if err != nil {
		writeScopeError(ctx, w, err)
		return
	}
	bound := scope.team
	// The proxy refuses the models of a suspended organization: they are not
	// listed (issue #337).
	orgs, err := h.activeOrgs(ctx, scope.orgIDs())
	if err != nil {
		slog.ErrorContext(ctx, "could not get the caller's organizations", slogx.Error(err))
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	orgIDs := make([]model.OrgID, 0, len(orgs))
	for _, org := range orgs {
		orgIDs = append(orgIDs, org.ID())
	}

	// Local model names in a personal virtual model resolve against the
	// organization of the token, which is only known when there is one.
	var defaultOrg model.OrgID
	if len(orgIDs) == 1 {
		defaultOrg = orgIDs[0]
	}
	var userID model.UserID
	if u := httpCtx.User(ctx); u != nil {
		userID = u.ID()
	}
	cards := h.modelCards.NewResolver(ctx, orgIDs, defaultOrg, userID)
	labels := newTeamLabels(h.teamStore)
	// charge is where personal cards are charged: the organization a request
	// of the caller is attributed to, set once its permissions are resolved
	// below; nil when it is none of the listing.
	chargeOrg := scope.requestOrg()
	var charge *personalCharge

	data := make([]openRouterModel, 0)
	canUsePersonalVM := false
	for _, org := range orgs {
		orgID := org.ID()
		perms, err := httpCtx.ResolvePermissions(ctx, orgID)
		if err != nil {
			modelsListingError(ctx, w, "could not resolve permissions", err, orgID)
			return
		}
		if service.CanUsePersonalVirtualModels(perms) {
			canUsePersonalVM = true
		}
		if orgID == chargeOrg {
			charge = &personalCharge{org: org, perms: perms, bound: bound}
		}
		models, err := h.providerStore.ListEnabledLLMModels(ctx, orgID)
		if err != nil {
			modelsListingError(ctx, w, "could not list enabled models", err, orgID)
			return
		}
		var currencies map[model.ProviderID]string
		if len(models) > 0 {
			currencies = cards.ProviderCurrencies(orgID)
		}
		settings, err := httpCtx.TenantSettings(ctx)
		if err != nil {
			modelsListingError(ctx, w, "could not read the tenant settings", err, orgID)
			return
		}
		for _, m := range models {
			if !settings.LLMModelPublished(m) {
				continue
			}
			for _, name := range service.ListedModelNames(perms, bound, org.Slug(), m.ProxyName(), string(m.ID()), rbac.ModelKindLLM) {
				model := h.llmModelToOpenRouterModel(org.Slug(), m, currencies[m.ProviderID()])
				named(ctx, &model, org, name, labels)
				if filterModel(model, filterParams, filterModalities) {
					data = append(data, model)
				}
			}
		}
		virtualModels, err := h.virtualModelStore.ListVirtualModels(ctx, orgID)
		if err != nil {
			modelsListingError(ctx, w, "could not list virtual models", err, orgID)
			return
		}
		for _, vm := range virtualModels {
			if !vm.Published() {
				continue
			}
			names := service.ListedModelNames(perms, bound, org.Slug(), vm.Name(), string(vm.ID()), rbac.ModelKindVirtual)
			if len(names) == 0 {
				continue
			}
			card := cards.OrgModelCard(vm)
			for _, name := range names {
				model := h.virtualModelToOpenRouterModel(org.Slug(), vm, card)
				named(ctx, &model, org, name, labels)
				if filterModel(model, filterParams, filterModalities) {
					data = append(data, model)
				}
			}
		}
	}

	// Personal virtual models — gated by the personal-vm permission.
	if h.personalVMStore != nil && canUsePersonalVM {
		user := httpCtx.User(ctx)
		if user != nil {
			pvms, err := h.personalVMStore.ListPersonalVirtualModels(ctx, user.ID())
			if err != nil {
				modelsListingError(ctx, w, "could not list personal virtual models", err, "")
				return
			}
			for _, pvm := range pvms {
				m := h.personalVMToOpenRouterModel(pvm, cards.PersonalModelCard(pvm))
				m.Xolo.Source = personalSource(ctx, pvm, charge, labels)
				if filterModel(m, filterParams, filterModalities) {
					data = append(data, m)
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, modelsResponse{
		Object: "list",
		Data:   data,
	})
}

// modelsListingError answers 500 to a store error of the models listing. Read
// as an empty part, it would answer a token, which has a single organization,
// an empty or partial list the proxy contradicts (issue #337), as the
// personal pipeline picker does not.
func modelsListingError(ctx context.Context, w http.ResponseWriter, msg string, err error, orgID model.OrgID) {
	attrs := []any{slogx.Error(err)}
	if orgID != "" {
		attrs = append(attrs, slog.String("orgID", string(orgID)))
	}
	slog.ErrorContext(ctx, msg, attrs...)
	writeError(w, http.StatusInternalServerError, "internal server error")
}

// baseSupportedParams lists the OpenAI chat parameters every model accepts:
// the ones the proxy maps explicitly plus those it forwards verbatim.
func baseSupportedParams() []string {
	return []string{
		"max_tokens", "max_completion_tokens", "temperature", "top_p", "stop",
		"seed", "frequency_penalty", "presence_penalty", "logit_bias", "user",
		"response_format", "structured_outputs",
	}
}

func (h *Handler) personalVMToOpenRouterModel(pvm model.PersonalVirtualModel, traits service.ModelCard) openRouterModel {
	card := modelCard(traits)
	card.ID = "~/" + pvm.Name()
	card.Created = int(pvm.CreatedAt().Unix())
	card.Name = pvm.Name()
	card.Description = pvm.Description()
	return card
}

func (h *Handler) llmModelToOpenRouterModel(orgSlug string, m model.LLMModel, currency string) openRouterModel {
	card := modelCard(service.ModelCardOf(m, currency))
	card.ID = orgSlug + "/" + m.ProxyName()
	card.Created = int(m.CreatedAt().Unix())
	card.Name = m.ProxyName()
	card.Description = m.Description()
	return card
}

func (h *Handler) virtualModelToOpenRouterModel(orgSlug string, vm model.VirtualModel, traits service.ModelCard) openRouterModel {
	card := modelCard(traits)
	card.ID = orgSlug + "/" + vm.Name()
	card.Created = int(vm.CreatedAt().Unix())
	card.Name = vm.Name()
	card.Description = vm.Description()
	return card
}

// modelCard renders traits as an OpenRouter-style card, shared by real and
// virtual models so both describe capabilities the same way. A virtual model
// whose traits are unknown renders as text only, free, without a window, and
// says so in its declarations.
func modelCard(t service.ModelCard) openRouterModel {
	caps := t.Capabilities
	inputModalities := []string{"text"}
	outputModalities := []string{"text"}

	if caps.Vision {
		inputModalities = append(inputModalities, "image")
	}
	if caps.Audio {
		outputModalities = append(outputModalities, "audio")
	}

	supportedParams := baseSupportedParams()
	if caps.Tools {
		supportedParams = append(supportedParams, "tools", "tool_choice", "parallel_tool_calls")
	}
	if caps.Reasoning {
		supportedParams = append(supportedParams, "reasoning", "include_reasoning")
	}

	// A model of another kind than completion outputs what its kind
	// produces, vectors or probabilities, and takes none of the parameters
	// of a completion.
	kind := model.KindOrDefault(t.Kind)
	if kind != model.ModelKindCompletion {
		outputModalities = []string{string(kind)}
		supportedParams = []string{}
	}

	var contextLength *int
	if t.ContextLength > 0 {
		cl := int(t.ContextLength)
		contextLength = &cl
	}

	// The token limit wraps the completion client only: on a model of
	// another kind it limits nothing, so the card announces none.
	var perLimits *perRequestLimits
	if kind == model.ModelKindCompletion && (t.PromptLimit > 0 || t.CompletionLimit > 0) {
		perLimits = &perRequestLimits{
			PromptTokens:     int(t.PromptLimit),
			CompletionTokens: int(t.CompletionLimit),
		}
	}

	// The windows tell a completion client how many tokens it may ask for,
	// whatever limit the operator set: per_request_limits keeps that one.
	var top *topProvider
	if kind == model.ModelKindCompletion && (t.ContextLength > 0 || t.OutputWindow > 0) {
		top = &topProvider{
			ContextLength:       int(max(t.ContextLength, 0)),
			MaxCompletionTokens: int(max(t.OutputWindow, 0)),
		}
	}

	return openRouterModel{
		Object:        "model",
		OwnedBy:       "xolo",
		ContextLength: contextLength,
		Architecture: modelArchitecture{
			InputModalities:  inputModalities,
			OutputModalities: outputModalities,
			Modality:         "text",
		},
		DefaultParameters: nil,
		Pricing: modelPricing{
			Prompt:          float64(t.PromptCost) / 1_000_000,
			Completion:      float64(t.CompletionCost) / 1_000_000,
			InputCacheRead:  float64(t.CachedPromptCost) / 1_000_000,
			InputCacheWrite: float64(t.CacheWritePromptCost) / 1_000_000,
		},
		PerRequestLimits: perLimits,
		TopProvider:      top,
		SupportedParams:  supportedParams,
		Xolo:             modelDeclarations{CapabilitiesDeclared: t.Declared, Currency: t.Currency, Kind: kind},
	}
}

func filterModel(m openRouterModel, filterParams, filterModalities string) bool {
	if filterParams != "" {
		wantParams := strings.Split(filterParams, ",")
		has := false
		for _, wp := range wantParams {
			if slices.Contains(m.SupportedParams, wp) {
				has = true
				break
			}
		}
		if !has {
			return false
		}
	}
	if filterModalities != "" && filterModalities != "all" {
		wantModalities := strings.Split(filterModalities, ",")
		has := false
		for _, wm := range wantModalities {
			if slices.Contains(m.Architecture.OutputModalities, wm) {
				has = true
				break
			}
		}
		if !has {
			return false
		}
	}
	return true
}

type apiError struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Error("could not write JSON response", slog.Any("error", err))
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	var resp apiError
	resp.Error.Message = msg
	resp.Error.Type = "invalid_request_error"
	writeJSON(w, status, resp)
}
