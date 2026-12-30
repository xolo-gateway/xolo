package service

import (
	"context"
	"errors"
	"testing"

	"github.com/xolo-gateway/xolo/internal/catalog"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

func (s *memoryProviderStore) GetProviderByID(_ context.Context, id model.ProviderID) (model.Provider, error) {
	p, ok := s.providers[id]
	if !ok {
		return nil, port.ErrNotFound
	}
	return p, nil
}

// memoryOriginStore is a port.CatalogOriginStore over a memoryProviderStore.
type memoryOriginStore struct {
	models  *memoryProviderStore
	origins map[model.LLMModelID]model.CatalogOrigin
	saveErr error
}

func (s *memoryOriginStore) GetCatalogOrigin(_ context.Context, id model.LLMModelID) (*model.CatalogOrigin, error) {
	if _, ok := s.models.models[id]; !ok {
		return nil, port.ErrNotFound
	}
	o, ok := s.origins[id]
	if !ok {
		return nil, nil
	}
	return &o, nil
}

func (s *memoryOriginStore) ListCatalogTrackedModels(context.Context) ([]model.CatalogTrackedModel, error) {
	var tracked []model.CatalogTrackedModel
	for id, o := range s.origins {
		m, ok := s.models.models[id]
		if !ok {
			// The origin goes with its model, as the column of its row.
			continue
		}
		tracked = append(tracked, model.CatalogTrackedModel{ModelID: id, OrgID: m.OrgID(), ProviderID: m.ProviderID(), Origin: o})
	}
	return tracked, nil
}

func (s *memoryOriginStore) SaveCatalogOrigin(_ context.Context, id model.LLMModelID, o *model.CatalogOrigin) error {
	if s.saveErr != nil {
		return s.saveErr
	}
	if o == nil {
		delete(s.origins, id)
		return nil
	}
	s.origins[id] = *o
	return nil
}

func (s *memoryOriginStore) UpdateCatalogOrigin(ctx context.Context, id model.LLMModelID, o model.CatalogOrigin) error {
	if _, ok := s.origins[id]; !ok {
		return port.ErrNotFound
	}
	return s.SaveCatalogOrigin(ctx, id, &o)
}

// fixedRate converts at rate, or fails when err is set.
type fixedRate struct {
	rate float64
	err  error
}

func (r *fixedRate) Convert(_ context.Context, amount int64, _, _ string) (int64, error) {
	if r.err != nil {
		return 0, r.err
	}
	return int64(float64(amount) * r.rate), nil
}

// followRelease is a release with one provider at https://api.example.com/v1
// serving one model, priced input/output per million tokens in USD.
func followRelease(version string, input, output float64, contextWindow int64) *catalog.Catalog {
	p := catalog.Provider{ID: "example", Name: "Example", Currency: "USD"}
	p.Xolo.Type, p.Xolo.BaseURL = "openai", "https://api.example.com/v1"
	p.Offerings = []catalog.Offering{{
		Model: "large", ModelID: "large-latest",
		Prices: catalog.Prices{Input: input, Output: output, Provenance: catalog.Provenance{Status: catalog.StatusPublished}},
	}}
	return &catalog.Catalog{
		Version: version,
		Models: []catalog.Model{{
			ID: "large", Name: "Large", Kind: "completion",
			ContextWindow: &catalog.Count{Value: contextWindow, Provenance: catalog.Provenance{Status: catalog.StatusEstimated}},
			Capabilities:  &catalog.Capabilities{Tools: true},
		}},
		Providers: []catalog.Provider{p},
	}
}

// importedFromCatalog is a provider in currency with the model of release
// c imported, its origin recorded as the catalog import records it.
func importedFromCatalog(t *testing.T, c *catalog.Catalog, currency string, rates CurrencyConverter) (*memoryProviderStore, *memoryOriginStore, model.Provider, model.LLMModelID) {
	t.Helper()
	ctx := context.Background()
	store := newMemoryProviderStore()
	origins := &memoryOriginStore{models: store, origins: map[model.LLMModelID]model.CatalogOrigin{}}
	p := model.NewProvider("org", "Example", "openai", "https://api.example.com/v1", "key", currency)
	if err := store.CreateProvider(ctx, p); err != nil {
		t.Fatal(err)
	}
	tb, err := c.BundleFor("example", "", p)
	if err != nil {
		t.Fatal(err)
	}
	converted := tb.Bundle
	converted.Models = append([]model.ProviderBundleModel(nil), tb.Bundle.Models...)
	if currency != converted.Provider.Currency {
		if err := ConvertBundleCurrency(ctx, rates, &converted, currency); err != nil {
			t.Fatal(err)
		}
	}
	m := model.NewLLMModelFromBundle(model.NewLLMModelID(), p.ID(), p.OrgID(), p.CreatedAt(), converted.Models[0])
	if err := store.CreateLLMModel(ctx, m); err != nil {
		t.Fatal(err)
	}
	origins.origins[m.ID()] = NewCatalogImport("example", c.Version, tb).Origin(tb.Bundle.Models[0], converted.Models[0])
	return store, origins, p, m.ID()
}

func TestCatalogFollower_TakesWhatTheCatalogChangedAndKeepsWhatTheOperatorChanged(t *testing.T) {
	ctx := context.Background()
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)

	// The operator raises the context window; the prices stay the catalog's.
	edited := model.BundleModelOf(store.models[id])
	edited.ContextWindow = 64_000
	store.models[id] = model.NewLLMModelFromBundle(id, store.models[id].ProviderID(), store.models[id].OrgID(), store.models[id].CreatedAt(), edited)

	follower := NewCatalogFollower(store, origins, nil)
	report, err := follower.Follow(ctx, followRelease("v2", 3, 9, 256_000))
	if err != nil {
		t.Fatal(err)
	}
	m := store.models[id]
	if m.PromptCostPer1KTokens() != 3000 || m.CompletionCostPer1KTokens() != 9000 {
		t.Fatalf("prices = %d / %d, want the new catalog prices", m.PromptCostPer1KTokens(), m.CompletionCostPer1KTokens())
	}
	if m.ContextWindow() != 64_000 {
		t.Fatalf("context window = %d, want the operator's 64000 kept", m.ContextWindow())
	}
	if report.Models != 1 || report.Updated != 1 || report.Fields != 2 || report.Kept != 1 || report.Failed != 0 {
		t.Fatalf("report = %+v", report)
	}
	origin := origins.origins[id]
	if origin.Version != "v2" || origin.Catalog.ContextWindow != 256_000 || origin.Applied.ContextWindow != 256_000 || origin.Applied.Prices.Input != 3 {
		t.Fatalf("origin = %+v, want the v2 values", origin)
	}
	// The window the operator kept is offered, with the catalog's value.
	divergences := CatalogDivergences(m, origin)
	if len(divergences) != 1 || divergences[0].Field != "context_window" || divergences[0].Catalog != "256000" {
		t.Fatalf("divergences = %+v, want the windows", divergences)
	}

	// Following the same release again writes nothing.
	writes := store.writes
	if report, err := follower.Follow(ctx, followRelease("v2", 3, 9, 256_000)); err != nil || report.Models != 0 || store.writes != writes {
		t.Fatalf("a second follow wrote: %+v, %v, %d writes", report, err, store.writes-writes)
	}
}

func TestCatalogFollower_ConvertsANewPriceAndLeavesAnUnchangedOneAtItsRate(t *testing.T) {
	ctx := context.Background()
	rates := &fixedRate{rate: 0.5}
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "EUR", rates)
	if got := store.models[id].PromptCostPer1KTokens(); got != 1000 {
		t.Fatalf("imported prompt cost = %d, want 1000 (2 USD at 0.5)", got)
	}

	// The rate moves, the catalog prices do not: the model keeps the prices
	// it was imported with.
	rates.rate = 0.8
	follower := NewCatalogFollower(store, origins, rates)
	if _, err := follower.Follow(ctx, followRelease("v2", 2, 6, 128_000)); err != nil {
		t.Fatal(err)
	}
	if got := store.models[id].PromptCostPer1KTokens(); got != 1000 {
		t.Fatalf("prompt cost = %d after a rate change alone, want 1000 kept", got)
	}
	if origins.origins[id].Version != "v2" || origins.origins[id].Applied.Prices.Input != 1 {
		t.Fatalf("origin = %+v, want v2 with the applied prices kept", origins.origins[id])
	}

	// The catalog changes its prices: converted at today's rate.
	if _, err := follower.Follow(ctx, followRelease("v3", 4, 6, 128_000)); err != nil {
		t.Fatal(err)
	}
	if got := store.models[id].PromptCostPer1KTokens(); got != 3200 {
		t.Fatalf("prompt cost = %d, want 3200 (4 USD at 0.8)", got)
	}
}

func TestCatalogFollower_LeavesAProviderItCannotConvertForLater(t *testing.T) {
	ctx := context.Background()
	rates := &fixedRate{rate: 0.5}
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "EUR", rates)
	rates.err = errors.New("no rate")
	follower := NewCatalogFollower(store, origins, rates)
	if _, err := follower.Follow(ctx, followRelease("v2", 4, 6, 128_000)); err == nil {
		t.Fatal("want the missing rate returned, for the follow to be tried again soon")
	}
	if got := store.models[id].PromptCostPer1KTokens(); got != 1000 {
		t.Fatalf("prompt cost = %d without a rate, want 1000 kept", got)
	}
	if origins.origins[id].Version != "v1" {
		t.Fatalf("origin version = %q, want v1 kept to follow v2 later", origins.origins[id].Version)
	}
	rates.err = nil
	if _, err := follower.Follow(ctx, followRelease("v2", 4, 6, 128_000)); err != nil {
		t.Fatal(err)
	}
	if got := store.models[id].PromptCostPer1KTokens(); got != 2000 {
		t.Fatalf("prompt cost = %d once the rate is back, want 2000", got)
	}
}

func TestCatalogFollower_FollowsAModelTheStoreRefusedAgainNextTime(t *testing.T) {
	ctx := context.Background()
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	store.refuse = map[string]bool{"large-latest": true}
	follower := NewCatalogFollower(store, origins, nil)
	report, err := follower.Follow(ctx, followRelease("v2", 3, 6, 128_000))
	if err != nil {
		t.Fatal(err)
	}
	if report.Failed != 1 || origins.origins[id].Version != "v1" {
		t.Fatalf("report = %+v, origin %q: want the failure reported and v1 kept", report, origins.origins[id].Version)
	}
	store.refuse = nil
	if _, err := follower.Follow(ctx, followRelease("v2", 3, 6, 128_000)); err != nil {
		t.Fatal(err)
	}
	if got := store.models[id].PromptCostPer1KTokens(); got != 3000 {
		t.Fatalf("prompt cost = %d, want the v2 price once the store takes it", got)
	}
}

func TestCatalogFollower_KeepsAModelWhoseOfferingIsGone(t *testing.T) {
	ctx := context.Background()
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	release := followRelease("v2", 3, 6, 128_000)
	release.Providers[0].Offerings = nil
	follower := NewCatalogFollower(store, origins, nil)
	if _, err := follower.Follow(ctx, release); err != nil {
		t.Fatal(err)
	}
	if got := store.models[id].PromptCostPer1KTokens(); got != 2000 || origins.origins[id].Version != "v1" {
		t.Fatalf("prompt cost %d, origin %q: want the model and its origin kept", got, origins.origins[id].Version)
	}
}

func TestCatalogFollower_KeepsAnAPIChangeTheModelKindRefuses(t *testing.T) {
	ctx := context.Background()
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	// The release moves the offering to the endpoint of an API that serves
	// no completion.
	release := followRelease("v2", 2, 6, 128_000)
	release.Providers[0].Offerings[0].APIType, release.Providers[0].Offerings[0].BaseURL = "typesafe", "https://decide.example.com"
	report, err := NewCatalogFollower(store, origins, nil).Follow(ctx, release)
	if err != nil {
		t.Fatal(err)
	}
	if store.models[id].APIType() != "" {
		t.Fatalf("api type = %q, want the change refused", store.models[id].APIType())
	}
	if report.Kept != 1 || report.Updated != 0 {
		t.Fatalf("report = %+v, want the refused change kept", report)
	}
	divergences := CatalogDivergences(store.models[id], origins.origins[id])
	if len(divergences) != 1 || divergences[0].Field != BundleFieldAPI {
		t.Fatalf("divergences = %+v, want the API offered", divergences)
	}
	// Accepting it is refused the same way.
	p := store.providers[store.models[id].ProviderID()]
	if err := AcceptCatalogValue(ctx, store, p, store.models[id], origins.origins[id], BundleFieldAPI); !errors.Is(err, port.ErrInvalid) {
		t.Fatalf("AcceptCatalogValue = %v, want ErrInvalid", err)
	}
}

func TestAcceptCatalogValue_WritesTheCatalogValueOfOneField(t *testing.T) {
	ctx := context.Background()
	store, origins, p, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	edited := model.BundleModelOf(store.models[id])
	edited.ContextWindow, edited.Prices.Input = 64_000, 5
	store.models[id] = model.NewLLMModelFromBundle(id, p.ID(), p.OrgID(), p.CreatedAt(), edited)
	if CatalogEstimated(store.models[id], origins.origins[id], "context_window") {
		t.Fatal("a window the operator changed is no catalog estimate")
	}

	if err := AcceptCatalogValue(ctx, store, p, store.models[id], origins.origins[id], "context_window"); err != nil {
		t.Fatal(err)
	}
	m := store.models[id]
	if m.ContextWindow() != 128_000 || m.PromptCostPer1KTokens() != 5000 {
		t.Fatalf("window %d, prompt cost %d: want the catalog window and the operator's price", m.ContextWindow(), m.PromptCostPer1KTokens())
	}
	if !CatalogEstimated(m, origins.origins[id], "context_window") || CatalogEstimated(m, origins.origins[id], "prompt_cost") {
		t.Fatal("want the window flagged as the catalog's estimate, the published price not")
	}
	// Narrowing the output window leaves the context window the catalog's
	// estimate.
	origin := origins.origins[id]
	origin.Estimated = append(origin.Estimated, "output_window")
	narrowed := model.BundleModelOf(m)
	narrowed.OutputWindow = 1000
	m = model.NewLLMModelFromBundle(id, p.ID(), p.OrgID(), p.CreatedAt(), narrowed)
	if !CatalogEstimated(m, origin, "context_window") || CatalogEstimated(m, origin, "output_window") {
		t.Fatal("want the context window still flagged, the narrowed output window not")
	}
	if err := AcceptCatalogValue(ctx, store, p, m, origins.origins[id], BundleFieldProxyName); !errors.Is(err, port.ErrInvalid) {
		t.Fatalf("accepting a field the catalog does not give = %v, want ErrInvalid", err)
	}
}

func TestCatalogFollower_FollowsEachPriceOnItsOwn(t *testing.T) {
	ctx := context.Background()
	store, origins, p, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	// The operator sets the input price; the release changes the output one.
	edited := model.BundleModelOf(store.models[id])
	edited.Prices.Input = 5
	store.models[id] = model.NewLLMModelFromBundle(id, p.ID(), p.OrgID(), p.CreatedAt(), edited)

	report, err := NewCatalogFollower(store, origins, nil).Follow(ctx, followRelease("v2", 3, 9, 128_000))
	if err != nil {
		t.Fatal(err)
	}
	m := store.models[id]
	if m.PromptCostPer1KTokens() != 5000 || m.CompletionCostPer1KTokens() != 9000 {
		t.Fatalf("prices = %d / %d, want the operator's input price and the new output price", m.PromptCostPer1KTokens(), m.CompletionCostPer1KTokens())
	}
	if report.Fields != 1 || report.Kept != 1 {
		t.Fatalf("report = %+v, want the output price written and the input price kept", report)
	}

	// Taking the catalog's input price keeps the output price as it is.
	m = store.models[id]
	edited = model.BundleModelOf(m)
	edited.Prices.Output = 12
	store.models[id] = model.NewLLMModelFromBundle(id, p.ID(), p.OrgID(), p.CreatedAt(), edited)
	if err := AcceptCatalogValue(ctx, store, p, store.models[id], origins.origins[id], "prompt_cost"); err != nil {
		t.Fatal(err)
	}
	if m := store.models[id]; m.PromptCostPer1KTokens() != 3000 || m.CompletionCostPer1KTokens() != 12000 {
		t.Fatalf("prices = %d / %d, want the catalog's input price and the operator's output price", m.PromptCostPer1KTokens(), m.CompletionCostPer1KTokens())
	}
}

func TestRecordCatalogOrigins_RecordsTheOthersWhenOneFails(t *testing.T) {
	ctx := context.Background()
	release := followRelease("v1", 2, 6, 128_000)
	release.Providers[0].Offerings = append(release.Providers[0].Offerings, catalog.Offering{Model: "large", ModelID: "large-mini", Prices: catalog.Prices{Input: 1, Output: 2}})
	store := newMemoryProviderStore()
	p := model.NewProvider("org", "Example", "openai", "https://api.example.com/v1", "key", "USD")
	if err := store.CreateProvider(ctx, p); err != nil {
		t.Fatal(err)
	}
	tb, err := release.BundleFor("example", "", p)
	if err != nil {
		t.Fatal(err)
	}
	plan := PlanProviderBundleImport(tb.Bundle, p, nil, takenNames{})
	sel := selectAll(plan)
	result, err := ApplyProviderBundle(ctx, store, plan, sel, nil)
	if err != nil || result.Created != 2 {
		t.Fatalf("created %d, %v", result.Created, err)
	}
	origins := &failingFirstOrigins{memoryOriginStore: memoryOriginStore{models: store, origins: map[model.LLMModelID]model.CatalogOrigin{}}}
	err = RecordCatalogOrigins(ctx, store, origins, NewCatalogImport("example", "v1", tb), plan, sel, result)
	if err == nil {
		t.Fatal("want the failure returned")
	}
	if len(origins.origins) != 1 {
		t.Fatalf("recorded %d origins, want the second model's despite the first failure", len(origins.origins))
	}
}

// failingFirstOrigins fails the first origin it is given to save.
type failingFirstOrigins struct {
	memoryOriginStore
	failed bool
}

func (s *failingFirstOrigins) UpdateCatalogOrigin(ctx context.Context, id model.LLMModelID, o model.CatalogOrigin) error {
	if _, ok := s.origins[id]; !ok {
		return port.ErrNotFound
	}
	return s.SaveCatalogOrigin(ctx, id, &o)
}

func (s *failingFirstOrigins) SaveCatalogOrigin(ctx context.Context, id model.LLMModelID, o *model.CatalogOrigin) error {
	if !s.failed {
		s.failed = true
		return errors.New("store down")
	}
	return s.memoryOriginStore.SaveCatalogOrigin(ctx, id, o)
}

func TestCatalogFollower_SavesTheOtherOriginsWhenOneFails(t *testing.T) {
	ctx := context.Background()
	release := func(version string, input float64) *catalog.Catalog {
		c := followRelease(version, input, 6, 128_000)
		c.Providers[0].Offerings = append(c.Providers[0].Offerings, catalog.Offering{Model: "large", ModelID: "large-mini", Prices: catalog.Prices{Input: input, Output: 2}})
		return c
	}
	store := newMemoryProviderStore()
	p := model.NewProvider("org", "Example", "openai", "https://api.example.com/v1", "key", "USD")
	if err := store.CreateProvider(ctx, p); err != nil {
		t.Fatal(err)
	}
	tb, err := release("v1", 1).BundleFor("example", "", p)
	if err != nil {
		t.Fatal(err)
	}
	plan := PlanProviderBundleImport(tb.Bundle, p, nil, takenNames{})
	sel := selectAll(plan)
	result, err := ApplyProviderBundle(ctx, store, plan, sel, nil)
	if err != nil {
		t.Fatal(err)
	}
	origins := &failingFirstOrigins{memoryOriginStore: memoryOriginStore{models: store, origins: map[model.LLMModelID]model.CatalogOrigin{}}, failed: true}
	if err := RecordCatalogOrigins(ctx, store, origins, NewCatalogImport("example", "v1", tb), plan, sel, result); err != nil || len(origins.origins) != 2 {
		t.Fatalf("recorded %d origins, %v", len(origins.origins), err)
	}

	origins.failed = false
	if _, err := NewCatalogFollower(store, origins, nil).Follow(ctx, release("v2", 3)); err == nil {
		t.Fatal("want the failed save returned")
	}
	followed := 0
	for _, o := range origins.origins {
		if o.Version == "v2" {
			followed++
		}
	}
	if followed != 1 {
		t.Fatalf("%d origins at v2, want the one the store saved despite the other's failure", followed)
	}
}

func TestCatalogFollower_DoesNotBringBackADetachedOrigin(t *testing.T) {
	ctx := context.Background()
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	// The operator detaches the model while the follow reads it.
	detaching := &detachingOrigins{memoryOriginStore: origins, id: id}
	if _, err := NewCatalogFollower(store, detaching, nil).Follow(ctx, followRelease("v2", 3, 6, 128_000)); err != nil {
		t.Fatal(err)
	}
	if _, ok := origins.origins[id]; ok {
		t.Fatal("the follow brought back the origin the operator detached")
	}
}

// detachingOrigins forgets the origin of id once it has been listed, as a
// detach saved while a follow runs.
type detachingOrigins struct {
	*memoryOriginStore
	id model.LLMModelID
}

func (s *detachingOrigins) ListCatalogTrackedModels(ctx context.Context) ([]model.CatalogTrackedModel, error) {
	tracked, err := s.memoryOriginStore.ListCatalogTrackedModels(ctx)
	delete(s.origins, s.id)
	return tracked, err
}

// A model saved with its throughputs in the reverse order, before they were
// ordered (#159), is compared to the catalog in the order the model form
// shows: the same bounds are no divergence, and taking one of them keeps the
// other.
func TestCatalogDivergences_ReadsReversedThroughputsInOrder(t *testing.T) {
	reversed := &model.BaseLLMModel{}
	reversed.SetTokensPerSecLow(30)
	reversed.SetTokensPerSecHigh(100)
	origin := model.CatalogOrigin{Applied: model.BundleModelOf(reversed)}
	origin.Applied.TokensPerSecLow, origin.Applied.TokensPerSecHigh = 100, 30
	if divergences := CatalogDivergences(reversed, origin); len(divergences) != 0 {
		t.Fatalf("divergences = %+v, want none", divergences)
	}

	origin.Applied.TokensPerSecLow = 120
	divergences := CatalogDivergences(reversed, origin)
	if len(divergences) != 1 || divergences[0].Field != "tokens_per_sec_low" || divergences[0].Current != "100" {
		t.Fatalf("divergences = %+v, want the max throughput, 100 against 120", divergences)
	}
	v, _ := lookupCatalogValue("tokens_per_sec_low")
	bm := model.BundleModelOf(reversed)
	v.set(&bm, origin.Applied)
	if bm.TokensPerSecLow != 120 || bm.TokensPerSecHigh != 30 {
		t.Fatalf("throughputs = %v / %v, want 120 / 30", bm.TokensPerSecLow, bm.TokensPerSecHigh)
	}
}

// throughputRelease is followRelease with the offering's throughputs max and
// min.
func throughputRelease(version string, max, min float64) *catalog.Catalog {
	c := followRelease(version, 2, 6, 128_000)
	c.Providers[0].Offerings[0].Throughput = &catalog.Throughput{Low: max, High: min}
	return c
}

// throughputsOf is the max and min throughputs of the model id.
func throughputsOf(store *memoryProviderStore, id model.LLMModelID) (float64, float64) {
	return model.OrderThroughputs(store.models[id].TokensPerSecLow(), store.models[id].TokensPerSecHigh())
}

// Taking one throughput that crosses the other one takes the catalog's pair:
// kept, the other one would have been swapped with it when saved, the value
// taken in the other energy scenario.
func TestAcceptCatalogValue_TakesTheCatalogPairWhenAThroughputCrossesTheOther(t *testing.T) {
	ctx := context.Background()
	store, origins, p, id := importedFromCatalog(t, throughputRelease("v1", 20, 10), "USD", nil)
	edited := model.BundleModelOf(store.models[id])
	edited.TokensPerSecLow, edited.TokensPerSecHigh = 100, 30
	store.models[id] = model.NewLLMModelFromBundle(id, p.ID(), p.OrgID(), p.CreatedAt(), edited)

	// The panel tells that taking the max takes the catalog's min too.
	divergences := CatalogDivergences(store.models[id], origins.origins[id])
	if len(divergences) != 2 || divergences[0].Field != "tokens_per_sec_low" || divergences[0].Also != "tokens_per_sec_high" || divergences[0].AlsoCatalog != "10" || divergences[1].Also != "" {
		t.Fatalf("divergences = %+v, want the max taking the min 10 too, and the min alone", divergences)
	}
	if err := AcceptCatalogValue(ctx, store, p, store.models[id], origins.origins[id], "tokens_per_sec_low"); err != nil {
		t.Fatal(err)
	}
	if max, min := throughputsOf(store, id); max != 20 || min != 10 {
		t.Fatalf("throughputs = max %v / min %v, want the catalog's 20 / 10", max, min)
	}
	if divergences := CatalogDivergences(store.models[id], origins.origins[id]); len(divergences) != 0 {
		t.Fatalf("divergences = %+v, want none", divergences)
	}

	// A throughput that stays on its side keeps the other one.
	edited = model.BundleModelOf(store.models[id])
	edited.TokensPerSecLow, edited.TokensPerSecHigh = 100, 5
	store.models[id] = model.NewLLMModelFromBundle(id, p.ID(), p.OrgID(), p.CreatedAt(), edited)
	if err := AcceptCatalogValue(ctx, store, p, store.models[id], origins.origins[id], "tokens_per_sec_low"); err != nil {
		t.Fatal(err)
	}
	if max, min := throughputsOf(store, id); max != 20 || min != 5 {
		t.Fatalf("throughputs = max %v / min %v, want the catalog's max 20 and the operator's min 5", max, min)
	}
}

// Following the catalog does not take a throughput that would cross the
// other one the operator changed: the operator's value is kept, and the
// catalog's offered.
func TestCatalogFollower_KeepsAThroughputThatWouldCrossTheOperatorsOther(t *testing.T) {
	ctx := context.Background()
	store, origins, p, id := importedFromCatalog(t, throughputRelease("v1", 100, 30), "USD", nil)
	edited := model.BundleModelOf(store.models[id])
	edited.TokensPerSecHigh = 50
	store.models[id] = model.NewLLMModelFromBundle(id, p.ID(), p.OrgID(), p.CreatedAt(), edited)

	report, err := NewCatalogFollower(store, origins, nil).Follow(ctx, throughputRelease("v2", 40, 30))
	if err != nil {
		t.Fatal(err)
	}
	if max, min := throughputsOf(store, id); max != 100 || min != 50 {
		t.Fatalf("throughputs = max %v / min %v, want the model's 100 / 50 kept", max, min)
	}
	if report.Fields != 0 || report.Kept != 1 {
		t.Fatalf("report = %+v, want the max kept", report)
	}
	divergences := CatalogDivergences(store.models[id], origins.origins[id])
	if len(divergences) != 2 {
		t.Fatalf("divergences = %+v, want both throughputs offered", divergences)
	}

	// Both bounds moved by the catalog, the operator's untouched, are taken
	// together, even when the new max is below the old min.
	store, origins, _, id = importedFromCatalog(t, throughputRelease("v1", 100, 30), "USD", nil)
	if _, err := NewCatalogFollower(store, origins, nil).Follow(ctx, throughputRelease("v2", 20, 10)); err != nil {
		t.Fatal(err)
	}
	if max, min := throughputsOf(store, id); max != 20 || min != 10 {
		t.Fatalf("throughputs = max %v / min %v, want the catalog's 20 / 10", max, min)
	}
}

// A catalog giving one throughput only: taking it across the operator's other
// one clears that one, to be derived from the taken one, and the panel says
// so beforehand.
func TestAcceptCatalogValue_ClearsTheOtherThroughputTheCatalogDoesNotGive(t *testing.T) {
	ctx := context.Background()
	store, origins, p, id := importedFromCatalog(t, throughputRelease("v1", 20, 0), "USD", nil)
	edited := model.BundleModelOf(store.models[id])
	edited.TokensPerSecLow, edited.TokensPerSecHigh = 100, 30
	store.models[id] = model.NewLLMModelFromBundle(id, p.ID(), p.OrgID(), p.CreatedAt(), edited)

	divergences := CatalogDivergences(store.models[id], origins.origins[id])
	if len(divergences) != 2 || divergences[0].Also != "tokens_per_sec_high" || divergences[0].AlsoCatalog != "0" || divergences[1].Also != "" {
		t.Fatalf("divergences = %+v, want the max clearing the min, and the min alone", divergences)
	}
	if err := AcceptCatalogValue(ctx, store, p, store.models[id], origins.origins[id], "tokens_per_sec_low"); err != nil {
		t.Fatal(err)
	}
	if max, min := throughputsOf(store, id); max != 20 || min != 0 {
		t.Fatalf("throughputs = max %v / min %v, want 20 / 0", max, min)
	}
}

// Only a throughput carries the note of another value taken: taking the
// catalog's input price, equal to the model's cached price, makes the cached
// price read as none, without writing it.
func TestCatalogDivergences_NotesNoOtherValueForAPrice(t *testing.T) {
	store, origins, p, id := importedFromCatalog(t, followRelease("v1", 1, 6, 128_000), "USD", nil)
	edited := model.BundleModelOf(store.models[id])
	edited.Prices = model.ModelPrices{Input: 2, CachedInput: 1, Output: 6}
	store.models[id] = model.NewLLMModelFromBundle(id, p.ID(), p.OrgID(), p.CreatedAt(), edited)
	divergences := CatalogDivergences(store.models[id], origins.origins[id])
	if len(divergences) == 0 {
		t.Fatal("want the input price diverging")
	}
	for _, d := range divergences {
		if d.Also != "" || d.AlsoCatalog != "" {
			t.Errorf("divergence %+v notes another value taken", d)
		}
	}
}

// The cache write price is followed like the others: a model imported before
// Xolo knew it takes it from the catalog, and the operator's own is kept.
func TestCatalogFollower_TakesTheCacheWritePrice(t *testing.T) {
	ctx := context.Background()
	release := func(version string, write float64) *catalog.Catalog {
		c := followRelease(version, 3, 15, 128_000)
		for _, p := range c.Providers {
			for i := range p.Offerings {
				p.Offerings[i].Prices.CacheWrite = write
			}
		}
		return c
	}
	store, origins, p, id := importedFromCatalog(t, release("v1", 0), "USD", nil)
	if got := store.models[id].CacheWritePromptCostPer1KTokens(); got != 3000 {
		t.Fatalf("cache write price = %d, want the prompt price", got)
	}
	if _, err := NewCatalogFollower(store, origins, nil).Follow(ctx, release("v2", 3.75)); err != nil {
		t.Fatal(err)
	}
	if got := store.models[id].CacheWritePromptCostPer1KTokens(); got != 3750 {
		t.Fatalf("cache write price = %d, want the catalog's 3750", got)
	}

	edited := model.BundleModelOf(store.models[id])
	edited.Prices.CacheWrite = 6
	store.models[id] = model.NewLLMModelFromBundle(id, p.ID(), p.OrgID(), p.CreatedAt(), edited)
	if _, err := NewCatalogFollower(store, origins, nil).Follow(ctx, release("v3", 4)); err != nil {
		t.Fatal(err)
	}
	if got := store.models[id].CacheWritePromptCostPer1KTokens(); got != 6000 {
		t.Fatalf("cache write price = %d, want the operator's 6000 kept", got)
	}
}

// heldThroughputFixture is a model following v1 (max 100, min 30) whose
// operator raised the min to 50, and that v2 (max 40) left held back: taken,
// the max would have crossed the operator's min (issue #344).
func heldThroughputFixture(t *testing.T) (*memoryProviderStore, *memoryOriginStore, model.Provider, model.LLMModelID) {
	t.Helper()
	store, origins, p, id := importedFromCatalog(t, throughputRelease("v1", 100, 30), "USD", nil)
	setThroughputs(store, p, id, 100, 50)
	if _, err := NewCatalogFollower(store, origins, nil).Follow(context.Background(), throughputRelease("v2", 40, 30)); err != nil {
		t.Fatal(err)
	}
	if max, min := throughputsOf(store, id); max != 100 || min != 50 {
		t.Fatalf("throughputs = max %v / min %v, want the max held back", max, min)
	}
	if held := origins.origins[id].Held; len(held) != 1 || held["tokens_per_sec_low"] != 100 {
		t.Fatalf("held = %v, want the max held back at 100", held)
	}
	return store, origins, p, id
}

// setThroughputs saves the model id with the max and min throughputs given,
// as the operator does in the model form.
func setThroughputs(store *memoryProviderStore, p model.Provider, id model.LLMModelID, max, min float64) {
	edited := model.BundleModelOf(store.models[id])
	edited.TokensPerSecLow, edited.TokensPerSecHigh = max, min
	store.models[id] = model.NewLLMModelFromBundle(id, p.ID(), p.OrgID(), p.CreatedAt(), edited)
}

// A bound held back still follows the catalog: once the operator's other
// bound no longer stands in the way, the next release takes it, even when
// the catalog kept its value.
func TestCatalogFollower_RetriesAHeldThroughputOnceItNoLongerCrosses(t *testing.T) {
	ctx := context.Background()
	store, origins, p, id := heldThroughputFixture(t)
	setThroughputs(store, p, id, 100, 20)

	report, err := NewCatalogFollower(store, origins, nil).Follow(ctx, throughputRelease("v3", 40, 30))
	if err != nil {
		t.Fatal(err)
	}
	if max, min := throughputsOf(store, id); max != 40 || min != 20 {
		t.Fatalf("throughputs = max %v / min %v, want the catalog's max 40 and the operator's min 20", max, min)
	}
	if report.Fields != 1 || report.Kept != 0 {
		t.Fatalf("report = %+v, want the max taken", report)
	}
	if held := origins.origins[id].Held; len(held) != 0 {
		t.Fatalf("held = %v, want nothing held any more", held)
	}

	// The max follows the catalog again.
	if _, err := NewCatalogFollower(store, origins, nil).Follow(ctx, throughputRelease("v4", 60, 30)); err != nil {
		t.Fatal(err)
	}
	if max, _ := throughputsOf(store, id); max != 60 {
		t.Fatalf("max = %v, want the catalog's 60", max)
	}
}

// While the crossing stands, the bound stays held back, without being
// counted again as a value the operator keeps; a new catalog value of the
// held bound that no longer crosses is taken.
func TestCatalogFollower_KeepsAHeldThroughputWhileItCrosses(t *testing.T) {
	ctx := context.Background()
	store, origins, _, id := heldThroughputFixture(t)

	report, err := NewCatalogFollower(store, origins, nil).Follow(ctx, throughputRelease("v3", 40, 30))
	if err != nil {
		t.Fatal(err)
	}
	if max, min := throughputsOf(store, id); max != 100 || min != 50 {
		t.Fatalf("throughputs = max %v / min %v, want the max still held back", max, min)
	}
	if report.Fields != 0 || report.Kept != 0 {
		t.Fatalf("report = %+v, want nothing new", report)
	}
	if held := origins.origins[id].Held; held["tokens_per_sec_low"] != 100 {
		t.Fatalf("held = %v, want the max still held back", held)
	}

	if _, err := NewCatalogFollower(store, origins, nil).Follow(ctx, throughputRelease("v4", 60, 30)); err != nil {
		t.Fatal(err)
	}
	if max, min := throughputsOf(store, id); max != 60 || min != 50 {
		t.Fatalf("throughputs = max %v / min %v, want the catalog's new max 60", max, min)
	}
}

// A held bound the operator changes is theirs: it is no longer held back, and
// the catalog's value stays offered in the panel.
func TestCatalogFollower_ForgetsAHeldThroughputTheOperatorChanged(t *testing.T) {
	ctx := context.Background()
	store, origins, p, id := heldThroughputFixture(t)
	setThroughputs(store, p, id, 90, 20)

	if _, err := NewCatalogFollower(store, origins, nil).Follow(ctx, throughputRelease("v3", 40, 30)); err != nil {
		t.Fatal(err)
	}
	if max, min := throughputsOf(store, id); max != 90 || min != 20 {
		t.Fatalf("throughputs = max %v / min %v, want the operator's", max, min)
	}
	if held := origins.origins[id].Held; len(held) != 0 {
		t.Fatalf("held = %v, want the max no longer held back", held)
	}
	divergences := CatalogDivergences(store.models[id], origins.origins[id])
	if len(divergences) != 2 || divergences[0].Field != "tokens_per_sec_low" || divergences[0].Catalog != "40" {
		t.Fatalf("divergences = %+v, want the catalog's max offered", divergences)
	}
}

// A catalog moving a held bound to another value that still crosses holds it
// back again: the model keeps its value, the panel offers the new one, and it
// is counted once as kept.
func TestCatalogFollower_HoldsBackANewValueOfAHeldThroughputThatStillCrosses(t *testing.T) {
	ctx := context.Background()
	store, origins, _, id := heldThroughputFixture(t)

	report, err := NewCatalogFollower(store, origins, nil).Follow(ctx, throughputRelease("v3", 45, 30))
	if err != nil {
		t.Fatal(err)
	}
	if max, min := throughputsOf(store, id); max != 100 || min != 50 {
		t.Fatalf("throughputs = max %v / min %v, want the max still held back", max, min)
	}
	if report.Fields != 0 || report.Kept != 1 {
		t.Fatalf("report = %+v, want the new max kept once", report)
	}
	origin := origins.origins[id]
	if origin.Held["tokens_per_sec_low"] != 100 || origin.Applied.TokensPerSecLow != 45 {
		t.Fatalf("held = %v, applied max = %v, want the max held back at 100 and the catalog's 45 offered", origin.Held, origin.Applied.TokensPerSecLow)
	}
}

// A catalog bringing a held bound back to the value the model holds has
// nothing to write: the bound follows the catalog again, and the report says
// nothing changed.
func TestCatalogFollower_FollowsAgainAHeldThroughputTheCatalogBringsBack(t *testing.T) {
	ctx := context.Background()
	store, origins, _, id := heldThroughputFixture(t)

	report, err := NewCatalogFollower(store, origins, nil).Follow(ctx, throughputRelease("v3", 100, 30))
	if err != nil {
		t.Fatal(err)
	}
	if max, min := throughputsOf(store, id); max != 100 || min != 50 {
		t.Fatalf("throughputs = max %v / min %v, want them unchanged", max, min)
	}
	if report.Updated != 0 || report.Fields != 0 || report.Kept != 0 {
		t.Fatalf("report = %+v, want nothing written nor kept", report)
	}
	origin := origins.origins[id]
	if len(origin.Held) != 0 || origin.Applied.TokensPerSecLow != 100 {
		t.Fatalf("held = %v, applied max = %v, want nothing held and the catalog's 100", origin.Held, origin.Applied.TokensPerSecLow)
	}
	if divergences := CatalogDivergences(store.models[id], origin); len(divergences) != 1 || divergences[0].Field != "tokens_per_sec_high" {
		t.Fatalf("divergences = %+v, want the operator's min only", divergences)
	}
}

func (s *memoryProviderStore) DeleteLLMModel(_ context.Context, id model.LLMModelID) error {
	if _, ok := s.models[id]; !ok {
		return port.ErrNotFound
	}
	delete(s.models, id)
	return nil
}

// fixedReferences answers refs for every model, or err.
type fixedReferences struct {
	refs []ModelReference
	err  error
}

func (r *fixedReferences) LLMModelReferences(context.Context, model.LLMModel) ([]ModelReference, error) {
	return r.refs, r.err
}

// releaseWithout is followRelease without the model's offering, the provider
// still there.
func releaseWithout(version string) *catalog.Catalog {
	c := followRelease(version, 2, 6, 128_000)
	c.Providers[0].Offerings = nil
	return c
}

func follow(t *testing.T, f *CatalogFollower, c *catalog.Catalog) CatalogFollowReport {
	t.Helper()
	report, err := f.Follow(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestCatalogFollower_DisablesAModelWhoseOfferingIsGoneOnce(t *testing.T) {
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	follower := NewCatalogFollower(store, origins, nil, WithCatalogRemoval(3, &fixedReferences{}))

	report := follow(t, follower, releaseWithout("v2"))
	if report.Disabled != 1 || store.models[id].Enabled() {
		t.Fatalf("report %+v, enabled %v: want the model disabled", report, store.models[id].Enabled())
	}
	gone := origins.origins[id].Gone
	if gone == nil || gone.Since != "v2" || gone.Releases != 1 || !gone.Disabled || origins.origins[id].Version != "v1" {
		t.Fatalf("origin %+v, gone %+v", origins.origins[id], gone)
	}
	// Following the same release again, on another replica, counts nothing.
	if report := follow(t, follower, releaseWithout("v2")); report.changed() || origins.origins[id].Gone.Releases != 1 {
		t.Fatalf("report %+v, releases %d: following v2 again must count nothing", report, origins.origins[id].Gone.Releases)
	}
}

func TestCatalogFollower_RemovesAModelAfterEnoughReleasesWithoutItsOffering(t *testing.T) {
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	follower := NewCatalogFollower(store, origins, nil, WithCatalogRemoval(3, &fixedReferences{}))
	follow(t, follower, releaseWithout("v2"))
	follow(t, follower, releaseWithout("v3"))
	if _, ok := store.models[id]; !ok {
		t.Fatal("removed after two releases, want three")
	}
	if report := follow(t, follower, releaseWithout("v4")); report.Removed != 1 {
		t.Fatalf("report %+v: want the model removed", report)
	}
	if _, ok := store.models[id]; ok {
		t.Fatal("the model is still there after three releases without its offering")
	}
	if report := follow(t, follower, releaseWithout("v4")); report.changed() {
		t.Fatalf("report %+v: following v4 again must do nothing", report)
	}
}

func TestCatalogFollower_EnablesAgainAModelWhoseOfferingIsBack(t *testing.T) {
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	follower := NewCatalogFollower(store, origins, nil, WithCatalogRemoval(3, &fixedReferences{}))
	follow(t, follower, releaseWithout("v2"))
	follow(t, follower, releaseWithout("v3"))

	report := follow(t, follower, followRelease("v4", 3, 6, 128_000))
	m := store.models[id]
	if report.Enabled != 1 || !m.Enabled() || origins.origins[id].Gone != nil {
		t.Fatalf("report %+v, enabled %v, gone %+v: want the model enabled again and its count reset", report, m.Enabled(), origins.origins[id].Gone)
	}
	if m.PromptCostPer1KTokens() != 3000 || origins.origins[id].Version != "v4" {
		t.Fatalf("prompt cost %d, version %q: want the catalog change of v4 taken too", m.PromptCostPer1KTokens(), origins.origins[id].Version)
	}
	// Gone again: a fresh count, starting over.
	follow(t, follower, releaseWithout("v5"))
	if g := origins.origins[id].Gone; g == nil || g.Since != "v5" || g.Releases != 1 {
		t.Fatalf("gone %+v: want a count starting over at v5", g)
	}
}

func TestCatalogFollower_LeavesDisabledAModelTheOperatorDisabled(t *testing.T) {
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	store.models[id].(*model.BaseLLMModel).SetEnabled(false)
	follower := NewCatalogFollower(store, origins, nil, WithCatalogRemoval(3, &fixedReferences{}))

	if report := follow(t, follower, releaseWithout("v2")); report.Disabled != 0 || origins.origins[id].Gone.Disabled {
		t.Fatalf("report %+v, gone %+v: the operator disabled the model, not the follow", report, origins.origins[id].Gone)
	}
	if report := follow(t, follower, followRelease("v3", 2, 6, 128_000)); report.Enabled != 0 || store.models[id].Enabled() {
		t.Fatalf("report %+v: a model the operator disabled stays disabled", report)
	}
}

func TestCatalogFollower_RemovesNothingWhenTheReleaseLosesTheProvider(t *testing.T) {
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	follower := NewCatalogFollower(store, origins, nil, WithCatalogRemoval(1, &fixedReferences{}))
	release := followRelease("v2", 2, 6, 128_000)
	release.Providers = nil
	if report := follow(t, follower, release); report.changed() || !store.models[id].Enabled() || origins.origins[id].Gone != nil {
		t.Fatalf("report %+v: a release without the provider must leave its models as they are", report)
	}
}

func TestCatalogFollower_KeepsDisabledAModelStillReferenced(t *testing.T) {
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	refs := &fixedReferences{refs: []ModelReference{{ModelReferenceVirtualModel, "assistant"}}}
	follower := NewCatalogFollower(store, origins, nil, WithCatalogRemoval(1, refs))

	report := follow(t, follower, releaseWithout("v2"))
	if report.Referenced != 1 || report.Removed != 0 || report.Disabled != 1 {
		t.Fatalf("report %+v: want the model disabled and kept", report)
	}
	m, ok := store.models[id]
	if !ok || m.Enabled() {
		t.Fatal("a referenced model must stay, disabled")
	}
	if g := origins.origins[id].Gone; g == nil || len(g.Referenced) != 1 || g.Referenced[0] != "virtual_model:assistant" {
		t.Fatalf("gone %+v: want what references the model", g)
	}
}

func TestCatalogFollower_OnlyDisablesWithoutARemovalCount(t *testing.T) {
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	follower := NewCatalogFollower(store, origins, nil, WithCatalogRemoval(0, &fixedReferences{}))
	for _, v := range []string{"v2", "v3", "v4", "v5"} {
		follow(t, follower, releaseWithout(v))
	}
	if m, ok := store.models[id]; !ok || m.Enabled() || origins.origins[id].Gone.Releases != 4 {
		t.Fatal("with no removal count the model is disabled and kept")
	}
}

func TestCatalogFollower_CountsAgainAReleaseWhoseReferenceCheckFailed(t *testing.T) {
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	failing := NewCatalogFollower(store, origins, nil, WithCatalogRemoval(1, &fixedReferences{err: errors.New("down")}))
	if _, err := failing.Follow(context.Background(), releaseWithout("v2")); err == nil {
		t.Fatal("want the reference check failure")
	}
	if _, ok := store.models[id]; !ok || store.models[id].Enabled() || !origins.origins[id].Gone.Disabled {
		t.Fatal("want the model disabled and kept, its disabling remembered")
	}
	working := NewCatalogFollower(store, origins, nil, WithCatalogRemoval(1, &fixedReferences{}))
	if report := follow(t, working, releaseWithout("v3")); report.Removed != 1 {
		t.Fatalf("report %+v: want the model removed on the next release", report)
	}
}

func TestCatalogFollower_LeavesAModelWhoseOfferingTheEndpointNoLongerServes(t *testing.T) {
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	follower := NewCatalogFollower(store, origins, nil, WithCatalogRemoval(1, &fixedReferences{}))
	// The release still lists the offering, at an endpoint the provider is
	// not at, served through another API than the one the provider speaks.
	release := followRelease("v2", 2, 6, 128_000)
	release.Providers[0].Xolo.BaseURL = "https://api.example.net/v1"
	release.Providers[0].Offerings[0].APIType = "anthropic"
	if report := follow(t, follower, release); report.changed() || !store.models[id].Enabled() || origins.origins[id].Gone != nil {
		t.Fatalf("report %+v: an offering the release still lists must not count as gone", report)
	}
}

func TestCatalogFollower_DisablesAgainAModelEnabledWhileItsOfferingIsGone(t *testing.T) {
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	follower := NewCatalogFollower(store, origins, nil, WithCatalogRemoval(5, &fixedReferences{}))
	follow(t, follower, releaseWithout("v2"))
	store.models[id].(*model.BaseLLMModel).SetEnabled(true)

	if report := follow(t, follower, releaseWithout("v3")); report.Disabled != 1 || store.models[id].Enabled() {
		t.Fatalf("report %+v: want the model disabled again", report)
	}
	if g := origins.origins[id].Gone; g.Releases != 2 || !g.Disabled || g.Since != "v2" {
		t.Fatalf("gone %+v: want the count going on", g)
	}
}

func TestCatalogFollower_DoesNotDisableAModelWhoseOriginItCannotSave(t *testing.T) {
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	origins.saveErr = errors.New("down")
	follower := NewCatalogFollower(store, origins, nil, WithCatalogRemoval(5, &fixedReferences{}))
	if _, err := follower.Follow(context.Background(), releaseWithout("v2")); err == nil {
		t.Fatal("want the save failure")
	}
	if !store.models[id].Enabled() {
		t.Fatal("disabled without the record that the follow did it")
	}
	origins.saveErr = nil
	if report := follow(t, follower, releaseWithout("v2")); report.Disabled != 1 || !origins.origins[id].Gone.Disabled {
		t.Fatalf("report %+v: want the release counted again", report)
	}
}

func TestCatalogFollower_ReportsAReferencedModelOnceForTheSameReferences(t *testing.T) {
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	refs := &fixedReferences{refs: []ModelReference{{ModelReferenceVirtualModel, "assistant"}}}
	follower := NewCatalogFollower(store, origins, nil, WithCatalogRemoval(1, refs))
	follow(t, follower, releaseWithout("v2"))
	if report := follow(t, follower, releaseWithout("v3")); report.Referenced != 0 {
		t.Fatalf("report %+v: the same references are not reported again", report)
	}
	refs.refs = append(refs.refs, ModelReference{ModelReferenceTeam, "Red"})
	if report := follow(t, follower, releaseWithout("v4")); report.Referenced != 1 || len(origins.origins[id].Gone.Referenced) != 2 {
		t.Fatalf("report %+v: new references are reported", report)
	}
}

func TestCatalogFollower_DisablesOnTheNextFollowAModelWhoseDisableFailed(t *testing.T) {
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	follower := NewCatalogFollower(store, origins, nil, WithCatalogRemoval(5, &fixedReferences{}))
	store.refuse = map[string]bool{store.models[id].ProxyName(): true}
	if report := follow(t, follower, releaseWithout("v2")); report.Failed != 1 || !store.models[id].Enabled() {
		t.Fatalf("report %+v: want the disable refused", report)
	}
	store.refuse = nil
	// The same release, read again at the next refresh.
	report := follow(t, follower, releaseWithout("v2"))
	if report.Disabled != 1 || store.models[id].Enabled() {
		t.Fatalf("report %+v: want the model disabled on the next follow", report)
	}
	if g := origins.origins[id].Gone; g.Releases != 1 || !g.Disabled {
		t.Fatalf("gone %+v: the release is counted once", g)
	}
}

func TestCatalogFollower_TakesBackTheDisableRecordWhenTheDisableFails(t *testing.T) {
	store, origins, _, id := importedFromCatalog(t, followRelease("v1", 2, 6, 128_000), "USD", nil)
	follower := NewCatalogFollower(store, origins, nil, WithCatalogRemoval(5, &fixedReferences{}))
	store.refuse = map[string]bool{store.models[id].ProxyName(): true}
	follow(t, follower, releaseWithout("v2"))
	if g := origins.origins[id].Gone; g == nil || g.Disabled || g.Releases != 1 {
		t.Fatalf("gone %+v: want the release counted, without the record of a disable that failed", g)
	}
	// The operator disables the model; the offering comes back.
	store.refuse = nil
	store.models[id].(*model.BaseLLMModel).SetEnabled(false)
	if report := follow(t, follower, followRelease("v3", 2, 6, 128_000)); report.Enabled != 0 || store.models[id].Enabled() {
		t.Fatalf("report %+v: the operator disabled the model, it stays disabled", report)
	}
}
