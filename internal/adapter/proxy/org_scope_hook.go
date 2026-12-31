package proxy

import (
	"context"
	"slices"
	"strings"

	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	authn "github.com/xolo-gateway/xolo/internal/http/middleware/authn"
)

// metaNamedOrg marks a request whose organization comes from the name of its
// model: PopulateMetaFromContext then leaves it alone.
const metaNamedOrg = "namedOrg"

// OrgScopeHook attributes a request to the organization its model name
// designates, "<org>/<model>", when the caller's identity names none: a
// session of the web UI, or a bearer token of an identity provider. Such a
// caller reaches every organization it is a member of, and the model listing
// shows it their models. Attributed to its first membership like the requests
// that name no organization (see service.RequestOrgID), a request to a model
// of another one would be answered as naming an unknown model.
//
// When the memberships of such a caller could not be read, the request is
// refused: attributed to no organization, it would escape its budgets.
//
// A Xolo token keeps its own organization, whatever the model: it was issued
// for that one.
type OrgScopeHook struct {
	orgStore port.OrgStore
}

func NewOrgScopeHook(orgStore port.OrgStore) *OrgScopeHook {
	return &OrgScopeHook{orgStore: orgStore}
}

func (h *OrgScopeHook) Name() string { return "xolo.org-scope" }

// Priority runs the hook before all the others, which read the organization of
// the request: hooks of equal priority run in no set order.
func (h *OrgScopeHook) Priority() int { return -1 }

// PreRequest implements proxy.PreRequestHook.
func (h *OrgScopeHook) PreRequest(ctx context.Context, req *genaiProxy.ProxyRequest) (*genaiProxy.HookResult, error) {
	if user := authn.OptionalContextUser(ctx); user != nil && user.OrgID != "" {
		return nil, nil
	}
	if httpCtx.MembershipsError(ctx) != nil {
		// Logged by the memberships middleware.
		return nil, genaiProxy.NewInternalError("the organizations of the caller could not be read")
	}
	memberships := httpCtx.Memberships(ctx)
	// With a single organization, there is nothing to choose.
	if len(memberships) < 2 {
		return nil, nil
	}
	slug, _, qualified := strings.Cut(req.Model, "/")
	// "~" is the prefix of the personal models, which name no organization.
	if !qualified || slug == "" || slug == "~" {
		return nil, nil
	}
	org, err := h.orgStore.GetOrgBySlug(ctx, httpCtx.TenantID(ctx), slug)
	if errors.Is(err, port.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}
	// An organization the caller is not in is left to the router, which
	// answers as for an unknown model.
	if !slices.ContainsFunc(memberships, func(m model.Membership) bool { return m.OrgID() == org.ID() }) {
		return nil, nil
	}
	PopulateMetaFromContext(ctx, req.Metadata)
	req.Metadata[MetaOrgID] = string(org.ID())
	req.Metadata[metaNamedOrg] = true
	return nil, nil
}

var _ genaiProxy.PreRequestHook = &OrgScopeHook{}
