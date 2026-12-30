package service

import (
	"context"
	stderrors "errors"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/catalog"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// catalogValue is one value the catalog gives a model, which following it
// keeps up to date: a price or a window on its own, so that the operator's
// change of one leaves the others followed. Group is the bundle field the
// import writes it with.
type catalogValue struct {
	name  string
	group string
	get   func(m model.ProviderBundleModel) any
	set   func(dst *model.ProviderBundleModel, src model.ProviderBundleModel)
}

// wholeField is a bundle field followed as one value.
func wholeField(name string) catalogValue {
	f := bundleField(name)
	return catalogValue{name: name, group: name, get: f.get, set: f.set}
}

// catalogValues are the values following the catalog keeps up to date, named
// after their model form field when they are one. The proxy name, the enabled
// flag, the token limit and the extra body are the operator's alone.
var catalogValues = []catalogValue{
	wholeField(BundleFieldDescription),
	wholeField(BundleFieldKind),
	{"prompt_cost", BundleFieldPrices,
		func(m model.ProviderBundleModel) any { return model.PricePerMillion(storedPrices(m.Prices)[0]) },
		func(d *model.ProviderBundleModel, s model.ProviderBundleModel) { d.Prices.Input = s.Prices.Input }},
	{"cached_prompt_cost", BundleFieldPrices,
		func(m model.ProviderBundleModel) any { return model.PricePerMillion(storedPrices(m.Prices)[1]) },
		func(d *model.ProviderBundleModel, s model.ProviderBundleModel) {
			d.Prices.CachedInput = s.Prices.CachedInput
		}},
	{"cache_write_prompt_cost", BundleFieldPrices,
		func(m model.ProviderBundleModel) any { return model.PricePerMillion(storedPrices(m.Prices)[3]) },
		func(d *model.ProviderBundleModel, s model.ProviderBundleModel) {
			d.Prices.CacheWrite = s.Prices.CacheWrite
		}},
	{"completion_cost", BundleFieldPrices,
		func(m model.ProviderBundleModel) any { return model.PricePerMillion(storedPrices(m.Prices)[2]) },
		func(d *model.ProviderBundleModel, s model.ProviderBundleModel) { d.Prices.Output = s.Prices.Output }},
	{"context_window", BundleFieldWindows,
		func(m model.ProviderBundleModel) any { return m.ContextWindow },
		func(d *model.ProviderBundleModel, s model.ProviderBundleModel) { d.ContextWindow = s.ContextWindow }},
	{"output_window", BundleFieldWindows,
		func(m model.ProviderBundleModel) any { return m.OutputWindow },
		func(d *model.ProviderBundleModel, s model.ProviderBundleModel) { d.OutputWindow = s.OutputWindow }},
	wholeField(BundleFieldActiveParams),
	// The throughputs are read in the order of the energy scenarios they feed,
	// as the model form shows them, whatever the order they were saved in.
	throughputValue("tokens_per_sec_low", true),
	throughputValue("tokens_per_sec_high", false),
	wholeField(BundleFieldCapabilities),
	wholeField(BundleFieldAPI),
}

func orderedThroughputs(m model.ProviderBundleModel) (low, high float64) {
	return model.OrderThroughputs(m.TokensPerSecLow, m.TokensPerSecHigh)
}

// throughputValue is the catalog value of one throughput bound: the max,
// TokensPerSecLow, when isMax is true, else the min, TokensPerSecHigh. Writing
// it keeps the other bound, unless the written one would cross it: the pair
// would then be saved swapped, the written value in the other energy
// scenario, so the catalog's pair is written whole.
func throughputValue(name string, isMax bool) catalogValue {
	return catalogValue{name, BundleFieldThroughput,
		func(m model.ProviderBundleModel) any {
			low, high := orderedThroughputs(m)
			if isMax {
				return low
			}
			return high
		},
		func(d *model.ProviderBundleModel, s model.ProviderBundleModel) {
			low, high := orderedThroughputs(*d)
			catalogLow, catalogHigh := orderedThroughputs(s)
			if isMax {
				low = catalogLow
			} else {
				high = catalogHigh
			}
			if low > 0 && high > 0 && low < high {
				low, high = catalogLow, catalogHigh
			}
			d.TokensPerSecLow, d.TokensPerSecHigh = low, high
		}}
}

// keepChangedThroughputs drops from take, the values following the catalog
// writes to current, a throughput bound that would cross the other bound,
// which the operator changed: written, it would replace the operator's value.
// It returns the values to write and the ones dropped.
func keepChangedThroughputs(take []string, current, applied model.ProviderBundleModel) ([]string, []string) {
	written := current
	for _, name := range take {
		v, _ := lookupCatalogValue(name)
		v.set(&written, applied)
	}
	var kept, dropped []string
	for _, name := range take {
		other := map[string]string{"tokens_per_sec_low": "tokens_per_sec_high", "tokens_per_sec_high": "tokens_per_sec_low"}[name]
		if other != "" && !slices.Contains(take, other) {
			if v, _ := lookupCatalogValue(other); !v.same(written, current) {
				dropped = append(dropped, name)
				continue
			}
		}
		kept = append(kept, name)
	}
	return kept, dropped
}

func lookupCatalogValue(name string) (catalogValue, bool) {
	for _, v := range catalogValues {
		if v.name == name {
			return v, true
		}
	}
	return catalogValue{}, false
}

func (v catalogValue) same(a, b model.ProviderBundleModel) bool {
	return reflect.DeepEqual(v.get(a), v.get(b))
}

func bundleField(name string) bundleModelField {
	for _, f := range bundleModelFields {
		if f.name == name {
			return f
		}
	}
	panic("service: unknown bundle field " + name)
}

// CatalogImport is the catalog entry the bundle of an import was converted
// from: the catalog import posts it back with the bundle, so that the models
// the import writes remember the release they come from.
type CatalogImport struct {
	// Provider is the catalog provider, Version the release.
	Provider string `json:"provider"`
	Version  string `json:"version"`
	// Currency is the currency of Models' prices, the catalog provider's.
	Currency string `json:"currency"`
	// Models are the bundle's models as the release gave them, before any
	// currency conversion.
	Models []model.ProviderBundleModel `json:"models"`
	// Estimated names, per RealModel, the model form fields the catalog
	// estimates.
	Estimated map[string][]string `json:"estimated,omitempty"`
}

// NewCatalogImport describes the catalog provider catalogProvider of the
// release version, converted into tb.
func NewCatalogImport(catalogProvider, version string, tb catalog.TargetBundle) CatalogImport {
	return CatalogImport{
		Provider:  catalogProvider,
		Version:   version,
		Currency:  tb.Bundle.Provider.Currency,
		Models:    slices.Clone(tb.Bundle.Models),
		Estimated: tb.Estimated,
	}
}

// Origin is the origin of a model imported with the values applied, in the
// provider's currency, of the catalog model raw.
func (ci CatalogImport) Origin(raw, applied model.ProviderBundleModel) model.CatalogOrigin {
	return model.CatalogOrigin{
		Provider:  ci.Provider,
		Model:     raw.RealModel,
		Version:   ci.Version,
		Currency:  ci.Currency,
		Catalog:   raw,
		Applied:   applied,
		Estimated: ci.Estimated[raw.RealModel],
	}
}

// RecordCatalogOrigins records the origin of the models an import of ci
// wrote, as planned by plan and applied with sel into result: the models it
// created, the ones it updated, and the ones it found unchanged. A model it
// failed to write, or the operator left out, gets none. An origin the store
// fails to record leaves that model out of following, not the others: the
// failures are returned together.
func RecordCatalogOrigins(ctx context.Context, store port.ProviderStore, origins port.CatalogOriginStore, ci CatalogImport, plan ProviderBundlePlan, sel BundleSelection, result BundleApplyResult) error {
	if result.Provider == nil {
		return nil
	}
	models, err := store.ListLLMModels(ctx, result.Provider.OrgID())
	if err != nil {
		return errors.WithStack(err)
	}
	failed := map[int]bool{}
	for _, f := range result.Failed {
		failed[f.Index] = true
	}
	var errs []error
	for _, mp := range plan.Models {
		i := slices.IndexFunc(ci.Models, func(bm model.ProviderBundleModel) bool { return bm.RealModel == mp.Model.RealModel })
		if i < 0 || failed[mp.Index] {
			continue
		}
		var id model.LLMModelID
		switch mp.Action {
		case BundleModelCreate:
			if !sel.Models[mp.Index] {
				continue
			}
			j := slices.IndexFunc(models, func(m model.LLMModel) bool {
				return m.ProviderID() == result.Provider.ID() && m.ProxyName() == mp.Model.ProxyName && m.RealModel() == mp.Model.RealModel
			})
			if j < 0 {
				continue
			}
			id = models[j].ID()
		case BundleModelUpdate:
			if len(sel.Fields[mp.Index]) == 0 {
				continue
			}
			id = mp.Existing.ID()
		case BundleModelUnchanged:
			id = mp.Existing.ID()
		default:
			continue
		}
		origin := ci.Origin(ci.Models[i], mp.Model)
		if err := origins.SaveCatalogOrigin(ctx, id, &origin); err != nil {
			errs = append(errs, errors.Wrapf(err, "model %s", mp.Model.ProxyName))
		}
	}
	return stderrors.Join(errs...)
}

// CatalogDivergence is a value of a model that differs from its catalog
// value: the operator changed it, or the catalog changed it and the model
// could not take it. Catalog is the catalog's value, in the provider's
// currency.
type CatalogDivergence struct {
	Field   string
	Current string
	Catalog string
	// Also names the other throughput that taking this one writes too, empty
	// when there is none: a throughput that would cross the other one takes
	// the catalog's pair. AlsoCatalog is the value written, "0" when the
	// catalog gives none.
	Also        string
	AlsoCatalog string
}

// CatalogDivergences lists the values of m that differ from the catalog
// values recorded in origin, each named as AcceptCatalogValue takes it.
func CatalogDivergences(m model.LLMModel, origin model.CatalogOrigin) []CatalogDivergence {
	current := model.BundleModelOf(m)
	var divergences []CatalogDivergence
	for _, v := range catalogValues {
		if v.same(current, origin.Applied) {
			continue
		}
		d := CatalogDivergence{Field: v.name, Current: displayValue(v.get(current)), Catalog: displayValue(v.get(origin.Applied))}
		d.Also, d.AlsoCatalog = otherThroughputTaken(v, current, origin.Applied)
		divergences = append(divergences, d)
	}
	return divergences
}

// otherThroughputTaken is the other throughput, and its value, that taking
// the catalog's value v from applied writes to current too; empty when v is
// no throughput or writes it alone. Only the throughputs are compared: the
// getter of another value can read differently without being written, as a
// cached price equal to the input price reads as none.
func otherThroughputTaken(v catalogValue, current, applied model.ProviderBundleModel) (string, string) {
	if v.group != BundleFieldThroughput {
		return "", ""
	}
	taken := current
	v.set(&taken, applied)
	for _, w := range catalogValues {
		if w.group == BundleFieldThroughput && w.name != v.name && !w.same(taken, current) {
			return w.name, displayValue(w.get(taken))
		}
	}
	return "", ""
}

// CatalogEstimated reports whether the model form field formField of m holds
// the catalog's estimate: the catalog estimates it, and the operator did not
// change it.
func CatalogEstimated(m model.LLMModel, origin model.CatalogOrigin, formField string) bool {
	if !slices.Contains(origin.Estimated, formField) {
		return false
	}
	v, ok := lookupCatalogValue(formField)
	return ok && v.same(model.BundleModelOf(m), origin.Applied)
}

// AcceptCatalogValue writes the catalog value named value, as
// CatalogDivergences names it, to the model m, which has the origin origin,
// through the bundle import: the same checks apply as to an import, the kind
// served by the API among them. The model's other values, even of the same
// bundle field, are kept. It returns ErrInvalid when the value is not one the
// catalog gives, or when the import refuses it.
func AcceptCatalogValue(ctx context.Context, store port.ProviderStore, p model.Provider, m model.LLMModel, origin model.CatalogOrigin, field string) error {
	if _, ok := lookupCatalogValue(field); !ok {
		return errors.Wrapf(port.ErrInvalid, "%q is no value of the catalog", field)
	}
	result, err := applyCatalogFields(ctx, store, p, []catalogFieldWrite{{model: m, values: origin.Applied, fields: []string{field}}})
	if err != nil {
		return err
	}
	if len(result.Failed) > 0 {
		return result.Failed[0].Err
	}
	if len(result.Skipped) > 0 {
		return errors.Wrapf(port.ErrInvalid, "the catalog value of %q cannot be applied", field)
	}
	return nil
}

// catalogFieldWrite is the catalog values, named in fields, to write to
// model, and the enabled flag to give it when enabled is set.
type catalogFieldWrite struct {
	model   model.LLMModel
	values  model.ProviderBundleModel
	fields  []string
	enabled *bool
}

// applyCatalogFields writes the given values of each model of p through the
// bundle import, so that the projections, the audit and the event feed see
// them and the import's checks apply. The models keep their names: no write
// renames one.
func applyCatalogFields(ctx context.Context, store port.ProviderStore, p model.Provider, writes []catalogFieldWrite) (BundleApplyResult, error) {
	models, err := store.ListLLMModels(ctx, p.OrgID())
	if err != nil {
		return BundleApplyResult{}, errors.WithStack(err)
	}
	// The provider's own settings: the plan offers no change of them.
	bundle := model.NewProviderBundle(p, nil, false, time.Now())
	sel := BundleSelection{Fields: map[int]map[string]bool{}}
	for _, w := range writes {
		bm := model.BundleModelOf(w.model)
		fields := map[string]bool{}
		for _, name := range w.fields {
			v, _ := lookupCatalogValue(name)
			v.set(&bm, w.values)
			fields[v.group] = true
		}
		if w.enabled != nil {
			bm.Enabled = *w.enabled
			fields[BundleFieldEnabled] = true
		}
		sel.Fields[len(bundle.Models)] = fields
		bundle.Models = append(bundle.Models, bm)
	}
	plan := PlanProviderBundleImportWith(bundle, p, models, keptNames{}, &sel)
	return ApplyProviderBundle(ctx, store, plan, sel, nil)
}

// keptNames refuses every name: following the catalog renames no model, and
// creates none.
type keptNames struct{}

func (keptNames) Conflict(string) string { return "following the catalog renames no model" }
func (keptNames) Declare(string)         {}
func (keptNames) Release(string)         {}

// CatalogFollower keeps the models imported from the open model catalog up
// to date with its releases: a value a newer release changes is written to
// the models that still hold the previous one, while a value the operator
// changed is kept, and offered in the model form. With WithCatalogRemoval, a
// model whose offering a release no longer lists is disabled, then removed.
type CatalogFollower struct {
	providers port.ProviderStore
	origins   port.CatalogOriginStore
	rates     CurrencyConverter
	removal   *catalogRemoval
	// mu runs one follow at a time.
	mu sync.Mutex
}

// catalogRemoval is how following the catalog treats a model whose offering
// is gone: disabled at the first release without it, removed after
// `after` consecutive releases without it (never when after is 0), unless
// refs finds something still referencing it.
type catalogRemoval struct {
	after int
	refs  LLMModelReferenceFinder
}

// CatalogFollowerOption configures a CatalogFollower.
type CatalogFollowerOption func(*CatalogFollower)

// WithCatalogRemoval has following the catalog disable a model whose offering
// a release no longer lists, while the release still has the provider, and
// remove it once `after` consecutive releases confirm it is gone. after 0
// only disables it. A model refs finds referenced is disabled but kept. A
// model the offering comes back to is enabled again when following the
// catalog is what disabled it.
func WithCatalogRemoval(after int, refs LLMModelReferenceFinder) CatalogFollowerOption {
	return func(f *CatalogFollower) {
		f.removal = &catalogRemoval{after: max(after, 0), refs: refs}
	}
}

// NewCatalogFollower follows the catalog for the models of providers, whose
// origins are in origins. rates converts the catalog prices into the
// currency of a provider billing in another; nil leaves such providers as
// they are.
func NewCatalogFollower(providers port.ProviderStore, origins port.CatalogOriginStore, rates CurrencyConverter, opts ...CatalogFollowerOption) *CatalogFollower {
	f := &CatalogFollower{providers: providers, origins: origins, rates: rates}
	for _, opt := range opts {
		opt(f)
	}
	return f
}

// CatalogFollowReport counts what following a release did.
type CatalogFollowReport struct {
	// Models counts the models compared with the release.
	Models int
	// Updated counts the models a catalog change was written to, Fields the
	// fields written.
	Updated int
	Fields  int
	// Kept counts the catalog changes left out because the operator changed
	// the value, or because the import refused them.
	Kept int
	// Failed counts the models the store refused to write: they are
	// compared with the release again next time.
	Failed int
	// Disabled counts the models disabled because the release no longer
	// lists their offering, Enabled the ones enabled again as it came back,
	// Removed the ones removed after enough releases without it.
	Disabled int
	Enabled  int
	Removed  int
	// Referenced counts the models due for removal kept because something
	// still references them.
	Referenced int
}

// changed reports whether following the release changed or kept anything.
func (r CatalogFollowReport) changed() bool {
	return r.Updated > 0 || r.Kept > 0 || r.Failed > 0 || r.Disabled > 0 || r.Enabled > 0 || r.Removed > 0 || r.Referenced > 0
}

// Follow compares the models imported from an older release than c with c.
// For each field the catalog gives, a model whose value is still the one it
// was imported with takes the new catalog value; one the operator changed
// keeps its own. A model whose provider the release no longer has is left as
// it is, and so is one whose offering is gone, unless WithCatalogRemoval
// says otherwise. Following is idempotent: it can run on every replica, and
// again on the same release.
//
// It returns the report of what it did even when it fails: a provider it
// could not follow, for want of an exchange rate or of the store, does not
// keep the others from following.
//
// It reads the models before writing them: an edit saved in between is
// overwritten by the bundle import's write of the whole model.
func (f *CatalogFollower) Follow(ctx context.Context, c *catalog.Catalog) (CatalogFollowReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var report CatalogFollowReport
	tracked, err := f.origins.ListCatalogTrackedModels(ctx)
	if err != nil {
		return report, errors.WithStack(err)
	}
	// The models to follow, per provider and catalog provider, in order.
	type group struct {
		provider        model.ProviderID
		catalogProvider string
	}
	var order []group
	groups := map[group][]model.CatalogTrackedModel{}
	for _, t := range tracked {
		if t.Origin.Version == c.Version {
			continue
		}
		g := group{t.ProviderID, t.Origin.Provider}
		if _, ok := groups[g]; !ok {
			order = append(order, g)
		}
		groups[g] = append(groups[g], t)
	}
	// One provider's failure leaves the others to follow; the failures are
	// returned together, for the caller to try again soon.
	var errs []error
	for _, g := range order {
		if err := f.followGroup(ctx, c, g.provider, g.catalogProvider, groups[g], &report); err != nil {
			errs = append(errs, errors.Wrapf(err, "provider %s, catalog provider %s", g.provider, g.catalogProvider))
		}
	}
	return report, stderrors.Join(errs...)
}

// Run follows the releases source serves until ctx is done: it fetches the
// release every interval, a minute at least, and follows it. While no release
// can be read, it fetches again after a minute. A follow that fails is tried
// again on the release already read, after a minute, then twice as long at
// each failure, up to the interval.
func (f *CatalogFollower) Run(ctx context.Context, source *catalog.Source, interval time.Duration) {
	interval = max(interval, time.Minute)
	retry := time.Minute
	var fetched time.Time
	for {
		if fetched.IsZero() || time.Since(fetched) >= interval {
			source.Refresh(ctx)
			fetched = time.Now()
		}
		wait := time.Until(fetched.Add(interval))
		c, err := source.Catalog(ctx)
		if err != nil {
			fetched, wait = time.Time{}, time.Minute
		} else {
			report, err := f.Follow(ctx, c)
			if err != nil {
				wait = min(wait, retry)
				retry = min(retry*2, interval)
				slog.WarnContext(ctx, "could not follow the model catalog", slog.String("version", c.Version), slogx.Error(err))
			} else {
				retry = time.Minute
			}
			if report.changed() {
				slog.InfoContext(ctx, "followed the model catalog", slog.String("version", c.Version),
					slog.Int("models", report.Models), slog.Int("updated", report.Updated), slog.Int("fields", report.Fields),
					slog.Int("kept", report.Kept), slog.Int("failed", report.Failed),
					slog.Int("disabled", report.Disabled), slog.Int("enabled", report.Enabled),
					slog.Int("removed", report.Removed), slog.Int("referenced", report.Referenced))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (f *CatalogFollower) followGroup(ctx context.Context, c *catalog.Catalog, providerID model.ProviderID, catalogProvider string, tracked []model.CatalogTrackedModel, report *CatalogFollowReport) error {
	p, err := f.providers.GetProviderByID(ctx, providerID)
	if errors.Is(err, port.ErrNotFound) {
		return nil
	}
	if err != nil {
		return errors.WithStack(err)
	}
	tb, err := c.BundleFor(catalogProvider, "", p)
	if errors.Is(err, catalog.ErrNotFound) {
		// The release no longer has the provider: its models keep their
		// values, and their origin, should it come back.
		return nil
	}
	if err != nil {
		return errors.WithStack(err)
	}
	if p.Currency() == "" {
		// Nothing tells the currency to write prices in: the catalog import
		// refuses such a provider, and it stays as it is until it has one.
		return nil
	}
	converted := tb.Bundle
	converted.Models = slices.Clone(tb.Bundle.Models)
	if p.Currency() != converted.Provider.Currency {
		if f.rates == nil {
			return errors.Errorf("cannot convert %s prices into %q", converted.Provider.Currency, p.Currency())
		}
		// Converted at today's rate. A price the catalog did not change is
		// not written again: the model keeps the one it was imported with.
		if err := ConvertBundleCurrency(ctx, f.rates, &converted, p.Currency()); err != nil {
			return errors.Wrap(err, "could not convert the catalog prices")
		}
	}
	models, err := f.providers.ListLLMModels(ctx, p.OrgID())
	if err != nil {
		return errors.WithStack(err)
	}
	byID := make(map[model.LLMModelID]model.LLMModel, len(models))
	for _, m := range models {
		if m.ProviderID() == p.ID() {
			byID[m.ID()] = m
		}
	}

	// BundleFor found it: the release has the provider.
	listed := c.Provider(catalogProvider)
	var writes []catalogFieldWrite
	var gone []model.CatalogTrackedModel
	next := map[model.LLMModelID]model.CatalogOrigin{}
	for _, t := range tracked {
		m, ok := byID[t.ModelID]
		if !ok {
			continue
		}
		i := slices.IndexFunc(tb.Bundle.Models, func(bm model.ProviderBundleModel) bool { return bm.RealModel == t.Origin.Model })
		if i < 0 {
			// The provider's endpoint no longer serves the offering, or the
			// release no longer lists it: the model keeps its values. Only an
			// offering the release itself no longer lists disables, then
			// removes, the model, when following the catalog removes models.
			if f.removal != nil && listed.Offering(t.Origin.Model) == nil {
				gone = append(gone, t)
			}
			continue
		}
		report.Models++
		raw, applied := tb.Bundle.Models[i], converted.Models[i]
		current := model.BundleModelOf(m)
		origin := t.Origin
		origin.Version, origin.Currency, origin.Catalog, origin.Estimated = c.Version, tb.Bundle.Provider.Currency, raw, tb.Estimated[raw.RealModel]
		origin.Held = nil
		// The offering is back: the model is enabled again if following the
		// catalog disabled it, and its absence count starts over.
		var enable *bool
		if g := t.Origin.Gone; g != nil && g.Disabled && !m.Enabled() {
			enable = new(bool)
			*enable = true
		}
		origin.Gone = nil
		var take, retried []string
		for _, v := range catalogValues {
			// A bound held back still follows the catalog while the model
			// holds the value it had then.
			held, isHeld := t.Origin.Held[v.name]
			wasHeld := isHeld && v.get(current) == any(held)
			if v.same(raw, t.Origin.Catalog) {
				// The catalog kept the value: a bound held back is tried
				// again, the other bound may have moved since.
				if wasHeld {
					take = append(take, v.name)
					retried = append(retried, v.name)
				}
				continue
			}
			// The catalog changed the value: the model takes it when it
			// still holds the one it was imported with. A bound held back
			// that the catalog brings back to the model's value is followed
			// again with nothing to write.
			if v.same(current, t.Origin.Applied) || wasHeld {
				if !v.same(current, applied) {
					take = append(take, v.name)
				}
			} else {
				report.Kept++
			}
			v.set(&origin.Applied, applied)
		}
		take, dropped := keepChangedThroughputs(take, current, applied)
		for _, name := range dropped {
			v, _ := lookupCatalogValue(name)
			if origin.Held == nil {
				origin.Held = map[string]float64{}
			}
			origin.Held[name], _ = v.get(current).(float64)
			// A bound held back again is no news.
			if !slices.Contains(retried, name) {
				report.Kept++
			}
		}
		next[m.ID()] = origin
		if len(take) > 0 || enable != nil {
			writes = append(writes, catalogFieldWrite{model: m, values: applied, fields: take, enabled: enable})
		}
	}
	goneWrites, undo, errs := f.offeringsGone(ctx, c, gone, byID, next, report)
	writes = append(writes, goneWrites...)
	// undoDisable takes back the record that following the catalog disabled
	// the model id, saved before a disable that did not land.
	undoDisable := func(id model.LLMModelID) {
		origin, ok := undo[id]
		if !ok {
			return
		}
		if err := f.origins.UpdateCatalogOrigin(ctx, id, origin); err != nil && !errors.Is(err, port.ErrNotFound) {
			errs = append(errs, errors.Wrapf(err, "model %s", id))
		}
	}

	if len(writes) > 0 {
		result, err := applyCatalogFields(ctx, f.providers, p, writes)
		if err != nil {
			for id := range undo {
				undoDisable(id)
			}
			return stderrors.Join(append(errs, err)...)
		}
		for _, failure := range result.Failed {
			// The model still holds its values: compared again next time.
			undoDisable(failure.ModelID)
			delete(next, failure.ModelID)
			report.Failed++
			slog.WarnContext(ctx, "could not follow the model catalog for a model", slog.String("model", failure.ProxyName), slogx.Error(failure.Err))
		}
		for _, w := range writes {
			if _, ok := next[w.model.ID()]; !ok {
				continue
			}
			// The import refuses a bundle field: every value written with it.
			// Never a throughput (planBundleModel refuses only the kind, the
			// API and the name of an existing model): a refused bound held
			// back would lose Held while the model kept its value.
			refused := 0
			for _, name := range w.fields {
				v, _ := lookupCatalogValue(name)
				if slices.ContainsFunc(result.Skipped, func(s BundleModelPlan) bool {
					return s.Existing != nil && s.Existing.ID() == w.model.ID() && s.RefusedField == v.group
				}) {
					refused++
				}
			}
			report.Kept += refused
			if written := len(w.fields) - refused; written > 0 {
				report.Updated++
				report.Fields += written
			}
			switch {
			case w.enabled == nil:
			case *w.enabled:
				report.Enabled++
				slog.InfoContext(ctx, "enabled a model again, its offering is back in the model catalog", slog.String("model", w.model.ProxyName()), slog.String("version", c.Version))
			default:
				report.Disabled++
				slog.InfoContext(ctx, "disabled a model, the model catalog no longer lists its offering", slog.String("model", w.model.ProxyName()), slog.String("version", c.Version))
			}
		}
	}
	errs = append(errs, f.removeGone(ctx, c, gone, byID, next, report)...)
	// An origin the store fails to save is compared again next time; the
	// others are saved.
	for _, t := range tracked {
		origin, ok := next[t.ModelID]
		if !ok {
			continue
		}
		// A model detached, or deleted, since it was read keeps no origin.
		if err := f.origins.UpdateCatalogOrigin(ctx, t.ModelID, origin); err != nil && !errors.Is(err, port.ErrNotFound) {
			errs = append(errs, errors.Wrapf(err, "model %s", t.ModelID))
		}
	}
	return stderrors.Join(errs...)
}

// offeringsGone counts the release c for the models of gone, whose offering
// it no longer lists, in the origins next will save, and returns the writes
// that disable the ones still enabled: at the first release without the
// offering, and at every later follow that finds them enabled again, by the
// operator or because the write failed. Their origin is saved first, so that
// the model is never disabled without the record that following the catalog
// did it, which enables it again when the offering comes back; undo holds,
// per model, the origin that takes the record back should the write fail. A
// release already counted counts nothing more.
func (f *CatalogFollower) offeringsGone(ctx context.Context, c *catalog.Catalog, gone []model.CatalogTrackedModel, byID map[model.LLMModelID]model.LLMModel, next map[model.LLMModelID]model.CatalogOrigin, report *CatalogFollowReport) (writes []catalogFieldWrite, undo map[model.LLMModelID]model.CatalogOrigin, errs []error) {
	undo = map[model.LLMModelID]model.CatalogOrigin{}
	for _, t := range gone {
		m := byID[t.ModelID]
		g := model.CatalogOfferingGone{Since: c.Version}
		if t.Origin.Gone != nil {
			g = *t.Origin.Gone
			g.Referenced = slices.Clone(g.Referenced)
		}
		counted := g.Last == c.Version
		if counted && !m.Enabled() {
			continue
		}
		report.Models++
		if !counted {
			g.Last = c.Version
			g.Releases++
		}
		origin := t.Origin
		origin.Gone = &g
		if m.Enabled() {
			before := g
			before.Referenced = slices.Clone(g.Referenced)
			g.Disabled = true
			if err := f.origins.UpdateCatalogOrigin(ctx, t.ModelID, origin); err != nil {
				// Detached since it was read, or not recorded: the model is
				// left enabled, and the release counted again next time.
				if !errors.Is(err, port.ErrNotFound) {
					errs = append(errs, errors.Wrapf(err, "model %s", m.ProxyName()))
				}
				continue
			}
			taken := t.Origin
			taken.Gone = &before
			undo[t.ModelID] = taken
			disabled := false
			writes = append(writes, catalogFieldWrite{model: m, enabled: &disabled})
		}
		next[m.ID()] = origin
	}
	return writes, undo, errs
}

// removeGone removes the models of gone whose offering enough consecutive
// releases no longer list, as counted in next, unless something still
// references them: those are kept, disabled, and their origin lists what
// references them. A removed model has no origin left to save.
func (f *CatalogFollower) removeGone(ctx context.Context, c *catalog.Catalog, gone []model.CatalogTrackedModel, byID map[model.LLMModelID]model.LLMModel, next map[model.LLMModelID]model.CatalogOrigin, report *CatalogFollowReport) []error {
	if f.removal == nil || f.removal.after == 0 {
		return nil
	}
	var errs []error
	for _, t := range gone {
		origin, ok := next[t.ModelID]
		if !ok || origin.Gone == nil || origin.Gone.Releases < f.removal.after {
			continue
		}
		m := byID[t.ModelID]
		var refs []ModelReference
		if f.removal.refs != nil {
			var err error
			if refs, err = f.removal.refs.LLMModelReferences(ctx, m); err != nil {
				// Counted all the same: removed on the next release.
				errs = append(errs, errors.Wrapf(err, "model %s", m.ProxyName()))
				continue
			}
		}
		if len(refs) > 0 {
			names := make([]string, len(refs))
			for i, r := range refs {
				names[i] = r.String()
			}
			if slices.Equal(names, origin.Gone.Referenced) {
				// Already reported.
				continue
			}
			origin.Gone.Referenced = names
			next[t.ModelID] = origin
			report.Referenced++
			slog.WarnContext(ctx, "kept a model the model catalog no longer lists, as it is still referenced",
				slog.String("model", m.ProxyName()), slog.String("version", c.Version), slog.Any("references", names))
			continue
		}
		if err := f.providers.DeleteLLMModel(ctx, t.ModelID); err != nil && !errors.Is(err, port.ErrNotFound) {
			errs = append(errs, errors.Wrapf(err, "model %s", m.ProxyName()))
			continue
		}
		delete(next, t.ModelID)
		report.Removed++
		slog.InfoContext(ctx, "removed a model the model catalog no longer lists",
			slog.String("model", m.ProxyName()), slog.String("since", origin.Gone.Since), slog.String("version", c.Version),
			slog.Int("releases", origin.Gone.Releases))
	}
	return errs
}
