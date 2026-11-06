package component

import (
	"context"
	"net/url"
	"time"

	"github.com/xolo-gateway/xolo/internal/catalog"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

type OrgDashboardVModel struct {
	common.AppLayoutVModel
	Org       model.Organization
	Members   []model.Membership
	Providers []model.Provider
}

type MembersPageVModel struct {
	common.AppLayoutVModel
	Org          model.Organization
	Members      []model.Membership
	Success      string
	CurrentPage  int
	PageSize     int
	TotalMembers int
}

type ProvidersPageVModel struct {
	common.AppLayoutVModel
	// CatalogEnabled offers the import from, or pre-fill by, the model
	// catalog: false when it is disabled.
	CatalogEnabled bool
	Org            model.Organization
	Providers      []model.Provider
	ModelCounts    map[model.ProviderID]int
	Success        string
	// Stats are the health and the 30-day figures of each provider, in
	// Currency, the organization's; HealthWindow is how far back the health
	// is judged.
	Stats        map[model.ProviderID]ProviderStats
	Currency     string
	HealthWindow time.Duration
}

// ProviderStats is how a provider has been doing: its health over the health
// window, and its figures over the last 30 days. A figure without data is
// absent.
type ProviderStats struct {
	HasHealth bool
	Health    model.ProviderHealthState
	Calls     int64
	Failures  int64

	HasCost   bool
	Cost      int64
	P95       *time.Duration
	ErrorRate *float64
}

type ProviderFormVModel struct {
	common.AppLayoutVModel
	Org      model.Organization
	Provider model.Provider
	IsNew    bool
	Error    string
	// Submitted is the form as it was posted, set when the page is rendered
	// back with an error: fields are refilled from it rather than from the
	// stored provider, so a rejected value is shown as typed instead of vanishing.
	Submitted url.Values
}

type ModelsPageVModel struct {
	common.AppLayoutVModel
	// CatalogEnabled offers the import from, or pre-fill by, the model
	// catalog: false when it is disabled.
	CatalogEnabled bool
	Org            model.Organization
	Provider       model.Provider
	Models         []model.LLMModel
	// ThroughputChecks are the models whose throughput the operator is asked
	// to check, see port.ThroughputCheckStore.
	ThroughputChecks map[model.LLMModelID]bool
	Success          string
}

// ModelImportVModel is the page listing the models a provider serves, to
// import some of them at once.
type ModelImportVModel struct {
	common.AppLayoutVModel
	Org        model.Organization
	Provider   model.Provider
	Candidates []ModelImportCandidate
	// Prefix is prepended to each imported ID to form its proxy name.
	Prefix string
	Error  string
	// Imported and Skipped report the last import when it left models out.
	Imported int
	Skipped  []string
}

// ModelImportCandidate is one model as the provider lists it.
type ModelImportCandidate struct {
	ID            string
	DisplayName   string
	ContextWindow int64
	OutputWindow  int64
	// DeclaredAs is the proxy name of the provider's model already serving
	// this ID, or empty.
	DeclaredAs string
	// ProxyName is the name the import would give it with the current prefix,
	// and Conflict why that name cannot be used, or empty.
	ProxyName string
	Conflict  string
	// Checked keeps the admin's selection when the page is shown again.
	Checked bool
	// Capabilities are the capabilities the catalog declares for the model,
	// empty when the catalog is disabled or does not know it. They are what
	// the import writes on the created model.
	Capabilities model.ModelCapabilities
}

type ModelFormVModel struct {
	common.AppLayoutVModel
	// CatalogEnabled offers the import from, or pre-fill by, the model
	// catalog: false when it is disabled.
	CatalogEnabled bool
	Org            model.Organization
	Provider       model.Provider
	Model          model.LLMModel
	IsNew          bool
	Error          string
	// Notice reports an action that succeeded, such as taking a catalog
	// value.
	Notice string
	// CatalogOrigin is the catalog entry the model was imported from, nil
	// when it has none; CatalogDivergences lists the fields that differ
	// from the catalog's values, and CatalogEstimated the form fields that
	// hold a catalog estimate.
	CatalogOrigin      *model.CatalogOrigin
	CatalogDivergences []service.CatalogDivergence
	CatalogEstimated   map[string]bool
	// ThroughputCheck asks the operator to check the model's throughput,
	// saved alone before its meaning changed: see port.ThroughputCheckStore.
	ThroughputCheck bool
	// Submitted is the form as it was posted, set when the page is rendered
	// back after a refusal: fields are refilled from it rather than from the
	// stored model, so fixing one value does not mean typing the others again.
	Submitted url.Values
}

type QuotaPageVModel struct {
	common.AppLayoutVModel
	Org         model.Organization
	Membership  model.Membership
	Application model.Application
	ScopeType   string
	ScopeID     string
	Quota       model.Quota
	Success     string
	DailyCost   int64 // current period spend in org currency (microcents)
	MonthlyCost int64
	YearlyCost  int64
	// Error explains why the submitted budget was refused.
	Error string
	// LoadError is set when the quota store or a spend lookup returned an
	// error other than ErrNotFound. The page still renders what it has, but
	// a banner warns the operator so the displayed numbers do not silently
	// disagree with what the enforcer actually enforces.
	LoadError string
	// Submitted carries the raw form values when the page is re-rendered
	// after a save validation failure (issue #88). When non-nil, the budget
	// fields display the operator's input verbatim instead of the stored
	// values, so a typo that was rejected does not silently become the
	// previous cap.
	Submitted map[string]string
	// FieldErrors maps a form field name ("daily_budget", …) to the
	// message parseBudgetField returned for it. The page marks the
	// offending MoneyInput as invalid and surfaces the first error at the
	// top of the form, so a hand-crafted POST that bypasses the browser's
	// HTML5 validation still gets a readable response (HTTP 422 with the
	// form re-rendered) rather than a silent no-op save.
	FieldErrors map[string]string
	// Allocation describes, on the organization page, how its budget is
	// allotted between the teams and the spend made outside them; nil
	// elsewhere or without teams.
	Allocation *QuotaAllocationVModel
}

// QuotaAllocationVModel is the allocation of an organization budget, period
// by period in the order daily, monthly, yearly (issue #299).
type QuotaAllocationVModel struct {
	Budget    [3]*int64
	Teams     [3]int64
	OutOfTeam [3]int64
	// Remainder is nil when the team envelopes are not reserved.
	Remainder [3]*int64
	// Spent is the spend made outside any team.
	Spent [3]int64
	// Violations explains the rules the allocation breaks as it stands.
	Violations []string
}

type InvitesPageVModel struct {
	common.AppLayoutVModel
	Org       model.Organization
	Invites   []model.InviteToken
	BaseURL   string
	Success   string
	NewURL    string
	RoleNames map[string]string // role ID → display name
	// TeamNames names the teams invitations make their invitee join.
	TeamNames map[model.TeamID]string
	// CanCreate allows creating invitations, for the organization or one of
	// WritableTeams; CanManageAll allows managing every invitation.
	CanCreate     bool
	CanManageAll  bool
	WritableTeams map[model.TeamID]bool
}

type InviteFormVModel struct {
	common.AppLayoutVModel
	Org      model.Organization
	OrgRoles []model.Role
	// Teams the invitee can be made to join. TeamOnly is set for a viewer
	// inviting on its teams only: a team is then required and the role is the
	// builtin member one.
	Teams    []model.Team
	TeamOnly bool
}

type OrgSettingsPageVModel struct {
	common.AppLayoutVModel
	Org     model.Organization
	Success string
	// Aperçu quota partagé (nil si non applicable)
	MemberCount         int
	SharedDailyBudget   *int64 // microcents, nil si org n'a pas ce budget
	SharedMonthlyBudget *int64
	SharedYearlyBudget  *int64
	// Rétention des événements (ring buffer).
	EventsMaxOverride *int // nil = utilise la valeur par défaut globale
	EventsDefault     int  // valeur par défaut globale
	EventsGlobalCap   int  // plafond global (borne supérieure)
}

type OrgDisplayUsageRecord struct {
	// Record is the request, unless the provider failed it: Failure is then
	// set instead, and the cost and energy fields are zero.
	Record           model.UsageRecord
	Failure          *model.RequestFailure
	DisplayModelName string // display name: "virtual -> resolved" or just the model name
	DisplayCost      int64
	DisplayCurrency  string
	Converted        bool
	EnergyWh         float64 // midpoint estimation in Wh (0 = unknown)
	EnergyLowWh      float64
	EnergyHighWh     float64
	CO2GramsMid      float64 // gCO₂ at world-average carbon intensity
	CO2GramsMin      float64 // gCO₂ at France nuclear intensity (best case)
	CO2GramsMax      float64 // gCO₂ at coal plant intensity (worst case)
}

type ChartDataPoint = common.ChartDataPoint

// ChartShare represents a value's share of a total, as a percentage, with
// an associated chart color (cycling through the design system's palette).
type ChartShare = common.ChartShare

// SubscriptionConstraintUsage holds runtime consumption data for one plan constraint.
type SubscriptionConstraintUsage struct {
	Constraint model.PlanConstraint
	// UpstreamModel is the model a per-model constraint's gauge is for; empty
	// for a provider-wide constraint, and for the single row of a per-model
	// constraint no model has consumed in the window.
	UpstreamModel string
	// rolling_window fields
	TokensUsed  int64
	ValueUsed   int64     // microcents, provider currency
	WindowStart time.Time // start of the current window (anchored or sliding)
	// OldestUsage is the creation time of the oldest usage record still counted in
	// the window (zero when the window is empty). For sliding windows, usage frees up
	// progressively from OldestUsage + Duration onwards.
	OldestUsage time.Time
	// Anchored is true when the window is a fixed (tumbling) window aligned on a manual
	// anchor, matching the upstream provider's real reset schedule.
	Anchored bool
	// ResetAt is the instant the current fixed window resets (zero for sliding windows).
	ResetAt time.Time
	// TokenMode and ValueMode explain how each per-user budget above was
	// allocated. They are read per gauge rather than per constraint: the pacing
	// factor depends on how full each budget is, so a constraint can be throttled
	// on tokens while still shared on value. Empty when the figures are org-wide
	// or the allocation could not be computed.
	TokenMode model.FairShareMode
	ValueMode model.FairShareMode
	// TokenShare and ValueShare are the viewer's shares, which the regimes
	// above may widen: what they are held to once the plan fills past its
	// share threshold. Zero when unknown.
	TokenShare int64
	ValueShare int64
	// ActiveUsers and MemberCount are the basis of the allocation, displayed so a
	// share that moves between two visits can be accounted for.
	ActiveUsers int
	MemberCount int
	// ShareDegraded reports that the active-user count was unavailable and that
	// the static share was applied, so ActiveUsers is not a measurement.
	ShareDegraded bool
	// concurrency fields
	InFlight  int
	Exhausted bool
	// ExhaustedUntil is when the cooldown that sets Exhausted ends, zero when
	// unknown. Not displayed: it tells which key of a pool frees up first.
	ExhaustedUntil time.Time
}

// SubscriptionProviderUsage aggregates plan usage for one subscription provider.
type SubscriptionProviderUsage struct {
	Provider    model.Provider
	Plan        model.SubscriptionPlan
	Constraints []SubscriptionConstraintUsage
	// PerUser is true when the figures represent the viewer's personal fair-share
	// (usage and budgets divided by the org member count) rather than the org-wide total.
	PerUser bool
	// Keys break the plan down by API key, for a provider spreading it over
	// several. Filled for the viewers who may read the providers only: the
	// keys are never shown to the users.
	Keys []SubscriptionKeyUsage
}

// SubscriptionKeyUsage is the consumption of a plan on one API key of its
// provider.
type SubscriptionKeyUsage struct {
	// Label is the key's label, empty for the provider's own key.
	Label       string
	Constraints []SubscriptionConstraintUsage
}

type OrgUsagePageVModel struct {
	common.AppLayoutVModel
	// Performance is the performance of the requests of the page's filter.
	Performance UsagePerformance
	Org         model.Organization
	Aggregate   *port.UsageAggregate
	Records     []OrgDisplayUsageRecord
	Users       map[model.UserID]model.User
	Members     []model.Membership // pour le filtre utilisateur
	OwnerFilter []string           // IDs sélectionnés (users + applications)
	// Teams are the teams the usage can be filtered on; TeamFilter the
	// selected one. TeamOnly hides the organization figures from a viewer
	// that reads the usage of its teams only.
	Teams      []model.Team
	TeamFilter model.TeamID
	TeamOnly   bool
	// BudgetTitle and BudgetHref name the budget shown by the budget card and
	// the page managing it: the organization's, or the filtered team's.
	BudgetTitle     string
	BudgetHref      string
	Applications    []model.Application
	ApplicationsMap map[model.ApplicationID]model.Application
	Since           time.Time
	Range           string // "7d", "30d", "90d", "180d", "365d"
	Page            int
	PageSize        int
	HasNext         bool
	// Subscription providers plan consumption
	SubscriptionProviders []SubscriptionProviderUsage
	// Chart/quota fields
	OrgQuota    model.Quota // may be nil if no quota defined
	DailyCost   int64       // today's org cost in org currency (microcents)
	MonthlyCost int64       // this month's org cost in org currency (microcents)
	YearlyCost  int64       // this year's org cost in org currency (microcents)
	Currency    string      // org currency
	ChartPerDay []ChartDataPoint
	// ChartCoveredPerDay is the value of the requests covered by a subscription,
	// stacked on ChartPerDay bar for bar.
	ChartCoveredPerDay  []ChartDataPoint
	ChartSharesPerModel []ChartShare
	ChartPerUser        []ChartDataPoint
	ChartPerProvider    []ChartDataPoint
	// PlanCoveredProviders holds the labels of ChartPerProvider billed by
	// subscription.
	PlanCoveredProviders map[string]bool
	// Consommation (en tokens) des requêtes couvertes par un abonnement, par utilisateur.
	// Séparé des graphiques de coût car le forfait est un coût fixe, pas marginal.
	ChartSubTokensPerUser []ChartDataPoint
	// Energy estimation
	TotalEnergyWh    float64 // sum of midpoint estimates (0 if all unknown)
	TotalCO2GramsMid float64 // sum of CO₂ midpoints (world average, grams)
}

type VirtualModelsPageVModel struct {
	common.AppLayoutVModel
	Org model.Organization
	// SharedPluginNodes are the plugin nodes several pipelines of the
	// organization place (#303).
	SharedPluginNodes []model.SharedPluginPlacement
	VirtualModels     []model.VirtualModel
	// Selected is the virtual model whose pipeline the right pane previews. The
	// screen is a master/detail, so it is never nil when VirtualModels is not
	// empty — the handler falls back to the first one.
	Selected model.VirtualModel
	// SelectedTeams are the teams granted the selected model.
	SelectedTeams []model.Team
	// SelectedStats is what the selected model's pipeline did over 30 days.
	SelectedStats common.PipelineStats
	BaseURL       string
	Success       string
	Error         string
}

type VirtualModelFormVModel struct {
	common.AppLayoutVModel
	Org          model.Organization
	VirtualModel model.VirtualModel
	IsNew        bool
	Name         string
	Description  string
	// Published is the state of the "Published on the API" switch.
	Published bool
	Error     string
}

type RolesPageVModel struct {
	common.AppLayoutVModel
	Org   model.Organization
	Roles []model.Role
	// Query filters the permission rows on their code, their label or the label
	// of their group.
	Query string
	// RoleID, when set, keeps only the permissions that role grants — the way to
	// audit one role in a matrix that shows them all.
	RoleID  string
	Success string
	// Error is the translated reason the last deletion was refused.
	Error string
}

// ModelGrantOption is a selectable model (LLM or virtual) for team model
// grants.
type ModelGrantOption struct {
	ID    string
	Kind  string // rbac.ModelKindLLM | rbac.ModelKindVirtual
	Label string
}

type RoleFormVModel struct {
	common.AppLayoutVModel
	Org      model.Organization
	Role     model.Role
	IsNew    bool
	Error    string
	Selected map[string]bool // permission code -> checked
}

// roleLabelFromMap uses only roles resolved in the invitation's organization,
// including explicitly mapped legacy builtin codes.
func roleLabelFromMap(ctx context.Context, names map[string]string, roleID string) string {
	if names != nil {
		if name, ok := names[roleID]; ok {
			return name
		}
	}
	return i18n.T(ctx, "org.invites.role_unavailable")
}

// BuiltinRoleLabel returns the label of a builtin role kind.
func BuiltinRoleLabel(ctx context.Context, kind string) string {
	switch kind {
	case model.BuiltinKindOwner:
		return i18n.T(ctx, "org.members.builtin_role.owner")
	case model.BuiltinKindAdmin:
		return i18n.T(ctx, "org.members.builtin_role.admin")
	default:
		return i18n.T(ctx, "org.members.builtin_role.user")
	}
}

// ProviderBundleImportVModel is the import of a provider bundle: the upload
// of the file, then the dry run of what it would change, to select from.
type ProviderBundleImportVModel struct {
	common.AppLayoutVModel
	Org model.Organization
	// Provider is the provider the models go to, nil when the import creates
	// a new provider.
	Provider model.Provider
	// Plan is nil until a bundle is uploaded.
	Plan *service.ProviderBundlePlan
	// Bundle is the uploaded bundle, posted again with the selection so that
	// the import is planned once more against the current state.
	Bundle string
	// Name is the name of the provider to create.
	Name  string
	Error string
	// Notice reports what the last apply did when it did not redirect, and
	// Failures the models the store refused.
	Notice   string
	Failures []string
	// OmittedHeaders names the credential-looking request headers the
	// bundle left out, to configure again on the provider.
	OmittedHeaders string
	// CatalogImport, when the bundle comes from the open model catalog, is
	// the catalog entry it was converted from (service.CatalogImport as
	// JSON), posted back with it so that the models written remember it.
	CatalogImport string
}

// CatalogImportVModel is the choice of a provider of the open model catalog
// to import from, before the dry run of the bundle it converts into.
type CatalogImportVModel struct {
	common.AppLayoutVModel
	Org model.Organization
	// Provider is the provider the models go to, nil when the import creates
	// a new provider.
	Provider model.Provider
	Catalog  *catalog.Catalog
	// Suggested is the catalog provider the existing provider most likely
	// is, listed first.
	Suggested string
	// Prefix is put before the proxy name of every model of the import:
	// the one most models of Provider share, or the one posted.
	Prefix string
	// PrefixFor is the catalog provider whose card posted Prefix, the only
	// card that shows it; empty when every card does.
	PrefixFor string
	Error     string
}

// UsagePerformance is the performance of the requests of a usage page: its
// figures over the period, their trend, and their breakdown by model and by
// provider (#267).
type UsagePerformance struct {
	// Each figure is shown when its read succeeded (TotalRead, SeriesRead,
	// ByModelRead, ByProviderRead): a failed read says so, never that there
	// was no traffic.
	Total          port.Performance
	TotalRead      bool
	SeriesRead     bool
	ByModelRead    bool
	ByProviderRead bool
	Series         common.PerformanceSeries
	ByModel        []PerformanceRow
	ByProvider     []PerformanceRow
}

// PerformanceRow is the performance of one model or provider.
type PerformanceRow struct {
	Name string
	port.Performance
}
