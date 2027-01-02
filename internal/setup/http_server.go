package setup

import (
	"context"
	"log/slog"
	gohttp "net/http"
	"time"

	"github.com/bornholm/genai/proxy"
	"github.com/pkg/errors"
	proxyAdapter "github.com/xolo-gateway/xolo/internal/adapter/proxy"
	"github.com/xolo-gateway/xolo/internal/catalog"
	"github.com/xolo-gateway/xolo/internal/config"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/core/service"
	"github.com/xolo-gateway/xolo/internal/http"
	"github.com/xolo-gateway/xolo/internal/http/handler/api"
	"github.com/xolo-gateway/xolo/internal/http/handler/apidocs"
	"github.com/xolo-gateway/xolo/internal/http/handler/metrics"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/admin"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	webcomponent "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	pipelineAssets "github.com/xolo-gateway/xolo/internal/http/handler/webui/pipeline"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authn"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authz"
	"github.com/xolo-gateway/xolo/internal/http/middleware/bridge"
	"github.com/xolo-gateway/xolo/internal/http/middleware/compress"
	localeMiddleware "github.com/xolo-gateway/xolo/internal/http/middleware/locale"
	membershipsMiddleware "github.com/xolo-gateway/xolo/internal/http/middleware/memberships"
	"github.com/xolo-gateway/xolo/internal/http/middleware/ratelimit"
	"github.com/xolo-gateway/xolo/internal/http/middleware/responsecount"
	"github.com/xolo-gateway/xolo/internal/http/middleware/tenant"
	"github.com/xolo-gateway/xolo/internal/i18n"
	"github.com/xolo-gateway/xolo/internal/plugin"
	"github.com/xolo-gateway/xolo/internal/telemetry"
)

func NewHTTPServerFromConfig(ctx context.Context, conf *config.Config) (*http.Server, error) {
	oidcAuthn, err := getSharedOIDCAuthnHandlerFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not configure authn oidc handler from config")
	}

	tokenAuthn, err := getTokenAuthnHandlerFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not configure authn token handler from config")
	}

	oidcTokenAuthn, err := getOIDCTokenAuthnHandlerFromConfig(ctx, conf, oidcAuthn)
	if err != nil {
		return nil, errors.Wrap(err, "could not configure authn oidc token handler from config")
	}

	oauth2TokenAuthn, err := getOAuth2TokenAuthnHandlerFromConfig(ctx, conf, oidcAuthn)
	if err != nil {
		return nil, errors.Wrap(err, "could not configure authn oauth2 token handler from config")
	}

	authenticators := []authn.Authenticator{tokenAuthn, oidcAuthn}
	if oidcTokenAuthn != nil {
		authenticators = append([]authn.Authenticator{oidcTokenAuthn}, authenticators...)
	}

	apiAuthenticators := apiAuthenticatorChain(tokenAuthn, oidcTokenAuthn, oauth2TokenAuthn, oidcAuthn)

	authnMiddleware := authn.Middleware(oidcAuthn.LoginRedirect, authenticators...)

	apiAuthnMiddleware := authn.Middleware(
		func(w gohttp.ResponseWriter, r *gohttp.Request) {
			gohttp.Error(w, gohttp.StatusText(gohttp.StatusUnauthorized), gohttp.StatusUnauthorized)
		},
		apiAuthenticators...,
	)

	bridgeMiddleware, err := getBridgeMiddlewareFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not configure bridge middleware from config")
	}

	assets := common.NewHandler()

	trustedProxies, err := conf.HTTP.RateLimit.TrustedProxyPrefixes()
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if conf.HTTP.RateLimit.TrustHeaders && len(trustedProxies) == 0 {
		slog.WarnContext(ctx, "the rate limiter trusts X-Forwarded-For without XOLO_HTTP_RATE_LIMIT_TRUSTED_PROXIES: any client can forge it to escape the limit")
	}
	if !conf.HTTP.RateLimit.TrustHeaders && len(trustedProxies) != 0 {
		slog.WarnContext(ctx, "XOLO_HTTP_RATE_LIMIT_TRUSTED_PROXIES has no effect while XOLO_HTTP_RATE_LIMIT_TRUST_HEADERS is false")
	}
	for _, prefix := range trustedProxies {
		// Trusting every address is trusting every client.
		if conf.HTTP.RateLimit.TrustHeaders && prefix.Bits() == 0 {
			slog.WarnContext(ctx, "XOLO_HTTP_RATE_LIMIT_TRUSTED_PROXIES trusts every address: any client can forge X-Forwarded-For to escape the limit", slog.String("range", prefix.String()))
			break
		}
	}

	rateLimiter := ratelimit.Middleware(
		conf.HTTP.RateLimit.TrustHeaders,
		trustedProxies,
		conf.HTTP.RateLimit.RequestInterval,
		conf.HTTP.RateLimit.RequestMaxBurst,
		conf.HTTP.RateLimit.CacheSize,
		conf.HTTP.RateLimit.CacheTTL,
	)

	locales, err := i18n.Load()
	if err != nil {
		return nil, errors.WithStack(err)
	}
	defaultLocale, ok := locales.Lookup(conf.DefaultLocale)
	if !ok {
		return nil, errors.Errorf("default locale %q is not supported", conf.DefaultLocale)
	}

	// The language a member chose comes first, once the user is resolved.
	authChain := func(h gohttp.Handler) gohttp.Handler {
		return authnMiddleware(bridgeMiddleware(localeMiddleware.Member(locales)(h)))
	}

	userStore, err := getUserStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create user store from config")
	}

	// A language switch looks the user up when signed in, and still works
	// signed out, as on the sign-in page. The lookup writes nothing: the
	// locale write opens the only transaction of the request.
	localeSignedIn := func(h gohttp.Handler) gohttp.Handler {
		return authn.Optional(h, authenticators...)(bridge.Lookup(userStore)(h))
	}
	transactions, err := getProvisioningTransactionFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create provisioning transactions from config")
	}
	memberLocale := service.NewMemberLocale(transactions)

	taskRunner, err := getTaskRunner(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create task runner from config")
	}

	orgStore, err := getOrgStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create org store from config")
	}

	roleStore, err := getRoleStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create role store from config")
	}

	providerStore, err := getProviderStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create provider store from config")
	}

	quotaStore, err := getQuotaStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create quota store from config")
	}

	quotaService, err := getQuotaServiceFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create quota service from config")
	}

	usageStore, err := getUsageStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create usage store from config")
	}

	inviteStore, err := getInviteStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create invite store from config")
	}

	exchangeRateService, err := getExchangeRateServiceFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create exchange rate service from config")
	}
	exchangeRateService.StartRefresher(ctx, model.SupportedCurrencies, conf.ExchangeRate.RefreshInterval)

	pluginManager, err := getPluginManagerFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create plugin manager from config")
	}

	virtualModelStore, err := getVirtualModelStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	personalVMStore, err := getPersonalVirtualModelStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create personal virtual model store from config")
	}

	middlewareStore, err := getMiddlewareStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create middleware store from config")
	}

	subscriptionState := proxyAdapter.NewSubscriptionState()

	fairShareService, err := getFairShareServiceFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	subscriptionEnforcer := proxyAdapter.NewXoloSubscriptionEnforcer(providerStore, usageStore, fairShareService, subscriptionState, orgStore)
	if conf.Proxy.DrainTimeout <= 0 {
		slog.WarnContext(ctx, "proxy abandoned stream draining is unbounded", slog.Duration("drain_timeout", conf.Proxy.DrainTimeout))
	}

	orgModelRouter := proxyAdapter.NewOrgModelRouter(providerStore, orgStore, conf.SecretKey,
		proxyAdapter.WithUpstreamTimeout(conf.Proxy.UpstreamTimeout),
		proxyAdapter.WithDrainTimeout(conf.Proxy.DrainTimeout),
		proxyAdapter.WithKeyExhaustionHandler(subscriptionEnforcer.MarkKeyExhausted),
		proxyAdapter.WithKeyRefusalHandler(subscriptionEnforcer.MarkKeyRefused),
	)

	teamStore, err := getTeamStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create team store from config")
	}

	usageTracker := proxyAdapter.NewXoloUsageTracker(usageStore, providerStore, orgStore, exchangeRateService,
		proxyAdapter.WithFailureRecordTimeout(conf.Usage.FailureRecordTimeout))

	webcomponent.SetTraceURLTemplate(conf.OTel.TraceURL)

	// The statuses the proxy API answers, counted in memory and saved every
	// few seconds: the request path never waits on the database (#274).
	gormStore, err := getGormStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	responseCounter := service.NewResponseCounter(gormStore)
	go responseCounter.Run(ctx, 10*time.Second)
	// Every route of the proxy API is counted: the routes registered beside
	// the /api/v1/ mount win over it in the mux.
	countResponses := responsecount.Middleware(responseCounter)

	// The health of an organization's providers, judged from the calls made
	// to them: the providers page and the topbar badge show it (#266).
	providerHealth := service.NewProviderHealthService(usageStore, providerStore, conf.ProviderHealth.Thresholds())
	webcomponent.SetProxyStatusResolver(func(ctx context.Context, orgID model.OrgID) (webcomponent.ProxyStatus, bool) {
		if !webcomponent.HasPermission(ctx, orgID, rbac.PermProvidersRead) {
			return webcomponent.ProxyStatusUnknown, false
		}
		state, err := providerHealth.OrgState(ctx, orgID)
		if err != nil {
			slog.WarnContext(ctx, "could not judge the health of the providers", slog.Any("error", err))
			return webcomponent.ProxyStatusUnknown, false
		}
		return webcomponent.ProxyStatusOf(state), true
	})

	quotaEnforcer := proxyAdapter.NewXoloQuotaEnforcer(quotaService, usageStore, providerStore)
	pipelineHookAdapter := proxyAdapter.NewPipelineHookAdapter(
		pluginManager,
		virtualModelStore,
		personalVMStore,
		providerStore,
		orgStore,
		middlewareStore,
		orgModelRouter,
	).WithQuotaInfo(proxyAdapter.NewQuotaInfoResolver(quotaService, usageStore)).WithTeams(teamStore).
		WithModelAdmission(quotaEnforcer, subscriptionEnforcer).
		WithBackwardTimeout(conf.Proxy.PipelineBackwardTimeout).
		WithDrainTimeout(conf.Proxy.DrainTimeout).
		WithFirstChunkTimeout(conf.Proxy.UpstreamTimeout).
		WithRejectionRecorder(usageTracker).
		WithPluginHeaderAllowlist(proxyAdapter.NewPluginHeaderAllowlist(conf.Plugins.HeaderAllowlist...))
	// Plugins may ask the host for a completion (e.g. llm-classifier); it goes
	// through the same model resolution as a proxied request.
	pluginManager.HostService().SetModelCompleter(pipelineHookAdapter)

	withMemberships := membershipsMiddleware.Middleware(orgStore, roleStore)

	applicationStore, err := getApplicationStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create application store from config")
	}

	secretStore, err := getSecretStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create secret store from config")
	}

	eventEmitter, err := getEventEmitterFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create event emitter from config")
	}
	pipelineHookAdapter.WithEventEmitter(eventEmitter)

	eventStore, err := getEventStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create event store from config")
	}

	alertStore, err := getAlertStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create alert store from config")
	}

	alertIncidentStore, err := getAlertIncidentStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create alert incident store from config")
	}

	eventSettingsStore, err := getEventSettingsStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create event settings store from config")
	}

	if _, err := getAlertEvaluatorFromConfig(ctx, conf); err != nil {
		return nil, errors.Wrap(err, "could not start alert evaluator from config")
	}

	if _, err := getEventPurgerFromConfig(ctx, conf); err != nil {
		return nil, errors.Wrap(err, "could not start event purger from config")
	}

	if _, err := startProvisioningEventRetentionFromConfig(ctx, conf); err != nil {
		return nil, errors.Wrap(err, "could not start provisioning event retention from config")
	}

	if _, err := startUsageTraceRetentionFromConfig(ctx, conf); err != nil {
		return nil, errors.Wrap(err, "could not start usage trace retention from config")
	}

	if _, err := startUsageRetentionFromConfig(ctx, conf); err != nil {
		return nil, errors.Wrap(err, "could not start usage retention from config")
	}

	if _, err := startOIDCSessionSweepFromConfig(ctx, conf); err != nil {
		return nil, errors.Wrap(err, "could not start oidc session sweep from config")
	}

	if _, err := startLifecyclePurgeFromConfig(ctx, conf); err != nil {
		return nil, errors.Wrap(err, "could not start lifecycle purge from config")
	}

	invitationService, err := getInvitationServiceFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create invitation service")
	}

	catalogSource, err := getCatalogSourceFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create model catalog source")
	}
	if _, err := getCatalogFollowerFromConfig(ctx, conf); err != nil {
		return nil, errors.Wrap(err, "could not start following the model catalog")
	}
	// The catalog origins and the throughput checks are columns of the
	// models the store writes apart from their configuration.
	modelStates, err := getGormStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create model catalog origin store")
	}

	// The budget pages check the allocation in the transaction that saves a
	// budget, as the provisioning API does.
	budgetTransactions, err := getProvisioningTransactionFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.Wrap(err, "could not create budget transactions")
	}

	tenantSettingsStore, err := getTenantSettingsStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	webuiHandler := webui.NewHandler(taskRunner, userStore, orgStore, roleStore, providerStore, virtualModelStore, middlewareStore, personalVMStore, usageStore, inviteStore, invitationService, applicationStore, quotaStore, quotaService, exchangeRateService, secretStore, conf.SecretKey, pluginManager, subscriptionState, fairShareService, eventStore, alertStore, alertIncidentStore, eventSettingsStore, conf.Events.MaxPerOrg, conf.Events.DefaultPerOrg).WithTeams(teamStore).WithCatalog(catalogSource, modelStates).WithThroughputChecks(modelStates).WithProviderHealth(providerHealth).
		WithOwnership(gormStore.OwnershipPolicy()).
		WithBudgetTransactions(budgetTransactions).
		WithPlatformHealth(admin.HealthSources{
			Providers:  gormStore,
			Incidents:  alertIncidentStore,
			Responses:  gormStore,
			Thresholds: conf.ProviderHealth.Thresholds(),
		}).
		WithTenantSettings(tenantSettingsStore).
		WithAPIDocs(conf.HTTP.APIDocs)

	apiHandler := newAPIHandler(apiHandlerDeps{
		providers: providerStore, orgs: orgStore, virtualModels: virtualModelStore, personalModels: personalVMStore,
		middlewares: middlewareStore, secrets: secretStore, rates: exchangeRateService, plugins: pluginManager,
		teams: teamStore, quotas: quotaService, usage: usageStore, catalog: catalogSource,
		subscriptions: subscriptionState, fairShare: fairShareService,
	}).WithDocumentation(conf.Documentation.SiteURL())

	proxyServer := proxy.NewServer(
		proxy.WithDrainTimeout(conf.Proxy.DrainTimeout),
		proxy.WithAuthExtractor(proxyAdapter.XoloAuthExtractor()),
		proxy.WithHook(proxyAdapter.NewXoloMetricsHook()),
		proxy.WithHook(proxyAdapter.NewOrgScopeHook(orgStore)),
		proxy.WithHook(&proxyAdapter.SessionIDHook{}),
		proxy.WithHook(proxyAdapter.NewTeamScopeHook(orgStore, teamStore, providerStore, virtualModelStore, personalVMStore)),
		proxy.WithHook(pipelineHookAdapter),
		proxy.WithHook(orgModelRouter),
		proxy.WithHook(quotaEnforcer),
		proxy.WithHook(subscriptionEnforcer),
		proxy.WithHook(usageTracker),
		proxy.WithHook(proxyAdapter.NewXoloEventEmitterHook(eventEmitter)),
		proxy.WithHook(&proxyAdapter.ClosedKeysHook{}),
	)

	// apiActiveCheck rejects authenticated-but-deactivated users on every API
	// surface. The webui enforces this per-route via authz.Active(); the LLM proxy
	// path did not, letting a deactivated account keep spending through a still-valid
	// API token or an existing browser session.
	apiActiveCheck := authz.Middleware(
		gohttp.HandlerFunc(func(w gohttp.ResponseWriter, r *gohttp.Request) {
			gohttp.Error(w, gohttp.StatusText(gohttp.StatusForbidden), gohttp.StatusForbidden)
		}),
		authz.Active(),
	)

	apiAuthChain := func(h gohttp.Handler) gohttp.Handler {
		return apiAuthnMiddleware(bridgeMiddleware(apiActiveCheck(withMemberships(h))))
	}

	tenantStore, err := getTenantStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	domainStore, err := getDomainStoreFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	// Tenant resolution wraps the whole server: authentication resolves a user
	// within a tenant, so no route may run before the tenant is known. A host
	// matching no active domain answers 404 — an unknown host must not reveal
	// whether the instance exists.
	tenantResolver, err := tenant.NewResolver(tenantStore, domainStore, conf.Multitenancy, conf.HTTP.BaseURL)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	tenantMiddleware := tenant.Middleware(
		tenantResolver,
		gohttp.HandlerFunc(func(w gohttp.ResponseWriter, r *gohttp.Request) {
			common.HandleError(w, r, common.NewHTTPError(gohttp.StatusNotFound))
		}),
	)

	readinessCheck, err := getReadinessCheckFromConfig(ctx, conf)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	// The API streams completions: it is left out of the compression.
	compressMiddleware, err := compress.Middleware("/api/v1/")
	if err != nil {
		return nil, errors.WithStack(err)
	}

	options := []http.OptionFunc{
		http.WithAddress(conf.HTTP.Address),
		http.WithReadinessCheck(readinessCheck),
		http.WithShutdownTimeout(conf.HTTP.ShutdownTimeout),
		http.WithBaseURL(conf.HTTP.BaseURL),
		http.WithMiddleware(compressMiddleware),
		// The language is resolved before the tenant so the tenant's error pages are
		// rendered in it too.
		http.WithMiddleware(localeMiddleware.Middleware(locales, defaultLocale, "/assets/", "/api/", "/metrics/", "/auth/token/")),
		http.WithMiddleware(tenantMiddleware, tenant.SettingsMiddleware(tenantSettingsStore)),
		http.WithRoute("POST /locale", rateLimiter(localeMiddleware.Handler(locales, conf.HTTP.Session.Cookie.Secure, memberLocale, localeSignedIn))),
		http.WithMount("/assets/", assets),
		http.WithMount("/assets/pipeline/", pipelineAssets.NewAssetsHandler()),
		http.WithMount("/assets/pipeline-assistant/", pipelineAssets.NewAssistantHandler()),
		http.WithRoute("GET /robots.txt", gohttp.HandlerFunc(func(w gohttp.ResponseWriter, r *gohttp.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("User-agent: *\nAllow: /\n"))
		})),
		http.WithMount("/auth/oidc/", rateLimiter(oidcAuthn)),
		// The identity provider may send logouts in bursts from a single
		// address, and a throttled one is lost: each request is authenticated
		// by its signed logout token instead.
		http.WithRoute("POST /auth/oidc/providers/{provider}/backchannel-logout", gohttp.StripPrefix("/auth/oidc", oidcAuthn)),
		http.WithMount("/auth/token/", rateLimiter(tokenAuthn)),
		http.WithMount("/metrics/", rateLimiter(authChain(metrics.NewHandler()))),
		// LLM proxy traffic is intentionally NOT behind the per-IP rate limiter:
		// requests are authenticated and already regulated by quotas, budgets and
		// per-provider rate limits. The per-IP limiter (1 req/s by default) would
		// otherwise reject concurrent embeddings/chat traffic with 429s.
		// The trace of a proxied request starts before its authentication:
		// a refused request is traced too.
		// The statuses of the proxy API are counted outside its
		// authentication: the console's proxy health page shows the refusals
		// before the proxy too (#274).
		http.WithMount("/api/v1/", countResponses(telemetry.Middleware(apiAuthChain(proxyServer)))),
	}

	// Every route of the API handler is exposed, behind its authentication,
	// and documented in its OpenAPI description (see apidocs).
	for _, pattern := range apiHandler.Routes() {
		if apiCountedRoutes[pattern] {
			options = append(options, http.WithRoute(pattern, countResponses(apiAuthChain(apiHandler))))
			continue
		}
		options = append(options, http.WithRoute(pattern, rateLimiter(apiAuthChain(apiHandler))))
	}
	if conf.HTTP.APIDocs {
		docs := apidocs.NewHandler()
		for _, pattern := range []string{apidocs.SpecRoute, apidocs.PageRoute, "GET " + apidocs.AssetsMount} {
			options = append(options, http.WithRoute(pattern, rateLimiter(docs)))
		}
	}
	// The web UI serves every other path.
	options = append(options, http.WithMount("/", authChain(withMemberships(webuiHandler))))

	server := http.NewServer(options...)

	return server, nil
}

// apiCountedRoutes are the routes of the API handler whose statuses are
// counted with the proxy's (#274), and which are left out of the per-IP
// limiter: the models list, read by the clients of the proxy, and the
// quota endpoints, read by the applications on behalf of their users, often
// from a single server address. The other routes are behind the per-IP
// limiter.
var apiCountedRoutes = map[string]bool{
	"GET /api/v1/models":   true,
	"GET /api/v1/quota":    true,
	"GET /api/v1/me/usage": true,
}

// apiHandlerDeps are what the API handler reads.
type apiHandlerDeps struct {
	providers      port.ProviderStore
	orgs           port.OrgStore
	virtualModels  port.VirtualModelStore
	personalModels port.PersonalVirtualModelStore
	middlewares    port.MiddlewareStore
	secrets        port.SecretStore
	rates          *service.ExchangeRateService
	plugins        *plugin.Manager
	teams          port.TeamStore
	quotas         *service.QuotaService
	usage          port.UsageStore
	catalog        *catalog.Source
	subscriptions  port.SubscriptionMonitor
	fairShare      *service.FairShareService
}

// newAPIHandler builds the handler of Xolo's own API, every route of it
// registered: the server exposes them all (see apiHandler.Routes).
func newAPIHandler(d apiHandlerDeps) *api.Handler {
	return api.NewHandler(d.providers, d.orgs, d.virtualModels, d.personalModels, d.middlewares, d.secrets, d.rates, d.plugins).
		WithTeams(d.teams).
		WithUserQuota(d.quotas, d.usage, time.Now).
		WithCatalog(d.catalog).
		WithSubscriptionUsage(service.NewPersonalSubscriptionUsage(d.providers, d.orgs, d.usage, d.subscriptions, d.fairShare))
}

// proxyRoutes are the routes the OpenAI-compatible proxy serves under
// /api/v1/, but GET /api/v1/models, which the API handler serves: the
// OpenAPI description documents them.
var proxyRoutes = []string{
	"POST /api/v1/chat/completions",
	"POST /api/v1/embeddings",
	"POST /api/v1/messages",
	"POST /api/v1/messages/count_tokens",
	"POST /api/v1/decisions",
}
