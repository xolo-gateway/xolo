package component

import (
	"context"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// providerHealthTone is the tone of a provider's health badge.
func providerHealthTone(state model.ProviderHealthState) common.Tone {
	switch state {
	case model.ProviderHealthOperational:
		return common.TonePositive
	case model.ProviderHealthDegraded:
		return common.ToneWarning
	case model.ProviderHealthDown:
		return common.ToneNegative
	default:
		return common.ToneNeutral
	}
}

// providerHealthLabel names a provider's health.
func providerHealthLabel(ctx context.Context, state model.ProviderHealthState) string {
	switch state {
	case model.ProviderHealthOperational:
		return i18n.T(ctx, "org.models.providers.health.operational")
	case model.ProviderHealthDegraded:
		return i18n.T(ctx, "org.models.providers.health.degraded")
	case model.ProviderHealthDown:
		return i18n.T(ctx, "org.models.providers.health.down")
	default:
		return i18n.T(ctx, "org.models.providers.health.unknown")
	}
}

// providerHealthDetail says what a provider's health was judged from.
func providerHealthDetail(ctx context.Context, stats ProviderStats, window time.Duration) string {
	return i18n.T(ctx, "org.models.providers.health.detail",
		common.FormatCount(ctx, stats.Calls), common.FormatCount(ctx, stats.Failures), common.FormatCount(ctx, int64(window/time.Minute)))
}

// errorRateTone colours an error rate: from 5 %, worth a look.
func errorRateTone(rate *float64) common.Tone {
	switch {
	case rate == nil:
		return common.ToneNeutral
	case *rate >= 0.5:
		return common.ToneNegative
	case *rate >= 0.05:
		return common.ToneWarning
	default:
		return common.ToneNeutral
	}
}
