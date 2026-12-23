package webui

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/catalog"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/admin"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/join"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/org"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/profile"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authz"
	"github.com/xolo-gateway/xolo/internal/plugin"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

type pluginManagerIface interface {
	List() []*proto.PluginDescriptor
	HTTPPort(pluginName string) uint32
	GrantUI(pluginName string, grant plugin.ScopeGrant) (uint32, string, func())
}

type Handler struct {
	mux                 *http.ServeMux
	inviteStore         port.InviteStore
	invitationService   *service.InvitationService
	quotaService        *service.QuotaService
	usageStore          port.UsageStore
	userStore           port.UserStore
	orgStore            port.OrgStore
	roleStore           port.RoleStore
	providerStore       port.ProviderStore
	virtualModelStore   port.VirtualModelStore
	middlewareStore     port.MiddlewareStore
	personalVMStore     port.PersonalVirtualModelStore
	applicationStore    port.ApplicationStore
	exchangeRateService *service.ExchangeRateService
	pluginManager       pluginManagerIface
	modelCards          *service.ModelCardService
	subscriptionMonitor port.SubscriptionMonitor
	fairShare           *service.FairShareService
	orgHandler          *org.Handler
	profileHandler      *profile.Handler
	adminHandler        *admin.Handler
	enrollment          bool
	enrollmentService   *service.EnrollmentService
}

// WithTeams enables the team pages and the team pickers of the profile.
func (h *Handler) WithTeams(teams port.TeamStore) *Handler {
	h.orgHandler.SetTeams(teams)
	h.profileHandler.SetTeams(teams)
	return h
}

// WithBudgetTransactions makes the organization pages check a budget, or the
// team binding of an application, in the transaction that saves it, so two
// concurrent saves can not both pass the allocation check. Required with
// WithTeams: without it, those saves are refused.
func (h *Handler) WithBudgetTransactions(transactions port.ProvisioningTransaction) *Handler {
	h.orgHandler.SetBudgetTransactions(transactions)
	return h
}

// WithOwnership gives the organization pages the write authority of each
// family (XOLO_OWNERSHIP): their forms leave the fields the control plane owns
// read-only.
func (h *Handler) WithOwnership(policy model.OwnershipPolicy) *Handler {
	h.orgHandler.SetOwnership(policy)
	return h
}

// WithTenantSettings lets the platform console edit the settings of the
// current tenant.
func (h *Handler) WithTenantSettings(store port.TenantSettingsStore) *Handler {
	h.adminHandler.WithTenantSettings(store)
	return h
}

// WithPlatformHealth gives the console's proxy health page what it reads.
func (h *Handler) WithPlatformHealth(sources admin.HealthSources) *Handler {
	h.adminHandler.SetHealth(sources)
	return h
}

// WithProviderHealth gives the organization pages the service judging the
// health of the providers.
func (h *Handler) WithProviderHealth(health *service.ProviderHealthService) *Handler {
	h.orgHandler.SetProviderHealth(health)
	return h
}

// WithEnrollment enables the pages of the enrollment rules. Nil leaves them
// out, for an instance where rules do not apply.
func (h *Handler) WithEnrollment(enrollment *service.EnrollmentService) *Handler {
	h.orgHandler.SetEnrollment(enrollment)
	h.adminHandler.SetEnrollment(enrollment)
	h.profileHandler.SetEnrollment(enrollment)
	h.enrollment = enrollment != nil
	h.enrollmentService = enrollment
	return h
}

// WithCatalog lets the provider pages import from the open model catalog,
// the models imported remembering their entry in origins.
func (h *Handler) WithCatalog(source *catalog.Source, origins port.CatalogOriginStore) *Handler {
	h.orgHandler.SetCatalog(source)
	h.orgHandler.SetCatalogOrigins(origins)
	return h
}

// WithThroughputChecks shows the models whose throughput the operator is
// asked to check, see port.ThroughputCheckStore.
func (h *Handler) WithThroughputChecks(checks port.ThroughputCheckStore) *Handler {
	h.orgHandler.SetThroughputChecks(checks)
	return h
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.enrollment {
		r = r.WithContext(httpCtx.SetEnrollmentEnabled(r.Context(), true))
		if h.mustTellEnrollment(r) {
			http.Redirect(w, r, enrollmentsRedirect(r), http.StatusSeeOther)
			return
		}
	}
	h.mux.ServeHTTP(w, r)
}

// enrollmentsPage tells a member which organizations rules enrolled them in.
const enrollmentsPage = "/profile/enrollments"

// enrollmentsRedirect sends to the enrollments page, which returns to the
// requested page once the member is told: an invitation link stays followed.
func enrollmentsRedirect(r *http.Request) string {
	requested := r.URL
	if current, ok := httpCtx.LookupCurrentURL(r.Context()); ok {
		requested = current
	}
	target := httpCtx.BaseURL(r.Context()).JoinPath(enrollmentsPage)
	target.RawQuery = url.Values{"return_to": {requested.RequestURI()}}.Encode()
	return target.String()
}

// mustTellEnrollment tells whether a page load must first send the member to
// the enrollments page: a rule made them a member of an organization they
// were not told about. Only a whole page is redirected, never a fragment, and
// never for an inactive account, which the page would refuse.
func (h *Handler) mustTellEnrollment(r *http.Request) bool {
	ctx := r.Context()
	user := httpCtx.User(ctx)
	if user == nil || !user.Active() || r.Method != http.MethodGet || r.Header.Get("HX-Request") != "" || strings.HasPrefix(r.URL.Path, enrollmentsPage) {
		return false
	}
	unacknowledged, err := h.enrollmentService.HasUnacknowledgedNotice(ctx, user.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not read enrollment notices", slogx.Error(err))
		return false
	}
	return unacknowledged
}

func NewHandler(
	taskRunner port.TaskRunner,
	userStore port.UserStore,
	orgStore port.OrgStore,
	roleStore port.RoleStore,
	providerStore port.ProviderStore,
	virtualModelStore port.VirtualModelStore,
	middlewareStore port.MiddlewareStore,
	personalVMStore port.PersonalVirtualModelStore,
	usageStore port.UsageStore,
	inviteStore port.InviteStore,
	invitationService *service.InvitationService,
	applicationStore port.ApplicationStore,
	quotaStore port.QuotaStore,
	quotaService *service.QuotaService,
	exchangeRateService *service.ExchangeRateService,
	secretStore port.SecretStore,
	secretKey string,
	pluginManager pluginManagerIface,
	subscriptionMonitor port.SubscriptionMonitor,
	fairShare *service.FairShareService,
	eventStore port.EventStore,
	alertStore port.AlertStore,
	alertIncidentStore port.AlertIncidentStore,
	eventSettingsStore port.EventSettingsStore,
	eventsMaxPerOrg int,
	eventsDefaultPerOrg int,
) *Handler {
	h := &Handler{
		mux:                 http.NewServeMux(),
		inviteStore:         inviteStore,
		invitationService:   invitationService,
		quotaService:        quotaService,
		usageStore:          usageStore,
		userStore:           userStore,
		orgStore:            orgStore,
		roleStore:           roleStore,
		providerStore:       providerStore,
		virtualModelStore:   virtualModelStore,
		middlewareStore:     middlewareStore,
		personalVMStore:     personalVMStore,
		applicationStore:    applicationStore,
		exchangeRateService: exchangeRateService,
		pluginManager:       pluginManager,
		subscriptionMonitor: subscriptionMonitor,
		fairShare:           fairShare,
		modelCards:          service.NewModelCardService(orgStore, providerStore, virtualModelStore, personalVMStore, plugin.ModelResolvers(pluginManager)),
	}

	isActive := authz.Middleware(http.HandlerFunc(h.getInactiveUserPage), authz.Active())

	mount(h.mux, "/", isActive(http.HandlerFunc(h.getHomePage)))
	mount(h.mux, "/no-org", isActive(http.HandlerFunc(h.getNoOrgPage)))
	h.mux.Handle("POST /no-org/invitations/{tokenID}/decline", http.HandlerFunc(h.declineInvitation))
	mount(h.mux, "/switcher", isActive(http.HandlerFunc(h.getSwitcherFragment)))
	mount(h.mux, "/usage", isActive(http.HandlerFunc(h.getDashboardPage)))
	h.mux.Handle("GET /usage/requests/{id}", isActive(http.HandlerFunc(h.getRequestDetails)))
	h.mux.Handle("GET /usage/failures/{id}", isActive(http.HandlerFunc(h.getFailureDetails)))
	h.mux.Handle("GET /usage/requests/{id}/graph", isActive(http.HandlerFunc(h.getRequestGraph)))
	h.mux.Handle("GET /usage/failures/{id}/graph", isActive(http.HandlerFunc(h.getFailureGraph)))
	mount(h.mux, "/events", isActive(http.HandlerFunc(h.getPersonalEventsRedirect)))
	hasModelAccess := authz.Middleware(http.HandlerFunc(h.getForbiddenPage), h.canAccessModelsPage())
	mount(h.mux, "/models", isActive(hasModelAccess(http.HandlerFunc(h.getModelsPage))))
	h.profileHandler = profile.NewHandler(userStore, orgStore, inviteStore, invitationService, personalVMStore, secretStore, pluginManager)
	h.profileHandler.SetUsage(usageStore)
	mount(h.mux, "/profile/", isActive(h.profileHandler))
	h.adminHandler = admin.NewHandler(userStore, orgStore, roleStore, usageStore, taskRunner, exchangeRateService, pluginManager)
	mount(h.mux, "/admin/", isActive(h.adminHandler))
	h.orgHandler = org.NewHandler(orgStore, roleStore, providerStore, virtualModelStore, middlewareStore, usageStore, inviteStore, invitationService, userStore, applicationStore, exchangeRateService, quotaStore, secretStore, secretKey, pluginManager, subscriptionMonitor, eventStore, alertStore, alertIncidentStore, eventSettingsStore, eventsMaxPerOrg, eventsDefaultPerOrg)
	mount(h.mux, "/orgs/", isActive(h.orgHandler))

	// Public join flow — no isActive wrapper (unauthenticated users get a sign-in prompt)
	h.mux.Handle("/join/", http.StripPrefix("/join", join.NewHandler(invitationService)))

	return h
}

func mount(mux *http.ServeMux, prefix string, handler http.Handler) {
	trimmed := strings.TrimSuffix(prefix, "/")

	if len(trimmed) > 0 {
		mux.Handle(prefix, http.StripPrefix(trimmed, handler))
	} else {
		mux.Handle(prefix, handler)
	}
}

var _ http.Handler = &Handler{}
