package component

import (
	"context"
	stdhtml "html"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

func perModelUsage(label string, budget int64, upstream string, used int64) SubscriptionConstraintUsage {
	return SubscriptionConstraintUsage{
		Constraint: model.PlanConstraint{
			Kind:        model.ConstraintRollingWindow,
			Label:       label,
			Duration:    model.PlanDuration(5 * time.Hour),
			Scope:       model.PlanScopeModel,
			TokenBudget: &budget,
		},
		UpstreamModel: upstream,
		TokensUsed:    used,
	}
}

func rowModels(rows []subscriptionGaugeRow) []string {
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		names = append(names, r.Usage.UpstreamModel)
	}
	return names
}

func TestGroupSubscriptionConstraints_GroupsByConstraintAndSortsByPercentage(t *testing.T) {
	groups := groupSubscriptionConstraints([]SubscriptionConstraintUsage{
		perModelUsage("5h", 100, "a", 1),
		perModelUsage("5h", 100, "b", 27),
		perModelUsage("5h", 100, "c", 3),
		perModelUsage("week", 100, "a", 44),
	})

	if len(groups) != 2 {
		t.Fatalf("got %d groups, want one per constraint", len(groups))
	}
	if got := strings.Join(rowModels(groups[0].Rows), ","); got != "b,c,a" {
		t.Errorf("rows = %s, want them sorted by percentage, descending", got)
	}
	if groups[0].Kind != gaugeTokens {
		t.Errorf("group kind = %v, want tokens shared by every row", groups[0].Kind)
	}
	if len(groups[0].Folded) != 0 {
		t.Errorf("folded %d rows, want none within the first %d", len(groups[0].Folded), subscriptionVisibleRows)
	}
}

func TestGroupSubscriptionConstraints_FoldsTheLeastConstrainedButNeverWhatMatters(t *testing.T) {
	exhausted := perModelUsage("5h", 100, "exhausted", 0)
	exhausted.Exhausted = true
	throttled := perModelUsage("5h", 100, "throttled", 0)
	throttled.TokenMode = model.FairShareModeThrottled

	groups := groupSubscriptionConstraints([]SubscriptionConstraintUsage{
		perModelUsage("5h", 100, "m1", 50),
		perModelUsage("5h", 100, "m2", 40),
		perModelUsage("5h", 100, "m3", 30),
		perModelUsage("5h", 100, "m4", 4),
		exhausted,
		perModelUsage("5h", 100, "m5", 2),
		throttled,
		perModelUsage("5h", 100, "m6", 1),
	})

	g := groups[0]
	if got := strings.Join(rowModels(g.Rows), ","); got != "m1,m2,m3,exhausted,throttled" {
		t.Errorf("visible rows = %s, want the top %d plus the pinned ones", got, subscriptionVisibleRows)
	}
	if got := strings.Join(rowModels(g.Folded), ","); got != "m4,m5,m6" {
		t.Errorf("folded rows = %s", got)
	}
	if g.FoldedPeak != 4 {
		t.Errorf("folded peak = %d, want the highest percentage hidden", g.FoldedPeak)
	}
}

func TestGroupSubscriptionConstraints_DoesNotFoldASingleRow(t *testing.T) {
	groups := groupSubscriptionConstraints([]SubscriptionConstraintUsage{
		perModelUsage("5h", 100, "m1", 4),
		perModelUsage("5h", 100, "m2", 3),
		perModelUsage("5h", 100, "m3", 2),
		perModelUsage("5h", 100, "m4", 1),
	})
	if len(groups[0].Folded) != 0 || len(groups[0].Rows) != 4 {
		t.Errorf("folded %d rows, want a lone extra row shown rather than behind a toggle", len(groups[0].Folded))
	}
}

func TestNewSubscriptionGaugeRow_BarsTheMostConstrainedBudget(t *testing.T) {
	cu := perModelUsage("5h", 1000, "m", 100) // 10 % of the tokens
	value := int64(1000)
	cu.Constraint.ValueBudget = &value
	cu.ValueUsed = 600 // 60 % of the value
	cu.TokenMode = model.FairShareModeCapped
	cu.ValueMode = model.FairShareModeShared

	row := newSubscriptionGaugeRow(cu)
	if row.Kind != gaugeValue || row.Pct != 60 {
		t.Errorf("bar = (%v, %d), want the 60 %% value budget", row.Kind, row.Pct)
	}
	if row.OtherKind != gaugeTokens || row.OtherPct != 10 {
		t.Errorf("text gauge = (%v, %d), want the 10 %% token budget", row.OtherKind, row.OtherPct)
	}
	if row.OtherMode != model.FairShareModeCapped {
		t.Errorf("other mode = %q, want the token badge kept", row.OtherMode)
	}
}

func TestGroupSubscriptionConstraints_MixedKindsAreSaidPerRow(t *testing.T) {
	free := perModelUsage("5h", 0, "free", 100)
	free.Constraint.TokenBudget = nil
	groups := groupSubscriptionConstraints([]SubscriptionConstraintUsage{
		perModelUsage("5h", 100, "metered", 10),
		free,
	})
	if groups[0].Kind != gaugeNone {
		t.Errorf("group kind = %v, want none when a row has no bar", groups[0].Kind)
	}
	if got := strings.Join(rowModels(groups[0].Rows), ","); got != "metered,free" {
		t.Errorf("rows = %s, want the row without a bar last", got)
	}

	light := perModelUsage("5h", 0, "light", 10)
	light.Constraint.TokenBudget = nil
	groups = groupSubscriptionConstraints([]SubscriptionConstraintUsage{light, free})
	if got := strings.Join(rowModels(groups[0].Rows), ","); got != "free,light" {
		t.Errorf("rows = %s, want rows without a bar ranked by tokens consumed", got)
	}
}

func TestSubscriptionUsageSection_SaysTheSharedInformationOnce(t *testing.T) {
	var usages []SubscriptionConstraintUsage
	for _, m := range []string{"m1", "m2", "m3", "m4", "m5"} {
		cu := perModelUsage("5h", 100, m, 1)
		cu.OldestUsage = time.Now()
		usages = append(usages, cu)
	}
	usages[2].TokensUsed = 44

	provider := model.NewProvider("org-1", "Acme", "openai", "", "", "EUR")
	var out strings.Builder
	err := SubscriptionUsageSection([]SubscriptionProviderUsage{{Provider: provider, Constraints: usages}}).Render(context.Background(), &out)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	html := stdhtml.UnescapeString(out.String())

	if n := strings.Count(html, "Fenêtre glissante de 5h"); n != 1 {
		t.Errorf("window described %d times, want once for the constraint", n)
	}
	if n := strings.Count(html, "se libère dans"); n != len(usages) {
		t.Errorf("countdown shown %d times, want one per model", n)
	}
	if !strings.Contains(html, "+ 2 autres modèles, jusqu'à 1%") {
		t.Error("the two least constrained models should fold behind a toggle showing their peak")
	}
	if !strings.Contains(html, "Pic : 44% · 5h · m3") {
		t.Error("the card header should sum up the most constrained gauge")
	}
	if first, second := strings.Index(html, ">m3<"), strings.Index(html, ">m1<"); first < 0 || second < 0 || first > second {
		t.Error("the most constrained model should come first")
	}
}

func TestSubscriptionUsageSection_RendersProviderWideAndConcurrencyLines(t *testing.T) {
	budget := int64(100)
	maxConcurrent := 5
	usages := []SubscriptionConstraintUsage{
		{Constraint: model.PlanConstraint{Kind: model.ConstraintRollingWindow, Label: "5h", Duration: model.PlanDuration(5 * time.Hour), TokenBudget: &budget}},
		{Constraint: model.PlanConstraint{Kind: model.ConstraintConcurrency, Label: "bounded", MaxConcurrent: &maxConcurrent}, InFlight: 2},
		{Constraint: model.PlanConstraint{Kind: model.ConstraintConcurrency, Label: "unbounded"}, InFlight: 3},
	}

	provider := model.NewProvider("org-1", "Acme", "openai", "", "", "EUR")
	var out strings.Builder
	err := SubscriptionUsageSection([]SubscriptionProviderUsage{{Provider: provider, Constraints: usages}}).Render(context.Background(), &out)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	html := stdhtml.UnescapeString(out.String())

	for _, want := range []string{
		"Tous les modèles",             // the provider-wide line
		"aucune consommation en cours", // an idle sliding window says so
		"2 / 5",                        // the bounded concurrency gauge
		"3 requêtes simultanées en cours",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("render is missing %q", want)
		}
	}
}

func TestGroupSubscriptionConstraints_KeepsDifferentlyAnchoredConstraintsApart(t *testing.T) {
	anchor := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	anchored := perModelUsage("5h", 100, "a", 1)
	anchored.Constraint.WindowAnchor = &anchor
	groups := groupSubscriptionConstraints([]SubscriptionConstraintUsage{perModelUsage("5h", 100, "a", 1), anchored})
	if len(groups) != 2 {
		t.Errorf("got %d groups, want a sliding and a fixed window kept apart", len(groups))
	}
}

func TestSubscriptionUsageSection_AttributesTheFairShareNoteOnATwoBudgetLine(t *testing.T) {
	cu := perModelUsage("5h", 1000, "m", 100)
	value := int64(1000)
	cu.Constraint.ValueBudget = &value
	cu.ValueUsed = 600
	cu.ValueMode = model.FairShareModeThrottled
	cu.TokenMode = model.FairShareModeShared

	provider := model.NewProvider("org-1", "Acme", "openai", "", "", "EUR")
	var out strings.Builder
	err := SubscriptionUsageSection([]SubscriptionProviderUsage{{Provider: provider, Constraints: []SubscriptionConstraintUsage{cu}}}).Render(context.Background(), &out)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if html := stdhtml.UnescapeString(out.String()); !strings.Contains(html, "Valeur : ") {
		t.Error("the fair-share note should name the budget it applies to when the line shows two")
	}
}

func TestSubscriptionUsageSection_SaysARegimeSharedByBothBudgetsOnce(t *testing.T) {
	cu := perModelUsage("5h", 1000, "m", 100)
	value := int64(1000)
	cu.Constraint.ValueBudget = &value
	cu.ValueUsed = 600
	cu.TokenMode = model.FairShareModeThrottled
	cu.ValueMode = model.FairShareModeThrottled

	provider := model.NewProvider("org-1", "Acme", "openai", "", "", "EUR")
	var out strings.Builder
	err := SubscriptionUsageSection([]SubscriptionProviderUsage{{Provider: provider, Constraints: []SubscriptionConstraintUsage{cu}}}).Render(context.Background(), &out)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	html := stdhtml.UnescapeString(out.String())
	if n := strings.Count(html, "Part réduite"); n != 1 {
		t.Errorf("badge rendered %d times, want once for a regime both budgets share", n)
	}
	if strings.Contains(html, "Valeur : ") || strings.Contains(html, "Tokens : ") {
		t.Error("a regime shared by both budgets should not be attributed to one of them")
	}
}

func unlimitedUsage(label, upstream string, used int64) SubscriptionConstraintUsage {
	cu := perModelUsage(label, 0, upstream, used)
	cu.Constraint.TokenBudget = nil
	return cu
}

func TestSubscriptionFoldLabel_DoesNotSumUpUnlimitedRowsAsZeroPercent(t *testing.T) {
	gauged := []SubscriptionConstraintUsage{
		perModelUsage("5h", 100, "m1", 50),
		perModelUsage("5h", 100, "m2", 40),
		perModelUsage("5h", 100, "m3", 30),
	}

	cases := []struct {
		name  string
		extra []SubscriptionConstraintUsage
		want  string
	}{
		{"only unlimited", []SubscriptionConstraintUsage{unlimitedUsage("5h", "free1", 900_000_000), unlimitedUsage("5h", "free2", 1)}, "+ 2 autres modèles sans limite"},
		{"mixed", []SubscriptionConstraintUsage{perModelUsage("5h", 100, "m4", 4), unlimitedUsage("5h", "free1", 900_000_000)}, "+ 1 modèle(s) de plus, jusqu'à 4%, et 1 sans limite"},
		{"only gauged", []SubscriptionConstraintUsage{perModelUsage("5h", 100, "m4", 4), perModelUsage("5h", 100, "m5", 2)}, "+ 2 autres modèles, jusqu'à 4%"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			groups := groupSubscriptionConstraints(append(slices.Clone(gauged), tc.extra...))
			if got := subscriptionFoldLabel(context.Background(), groups[0]); got != tc.want {
				t.Errorf("fold label = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGroupSubscriptionConstraints_DoesNotDependOnEntryOrder(t *testing.T) {
	groups := groupSubscriptionConstraints([]SubscriptionConstraintUsage{
		perModelUsage("5h", 100, "a", 1),
		perModelUsage("week", 100, "a", 1),
		perModelUsage("5h", 100, "b", 2),
	})
	if len(groups) != 2 {
		t.Fatalf("got %d groups, want one per constraint whatever the entry order", len(groups))
	}
	if groups[0].Constraint.Label != "5h" || len(groups[0].Rows) != 2 {
		t.Errorf("first group = %s with %d rows, want 5h with both of its models", groups[0].Constraint.Label, len(groups[0].Rows))
	}
}

func TestSubscriptionUsageSection_SaysTheConsumptionAgainstTheShare(t *testing.T) {
	// An open plan widens the allowance: the bar reads half full while the
	// viewer already stands at three times their share.
	threshold := 0.7
	cu := perModelUsage("Mois", 600, "m", 300)
	cu.Constraint.ShareThreshold = &threshold
	cu.TokenMode = model.FairShareModeOpenPaced
	cu.TokenShare = 100

	provider := model.NewProvider("org-1", "Acme", "openai", "", "", "EUR")
	var out strings.Builder
	err := SubscriptionUsageSection([]SubscriptionProviderUsage{{Provider: provider, Constraints: []SubscriptionConstraintUsage{cu}}}).Render(context.Background(), &out)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	html := stdhtml.UnescapeString(out.String())
	for _, want := range []string{"300% de votre part", "Accès libre ralenti", "seuil de partage (70 %)", "jusqu'à 2 fois votre part"} {
		if !strings.Contains(html, want) {
			t.Errorf("rendered gauge lacks %q", want)
		}
	}
}

func TestSharePct(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mode        model.FairShareMode
		used, share int64
		want        int
	}{
		{"nominal under the share", model.FairShareModeShared, 50, 100, 0},
		{"nominal past the share", model.FairShareModeShared, 530, 100, 530},
		{"open under the share", model.FairShareModeOpen, 50, 100, 50},
		{"happy hour", model.FairShareModeHappyHour, 150, 100, 150},
		{"unknown share", model.FairShareModeOpen, 50, 0, 0},
		{"nothing consumed", model.FairShareModeOpen, 0, 100, 0},
	} {
		if got := sharePct(tc.mode, tc.used, tc.share); got != tc.want {
			t.Errorf("%s: sharePct = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// A budget of 0 is a cap reached from the start: its gauge is full, not
// missing, which would read as unlimited while every request is refused.
func TestNewSubscriptionGaugeRow_ZeroBudgetIsAFullGauge(t *testing.T) {
	tokens := newSubscriptionGaugeRow(perModelUsage("5h", 0, "m", 0))
	if tokens.Kind != gaugeTokens || tokens.Pct != 100 {
		t.Errorf("token gauge = (%v, %d), want a full token gauge", tokens.Kind, tokens.Pct)
	}

	cu := perModelUsage("5h", 0, "m", 0)
	cu.Constraint.TokenBudget = nil
	zero := int64(0)
	cu.Constraint.ValueBudget = &zero
	value := newSubscriptionGaugeRow(cu)
	if value.Kind != gaugeValue || value.Pct != 100 {
		t.Errorf("value gauge = (%v, %d), want a full value gauge", value.Kind, value.Pct)
	}

	cu.Constraint.ValueBudget = nil
	if unlimited := newSubscriptionGaugeRow(cu); unlimited.Kind != gaugeNone {
		t.Errorf("gauge = %v, want none without a budget", unlimited.Kind)
	}
}

// A zero budget refuses every request in every window: no countdown may
// promise room back, neither the reset of a fixed window nor the ageing out of
// a sliding one.
func TestSubscriptionUsage_AZeroBudgetGivesNoCountdown(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	usage := func(budget int64, anchored bool) SubscriptionConstraintUsage {
		cu := perModelUsage("5h", budget, "m", 50)
		cu.Constraint.Scope = ""
		cu.Anchored, cu.ResetAt, cu.OldestUsage = anchored, now.Add(time.Hour), now.Add(-time.Hour)
		return cu
	}
	// A context without a language renders French.
	for budget, wantCountdown := range map[int64]bool{0: false, 100: true} {
		g := groupSubscriptionConstraints([]SubscriptionConstraintUsage{usage(budget, false)})[0]
		figures := strings.Join(subscriptionGaugeFigures(ctx, g, g.Rows[0]), " | ")
		if got := strings.Contains(figures, "se libère dans"); got != wantCountdown {
			t.Errorf("budget %d, sliding window: figures = %q, want a release countdown: %v", budget, figures, wantCountdown)
		}

		g = groupSubscriptionConstraints([]SubscriptionConstraintUsage{usage(budget, true)})[0]
		timing := subscriptionGroupTiming(ctx, g)
		if got := strings.Contains(timing, "réinitialisation dans"); got != wantCountdown || !strings.HasPrefix(timing, "Fenêtre fixe de") {
			t.Errorf("budget %d, fixed window: timing = %q, want a reset countdown: %v", budget, timing, wantCountdown)
		}
	}
}

// An unused per-model constraint whose own budget is 0 still lets through the
// models with a budget of their own: its gauge is not full, as the dashboard
// keeps its key open.
func TestNewSubscriptionGaugeRow_AZeroBaseBudgetWithModelBudgetsIsNotFull(t *testing.T) {
	five := int64(5)
	cu := perModelUsage("5h", 0, "", 0)
	cu.Constraint.ModelBudgets = map[string]model.PlanBudget{"m": {TokenBudget: &five}}
	if row := newSubscriptionGaugeRow(cu); row.Pct != 0 {
		t.Errorf("gauge = %d%%, want 0%%: model m still has a budget", row.Pct)
	}
}

func TestSubscriptionKeysViewMarksARefusedKey(t *testing.T) {
	render := func(refused bool) string {
		var out strings.Builder
		keys := []SubscriptionKeyUsage{{}, {Label: "member 2", Refused: refused}}
		if err := subscriptionKeysView(keys).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	for _, key := range []string{"org.subscription.keys_refused", "org.subscription.key_refused", "org.subscription.key_refused_help"} {
		text := i18n.T(context.Background(), key)
		if got := strings.Count(render(true), text); got != 1 {
			t.Errorf("%q shown %d times with one refused key, want once", text, got)
		}
		if strings.Contains(render(false), text) {
			t.Errorf("%q shown without a refused key", text)
		}
	}
}
