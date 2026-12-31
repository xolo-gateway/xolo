//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	gormadapter "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/crypto"
	"gorm.io/gorm"
)

// Plugins built from the working tree and served to the server under test.
// fuzzy-evaluator (covered by its own unit tests) is left out on purpose;
// mcp-bridge runs against the fake MCP server of guides_test.go.
var e2ePlugins = []string{
	"pseudonymizer",
	"system-prompt",
	"time-restriction",
	"dummy-model",
	"request-inspector",
	"complexity-scorer",
	"text-classifier",
	"energy-estimator",
	"budget-pressure",
	"prompt-guard",
	"script-processor",
	"llm-classifier",
	"mcp-bridge",
}

// Models added on the fake provider. The fake answers any real model name,
// and fails every call to realModelBroken with a 503 so fallback chains can be
// exercised.
const (
	modelFast   = "acme/e2e-fast"
	modelStrong = "acme/e2e-strong"
	modelBroken = "acme/e2e-broken"
	// modelIndecis is wrapped by a pseudonymizer with the indecis engine.
	modelIndecis = "acme/" + realModelIndecis

	realModelBroken  = "e2e-broken"
	realModelIndecis = "e2e-indecis"
	// realModelUnavailable is wrapped by a pseudonymizer whose model cannot
	// be loaded, and which refuses the requests it cannot read.
	realModelUnavailable = "e2e-pseudo-unavailable"

	// A provider of type anthropic, pointed at the fake Messages endpoint,
	// with two models: one wrapped by a pseudonymizer middleware, one
	// reached directly. The direct one declares no cached-prompt tariff, so
	// the tariff fallback is exercised.
	providerAcmeAnthropic = "prov-acme-anthropic"
	modelClaude           = "acme/e2e-claude"
	modelClaudeID         = "mdl-e2e-claude"
	realModelClaude       = "e2e-claude"
	modelClaudeDirect     = "acme/e2e-claude-direct"
	modelClaudeDirectID   = "mdl-e2e-claude-direct"
	realModelClaudeDirect = "e2e-claude-direct"

	// Models wrapped by a middleware whose node returns messages the proxy
	// cannot convert, one per upstream format: reached only by the
	// fail-closed scenario.
	realModelBadMiddleware       = "e2e-bad-middleware"
	modelBadMiddleware           = "acme/" + realModelBadMiddleware
	realModelBadMiddlewareClaude = "e2e-bad-middleware-claude"
	modelBadMiddlewareClaude     = "acme/" + realModelBadMiddlewareClaude

	// A provider of type typesafe, pointed at the fake evaluation endpoint,
	// with one decision model.
	providerAcmeTypeSafe = "prov-acme-typesafe"
	modelJev             = "acme/e2e-jev"
	modelJevID           = "mdl-e2e-jev"
	realModelJev         = "jev-latest"
)

// Virtual models created by the harness, one per scenario family.
const (
	vmRouter       = "acme/e2e-router"          // complexity-scorer → compare → select → model
	vmLogic        = "acme/e2e-logic"           // value, math, compare, select, sample, context, trace
	vmDates        = "acme/e2e-dates"           // date_range, past and current → select → model
	vmFallback     = "acme/e2e-fallback"        // model_fallback: broken → fast
	vmSystemPrompt = "acme/e2e-system-prompt"   // system-prompt plugin
	vmSystemAppend = "acme/e2e-system-append"   // system-prompt plugin, append mode
	vmSystemClaude = "acme/e2e-system-claude"   // system-prompt plugin, append mode, anthropic upstream
	vmDummy        = "acme/e2e-dummy"           // dummy-model plugin (no upstream call)
	vmClosed       = "acme/e2e-closed"          // time-restriction, always outside the slots
	vmOpen         = "acme/e2e-open"            // time-restriction, always inside the slots
	vmGuard        = "acme/e2e-guard"           // prompt-guard in blocking mode
	vmTelemetry    = "acme/e2e-telemetry"       // request-inspector, text-classifier, energy-estimator, budget-pressure, script-processor → trace
	vmBlock        = "acme/e2e-block"           // prompt-guard risk → compare → block
	vmAgent        = "acme/e2e-agent"           // the guarded agent: system-prompt, pseudonymizer, prompt-guard → compare → block, llm-classifier → compare(text) → select, trace
	vmTraceCond    = "acme/e2e-trace-condition" // two traces, one whose condition holds and one whose condition does not
	vmHeaders      = "acme/e2e-headers"         // script-processor reading the allowed request headers → trace
	vmBadMessages  = "acme/e2e-bad-messages"    // script-processor returning messages the proxy cannot convert
	vmRewrite      = "acme/e2e-script-rewrite"  // system-prompt → script-processor rewriting the messages → model
	vmScriptAlone  = "acme/e2e-script-alone"    // script-processor rewriting the client's messages → model
	vmBadClaude    = "acme/e2e-bad-claude"      // the same, anthropic upstream
)

// badMessagesScript returns a conversation that is not one: the request must
// be refused rather than sent with the client's own messages.
const badMessagesScript = `export func(ctx) { return { messages: "pas une conversation" } }`

// pluginHeaderAllowlist is the server's XOLO_PLUGINS_HEADER_ALLOWLIST, in a
// case the server has to canonicalize.
const pluginHeaderAllowlist = "x-xolo-project, X-Tag"

const dummyTemplate = "Réponse factice pour {{.User}} : {{.LastMessage}}"

// ── Graph builder ────────────────────────────────────────────────────────────

// graph is a small builder keeping the fixtures readable: nodes are declared
// by type with their data, edges as "node.port" pairs.
type graph struct {
	g     model.PipelineGraph
	edges int
}

func newGraph() *graph { return &graph{} }

func (b *graph) node(id string, typ model.PipelineNodeType, data any) *graph {
	n := model.PipelineNode{ID: id, Type: typ, Position: model.NodePosition{X: float64(len(b.g.Nodes)) * 220, Y: 120}}
	if data != nil {
		n.Data = mustJSON(data)
	}
	b.g.Nodes = append(b.g.Nodes, n)
	return b
}

func (b *graph) generator(id string) *graph { return b.node(id, model.NodeTypeGenerator, nil) }
func (b *graph) sink(id string) *graph      { return b.node(id, model.NodeTypeSink, nil) }

func (b *graph) plugin(id, name, config string) *graph {
	data := model.PluginNodeData{PluginName: name}
	if config != "" {
		data.Config = json.RawMessage(config)
	}
	return b.node(id, model.NodeTypePlugin, data)
}

func (b *graph) modelNode(id, proxyName string) *graph {
	return b.node(id, model.NodeTypeModel, model.ModelNodeData{ProxyName: proxyName})
}

func (b *graph) modelRef(id, proxyName string) *graph {
	return b.node(id, model.NodeTypeModelRef, model.ModelRefNodeData{ProxyName: proxyName})
}

func (b *graph) value(id, portType, value string) *graph {
	return b.node(id, model.NodeTypeValue, model.ValueNodeData{PortType: portType, Value: value})
}

func (b *graph) compare(id, op string, threshold float64) *graph {
	return b.node(id, model.NodeTypeCompare, model.CompareNodeData{Op: op, Threshold: threshold})
}

func (b *graph) selectNode(id string) *graph { return b.node(id, model.NodeTypeSelect, nil) }

func (b *graph) compareText(id, op, expected string) *graph {
	return b.node(id, model.NodeTypeCompare, model.CompareNodeData{Op: op, Expected: expected})
}

func (b *graph) block(id, label, message string) *graph {
	return b.node(id, model.NodeTypeBlock, model.BlockNodeData{Label: label, Message: message})
}

func (b *graph) math(id, op string, weights ...float64) *graph {
	return b.node(id, model.NodeTypeMath, model.MathNodeData{Op: op, Weights: weights})
}

func (b *graph) sample(id string, percent float64, key string) *graph {
	return b.node(id, model.NodeTypeSample, model.SampleNodeData{Percent: percent, Key: key, Salt: "e2e"})
}

func (b *graph) context(id string) *graph {
	return b.node(id, model.NodeTypeContext, model.ContextNodeData{Timezone: "UTC"})
}

// dates is a date_range node active from start to end, days in UTC.
func (b *graph) dates(id, start, end string) *graph {
	return b.node(id, model.NodeTypeDateRange, model.DateRangeNodeData{Ranges: []model.DateRange{{Start: start, End: end}}})
}

// trace declares a trace node whose ports are given as "name:type" pairs.
func (b *graph) trace(id, label string, ports ...string) *graph {
	data := model.TraceNodeData{Label: label, Severity: "info"}
	for _, p := range ports {
		name, typ, _ := strings.Cut(p, ":")
		data.Inputs = append(data.Inputs, model.TraceInputDef{Name: name, PortType: typ})
	}
	return b.node(id, model.NodeTypeTrace, data)
}

func (b *graph) fallback(id string, models ...string) *graph {
	return b.node(id, model.NodeTypeModelFallback, model.ModelFallbackNodeData{Models: models})
}

// edge connects "source.port" to "target.port".
func (b *graph) edge(from, to string) *graph {
	src, srcPort, _ := strings.Cut(from, ".")
	dst, dstPort, _ := strings.Cut(to, ".")
	b.edges++
	b.g.Edges = append(b.g.Edges, model.PipelineEdge{
		ID: fmt.Sprintf("e%d", b.edges), Source: src, SourcePort: srcPort, Target: dst, TargetPort: dstPort,
	})
	return b
}

func (b *graph) json() string { return string(mustJSON(b.g)) }

// ── Fixtures ─────────────────────────────────────────────────────────────────

// prepareDatabase points the seeded OpenAI provider at the fake one and adds
// the models, middlewares and virtual models the scenarios rely on.
func prepareDatabase(dsn, providerURL, mcpURL string) error {
	db, err := openDB(dsn)
	if err != nil {
		return err
	}
	defer func() {
		if sqlDB, err := db.DB(); err == nil {
			sqlDB.Close()
		}
	}()

	if err := db.Model(&gormadapter.Provider{}).
		Where("id = ?", providerAcmeOpenAI).
		Update("base_url", providerURL).Error; err != nil {
		return fmt.Errorf("point provider at fake: %w", err)
	}

	if err := createAnthropicProvider(db, providerURL); err != nil {
		return err
	}
	if err := createTypeSafeProvider(db, providerURL); err != nil {
		return err
	}
	if err := createModels(db); err != nil {
		return err
	}
	if err := createMiddlewares(db); err != nil {
		return err
	}
	if err := createVirtualModels(db); err != nil {
		return err
	}
	if err := createGuideVirtualModels(db, mcpURL); err != nil {
		return err
	}
	if err := joinSeededTeam(db); err != nil {
		return err
	}
	return createPersonalHashModels(db)
}

// joinSeededTeam adds Carol to the seeded "analystes" team of Acme, which
// grants gpt-4o-mini and mistral-small. Carol keeps the organization-wide
// access of the builtin member role: the short names stay hers.
func joinSeededTeam(db *gorm.DB) error {
	if err := db.Create(&gormadapter.TeamMember{TeamID: teamAcmeAnalysts, MembershipID: membershipCarolAcme, CreatedAt: time.Now()}).Error; err != nil {
		return fmt.Errorf("join seeded team: %w", err)
	}
	return nil
}

// createAnthropicProvider clones the seeded OpenAI provider (whose API key is
// already encrypted with the seed secret) into a provider of type anthropic
// aimed at the fake, and gives it one model with a distinct cached-prompt
// tariff.
func createAnthropicProvider(db *gorm.DB, providerURL string) error {
	var source gormadapter.Provider
	if err := db.Where("id = ?", providerAcmeOpenAI).First(&source).Error; err != nil {
		return fmt.Errorf("load seeded provider: %w", err)
	}

	now := time.Now()
	p := source
	p.ID = providerAcmeAnthropic
	p.Name = "Anthropic (e2e)"
	p.Type = "anthropic"
	p.BaseURL = providerURL
	p.CreatedAt, p.UpdatedAt = now, now
	p.LLMModels = nil
	// The seeded OpenAI provider retries and rate-limits; neither belongs on
	// this clone, whose scenarios count upstream calls.
	p.RetryConfig = gormadapter.JSONColumn[model.RetryConfig]{}
	p.RateLimitConfig = gormadapter.JSONColumn[model.RateLimitConfig]{}
	if err := db.Create(&p).Error; err != nil {
		return fmt.Errorf("create anthropic provider: %w", err)
	}

	models := []*gormadapter.LLMModel{
		{
			ID: modelClaudeID, CreatedAt: now, UpdatedAt: now,
			ProviderID: providerAcmeAnthropic, OrgID: orgAcme,
			ProxyName: realModelClaude, RealModel: realModelClaude,
			Description:           "Modèle de test e2e servi par le faux endpoint Messages.",
			Enabled:               1,
			PromptCostPer1KTokens: 100, CachedPromptCostPer1KTokens: 10, CacheWritePromptCostPer1KTokens: 200, CompletionCostPer1KTokens: 500,
			ContextWindow: 200_000, OutputWindow: 8_192, ActiveParams: 8_000_000_000,
			TokensPerSecLow: 100, TokensPerSecHigh: 50,
		},
		{
			ID: modelClaudeDirectID, CreatedAt: now, UpdatedAt: now,
			ProviderID: providerAcmeAnthropic, OrgID: orgAcme,
			ProxyName: realModelClaudeDirect, RealModel: realModelClaudeDirect,
			Description:           "Modèle de test e2e sans middleware, sans tarif de cache.",
			Enabled:               1,
			PromptCostPer1KTokens: 100, CompletionCostPer1KTokens: 500,
			ContextWindow: 200_000, OutputWindow: 8_192, ActiveParams: 8_000_000_000,
			TokensPerSecLow: 100, TokensPerSecHigh: 50,
		},
		{
			ID: "mdl-" + realModelBadMiddlewareClaude, CreatedAt: now, UpdatedAt: now,
			ProviderID: providerAcmeAnthropic, OrgID: orgAcme,
			ProxyName: realModelBadMiddlewareClaude, RealModel: realModelBadMiddlewareClaude,
			Description:           "Modèle de test e2e derrière un middleware aux messages inconvertibles.",
			Enabled:               1,
			PromptCostPer1KTokens: 100, CompletionCostPer1KTokens: 500,
			ContextWindow: 200_000, OutputWindow: 8_192, ActiveParams: 8_000_000_000,
			TokensPerSecLow: 100, TokensPerSecHigh: 50,
		},
	}
	for _, m := range models {
		if err := db.Create(m).Error; err != nil {
			return fmt.Errorf("create model %s: %w", m.ProxyName, err)
		}
	}
	return nil
}

// createTypeSafeProvider clones the seeded OpenAI provider, like
// createAnthropicProvider, into a provider of type typesafe aimed at the
// fake, with one decision model.
func createTypeSafeProvider(db *gorm.DB, providerURL string) error {
	var source gormadapter.Provider
	if err := db.Where("id = ?", providerAcmeOpenAI).First(&source).Error; err != nil {
		return fmt.Errorf("load seeded provider: %w", err)
	}

	now := time.Now()
	p := source
	p.ID = providerAcmeTypeSafe
	p.Name = "TypeSafe (e2e)"
	p.Type = "typesafe"
	p.BaseURL = providerURL
	p.CreatedAt, p.UpdatedAt = now, now
	p.LLMModels = nil
	p.RetryConfig = gormadapter.JSONColumn[model.RetryConfig]{}
	p.RateLimitConfig = gormadapter.JSONColumn[model.RateLimitConfig]{}
	if err := db.Create(&p).Error; err != nil {
		return fmt.Errorf("create typesafe provider: %w", err)
	}

	m := &gormadapter.LLMModel{
		ID: modelJevID, CreatedAt: now, UpdatedAt: now,
		ProviderID: providerAcmeTypeSafe, OrgID: orgAcme,
		ProxyName: "e2e-jev", RealModel: realModelJev,
		Description:           "Modèle de décision e2e servi par le faux endpoint TypeSafe.",
		Enabled:               1,
		Kind:                  string(model.ModelKindDecision),
		PromptCostPer1KTokens: 100, CompletionCostPer1KTokens: 400,
	}
	if err := db.Create(m).Error; err != nil {
		return fmt.Errorf("create model %s: %w", m.ProxyName, err)
	}
	return nil
}

func createModels(db *gorm.DB) error {
	now := time.Now()
	names := append([]string{"e2e-fast", "e2e-strong", realModelBroken, realModelIndecis, realModelUnavailable, realModelBadMiddleware}, guideModels...)
	for _, name := range names {
		m := &gormadapter.LLMModel{
			ID: "mdl-" + name, CreatedAt: now, UpdatedAt: now,
			ProviderID: providerAcmeOpenAI, OrgID: orgAcme,
			ProxyName: name, RealModel: name,
			Description:           "Modèle de test e2e servi par le fournisseur factice.",
			Enabled:               1,
			PromptCostPer1KTokens: 100, CompletionCostPer1KTokens: 200,
			ContextWindow: 32_000, OutputWindow: 4_096, ActiveParams: 8_000_000_000,
			TokensPerSecLow: 100, TokensPerSecHigh: 50,
		}
		if err := db.Create(m).Error; err != nil {
			return fmt.Errorf("create model %s: %w", name, err)
		}
	}
	return nil
}

func createMiddlewares(db *gorm.DB) error {
	middlewares := []*gormadapter.Middleware{
		pseudonymizerMiddleware("mw-e2e-pseudo-tag", "e2e-pseudonymizer-tag", modelAcmeGPT4oMini,
			`{"language":"fr","strategy":"tag"}`),
		pseudonymizerMiddleware("mw-e2e-pseudo-hash", "e2e-pseudonymizer-hash", modelAcmeGPT4o,
			`{"language":"fr","strategy":"hash"}`),
		pseudonymizerMiddleware("mw-e2e-pseudo-claude", "e2e-pseudonymizer-claude", modelClaudeID,
			`{"language":"fr","strategy":"tag"}`),
		pseudonymizerMiddleware("mw-e2e-pseudo-indecis", "e2e-pseudonymizer-indecis", "mdl-"+realModelIndecis,
			`{"engine":"indecis","language":"fr","strategy":"tag"}`),
		pseudonymizerMiddleware("mw-e2e-pseudo-unavailable", "e2e-pseudonymizer-unavailable", "mdl-"+realModelUnavailable,
			`{"engine":"indecis","model_dir":"/nonexistent/indecis","offline":true,"on_failure":"block"}`),
		badMessagesMiddleware(),
	}
	for _, mw := range middlewares {
		if err := db.Create(mw).Error; err != nil {
			return fmt.Errorf("create middleware %s: %w", mw.ID, err)
		}
	}
	return nil
}

// pseudonymizerMiddleware builds a middleware wrapping a single LLM model with
// a pseudonymizer node: generator → pseudonymizer → model (passthrough) → sink.
func pseudonymizerMiddleware(id, name, targetModelID, pluginConfig string) *gormadapter.Middleware {
	g := newGraph().
		generator("gen").
		plugin("pseudo", "pseudonymizer", pluginConfig).
		node("llm", model.NodeTypeModel, model.ModelNodeData{Passthrough: true}).
		sink("out").
		edge("gen.request", "pseudo.request").
		edge("pseudo.request", "llm.request").
		edge("llm.response", "out.response")
	now := time.Now()
	return &gormadapter.Middleware{
		ID:          id,
		OrgID:       orgAcme,
		Name:        name,
		Enabled:     true,
		Priority:    5,
		TargetsJSON: string(mustJSON([]model.ModelRef{{Kind: model.ModelRefKindLLM, ID: targetModelID}})),
		GraphJSON:   g.json(),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
}

// badMessagesMiddleware wraps the bad-middleware models with a script that
// returns messages the proxy cannot convert:
// generator → script → model (passthrough) → sink.
func badMessagesMiddleware() *gormadapter.Middleware {
	g := newGraph().
		generator("gen").
		plugin("script", "script-processor", string(mustJSON(map[string]any{
			"script":  badMessagesScript,
			"inputs":  []map[string]string{{"name": "request", "portType": "request"}},
			"outputs": []map[string]string{{"name": "request", "portType": "request"}},
		}))).
		node("llm", model.NodeTypeModel, model.ModelNodeData{Passthrough: true}).
		sink("out").
		edge("gen.request", "script.request").
		edge("script.request", "llm.request").
		edge("llm.response", "out.response")
	now := time.Now()
	return &gormadapter.Middleware{
		ID:       "mw-e2e-bad-messages",
		OrgID:    orgAcme,
		Name:     "e2e-bad-messages",
		Enabled:  true,
		Priority: 5,
		TargetsJSON: string(mustJSON([]model.ModelRef{
			{Kind: model.ModelRefKindLLM, ID: "mdl-" + realModelBadMiddleware},
			{Kind: model.ModelRefKindLLM, ID: "mdl-" + realModelBadMiddlewareClaude},
		})),
		GraphJSON: g.json(),
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func createVirtualModels(db *gorm.DB) error {
	now := time.Now()
	for name, g := range virtualModelGraphs() {
		short := strings.TrimPrefix(name, "acme/")
		vm := &gormadapter.VirtualModel{
			ID: "vm-" + short, OrgID: orgAcme, Name: short,
			Description: "Modèle virtuel de test e2e.",
			GraphJSON:   g.json(),
			CreatedAt:   now, UpdatedAt: now,
		}
		if err := db.Create(vm).Error; err != nil {
			return fmt.Errorf("create virtual model %s: %w", name, err)
		}
	}
	return nil
}

// virtualModelGraphs declares every scenario pipeline, keyed by proxy name.
func virtualModelGraphs() map[string]*graph {
	return map[string]*graph{
		// Routing by complexity: the scorer feeds compare, select picks a
		// model_ref, and a trace keeps the decision visible.
		vmRouter: newGraph().
			generator("gen").
			plugin("scorer", "complexity-scorer", "").
			compare("cmp", "gt", 0.5).
			modelRef("strong", modelStrong).
			modelRef("fast", modelFast).
			selectNode("sel").
			trace("trace", "router", "complexity:number", "model_name:string").
			modelNode("llm", "").
			sink("out").
			edge("gen.request", "scorer.request").
			edge("scorer.complexity", "cmp.value").
			edge("cmp.result", "sel.condition").
			edge("strong.model_name", "sel.when_true").
			edge("fast.model_name", "sel.when_false").
			edge("sel.value", "llm.model_name").
			edge("scorer.complexity", "trace.complexity").
			edge("sel.value", "trace.model_name").
			edge("gen.request", "llm.request").
			edge("llm.response", "out.response"),

		// Pure built-in logic, fully deterministic: max(0.2, 0.9) > 0.5 picks
		// the strong model; a 0 % sample never selects; context exposes the
		// caller; everything lands in one trace event.
		vmLogic: newGraph().
			generator("gen").
			value("low", "number", "0.2").
			value("high", "number", "0.9").
			math("max", "max").
			compare("cmp", "gt", 0.5).
			modelRef("strong", modelStrong).
			modelRef("fast", modelFast).
			selectNode("sel").
			sample("canary", 0, "user").
			value("new", "string", "canary-model").
			value("old", "string", "stable-model").
			selectNode("canarySel").
			context("ctx").
			trace("trace", "logic", "score:number", "model_name:string", "selected:boolean", "canary:string", "user_id:string", "weekday:string").
			modelNode("llm", "").
			sink("out").
			edge("low.value", "max.a").
			edge("high.value", "max.b").
			edge("max.result", "cmp.value").
			edge("cmp.result", "sel.condition").
			edge("strong.model_name", "sel.when_true").
			edge("fast.model_name", "sel.when_false").
			edge("sel.value", "llm.model_name").
			edge("canary.selected", "canarySel.condition").
			edge("new.value", "canarySel.when_true").
			edge("old.value", "canarySel.when_false").
			edge("max.result", "trace.score").
			edge("sel.value", "trace.model_name").
			edge("canary.selected", "trace.selected").
			edge("canarySel.value", "trace.canary").
			edge("ctx.user_id", "trace.user_id").
			edge("ctx.weekday", "trace.weekday").
			edge("gen.request", "llm.request").
			edge("llm.response", "out.response"),

		// A contract over since 2020 and a period open since then: the strong
		// model is named, not the fast one.
		vmDates: newGraph().
			generator("gen").
			dates("contract", "", "2020-12-31").
			dates("after", "2021-01-01", "").
			modelRef("strong", modelStrong).
			modelRef("fast", modelFast).
			selectNode("current").
			selectNode("sel").
			modelNode("llm", "").
			sink("out").
			edge("after.active", "current.condition").
			edge("strong.model_name", "current.when_true").
			edge("fast.model_name", "current.when_false").
			edge("contract.active", "sel.condition").
			edge("fast.model_name", "sel.when_true").
			edge("current.value", "sel.when_false").
			edge("sel.value", "llm.model_name").
			edge("gen.request", "llm.request").
			edge("llm.response", "out.response"),

		vmFallback: newGraph().
			generator("gen").
			fallback("fb", modelBroken, modelFast).
			sink("out").
			edge("gen.request", "fb.request").
			edge("fb.response", "out.response"),

		vmSystemPrompt: newGraph().
			generator("gen").
			plugin("sys", "system-prompt", `{"system_prompt":"Tu es l'assistant e2e."}`).
			modelNode("llm", modelFast).
			sink("out").
			edge("gen.request", "sys.request").
			edge("sys.request", "llm.request").
			edge("llm.response", "out.response"),

		vmSystemAppend: newGraph().
			generator("gen").
			plugin("sys", "system-prompt", `{"system_prompt":"Tu es l'assistant e2e.","append":true}`).
			modelNode("llm", modelFast).
			sink("out").
			edge("gen.request", "sys.request").
			edge("sys.request", "llm.request").
			edge("llm.response", "out.response"),

		vmSystemClaude: newGraph().
			generator("gen").
			plugin("sys", "system-prompt", `{"system_prompt":"Tu es l'assistant e2e.","append":true}`).
			modelNode("llm", modelClaudeDirect).
			sink("out").
			edge("gen.request", "sys.request").
			edge("sys.request", "llm.request").
			edge("llm.response", "out.response"),

		vmDummy: newGraph().
			generator("gen").
			plugin("dummy", "dummy-model", string(mustJSON(map[string]any{"response_template": dummyTemplate}))).
			sink("out").
			edge("gen.request", "dummy.request").
			edge("dummy.response", "out.response"),

		vmClosed: timeRestrictedGraph(false),
		vmOpen:   timeRestrictedGraph(true),

		vmGuard: newGraph().
			generator("gen").
			plugin("guard", "prompt-guard", `{"block_above":0.6,"block_message":"Requête refusée par prompt-guard (e2e)."}`).
			modelNode("llm", modelFast).
			sink("out").
			edge("gen.request", "guard.request").
			edge("gen.request", "llm.request").
			edge("llm.response", "out.response"),

		// The same refusal as vmGuard, but decided by the pipeline: the guard
		// only scores, a compare sets the threshold and a block node refuses.
		vmBlock: newGraph().
			generator("gen").
			plugin("guard", "prompt-guard", `{}`).
			compare("cmp", "gt", 0.6).
			block("policy", "injection", "Requête refusée par la politique (e2e).").
			modelNode("llm", modelFast).
			sink("out").
			edge("gen.request", "guard.request").
			edge("guard.risk", "cmp.value").
			edge("cmp.result", "policy.condition").
			edge("gen.request", "llm.request").
			edge("llm.response", "out.response"),

		// A guarded agent assembled from the pieces above: the system prompt
		// frames the role, names leave pseudonymised, the guard scores and
		// the graph decides the refusal, a trace records the risk.
		// The classifier asks the fake provider, which echoes the last user
		// turn: a message that names the category classifies as it, any other
		// falls back to "support". The off-topic branch routes to the dummy
		// virtual model, so the answer tells which branch ran.
		vmAgent: newGraph().
			generator("gen").
			plugin("sys", "system-prompt", `{"system_prompt":"Tu es l'assistant support e2e."}`).
			plugin("pseudo", "pseudonymizer", `{"language":"fr","strategy":"tag"}`).
			plugin("guard", "prompt-guard", `{}`).
			compare("cmp", "gt", 0.6).
			block("policy", "injection", "Requête refusée par la politique de l'agent (e2e).").
			plugin("cls", "llm-classifier", string(mustJSON(map[string]any{
				"model": modelFast, "fallback_category": "support", "temperature": 0,
				"categories": []map[string]string{
					{"name": "support", "description": "Une question sur le service."},
					{"name": "hors_sujet", "description": "Tout le reste."},
				},
			}))).
			compareText("cmptext", "eq", "hors_sujet").
			modelRef("refus", vmDummy).
			modelRef("strong", modelFast).
			selectNode("sel").
			trace("trace", "agent", "risk:number", "category:string", "model_name:string").
			modelNode("llm", "").
			sink("out").
			edge("gen.request", "sys.request").
			edge("sys.request", "pseudo.request").
			edge("pseudo.request", "llm.request").
			edge("gen.request", "guard.request").
			edge("guard.risk", "cmp.value").
			edge("cmp.result", "policy.condition").
			edge("pseudo.request", "cls.request").
			edge("cls.category", "cmptext.text").
			edge("cmptext.result", "sel.condition").
			edge("refus.model_name", "sel.when_true").
			edge("strong.model_name", "sel.when_false").
			edge("sel.value", "llm.model_name").
			edge("guard.risk", "trace.risk").
			edge("cls.category", "trace.category").
			edge("sel.value", "trace.model_name").
			edge("llm.response", "out.response"),

		// Two traces recording the same value, the condition of one true and
		// of the other false: only the first may produce an event.
		vmTraceCond: newGraph().
			generator("gen").
			value("yes", "boolean", "true").
			value("no", "boolean", "false").
			value("score", "number", "0.83").
			trace("recorded", "condition-vraie", "score:number").
			trace("skipped", "condition-fausse", "score:number").
			modelNode("llm", modelFast).
			sink("out").
			edge("yes.value", "recorded.condition").
			edge("no.value", "skipped.condition").
			edge("score.value", "recorded.score").
			edge("score.value", "skipped.score").
			edge("gen.request", "llm.request").
			edge("llm.response", "out.response"),

		// A script reporting what it reads of the request headers: the
		// allowed ones, and whether the credentials reached it.
		vmHeaders: newGraph().
			generator("gen").
			plugin("script", "script-processor", string(mustJSON(map[string]any{
				"script": `export func(ctx) {
	value := func(name) { v := ctx.headers[name]; return is_undefined(v) ? "absent" : v }
	return { outputs: {
		project: value("X-Xolo-Project"),
		tag: value("X-Tag"),
		credentials: !is_undefined(ctx.headers["Authorization"]) || !is_undefined(ctx.headers["Cookie"]),
		count: len(ctx.headers)
	} }
}`,
				"outputs": []map[string]string{
					{"name": "project", "portType": "string"},
					{"name": "tag", "portType": "string"},
					{"name": "credentials", "portType": "boolean"},
					{"name": "count", "portType": "number"},
				},
			}))).
			trace("trace", "headers", "project:string", "tag:string", "credentials:boolean", "count:number").
			modelNode("llm", modelFast).
			sink("out").
			edge("script.project", "trace.project").
			edge("script.tag", "trace.tag").
			edge("script.credentials", "trace.credentials").
			edge("script.count", "trace.count").
			edge("gen.request", "llm.request").
			edge("llm.response", "out.response"),

		// A node whose messages cannot be converted, in front of each
		// upstream format.
		vmBadMessages: newGraph().
			generator("gen").
			plugin("script", "script-processor", string(mustJSON(map[string]any{
				"script":  badMessagesScript,
				"inputs":  []map[string]string{{"name": "request", "portType": "request"}},
				"outputs": []map[string]string{{"name": "request", "portType": "request"}},
			}))).
			modelNode("llm", modelFast).
			sink("out").
			edge("gen.request", "script.request").
			edge("script.request", "llm.request").
			edge("llm.response", "out.response"),

		// A script rewriting what the node before it rewrote.
		vmRewrite: newGraph().
			generator("gen").
			plugin("sys", "system-prompt", `{"system_prompt":"Tu es l'assistant e2e."}`).
			plugin("script", "script-processor", string(mustJSON(map[string]any{
				"script":  `export func(ctx) { return { messages: ctx.request["messages"] + [{role: "user", content: "ajout du script"}] } }`,
				"inputs":  []map[string]string{{"name": "request", "portType": "request"}},
				"outputs": []map[string]string{{"name": "request", "portType": "request"}},
			}))).
			modelNode("llm", modelFast).
			sink("out").
			edge("gen.request", "sys.request").
			edge("sys.request", "script.request").
			edge("script.request", "llm.request").
			edge("llm.response", "out.response"),

		vmScriptAlone: newGraph().
			generator("gen").
			plugin("script", "script-processor", string(mustJSON(map[string]any{
				"script":  `export func(ctx) { return { messages: ctx.request["messages"] + [{role: "user", content: "ajout du script"}] } }`,
				"inputs":  []map[string]string{{"name": "request", "portType": "request"}},
				"outputs": []map[string]string{{"name": "request", "portType": "request"}},
			}))).
			modelNode("llm", modelFast).
			sink("out").
			edge("gen.request", "script.request").
			edge("script.request", "llm.request").
			edge("llm.response", "out.response"),

		vmBadClaude: newGraph().
			generator("gen").
			plugin("script", "script-processor", string(mustJSON(map[string]any{
				"script":  badMessagesScript,
				"inputs":  []map[string]string{{"name": "request", "portType": "request"}},
				"outputs": []map[string]string{{"name": "request", "portType": "request"}},
			}))).
			modelNode("llm", modelClaudeDirect).
			sink("out").
			edge("gen.request", "script.request").
			edge("script.request", "llm.request").
			edge("llm.response", "out.response"),

		// Analysis plugins feeding one trace: their outputs become event
		// attributes the test can read back.
		vmTelemetry: newGraph().
			generator("gen").
			plugin("inspect", "request-inspector", "").
			plugin("classify", "text-classifier", "").
			plugin("energy", "energy-estimator", "").
			plugin("budget", "budget-pressure", "").
			plugin("script", "script-processor", string(mustJSON(map[string]any{
				"script":  `export func(ctx) { return { outputs: { double: ctx.inputs.n * 2 } } }`,
				"inputs":  []map[string]string{{"name": "n", "portType": "number"}},
				"outputs": []map[string]string{{"name": "double", "portType": "number"}},
			}))).
			trace("trace", "telemetry",
				"message_count:number", "input_tokens:number", "double:number",
				"category:string", "source:string",
				"energy_wh:number", "has_budget:boolean").
			modelNode("llm", modelFast).
			sink("out").
			edge("gen.request", "inspect.request").
			edge("gen.request", "classify.request").
			edge("gen.request", "budget.request").
			edge("inspect.input_tokens", "energy.input_tokens").
			edge("inspect.message_count", "script.n").
			edge("inspect.message_count", "trace.message_count").
			edge("inspect.input_tokens", "trace.input_tokens").
			edge("script.double", "trace.double").
			edge("classify.category", "trace.category").
			edge("classify.source", "trace.source").
			edge("energy.energy_wh", "trace.energy_wh").
			edge("budget.has_budget", "trace.has_budget").
			edge("gen.request", "llm.request").
			edge("llm.response", "out.response"),
	}
}

// timeRestrictedGraph wraps the fast model with a time-restriction node whose
// slots either cover the whole week (open) or only a day that is not today in
// UTC (closed), so the outcome does not depend on when the suite runs.
func timeRestrictedGraph(open bool) *graph {
	days := []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"}
	if !open {
		today := strings.ToLower(time.Now().UTC().Weekday().String())
		for i, d := range days {
			if d != today {
				days = days[i : i+1]
				break
			}
		}
	}
	cfg := mustJSON(map[string]any{
		"timezone": "UTC",
		"slots":    []map[string]any{{"days": days, "start": "00:00", "end": "23:59"}},
	})
	return newGraph().
		generator("gen").
		plugin("hours", "time-restriction", string(cfg)).
		modelNode("llm", modelFast).
		sink("out").
		edge("gen.request", "hours.request").
		edge("hours.request", "llm.request").
		edge("llm.response", "out.response")
}

// Personal graphs reuse the organization middleware's node ID. Only Alice's
// profile has an HMAC key; neither Carol nor the org graph may fall back to it.
func createPersonalHashModels(db *gorm.DB) error {
	g := newGraph().generator("gen").
		plugin("pseudo", "pseudonymizer", `{"language":"fr","strategy":"hash"}`).
		modelNode("llm", modelFast).sink("out").
		edge("gen.request", "pseudo.request").edge("pseudo.request", "llm.request").edge("llm.response", "out.response")
	now := time.Now()
	for _, user := range []string{"00000000-0000-4000-8000-000000000005", "00000000-0000-4000-8000-000000000007"} {
		vm := &gormadapter.PersonalVirtualModel{ID: "pvm-e2e-hash-" + user, UserID: user, Name: "e2e-personal-hash", GraphJSON: g.json(), CreatedAt: now, UpdatedAt: now}
		if err := db.Create(vm).Error; err != nil {
			return err
		}
	}
	encrypted, err := crypto.Encrypt(seedSecretKey, strings.Repeat("ab", 32))
	if err != nil {
		return err
	}
	return db.Create(&gormadapter.PluginNodeSecret{ID: "secret-e2e-personal-hash", OrgID: "~:00000000-0000-4000-8000-000000000005", PluginName: "pseudonymizer", NodeID: "pseudo", Key: "hash_key", ValueEncrypted: encrypted, CreatedAt: now, UpdatedAt: now}).Error
}
