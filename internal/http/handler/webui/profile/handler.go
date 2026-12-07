package profile

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/a-h/templ"
	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	"github.com/xolo-gateway/xolo/internal/crypto"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	webcommon "github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/profile/component"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authz"
	"github.com/xolo-gateway/xolo/internal/i18n"
	"github.com/xolo-gateway/xolo/internal/plugin"
)

type pluginManagerIface interface {
	// GrantUI returns the UI port of a plugin and a capability scoped to
	// grant, for one relayed request; see plugin.Manager.GrantUI.
	GrantUI(pluginName string, grant plugin.ScopeGrant) (uint32, string, func())
}

type Handler struct {
	mux               *http.ServeMux
	userStore         port.UserStore
	orgStore          port.OrgStore
	inviteStore       port.InviteStore
	invitationService *service.InvitationService
	personalVMStore   port.PersonalVirtualModelStore
	secretStore       port.SecretStore
	pluginManager     pluginManagerIface
	// teamStore enables the team pickers of tokens and personal virtual
	// models, see SetTeams.
	teamStore port.TeamStore
	// usageStore reads the figures of the personal models' pipelines, see
	// SetUsage.
	usageStore port.UsageStore
	// enrollment enables the enrollments page, see SetEnrollment.
	enrollment *service.EnrollmentService
}

// SetUsage gives the personal models page the figures of their pipelines.
func (h *Handler) SetUsage(usage port.UsageStore) {
	h.usageStore = usage
}

// SetTeams enables the team pickers of tokens and personal virtual models.
func (h *Handler) SetTeams(teams port.TeamStore) {
	h.teamStore = teams
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

func NewHandler(userStore port.UserStore, orgStore port.OrgStore, inviteStore port.InviteStore, invitationService *service.InvitationService, personalVMStore port.PersonalVirtualModelStore, secretStore port.SecretStore, pluginManager pluginManagerIface) *Handler {
	h := &Handler{
		mux:               http.NewServeMux(),
		userStore:         userStore,
		orgStore:          orgStore,
		inviteStore:       inviteStore,
		invitationService: invitationService,
		personalVMStore:   personalVMStore,
		secretStore:       secretStore,
		pluginManager:     pluginManager,
	}

	// Require authentication for all profile routes
	assertUser := authz.Middleware(http.HandlerFunc(h.getForbiddenPage), authz.OneOf(authz.Has(authz.RoleUser), authz.Has(authz.RoleAdmin)))

	h.mux.Handle("GET /", assertUser(http.HandlerFunc(h.getProfilePage)))
	h.mux.Handle("GET /tokens", assertUser(http.HandlerFunc(h.getTokensPage)))
	h.mux.Handle("POST /tokens", assertUser(http.HandlerFunc(h.createToken)))
	h.mux.Handle("DELETE /tokens/{tokenID}", assertUser(http.HandlerFunc(h.deleteToken)))
	h.mux.Handle("GET /invitations", assertUser(http.HandlerFunc(h.getInvitationsPage)))
	h.mux.Handle("GET /enrollments", assertUser(http.HandlerFunc(h.getEnrollmentsPage)))
	h.mux.Handle("POST /enrollments/acknowledge", assertUser(http.HandlerFunc(h.acknowledgeEnrollments)))
	h.mux.Handle("POST /enrollments/{orgID}/leave", assertUser(http.HandlerFunc(h.leaveEnrolledOrg)))
	// Plugin UI proxy (personal context — no org required)
	// Both GET and POST are registered explicitly to avoid a ServeMux conflict
	// with the "GET /" catch-all pattern.
	pluginUIHandler := assertUser(http.HandlerFunc(h.servePersonalPluginUI))
	h.mux.Handle("GET /plugins/{pluginName}/ui/{uiPath...}", pluginUIHandler)
	h.mux.Handle("POST /plugins/{pluginName}/ui/{uiPath...}", pluginUIHandler)
	// Personal virtual models
	h.mux.Handle("GET /personal-models", assertUser(http.HandlerFunc(h.getPersonalModelsPage)))
	h.mux.Handle("GET /personal-models/new", assertUser(http.HandlerFunc(h.getNewPersonalModelPage)))
	h.mux.Handle("POST /personal-models", assertUser(http.HandlerFunc(h.createPersonalModel)))
	h.mux.Handle("GET /personal-models/{vmID}/edit", assertUser(http.HandlerFunc(h.getEditPersonalModelPage)))
	h.mux.Handle("POST /personal-models/{vmID}/edit", assertUser(http.HandlerFunc(h.updatePersonalModel)))
	h.mux.Handle("DELETE /personal-models/{vmID}", assertUser(http.HandlerFunc(h.deletePersonalModel)))
	h.mux.Handle("GET /personal-models/{vmID}/pipeline", assertUser(http.HandlerFunc(h.getPersonalPipelineEditorPage)))

	return h
}

func (h *Handler) getProfilePage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := httpCtx.User(ctx)

	vmodel := component.ProfilePageVModel{
		User: user,
		AppLayoutVModel: common.AppLayoutVModel{
			User:         user,
			SelectedItem: "profile",
			Breadcrumbs: []common.BreadcrumbItem{
				{Label: i18n.T(ctx, "profile.breadcrumb.personal_space"), Href: "/usage"},
				{Label: i18n.T(ctx, "profile.breadcrumb.profile"), Href: ""},
			},
			Context: common.ContextPersonal,
		},
	}

	profilePage := component.ProfilePage(vmodel)
	templ.Handler(profilePage).ServeHTTP(w, r)
}

func (h *Handler) getTokensPage(w http.ResponseWriter, r *http.Request) {
	h.renderTokensPage(w, r, "")
}

// renderTokensPage renders the API keys page. createdToken carries the
// clear-text value of a key that was just created, and is the only moment it is
// ever displayed. It is passed in rather than read from the query string: a
// redirect would leak the key into access logs, browser history and Referer
// headers of every third party the page loads.
func (h *Handler) renderTokensPage(w http.ResponseWriter, r *http.Request, createdToken string) {
	ctx := r.Context()
	user := httpCtx.User(ctx)

	// Fetch user's auth tokens
	tokens, err := h.userStore.GetUserAuthTokens(ctx, user.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not fetch user auth tokens", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	// Fetch user's org memberships
	memberships, err := h.orgStore.GetUserMemberships(ctx, user.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not fetch user memberships", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	q := r.URL.Query()
	deletedToken := q.Get("token_deleted")
	tokenError := q.Get("error")
	// The dialog reopens only when the previous POST bounced back with an
	// error. On a successful create the clear-text token is rendered in a
	// page-level alert (see TokensPage), and opening the dialog on top of it
	// would dim the alert under the modal overlay — the user would have to
	// dismiss an empty form before they could copy the one-time key.
	openDialog := tokenError != ""

	teams, err := h.userTeams(ctx, user.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not list user teams", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	vmodel := component.TokensPageVModel{
		AuthTokens:     tokens,
		OrgMemberships: memberships,
		Teams:          teams,
		CreatedToken:   createdToken,
		DeletedToken:   deletedToken != "",
		Error:          tokenError,
		OpenDialog:     openDialog,
		FormLabel:      q.Get("label"),
		FormOrgID:      model.OrgID(q.Get("org_id")),
		FormExpiresAt:  q.Get("expires_at"),
		FormTeamID:     model.TeamID(q.Get("team_id")),
		AppLayoutVModel: common.AppLayoutVModel{
			User:         user,
			SelectedItem: "tokens",
			Breadcrumbs: []common.BreadcrumbItem{
				{Label: i18n.T(ctx, "profile.breadcrumb.personal_space"), Href: "/usage"},
				{Label: i18n.T(ctx, "profile.breadcrumb.profile"), Href: "/profile/"},
				{Label: i18n.T(ctx, "profile.breadcrumb.tokens"), Href: ""},
			},
			Context: common.ContextPersonal,
		},
	}

	templ.Handler(component.TokensPage(vmodel)).ServeHTTP(w, r)
}

func (h *Handler) createToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := httpCtx.User(ctx)

	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, redirectTokensWithForm(r, "invalid_form"), http.StatusSeeOther)
		return
	}

	label := strings.TrimSpace(r.FormValue("label"))
	if label == "" {
		http.Redirect(w, r, redirectTokensWithForm(r, "label_required"), http.StatusSeeOther)
		return
	}

	orgID := model.OrgID(strings.TrimSpace(r.FormValue("org_id")))
	if orgID == "" {
		http.Redirect(w, r, redirectTokensWithForm(r, "org_required"), http.StatusSeeOther)
		return
	}

	// Authorization: the AuthToken's OrgID is later used verbatim by the proxy
	// to resolve which models and quotas the bearer can reach. Without this
	// check any authenticated user could mint a key for any org they could
	// guess the ID of, and consume that organisation's budget.
	//
	// The IsMember check is a one-shot gate at creation time, not a
	// per-request re-validation. A user removed from the org after this
	// point keeps the token and its OrgID: FindAuthToken only checks the
	// expiry, and RemoveMember does not delete AuthToken rows (see
	// internal/adapter/gorm/user_store.go::FindAuthToken and
	// org_store.go::RemoveMember, and the "keeps its API tokens" comment
	// at http/middleware/authn/token/login.go:120). Closing that residual
	// window — revalidating membership on every authenticated request, or
	// deleting keys on RemoveMember — is a store- or middleware-level
	// change, not something this handler can solve.
	isMember, err := h.orgStore.IsMember(ctx, user.ID(), orgID)
	if err != nil {
		slog.ErrorContext(ctx, "could not verify org membership", slogx.Error(err), slog.String("org_id", string(orgID)))
		http.Redirect(w, r, redirectTokensWithForm(r, "org_lookup_failed"), http.StatusSeeOther)
		return
	}
	if !isMember {
		http.Redirect(w, r, redirectTokensWithForm(r, "org_not_member"), http.StatusSeeOther)
		return
	}

	var expiresAt *time.Time
	if expiresStr := r.FormValue("expires_at"); expiresStr != "" {
		t, err := time.Parse("2006-01-02", expiresStr)
		if err == nil {
			expiresAt = &t
		} else {
			// The optional date field used to be dropped silently: the user
			// would see a success page with no warning that the date they
			// typed was rejected, and the key would simply never expire.
			// Surface it instead so the round-tripped draft still contains
			// the rejected value (the user can fix the format and resubmit).
			http.Redirect(w, r, redirectTokensWithForm(r, "invalid_expires_at"), http.StatusSeeOther)
			return
		}
	}

	// The team, when one is picked, is one of the user's teams in the chosen
	// organization.
	var team component.TeamOption
	if teamID := model.TeamID(strings.TrimSpace(r.FormValue("team_id"))); teamID != "" {
		teams, err := h.userTeams(ctx, user.ID())
		if err != nil {
			slog.ErrorContext(ctx, "could not list user teams", slogx.Error(err))
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		var ok bool
		if team, ok = pickTeam(teams, teamID); !ok || team.OrgID != orgID {
			http.Redirect(w, r, redirectTokensWithForm(r, "team_not_in_org"), http.StatusSeeOther)
			return
		}
	}

	// Generate secure token
	tokenValue, err := crypto.GenerateSecureToken()
	if err != nil {
		slog.ErrorContext(ctx, "could not generate secure token", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	authToken := model.NewAuthToken(user, orgID, label, tokenValue, expiresAt)
	authToken.SetTeamID(team.TeamID)
	if err := h.userStore.CreateAuthToken(ctx, authToken); err != nil {
		slog.ErrorContext(ctx, "could not create auth token", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	h.renderTokensPage(w, r, tokenValue)
}

// redirectTokensWithForm builds a URL that sends the user back to the tokens
// page with their in-progress values preserved: a typed name and a chosen
// expiry should not be lost because the form bounced back for a missing
// organisation. The `error` query parameter carries the failure code that
// common/flash.templ translates into a user-facing message; the dialog
// reopens on its own as soon as `error` is set.
//
// `label`, `org_id` and `expires_at` are the trimmed values the handler
// actually validated; passing the raw `r.FormValue(...)` would round-trip
// a whitespace-padded draft that does not match what was checked. For
// `org_id` the visible effect is that the selectbox no longer finds the
// matching item to pre-select, so the user loses their previous choice
// without anything telling them why; for `expires_at` the browser silently
// drops a non-ISO date and the user lands on a blank field, again without
// a signal. The native <input type=date> normally cannot post padding, so
// this matters mostly for non-browser clients and for symmetry with the
// other two fields.
func redirectTokensWithForm(r *http.Request, errorCode string) string {
	q := url.Values{}
	q.Set("error", errorCode)
	q.Set("label", strings.TrimSpace(r.FormValue("label")))
	q.Set("expires_at", strings.TrimSpace(r.FormValue("expires_at")))
	q.Set("org_id", strings.TrimSpace(r.FormValue("org_id")))
	q.Set("team_id", strings.TrimSpace(r.FormValue("team_id")))
	return "/profile/tokens?" + q.Encode()
}

func (h *Handler) deleteToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := httpCtx.User(ctx)
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	tokenID := r.PathValue("tokenID")
	if tokenID == "" {
		http.Error(w, "Token ID is required", http.StatusBadRequest)
		return
	}

	// Verify the token belongs to the current user
	tokens, err := h.userStore.GetUserAuthTokens(ctx, user.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not fetch user auth tokens", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	// Check if token belongs to user
	found := false
	for _, token := range tokens {
		if string(token.ID()) == tokenID {
			found = true
			break
		}
	}

	if !found {
		http.Error(w, "Token not found", http.StatusNotFound)
		return
	}

	// Delete the token
	if err := h.userStore.DeleteAuthToken(ctx, model.AuthTokenID(tokenID)); err != nil {
		if errors.Is(err, port.ErrNotFound) {
			http.Error(w, "Token not found", http.StatusNotFound)
			return
		}
		slog.ErrorContext(ctx, "could not delete auth token", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	// Redirect back to tokens page
	http.Redirect(w, r, "/profile/tokens?token_deleted=1", http.StatusSeeOther)
}

func (h *Handler) getInvitationsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := httpCtx.User(ctx)

	invites, err := h.inviteStore.ListPendingInvitesForEmail(ctx, httpCtx.TenantID(ctx), user.Email())
	if err != nil {
		slog.ErrorContext(ctx, "could not fetch invitations", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	invites, names, err := webcommon.PrepareInvitationList(ctx, h.invitationService, httpCtx.TenantID(ctx), user.ID(), invites)
	if err != nil {
		webcommon.WriteInvitationError(w, r, err)
		return
	}
	vmodel := component.InvitationsPageVModel{
		RoleNames: names,
		Invites:   invites,
		AppLayoutVModel: common.AppLayoutVModel{
			User:         user,
			SelectedItem: "profile",
			Breadcrumbs: []common.BreadcrumbItem{
				{Label: i18n.T(ctx, "profile.breadcrumb.personal_space"), Href: "/usage"},
				{Label: i18n.T(ctx, "profile.breadcrumb.profile"), Href: "/profile/"},
				{Label: i18n.T(ctx, "profile.breadcrumb.invitations"), Href: ""},
			},
			Context: common.ContextPersonal,
		},
	}

	templ.Handler(component.InvitationsPage(vmodel)).ServeHTTP(w, r)
}

func (h *Handler) getForbiddenPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	vmodel := common.ErrorPageVModel{
		Message: i18n.T(ctx, "profile.forbidden.message"),
		Links: []common.LinkItem{
			{
				URL:   string(common.BaseURL(ctx, common.WithPath("/auth/oidc/logout"))),
				Label: i18n.T(ctx, "profile.forbidden.logout"),
			},
		},
	}

	forbiddenPage := common.ErrorPage(vmodel)

	w.WriteHeader(http.StatusForbidden)
	templ.Handler(forbiddenPage).ServeHTTP(w, r)
}

var _ http.Handler = &Handler{}
