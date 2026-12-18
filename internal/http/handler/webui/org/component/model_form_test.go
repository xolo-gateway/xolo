package component

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

func TestThroughputBounds(t *testing.T) {
	for name, tc := range map[string]struct{ low, high, min, max float64 }{
		"in order":     {low: 100, high: 30, min: 30, max: 100},
		"reversed":     {low: 30, high: 100, min: 30, max: 100},
		"only maximum": {low: 100, max: 100},
		"only minimum": {high: 30, min: 30},
		"unset":        {},
	} {
		t.Run(name, func(t *testing.T) {
			m := &model.BaseLLMModel{}
			m.SetTokensPerSecLow(tc.low)
			m.SetTokensPerSecHigh(tc.high)
			vmodel := ModelFormVModel{Model: m}
			if got := minThroughput(vmodel); got != tc.min {
				t.Errorf("min = %v, want %v", got, tc.min)
			}
			if got := maxThroughput(vmodel); got != tc.max {
				t.Errorf("max = %v, want %v", got, tc.max)
			}
		})
	}
	if got := minThroughput(ModelFormVModel{IsNew: true}); got != 0 {
		t.Errorf("min of a new model = %v, want 0", got)
	}
}

// The min throughput is the slowest, which feeds the high energy scenario
// (tokens_per_sec_high); the max throughput feeds the low one. Binding a
// label to the other field inverts the energy range (#159).
func TestModelThroughputFieldsBinding(t *testing.T) {
	for name, tc := range map[string]struct{ low, high float64 }{
		"in order": {low: 100, high: 30},
		"reversed": {low: 30, high: 100},
	} {
		t.Run(name, func(t *testing.T) {
			m := &model.BaseLLMModel{}
			m.SetTokensPerSecLow(tc.low)
			m.SetTokensPerSecHigh(tc.high)
			var b strings.Builder
			if err := modelThroughputFields(ModelFormVModel{Model: m}, false).Render(context.Background(), &b); err != nil {
				t.Fatal(err)
			}
			fields := strings.Split(b.String(), `<div class="space-y-2">`)[1:]
			if len(fields) != 2 {
				t.Fatalf("%d throughput fields, want 2", len(fields))
			}
			for i, want := range [][]string{
				{"Débit min", `for="tokens_per_sec_high"`, `name="tokens_per_sec_high"`, `value="30"`},
				{"Débit max", `for="tokens_per_sec_low"`, `name="tokens_per_sec_low"`, `value="100"`},
			} {
				for _, w := range want {
					if !strings.Contains(fields[i], w) {
						t.Errorf("throughput field %d lacks %s", i, w)
					}
				}
			}
		})
	}
}

// renderModelForm renders the model form of m, which follows the catalog with
// the divergences given.
func renderModelForm(t *testing.T, m model.LLMModel, divergences ...service.CatalogDivergence) string {
	t.Helper()
	current, _ := url.Parse("http://xolo.test/orgs/acme/admin/providers")
	ctx := httpCtx.SetBaseURL(context.Background(), "http://xolo.test")
	ctx = httpCtx.SetCurrentURL(ctx, current)
	org := model.NewOrganization("tenant", "acme", "Acme", "")
	p := model.NewProvider(org.ID(), "Example", "openai", "https://api.example.com/v1", "key", "EUR")
	vmodel := ModelFormVModel{Org: org, Provider: p, Model: m}
	if len(divergences) > 0 {
		vmodel.CatalogOrigin = &model.CatalogOrigin{Provider: "example", Model: "large", Version: "v1"}
		vmodel.CatalogDivergences = divergences
	}
	var b strings.Builder
	if err := ModelForm(vmodel).Render(ctx, &b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// The whole form, not only its throughput fields, posts the min throughput
// as tokens_per_sec_high and the max as tokens_per_sec_low, once each.
func TestModelFormPostsEachThroughputOnce(t *testing.T) {
	m := model.NewLLMModel("", "org", "large", "large-latest", "", 0, 0)
	m.SetTokensPerSecLow(30)
	m.SetTokensPerSecHigh(100)
	html := renderModelForm(t, m)
	for name, value := range map[string]string{"tokens_per_sec_high": "30", "tokens_per_sec_low": "100"} {
		inputs := regexp.MustCompile(`<input[^>]*name="`+name+`"[^>]*>`).FindAllString(html, -1)
		if len(inputs) != 1 {
			t.Fatalf("%d inputs named %s, want 1", len(inputs), name)
		}
		if !strings.Contains(inputs[0], `value="`+value+`"`) {
			t.Errorf("%s = %s, want %s", name, inputs[0], value)
		}
	}
}

// The catalog panel tells which other throughput taking one writes too.
func TestModelCatalogPanelTellsTheOtherThroughputTaken(t *testing.T) {
	m := model.NewLLMModel("", "org", "large", "large-latest", "", 0, 0)
	html := renderModelForm(t, m,
		service.CatalogDivergence{Field: "tokens_per_sec_low", Current: "100", Catalog: "20", Also: "tokens_per_sec_high", AlsoCatalog: "10"},
		service.CatalogDivergence{Field: "tokens_per_sec_high", Current: "30", Catalog: "10"},
	)
	if !strings.Contains(html, "Reprend aussi « Débit minimal » du catalogue (10)") {
		t.Errorf("the panel does not tell that the min is taken too")
	}
	if strings.Count(html, "Reprend aussi") != 1 {
		t.Errorf("want the note on the max only")
	}
	html = renderModelForm(t, m, service.CatalogDivergence{Field: "tokens_per_sec_low", Current: "100", Catalog: "20", Also: "tokens_per_sec_high", AlsoCatalog: "0"})
	if !strings.Contains(html, "Efface aussi « Débit minimal », que le catalogue ne donne pas") {
		t.Errorf("the panel does not tell that the min is cleared")
	}
}

// A lone throughput saved before #336 shows under the label of the field it
// is stored in: tokens_per_sec_low under the max, tokens_per_sec_high under
// the min.
func TestThroughputCheckMessageNamesTheLabelShown(t *testing.T) {
	for name, tc := range map[string]struct {
		low, high float64
		want      string
	}{
		"stored low":  {low: 60, want: "affiché maintenant en Débit max (tok/s) : 60"},
		"stored high": {high: 25.5, want: "affiché maintenant en Débit min (tok/s) : 25.5"},
	} {
		t.Run(name, func(t *testing.T) {
			m := &model.BaseLLMModel{}
			m.SetTokensPerSecLow(tc.low)
			m.SetTokensPerSecHigh(tc.high)
			if got := throughputCheckMessage(context.Background(), m); !strings.Contains(got, tc.want) {
				t.Errorf("message = %q, want %q in it", got, tc.want)
			}
		})
	}
}
