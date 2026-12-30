package org

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/a-h/templ"
	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	webcommon "github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/org/component"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// resolveOrgAndApplication loads the organization designated by orgSlug and the
// application designated by appID, and asserts the application belongs to that
// organization.
//
// Every application handler goes through it. port.ApplicationStore.GetApplication
// is keyed by application id alone, so without this check the permission
// assertion on the URL org — which the caller legitimately holds — would be
// enough to reach an application of any other organization, and any other
// tenant. A mismatch is reported as ErrNotFound so callers answer 404 rather
// than confirming the application exists elsewhere.
func (h *Handler) resolveOrgAndApplication(ctx context.Context, orgSlug, appID string) (model.Organization, model.Application, error) {
	org, err := h.orgStore.GetOrgBySlug(ctx, httpCtx.TenantID(ctx), orgSlug)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	app, err := h.applicationStore.GetApplication(ctx, model.ApplicationID(appID))
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}

	if app.OrgID() != org.ID() {
		return nil, nil, errors.WithStack(port.ErrNotFound)
	}

	return org, app, nil
}

func (h *Handler) getApplicationsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")
	user := httpCtx.User(ctx)

	org, err := h.orgStore.GetOrgBySlug(ctx, httpCtx.TenantID(ctx), orgSlug)
	if err != nil {
		writeResourceLookupError(w, r, err)
		return
	}

	apps, err := h.applicationStore.QueryApplications(ctx, org.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not list applications", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	appRoles := make(map[model.ApplicationID][]model.Role, len(apps))
	tokenCounts := make(map[model.ApplicationID]int, len(apps))
	for _, app := range apps {
		roles, err := h.roleStore.ListApplicationRoles(ctx, app.ID())
		if err != nil {
			slog.ErrorContext(ctx, "could not list application roles", slogx.Error(err))
			webcommon.InternalError(w, r)
			return
		}
		appRoles[app.ID()] = roles

		// An application without a token cannot call anything, which the list is
		// the only place to notice — so the count is loaded here despite the extra
		// query per row, exactly as the roles above are.
		tokens, err := h.applicationStore.GetApplicationAuthTokens(ctx, app.ID())
		if err != nil {
			slog.ErrorContext(ctx, "could not list application auth tokens", slogx.Error(err))
			webcommon.InternalError(w, r)
			return
		}
		tokenCounts[app.ID()] = len(tokens)
	}

	vmodel := component.ApplicationsPageVModel{
		Org:         org,
		Apps:        apps,
		AppRoles:    appRoles,
		TokenCounts: tokenCounts,
		Stats:       h.applicationStats(ctx, org),
		Success:     r.URL.Query().Get("success"),
		AppLayoutVModel: common.AppLayoutVModel{
			User:         user,
			SelectedItem: "org-" + orgSlug + "-applications",
			Context:      common.ContextOrg,
			ContextName:  org.Name(),
			ContextSlug:  org.Slug(),
			ContextOrgID: org.ID(),
			Breadcrumbs: []common.BreadcrumbItem{
				{Label: org.Name(), Href: common.LocalURL(ctx, "/orgs/"+orgSlug+"/admin/")},
				{Label: i18n.T(ctx, "org.nav.applications"), Href: ""},
			},
		},
	}

	templ.Handler(component.ApplicationsPage(vmodel)).ServeHTTP(w, r)
}

func (h *Handler) getNewApplicationPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")

	org, err := h.orgStore.GetOrgBySlug(ctx, httpCtx.TenantID(ctx), orgSlug)
	if err != nil {
		writeResourceLookupError(w, r, err)
		return
	}

	orgRoles, err := h.roleStore.ListOrgRoles(ctx, org.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not list org roles", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	// Pre-select the builtin "member" role: it carries the model usage
	// permissions an application needs to call the proxy at all.
	assigned := map[model.RoleID]bool{}
	for _, role := range orgRoles {
		if role.BuiltinKind() == model.BuiltinKindMember {
			assigned[role.ID()] = true
		}
	}

	h.renderNewApplicationPage(w, r, org, orgRoles, nil, assigned, "")
}

// renderNewApplicationPage renders the creation form. draft holds what was
// submitted, nil on a first display, and formErr why it was refused.
func (h *Handler) renderNewApplicationPage(w http.ResponseWriter, r *http.Request, org model.Organization, orgRoles []model.Role, draft model.Application, assigned map[model.RoleID]bool, formErr string) {
	ctx := r.Context()
	orgSlug := org.Slug()

	teams, err := h.orgTeams(ctx, org.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not list teams", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	vmodel := component.ApplicationFormVModel{
		Org:             org,
		App:             draft,
		OrgRoles:        orgRoles,
		AssignedRoleIDs: assigned,
		Teams:           teams,
		IsNew:           true,
		Error:           formErr,
		AppLayoutVModel: common.AppLayoutVModel{
			User:         httpCtx.User(ctx),
			SelectedItem: "org-" + orgSlug + "-applications",
			Context:      common.ContextOrg,
			ContextName:  org.Name(),
			ContextSlug:  org.Slug(),
			ContextOrgID: org.ID(),
			Breadcrumbs: []common.BreadcrumbItem{
				{Label: org.Name(), Href: common.LocalURL(ctx, "/orgs/"+orgSlug+"/admin/")},
				{Label: i18n.T(ctx, "org.nav.applications"), Href: common.LocalURL(ctx, "/orgs/"+orgSlug+"/admin/applications")},
				{Label: i18n.T(ctx, "org.nav.applications_new"), Href: ""},
			},
		},
	}

	templ.Handler(component.ApplicationForm(vmodel), templ.WithStatus(formStatusCode(formErr))).ServeHTTP(w, r)
}

func (h *Handler) createApplication(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")

	if err := r.ParseForm(); err != nil {
		webcommon.InvalidForm(w, r)
		return
	}

	name := r.FormValue("name")
	description := r.FormValue("description")

	org, err := h.orgStore.GetOrgBySlug(ctx, httpCtx.TenantID(ctx), orgSlug)
	if err != nil {
		writeResourceLookupError(w, r, err)
		return
	}

	orgRoles, err := h.roleStore.ListOrgRoles(ctx, org.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not list org roles", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}
	selected := selectOrgRoleIDs(orgRoles, r.Form["roles"])

	app := model.NewApplication(org.ID(), name, description, true)
	refuse := func(msg string) {
		assigned := make(map[model.RoleID]bool, len(selected))
		for _, id := range selected {
			assigned[id] = true
		}
		h.renderNewApplicationPage(w, r, org, orgRoles, app, assigned, msg)
	}

	teamID, ok := h.selectedOrgTeam(w, r, org.ID(), refuse)
	if !ok {
		return
	}
	app.SetTeamID(teamID)
	if strings.TrimSpace(name) == "" {
		refuse(i18n.T(ctx, "org.errors.applications.name_required"))
		return
	}
	if err := h.applicationStore.CreateApplication(ctx, app); err != nil {
		if webcommon.RejectLocked(w, r, err) {
			return
		}
		slog.ErrorContext(ctx, "could not create application", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	if err := h.roleStore.SetApplicationRoles(ctx, app.ID(), selected); err != nil {
		if webcommon.RejectLocked(w, r, err) {
			return
		}
		slog.ErrorContext(ctx, "could not set application roles", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	http.Redirect(w, r, common.LocalURL(r.Context(), "/orgs/"+orgSlug+"/admin/applications?success=created"), http.StatusSeeOther)
}

// selectedOrgRoleIDs keeps only the submitted role IDs that actually belong to
// the organization, so a forged form can never grant a role from another org.
func (h *Handler) selectedOrgRoleIDs(ctx context.Context, orgID model.OrgID, raw []string) ([]model.RoleID, error) {
	orgRoles, err := h.roleStore.ListOrgRoles(ctx, orgID)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	return selectOrgRoleIDs(orgRoles, raw), nil
}

func selectOrgRoleIDs(orgRoles []model.Role, raw []string) []model.RoleID {
	valid := make(map[model.RoleID]struct{}, len(orgRoles))
	for _, role := range orgRoles {
		valid[role.ID()] = struct{}{}
	}

	var selected []model.RoleID
	for _, id := range raw {
		roleID := model.RoleID(id)
		if _, ok := valid[roleID]; !ok {
			continue
		}
		selected = append(selected, roleID)
	}

	return selected
}

func (h *Handler) getEditApplicationPage(w http.ResponseWriter, r *http.Request) {
	h.renderEditApplicationPage(w, r, "", "")
}

// renderEditApplicationPage renders the application form. createdToken carries
// the clear-text value of a key that was just created, and is the only moment
// it is ever displayed: stored keys are rendered masked, so a value not copied
// here cannot be recovered afterwards.
//
// formErr explains why a submitted change was refused.
func (h *Handler) renderEditApplicationPage(w http.ResponseWriter, r *http.Request, createdToken, formErr string) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")
	appID := r.PathValue("appID")
	user := httpCtx.User(ctx)

	org, app, err := h.resolveOrgAndApplication(ctx, orgSlug, appID)
	if err != nil {
		writeResourceLookupError(w, r, err)
		return
	}

	tokens, err := h.applicationStore.GetApplicationAuthTokens(ctx, app.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not list tokens", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	orgRoles, err := h.roleStore.ListOrgRoles(ctx, org.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not list org roles", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	appRoles, err := h.roleStore.ListApplicationRoles(ctx, app.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not list application roles", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	assigned := make(map[model.RoleID]bool, len(appRoles))
	for _, role := range appRoles {
		assigned[role.ID()] = true
	}

	// Load the application budget, if any, and precompute a short summary for
	// the edit form. The dedicated editor lives at /admin/applications/{appID}/quota;
	// the edit form shows the current value and links to it.
	//
	// A quota row missing (port.ErrNotFound) is the normal "no budget yet"
	// case and renders as such. Any other error means the store is failing:
	// we surface it on the form rather than silently rendering "no budget",
	// which would diverge from what the enforcer actually enforces.
	quota, err := h.quotaStore.GetQuota(ctx, model.QuotaScopeApplication, appID)
	quotaSummary, quotaLoadError := applicationBudgetSummary(ctx, quota, err)
	if quotaLoadError != "" {
		slog.ErrorContext(ctx, "could not load application budget for summary", slogx.Error(err))
	}
	quotaEditURL := common.BaseURLString(ctx, common.WithPath("/orgs/", orgSlug, "/admin/applications/", appID, "/quota"))

	teams, err := h.orgTeams(ctx, org.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not list teams", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	vmodel := component.ApplicationFormVModel{
		Org:             org,
		App:             app,
		Tokens:          tokens,
		CreatedToken:    createdToken,
		OrgRoles:        orgRoles,
		AssignedRoleIDs: assigned,
		Teams:           teams,
		IsNew:           false,
		Error:           formErr,
		QuotaSummary:    quotaSummary,
		QuotaEditURL:    quotaEditURL,
		QuotaLoadError:  quotaLoadError,
		AppLayoutVModel: common.AppLayoutVModel{
			User:         user,
			SelectedItem: "org-" + orgSlug + "-applications",
			Context:      common.ContextOrg,
			ContextName:  org.Name(),
			ContextSlug:  org.Slug(),
			ContextOrgID: org.ID(),
			Breadcrumbs: []common.BreadcrumbItem{
				{Label: org.Name(), Href: common.LocalURL(ctx, "/orgs/"+orgSlug+"/admin/")},
				{Label: i18n.T(ctx, "org.nav.applications"), Href: common.LocalURL(ctx, "/orgs/"+orgSlug+"/admin/applications")},
				{Label: app.Name(), Href: ""},
			},
		},
	}

	templ.Handler(component.ApplicationForm(vmodel), templ.WithStatus(formStatusCode(formErr))).ServeHTTP(w, r)
}

// applicationBudgetSummary renders a one-line description of a QuotaScopeApplication
// row, plus a banner text rendered on the form when the store returned an
// error other than port.ErrNotFound.
//
// The pair (summary, banner) is computed in one place so the call site does
// not duplicate the wording or risk rendering a stale "Aucun budget" on
// top of a "Budget indisponible" banner. The banner is empty on success and
// non-empty on store failure; callers check it with `if banner != ""` and
// pass it through to the template.
func applicationBudgetSummary(ctx context.Context, quota model.Quota, err error) (string, string) {
	if err != nil && !errors.Is(err, port.ErrNotFound) {
		// Empty summary: the operator would otherwise see "Budget indisponible"
		// twice (once as the summary, once as the banner). The banner alone
		// carries the diagnostic.
		return "", i18n.T(ctx, "org.flash.applications.budget_unavailable")
	}
	if quota == nil {
		return i18n.T(ctx, "org.flash.applications.no_budget"), ""
	}
	currency := quota.Currency()
	if currency == "" {
		currency = model.DefaultCurrency
	}
	parts := make([]string, 0, 3)
	if d := quota.DailyBudget(); d != nil {
		parts = append(parts, i18n.T(ctx, "org.flash.applications.budget_per_day", common.FormatCost(ctx, *d, currency)))
	}
	if m := quota.MonthlyBudget(); m != nil {
		parts = append(parts, i18n.T(ctx, "org.flash.applications.budget_per_month", common.FormatCost(ctx, *m, currency)))
	}
	if y := quota.YearlyBudget(); y != nil {
		parts = append(parts, i18n.T(ctx, "org.flash.applications.budget_per_year", common.FormatCost(ctx, *y, currency)))
	}
	if len(parts) == 0 {
		return i18n.T(ctx, "org.flash.applications.no_budget"), ""
	}
	return strings.Join(parts, "  +  "), ""
}

func (h *Handler) updateApplication(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")
	appID := r.PathValue("appID")

	if err := r.ParseForm(); err != nil {
		webcommon.InvalidForm(w, r)
		return
	}

	name := r.FormValue("name")
	description := r.FormValue("description")
	active := r.FormValue("active") == "on"

	org, app, err := h.resolveOrgAndApplication(ctx, orgSlug, appID)
	if err != nil {
		writeResourceLookupError(w, r, err)
		return
	}

	selected, err := h.selectedOrgRoleIDs(ctx, app.OrgID(), r.Form["roles"])
	if err != nil {
		slog.ErrorContext(ctx, "could not resolve selected roles", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	refuse := func(msg string) { h.renderEditApplicationPage(w, r, "", msg) }
	teamID, ok := h.selectedOrgTeam(w, r, app.OrgID(), refuse)
	if !ok {
		return
	}
	if strings.TrimSpace(name) == "" {
		refuse(i18n.T(ctx, "org.errors.applications.name_required"))
		return
	}
	updated := model.UpdateApplication(app,
		model.WithApplicationName(name),
		model.WithApplicationDescription(description),
		model.WithApplicationActive(active),
		model.WithApplicationTeamID(teamID),
	)

	// Binding the application to a team, or unbinding it, moves its budget
	// in or out of the allocation of the organization budget: checked in the
	// transaction that saves the binding.
	rebinds := (teamID == "") != (app.TeamID() == "") && h.teamStore != nil
	switch {
	case rebinds && h.budgetTx != nil:
		err = h.budgetTx.WithProvisioningTransaction(ctx, func(tx port.ProvisioningTx) error {
			if err := service.CheckApplicationBinding(ctx, tx, app.OrgID(), app.ID(), teamID); err != nil {
				return err
			}
			return tx.UpdateApplication(ctx, updated)
		})
		var violation *service.CascadeViolation
		if errors.As(err, &violation) {
			refuse(cascadeViolationMessage(ctx, violation, orgCurrency(org)))
			return
		}
	case rebinds:
		h.requireBudgetTransactions(w, r)
		return
	default:
		err = h.applicationStore.UpdateApplication(ctx, updated)
	}
	if err != nil {
		if webcommon.RejectLocked(w, r, err) {
			return
		}
		slog.ErrorContext(ctx, "could not update application", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	if err := h.roleStore.SetApplicationRoles(ctx, app.ID(), selected); err != nil {
		if webcommon.RejectLocked(w, r, err) {
			return
		}
		slog.ErrorContext(ctx, "could not set application roles", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	http.Redirect(w, r, common.LocalURL(r.Context(), "/orgs/"+orgSlug+"/admin/applications?success=saved"), http.StatusSeeOther)
}

func (h *Handler) deleteApplication(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")
	appID := r.PathValue("appID")

	if _, _, err := h.resolveOrgAndApplication(ctx, orgSlug, appID); err != nil {
		writeResourceLookupError(w, r, err)
		return
	}

	if err := h.applicationStore.DeleteApplication(ctx, model.ApplicationID(appID)); err != nil {
		if webcommon.RejectLocked(w, r, err) {
			return
		}
		slog.ErrorContext(ctx, "could not delete application", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	http.Redirect(w, r, common.LocalURL(r.Context(), "/orgs/"+orgSlug+"/admin/applications?success=deleted"), http.StatusSeeOther)
}

func (h *Handler) createApplicationToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")
	appID := r.PathValue("appID")

	if err := r.ParseForm(); err != nil {
		webcommon.InvalidForm(w, r)
		return
	}

	label := r.FormValue("label")
	expiryDays := r.FormValue("expiry")

	org, app, err := h.resolveOrgAndApplication(ctx, orgSlug, appID)
	if err != nil {
		writeResourceLookupError(w, r, err)
		return
	}

	if label == "" {
		h.renderEditApplicationPage(w, r, "", i18n.T(ctx, "org.errors.applications.token_label_required"))
		return
	}

	tokenValue := generateTokenValue()
	var expiresAt *time.Time
	if expiryDays != "" {
		days := 365
		if _, err := fmt.Sscanf(expiryDays, "%d", &days); err == nil {
			t := time.Now().Add(time.Duration(days) * 24 * time.Hour)
			expiresAt = &t
		}
	}

	token := model.NewApplicationAuthToken(app, org.ID(), label, tokenValue, expiresAt)
	if err := h.applicationStore.CreateApplicationAuthToken(ctx, token); err != nil {
		slog.ErrorContext(ctx, "could not create token", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	// The value is rendered straight into the response rather than carried by a
	// redirect: a query string would leak the key into access logs, browser
	// history and Referer headers.
	h.renderEditApplicationPage(w, r, tokenValue, "")
}

func (h *Handler) deleteApplicationToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")
	appID := r.PathValue("appID")
	tokenID := r.PathValue("tokenID")

	_, app, err := h.resolveOrgAndApplication(ctx, orgSlug, appID)
	if err != nil {
		writeResourceLookupError(w, r, err)
		return
	}

	// DeleteApplicationAuthToken deletes by token id alone, so the token has to
	// be tied back to the application of the URL before the call.
	tokens, err := h.applicationStore.GetApplicationAuthTokens(ctx, app.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not list tokens", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	owned := slices.ContainsFunc(tokens, func(t model.AuthToken) bool {
		return string(t.ID()) == tokenID
	})
	if !owned {
		webcommon.NotFound(w, r)
		return
	}

	if err := h.applicationStore.DeleteApplicationAuthToken(ctx, model.AuthTokenID(tokenID)); err != nil {
		slog.ErrorContext(ctx, "could not delete token", slogx.Error(err))
		webcommon.InternalError(w, r)
		return
	}

	http.Redirect(w, r, common.LocalURL(r.Context(), "/orgs/"+orgSlug+"/admin/applications/"+appID+"/edit?success=token-deleted"), http.StatusSeeOther)
}

func generateTokenValue() string {
	b := make([]byte, 32)
	rand.Read(b)
	return "xapp_" + hex.EncodeToString(b)
}

// orgTeams lists the teams of the organization, none when teams are not
// enabled.
func (h *Handler) orgTeams(ctx context.Context, orgID model.OrgID) ([]model.Team, error) {
	if h.teamStore == nil {
		return nil, nil
	}
	return h.teamStore.ListOrgTeams(ctx, orgID)
}

// selectedOrgTeam reads the team_id field of the form: empty, or a team of
// the organization, so that a forged form can never bind a team of another
// organization. Otherwise it answers, through refuse when the form is to blame,
// and returns false.
func (h *Handler) selectedOrgTeam(w http.ResponseWriter, r *http.Request, orgID model.OrgID, refuse func(msg string)) (model.TeamID, bool) {
	id := model.TeamID(r.FormValue("team_id"))
	if id == "" || h.teamStore == nil {
		return "", true
	}
	team, err := h.teamStore.GetTeamByID(r.Context(), id)
	if errors.Is(err, port.ErrNotFound) || (err == nil && team.OrgID() != orgID) {
		refuse(i18n.T(r.Context(), "org.errors.applications.team_not_found"))
		return "", false
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "could not load team", slogx.Error(err))
		webcommon.InternalError(w, r)
		return "", false
	}
	return team.ID(), true
}

// formStatusCode is the status of a rendered form: 422 when it comes back with
// the reason why it was refused.
func formStatusCode(formErr string) int {
	if formErr != "" {
		return http.StatusUnprocessableEntity
	}
	return http.StatusOK
}
