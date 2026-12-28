package component

import (
	"context"
	"log/slog"
	"slices"

	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// modelTrial returns the button opening a conversation with m, a model of p,
// disabled with the reason when the gateway would refuse the user's requests.
// It reports false for a model that holds no conversation, and when the user's
// permissions cannot be read.
func modelTrial(ctx context.Context, org model.Organization, p model.Provider, m model.LLMModel) (common.TryModelButtonProps, bool) {
	if m.Kind() != model.ModelKindCompletion {
		return common.TryModelButtonProps{}, false
	}
	blocked := func(key string) (common.TryModelButtonProps, bool) {
		return common.TryModelButtonProps{Blocked: i18n.T(ctx, key)}, true
	}
	if !p.Active() {
		return blocked("common.try_model.provider_disabled")
	}
	if !m.Enabled() {
		return blocked("org.models.try.disabled")
	}
	if virtualModelsOnly(ctx) {
		return blocked("org.models.try.virtual_models_only")
	}
	if !m.Published() {
		return blocked("org.models.try.unpublished")
	}
	// A platform administrator visits organizations they are not in: the
	// gateway attributes a request to an organization of its caller only.
	if !slices.ContainsFunc(httpCtx.Memberships(ctx), func(m model.Membership) bool { return m.OrgID() == org.ID() }) {
		return blocked("org.models.try.not_member")
	}
	perms, err := httpCtx.ResolvePermissions(ctx, org.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not resolve permissions", slogx.Error(err), slog.String("orgID", string(org.ID())))
		return common.TryModelButtonProps{}, false
	}
	names := service.ListedModelNames(perms, "", org.Slug(), m.ProxyName(), string(m.ID()), rbac.ModelKindLLM)
	if len(names) == 0 {
		return blocked("org.models.try.no_access")
	}
	return common.TryModelButtonProps{Name: names[0].Name.String()}, true
}
