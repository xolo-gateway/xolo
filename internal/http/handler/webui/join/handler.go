package join

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/a-h/templ"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/common"
	commonComp "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/join/component"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authn/oidc"
)

type Handler struct {
	mux         *http.ServeMux
	invitations *service.InvitationService
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

func NewHandler(invitations *service.InvitationService) *Handler {
	h := &Handler{mux: http.NewServeMux(), invitations: invitations}
	h.mux.HandleFunc("GET /{tokenID}", h.getJoinPage)
	h.mux.HandleFunc("POST /{tokenID}", h.acceptInvite)
	return h
}

func (h *Handler) getJoinPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := httpCtx.User(ctx)
	var userID model.UserID
	if user != nil {
		userID = user.ID()
	}
	tokenID := r.PathValue("tokenID")
	view, err := h.invitations.Prepare(ctx, httpCtx.TenantID(ctx), model.InviteTokenID(tokenID), userID)
	if err != nil {
		common.WriteInvitationError(w, r, err)
		return
	}
	baseURL := httpCtx.BaseURL(ctx)
	loginURL := SignInURL(baseURL, tokenID)
	if view.LoginRequired {
		templ.Handler(component.JoinLogin(loginURL)).ServeHTTP(w, r)
		return
	}
	templ.Handler(component.JoinPage(component.JoinPageVModel{
		User: user, Org: view.Org, RoleName: view.Role.Name(), LoginURL: loginURL,
		AcceptURL:        baseURL.JoinPath("/join/" + tokenID).String(),
		DeclineURL:       baseURL.JoinPath("/no-org/invitations/" + tokenID + "/decline").String(),
		SwitchAccountURL: switchAccountURL(baseURL, tokenID),
	})).ServeHTTP(w, r)
}

func (h *Handler) acceptInvite(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := httpCtx.User(ctx)
	if user == nil {
		http.Redirect(w, r, SignInURL(httpCtx.BaseURL(ctx), r.PathValue("tokenID")), http.StatusSeeOther)
		return
	}
	result, err := h.invitations.Accept(ctx, httpCtx.TenantID(ctx), model.InviteTokenID(r.PathValue("tokenID")), user.ID())
	if err != nil {
		common.WriteInvitationError(w, r, err)
		return
	}
	names := make([]string, 0, len(result.Roles))
	destination := "/usage"
	for _, role := range result.Roles {
		names = append(names, role.Name())
		if role.Builtin() && (role.BuiltinKind() == model.BuiltinKindAdmin || role.BuiltinKind() == model.BuiltinKindOwner) {
			destination = "/orgs/" + result.Org.Slug() + "/usage"
		}
	}
	templ.Handler(component.JoinSuccess(component.JoinSuccessVModel{
		User: user, OrgName: result.Org.Name(), OrgSlug: result.Org.Slug(),
		RoleName: strings.Join(names, ", "), AlreadyMember: result.AlreadyMember, Destination: commonComp.LocalURL(r.Context(), destination),
	})).ServeHTTP(w, r)
}

// SignInURL is the login page of baseURL, told to come back to the invitation
// tokenID once the person is signed in.
func SignInURL(baseURL *url.URL, tokenID string) string {
	return withNext(baseURL.JoinPath("/auth/oidc/login"), invitationPath(baseURL, tokenID))
}

// switchAccountURL signs out, then signs in again and comes back to the
// invitation tokenID.
func switchAccountURL(baseURL *url.URL, tokenID string) string {
	return withNext(baseURL.JoinPath("/auth/oidc/logout"), invitationPath(baseURL, tokenID))
}

// invitationPath is the path of the invitation page as the browser sees it,
// base URL path included: the callback redirects to it as it is.
func invitationPath(baseURL *url.URL, tokenID string) string {
	path := baseURL.JoinPath("/join", tokenID).Path
	// JoinPath leaves the path relative when the base URL has none.
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return path
}

func withNext(u *url.URL, next string) string {
	u.RawQuery = url.Values{oidc.NextParam: {next}}.Encode()
	return u.String()
}

var _ http.Handler = (*Handler)(nil)
