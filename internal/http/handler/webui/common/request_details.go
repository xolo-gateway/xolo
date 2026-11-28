package common

import (
	"context"
	"log/slog"

	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
)

// RequestDetailsInput gathers what the details panel of a request shows
// besides the record itself: its trace and the name of its provider. The
// caller sets the level and, for the organization's view, the caller name;
// it has asserted the viewer may read the record.
//
// A missing trace or provider is not an error: the panel shows what is
// there, a record written before the traces existed included.
func RequestDetailsInput(ctx context.Context, usage port.UsageStore, providers port.ProviderStore, record model.UsageRecord) (component.RequestDetailsInput, error) {
	in := component.RequestDetailsInput{
		Record:          record,
		DisplayCost:     record.Cost(),
		DisplayCurrency: record.Currency(),
	}

	trace, err := usage.GetUsageTrace(ctx, record.ID())
	switch {
	case err == nil:
		in.Trace = trace
	case !errors.Is(err, port.ErrNotFound):
		return in, errors.WithStack(err)
	}

	in.ProviderName = providerName(ctx, providers, record.ProviderID())
	return in, nil
}

// ConvertRequestCost shows the cost of a request in currency, the one its log
// row is shown in, keeping the recorded amount for the panel to mention. The
// recorded amount stays when there is no rate to convert it with, as in the
// log.
func ConvertRequestCost(ctx context.Context, rates *service.ExchangeRateService, in *component.RequestDetailsInput, currency string) {
	if currency == "" {
		currency = model.DefaultCurrency
	}
	if in.Record == nil || rates == nil || currency == in.Record.Currency() {
		return
	}
	converted, err := rates.Convert(ctx, in.Record.Cost(), in.Record.Currency(), currency)
	if err != nil {
		return
	}
	in.DisplayCost, in.DisplayCurrency = converted, currency
}

// RequestFailureDetailsInput gathers what the details panel of a failed
// request shows besides the failure itself, which carries its own trace. The
// caller has asserted the viewer may read it.
func RequestFailureDetailsInput(ctx context.Context, providers port.ProviderStore, failure *model.RequestFailure) component.RequestDetailsInput {
	return component.RequestDetailsInput{
		Failure:      failure,
		ProviderName: providerName(ctx, providers, failure.ProviderID),
	}
}

// providerName names a provider, empty when it is unknown or gone.
func providerName(ctx context.Context, providers port.ProviderStore, id model.ProviderID) string {
	if id == "" {
		return ""
	}
	provider, err := providers.GetProviderByID(ctx, id)
	switch {
	case err == nil:
		return provider.Name()
	case !errors.Is(err, port.ErrNotFound):
		slog.WarnContext(ctx, "could not load the provider of a request", slogx.Error(err), slog.String("providerID", string(id)))
	}
	return ""
}
