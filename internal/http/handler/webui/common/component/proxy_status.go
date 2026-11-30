package component

import (
	"context"
	"sync/atomic"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// ProxyStatusResolver returns the health the header shows in the context of
// an organization, and whether the viewer may see it.
type ProxyStatusResolver func(ctx context.Context, orgID model.OrgID) (ProxyStatus, bool)

var proxyStatusResolver atomic.Pointer[ProxyStatusResolver]

// SetProxyStatusResolver installs the resolver of the header's health badge.
// Set once, at startup: without one, the badge is not shown. It is a process
// global: a test installing one must not run in parallel with another that
// renders the layout, and must remove it once done.
func SetProxyStatusResolver(resolver ProxyStatusResolver) {
	if resolver == nil {
		proxyStatusResolver.Store(nil)
		return
	}
	proxyStatusResolver.Store(&resolver)
}

// headerProxyStatus returns the health the header shows and whether to show
// it: the one the page set, or the one of its organization.
func headerProxyStatus(ctx context.Context, vmodel AppLayoutVModel) (ProxyStatus, bool) {
	if vmodel.ProxyStatus != ProxyStatusUnknown {
		return vmodel.ProxyStatus, true
	}
	resolver := proxyStatusResolver.Load()
	if resolver == nil || vmodel.ContextOrgID == "" {
		return ProxyStatusUnknown, false
	}
	return (*resolver)(ctx, vmodel.ContextOrgID)
}

// ProxyStatusOf maps a provider health onto the header's status.
func ProxyStatusOf(state model.ProviderHealthState) ProxyStatus {
	switch state {
	case model.ProviderHealthOperational:
		return ProxyStatusOperational
	case model.ProviderHealthDegraded:
		return ProxyStatusDegraded
	case model.ProviderHealthDown:
		return ProxyStatusDown
	default:
		return ProxyStatusUnknown
	}
}
