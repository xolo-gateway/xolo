package context

import (
	"context"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

const keyTenantSettingsResolver contextKey = "tenant_settings_resolver"

// TenantSettingsResolverFunc reads the settings of the request tenant.
type TenantSettingsResolverFunc func(ctx context.Context) (model.TenantSettings, error)

// SetTenantSettingsResolver installs the reader of the request tenant's
// settings. They are read on demand: most requests never need them.
func SetTenantSettingsResolver(ctx context.Context, resolver TenantSettingsResolverFunc) context.Context {
	return context.WithValue(ctx, keyTenantSettingsResolver, resolver)
}

// TenantSettings returns the settings of the request tenant, the defaults
// when no resolver is installed (a context built outside an HTTP request).
func TenantSettings(ctx context.Context) (model.TenantSettings, error) {
	resolver, ok := ctx.Value(keyTenantSettingsResolver).(TenantSettingsResolverFunc)
	if !ok || resolver == nil {
		return model.TenantSettings{}, nil
	}
	return resolver(ctx)
}
