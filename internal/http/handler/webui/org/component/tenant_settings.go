package component

import (
	"context"
	"log/slog"

	"github.com/bornholm/go-x/slogx"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

// virtualModelsOnly reports whether the tenant exposes only its virtual
// models on the API, which takes every LLM model off it. It is a display
// hint: a settings read that fails shows the models as their own switch says.
func virtualModelsOnly(ctx context.Context) bool {
	settings, err := httpCtx.TenantSettings(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "could not read the tenant settings", slogx.Error(err))
		return false
	}
	return settings.VirtualModelsOnly
}
