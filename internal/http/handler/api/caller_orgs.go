package api

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authn"
)

// errNoCaller reports a request that names no organization and carries no
// user whose memberships could name one.
var errNoCaller = errors.New("no caller")

// callerScope is where the organizations an API caller reaches come from. The
// handlers of the API resolve it the same way (issue #338), and each keeps
// its own policy on top of it.
type callerScope struct {
	// tokenOrg is the organization the caller's token is in, empty for an
	// identity that names none. It is the only one an application has: its
	// shadow user is a member of nothing. It is the same source the proxy
	// reads (see XoloAuthExtractor).
	tokenOrg model.OrgID
	// team is the team the token is bound to, empty when it is bound to none
	// or when there is no token organization.
	team model.TeamID
	// memberships are the caller's memberships when there is no token
	// organization: an OIDC session, or a bearer token of an identity
	// provider. Such a principal with no membership reaches no organization,
	// and nothing binds it to one: its listings are empty.
	memberships []model.Membership
}

// requestOrg returns the organization a request of the caller to the proxy
// is attributed to (service.RequestOrgID), from what the proxy reads: the
// token's organization, else the first of the memberships the memberships
// middleware loaded. When that middleware could not load them, the proxy
// attributes the request to no organization, and so does requestOrg, even
// though the listing read them from the store.
func (s callerScope) requestOrg(ctx context.Context) model.OrgID {
	return service.RequestOrgID(s.tokenOrg, httpCtx.Memberships(ctx))
}

// orgIDs lists the organizations of the scope: the token's, else those of
// the memberships. A membership only holds an active organization; the
// token's is read by ID, active or not.
func (s callerScope) orgIDs() []model.OrgID {
	if s.tokenOrg != "" {
		return []model.OrgID{s.tokenOrg}
	}
	ids := make([]model.OrgID, 0, len(s.memberships))
	for _, m := range s.memberships {
		ids = append(ids, m.OrgID())
	}
	return ids
}

// resolveCallerScope reads the scope of the request's caller. It answers
// errNoCaller when the request has neither a token organization nor a user.
func (h *Handler) resolveCallerScope(ctx context.Context) (callerScope, error) {
	if authnUser := authn.OptionalContextUser(ctx); authnUser != nil && authnUser.OrgID != "" {
		return callerScope{
			tokenOrg: model.OrgID(authnUser.OrgID),
			team:     model.TeamID(authnUser.TeamID),
		}, nil
	}
	user := httpCtx.User(ctx)
	if user == nil {
		return callerScope{}, errors.WithStack(errNoCaller)
	}
	memberships, err := h.userMemberships(ctx, user.ID())
	if err != nil {
		return callerScope{}, err
	}
	return callerScope{memberships: memberships}, nil
}

// scopeErrorStatus classifies an error of resolveCallerScope for every
// handler alike: a request with no caller is unauthorized, any other error is
// logged and internal.
func scopeErrorStatus(ctx context.Context, err error) (int, string) {
	if errors.Is(err, errNoCaller) {
		return http.StatusUnauthorized, "unauthorized"
	}
	slog.ErrorContext(ctx, "could not resolve the caller's organizations", slogx.Error(err))
	return http.StatusInternalServerError, "internal server error"
}

// writeScopeError answers an error of resolveCallerScope.
func writeScopeError(ctx context.Context, w http.ResponseWriter, err error) {
	status, msg := scopeErrorStatus(ctx, err)
	writeError(w, status, msg)
}

// userMemberships returns the active memberships of the user in active
// organizations: those the memberships middleware loaded, else the store's.
func (h *Handler) userMemberships(ctx context.Context, userID model.UserID) ([]model.Membership, error) {
	if memberships := httpCtx.Memberships(ctx); memberships != nil {
		return memberships, nil
	}
	memberships, err := h.orgStore.GetUserMemberships(ctx, userID)
	if err != nil {
		return nil, errors.Wrap(err, "could not fetch user memberships")
	}
	return memberships, nil
}

// activeOrgs loads the organizations of ids, in order, and leaves out the
// missing and inactive ones: the proxy refuses a request to either. Any other
// store error is returned: read as a missing organization, it would answer a
// token, which has a single one, an empty list.
func (h *Handler) activeOrgs(ctx context.Context, ids []model.OrgID) ([]model.Organization, error) {
	orgs := make([]model.Organization, 0, len(ids))
	for _, id := range ids {
		org, err := h.orgStore.GetOrgByID(ctx, id)
		if errors.Is(err, port.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, errors.Wrapf(err, "could not get organization %s", id)
		}
		if !org.Active() {
			continue
		}
		orgs = append(orgs, org)
	}
	return orgs, nil
}
