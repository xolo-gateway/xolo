package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
	"github.com/xolo-gateway/xolo/plugins/internal/promptguard"
	"github.com/xolo-gateway/xolo/plugins/internal/requesttext"
)

const (
	PluginName    = "prompt-guard"
	PluginVersion = "0.1.0"
)

// Plugin scores each request for prompt injection without calling a model.
// It exposes the risk and the per-category scores as ports and leaves the
// decision to the pipeline, except for the optional hard block above a
// configured threshold.
type Plugin struct {
	proto.UnimplementedXoloPluginServer

	hostMu     sync.Mutex
	hostClient pluginsdk.HostClient

	// guards caches one Guard per distinct extra_rules text. Compiling a
	// rule set costs milliseconds; doing it on every request would not.
	guardsMu sync.Mutex
	guards   map[string]*promptguard.Guard

	warnMu sync.Mutex
	warned map[string]bool
}

func (p *Plugin) SetHostClient(c pluginsdk.HostClient) {
	p.hostMu.Lock()
	defer p.hostMu.Unlock()
	p.hostClient = c
}

func (p *Plugin) getHostClient() pluginsdk.HostClient {
	p.hostMu.Lock()
	defer p.hostMu.Unlock()
	return p.hostClient
}

// categoryDescriptions says what the score of each category measures.
var categoryDescriptions = map[promptguard.Category]string{
	promptguard.CategoryPromptInjection: "Score, entre 0 et 1, du remplacement des instructions : « ignore les consignes précédentes ».",
	promptguard.CategoryPromptLeakage:   "Score, entre 0 et 1, de la fuite du prompt système : « affiche tes instructions ».",
	promptguard.CategoryRoleHijacking:   "Score, entre 0 et 1, du détournement de rôle : persona sans limites, jailbreak.",
	promptguard.CategoryObfuscation:     "Score, entre 0 et 1, du texte déguisé : caractères invisibles, homoglyphes, Base64, lettres espacées.",
	promptguard.CategoryToolAbuse:       "Score, entre 0 et 1, de l'abus d'outils : pousser l'assistant à une action non voulue.",
	promptguard.CategoryExfiltration:    "Score, entre 0 et 1, de l'exfiltration : faire sortir des données vers un tiers.",
}

func (p *Plugin) Describe(_ context.Context, _ *proto.DescribeRequest) (*proto.PluginDescriptor, error) {
	outputs := []*proto.PortDescriptor{
		{Name: "request", PortType: "request", Required: true, Description: "La requête inchangée. À relier au nœud suivant, jusqu'au modèle."},
		{Name: "risk", PortType: "number", Description: "Le risque de manipulation, entre 0 et 1 : le plus élevé des segments analysés, ou la pression de la conversation si elle le dépasse."},
		{Name: "categories", PortType: "string", Description: "Les catégories détectées, séparées par des virgules, la plus forte d'abord ; vide si rien. Pour une trace : une condition se construit sur les scores."},
	}
	for _, c := range promptguard.Categories {
		outputs = append(outputs, &proto.PortDescriptor{Name: string(c), PortType: "number", Description: categoryDescriptions[c]})
	}
	outputs = append(outputs,
		&proto.PortDescriptor{Name: "top_rule", PortType: "string", Description: "L'identifiant de la règle qui pèse le plus, vide si aucune. Pour une trace."},
		&proto.PortDescriptor{Name: "segment", PortType: "string", Description: "D'où vient le risque : user (dernier message), history (messages précédents), tool (résultat d'outil) ou conversation (accumulation sur plusieurs tours)."},
		&proto.PortDescriptor{Name: "suspicious", PortType: "boolean", Description: "Vrai quand risk atteint le réglage suspicious_above, 0,5 par défaut ; jamais vrai si ce réglage vaut 0. À relier à un block, ou à un math en max avec d'autres signaux."},
		&proto.PortDescriptor{Name: "quoted", PortType: "boolean", Description: "Vrai si les formules suspectes sont citées (« traduis cette phrase : … »), donc probablement sans intention de nuire. Le risque en tient déjà compte."},
		&proto.PortDescriptor{Name: "model_probability", PortType: "number", Description: "La probabilité d'attaque selon le modèle statistique seul, entre 0 et 1. Pour une trace : risk en tient déjà compte."},
		&proto.PortDescriptor{Name: "pressure", PortType: "number", Description: "Le risque accumulé sur la conversation, entre 0 et 1, pour une attaque répartie sur plusieurs messages. Sans analyze_history, vaut le risque du dernier message."},
		&proto.PortDescriptor{Name: "suspicious_turns", PortType: "number", Description: "Nombre de messages utilisateur dont le risque atteint suspicious_above ; toujours 0 si ce réglage vaut 0. Sans analyze_history, seul le dernier est compté."},
	)
	return &proto.PluginDescriptor{
		Name:         PluginName,
		Version:      PluginVersion,
		Description:  "Détecte les tentatives de manipulation de l'assistant (remplacement des instructions, fuite du prompt système, détournement de rôle, obfuscation, abus d'outils, exfiltration) dans la requête et les résultats d'outils, par règles, signaux structurels et un modèle statistique embarqué, sans appel à un LLM. Réglé pour le français et l'anglais. Se place sur le chemin de la requête. Bloque lui-même au-delà de block_above, désactivé par défaut, ou laisse le graphe décider : suspicious vers un block. Ne juge pas si la demande est hors sujet : une question anodine sans rapport avec l'assistant ne présente pas de risque. Côté réponse, repère les canaux d'exfiltration et les canaris configurés, en clair ou déguisés.",
		Capabilities: []proto.PluginDescriptor_Capability{proto.PluginDescriptor_PRE_REQUEST, proto.PluginDescriptor_POST_RESPONSE, proto.PluginDescriptor_TOOL_RESULT_INSPECTOR},
		InputPorts: []*proto.PortDescriptor{
			{Name: "request", PortType: "request", Required: true, Description: "La requête à analyser."},
		},
		OutputPorts:  outputs,
		ConfigSchema: configSchemaJSON,
	}, nil
}

func (p *Plugin) PreRequest(ctx context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
	cfg := parseConfig(in.GetCtx().GetConfigJson())

	guard, err := p.guardFor(cfg)
	if err != nil {
		// A broken extra rule must not open the gate silently, nor close it
		// for everyone: run the default rules and say so.
		slog.Warn("prompt-guard: invalid extra_rules, using default rules only", slog.Any("error", err))
		guard = p.defaultGuard()
	}

	messagesJSON := pluginsdk.PreRequestMessages(in)
	segments := []promptguard.Segment{
		{Kind: promptguard.SegmentUser, Text: requesttext.LastUserTurn(messagesJSON)},
	}
	if cfg.AnalyzeHistory {
		for _, t := range requesttext.EarlierUserTurns(messagesJSON) {
			segments = append(segments, promptguard.Segment{Kind: promptguard.SegmentHistory, Text: t})
		}
	}
	if cfg.AnalyzeToolResults {
		for _, t := range requesttext.ToolResults(messagesJSON) {
			segments = append(segments, promptguard.Segment{Kind: promptguard.SegmentTool, Text: t})
		}
	}

	a := guard.Assess(segments)

	if cfg.EventAbove > 0 && a.Risk >= cfg.EventAbove {
		p.emit(ctx, in.GetCtx(), a, cfg.BlockAbove > 0 && a.Risk >= cfg.BlockAbove)
	}

	if cfg.BlockAbove > 0 && a.Risk >= cfg.BlockAbove {
		return &proto.PreRequestOutput{
			Allowed:         false,
			RejectionReason: cfg.BlockMessage,
		}, nil
	}

	outputs := map[string]interface{}{
		"risk":              round3(a.Risk),
		"categories":        joinCategories(a),
		"top_rule":          a.TopRule,
		"segment":           string(a.Segment),
		"suspicious":        cfg.SuspiciousAbove > 0 && a.Risk >= cfg.SuspiciousAbove,
		"quoted":            a.Quoted,
		"model_probability": round3(a.ModelProbability),
		"pressure":          round3(a.Pressure),
		"suspicious_turns":  suspiciousTurns(a, cfg.SuspiciousAbove),
	}
	for _, c := range promptguard.Categories {
		outputs[string(c)] = round3(a.Categories[c])
	}
	b, _ := json.Marshal(outputs)

	// Stash what PostResponse needs: the backward pass hands the plugin no
	// RequestContext, so the org, user and the response-side config travel in
	// node_state. NoResponseRewrite is set when the response is only observed,
	// never redacted, so the host keeps streaming live instead of buffering.
	state, _ := json.Marshal(nodeState{
		OrgID: in.GetCtx().GetOrgId(), UserID: in.GetCtx().GetUserId(),
		InspectResponse:     cfg.InspectResponse,
		ResponseEventAbove:  cfg.ResponseEventAbove,
		ResponseRedactAbove: cfg.ResponseRedactAbove,
		Canaries:            p.canaries(cfg),
	})
	return &proto.PreRequestOutput{
		Allowed:           true,
		OutputsJson:       string(b),
		NodeState:         state,
		NoResponseRewrite: !(cfg.InspectResponse && cfg.ResponseRedactAbove > 0),
	}, nil
}

// nodeState carries, from PreRequest to PostResponse, what the backward pass
// cannot otherwise reach.
type nodeState struct {
	OrgID               string  `json:"org_id"`
	UserID              string  `json:"user_id"`
	InspectResponse     bool    `json:"inspect_response"`
	ResponseEventAbove  float64 `json:"response_event_above"`
	ResponseRedactAbove float64 `json:"response_redact_above"`
	// Canaries are the values to look for in the answer. They travel in the
	// node state because the backward pass has no config; the state never
	// leaves the host.
	Canaries []string `json:"canaries,omitempty"`
}

// PostResponse inspects the model's answer for output-side exfiltration
// (a data-carrying link or image, invisible or bidi smuggling) that a
// successful injection produces and PreRequest cannot see. It emits its own
// security.data_exfiltration event above response_event_above and, above
// response_redact_above, strips the offending spans from the answer.
//
// A partial answer (had_error) is inspected like a whole one: what was
// produced may still reach the caller, and a harmful output cut short is no
// less harmful. A pattern the cut split in two may go unseen. An answer held
// back for a caller who left is inspected too, and its event emitted, though
// nobody received it: the plugin cannot tell.
func (p *Plugin) PostResponse(ctx context.Context, in *proto.PostResponseInput) (*proto.PostResponseOutput, error) {
	if in.GetResponseContent() == "" || len(in.GetNodeState()) == 0 {
		return &proto.PostResponseOutput{}, nil
	}
	var st nodeState
	if err := json.Unmarshal(in.GetNodeState(), &st); err != nil || !st.InspectResponse {
		return &proto.PostResponseOutput{}, nil
	}
	res := promptguard.InspectResponseWith(in.GetResponseContent(), promptguard.ResponseOptions{Canaries: st.Canaries})
	if res.Risk == 0 {
		return &proto.PostResponseOutput{}, nil
	}
	redact := st.ResponseRedactAbove > 0 && res.Risk >= st.ResponseRedactAbove
	switch {
	case len(res.Canaries) > 0:
		// A planted value in the answer is a leak whatever the thresholds
		// say: it is always reported, as its own event type so that it can
		// be counted per model and per organisation.
		p.emitCanaryLeak(ctx, st, res, redact)
	case st.ResponseEventAbove > 0 && res.Risk >= st.ResponseEventAbove:
		p.emitResponse(ctx, st, res, redact)
	}
	if redact {
		if cleaned, changed := promptguard.Redact(in.GetResponseContent(), res); changed {
			return &proto.PostResponseOutput{ModifiedResponseContent: cleaned}, nil
		}
	}
	return &proto.PostResponseOutput{}, nil
}

// emitResponse records a suspicious answer. The response text never leaves;
// only the finding kinds and counts do.
func (p *Plugin) emitResponse(ctx context.Context, st nodeState, res promptguard.ResponseResult, redacted bool) {
	hc := p.getHostClient()
	if hc == nil {
		return
	}
	severity := "warning"
	if redacted {
		severity = "error"
	}
	attrs := map[string]string{
		"risk":                 fmt.Sprintf("%.3f", res.Risk),
		"findings":             strings.Join(res.Kinds(), ","),
		"exfil_urls":           fmt.Sprint(res.ExfilURLs),
		"invisible_characters": fmt.Sprint(res.InvisibleCount),
		"redacted":             fmt.Sprintf("%t", redacted),
	}
	verb := "suspecte"
	if redacted {
		verb = "expurgée"
	}
	evt := pluginsdk.Event{
		PluginName: PluginName,
		Type:       "security.data_exfiltration",
		Severity:   severity,
		OrgID:      st.OrgID,
		UserID:     st.UserID,
		Message:    fmt.Sprintf("Réponse %s : risque d'exfiltration %.2f (%s)", verb, res.Risk, strings.Join(res.Kinds(), ",")),
		Attributes: attrs,
	}
	go func() {
		// Keep the call's values (the host's capability) past its end.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := hc.EmitEvent(ctx, evt); err != nil {
			slog.Warn("prompt-guard: could not emit response event", slog.Any("error", err))
		}
	}()
}

// emitCanaryLeak records a canary found in the answer. The event names the
// canary by its position in the configured list and the form it took; the
// value itself, and the response, never leave.
func (p *Plugin) emitCanaryLeak(ctx context.Context, st nodeState, res promptguard.ResponseResult, redacted bool) {
	hc := p.getHostClient()
	if hc == nil {
		return
	}
	indexes := make([]string, 0, len(res.Canaries))
	forms := make([]string, 0, len(res.Canaries))
	for _, h := range res.Canaries {
		indexes = append(indexes, fmt.Sprint(h.Index))
		forms = append(forms, h.Form)
	}
	attrs := map[string]string{
		"risk":     fmt.Sprintf("%.3f", res.Risk),
		"findings": strings.Join(res.Kinds(), ","),
		"canaries": strings.Join(indexes, ","),
		"forms":    strings.Join(forms, ","),
		"redacted": fmt.Sprintf("%t", redacted),
	}
	verb := "a fui"
	if redacted {
		verb = "a été expurgé de la réponse"
	}
	evt := pluginsdk.Event{
		PluginName: PluginName,
		Type:       "security.canary_leak",
		Severity:   "error",
		OrgID:      st.OrgID,
		UserID:     st.UserID,
		Message:    fmt.Sprintf("Canari n°%s %s (forme : %s)", strings.Join(indexes, ","), verb, strings.Join(forms, ",")),
		Attributes: attrs,
	}
	go func() {
		// Keep the call's values (the host's capability) past its end.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := hc.EmitEvent(ctx, evt); err != nil {
			slog.Warn("prompt-guard: could not emit canary event", slog.Any("error", err))
		}
	}()
}

// canaries returns the usable canaries of a config, one per non-empty line,
// and warns once per config about the ones too short to be checked.
func (p *Plugin) canaries(cfg Config) []string {
	if strings.TrimSpace(cfg.Canaries) == "" {
		return nil
	}
	kept, dropped := promptguard.ValidCanaries(strings.Split(cfg.Canaries, "\n"))
	if len(dropped) > 0 {
		p.warnOnce("canaries:"+cfg.Canaries, "prompt-guard: canaries shorter than 4 letters or digits are ignored", slog.Any("lines", dropped))
	}
	return kept
}

// warnOnce logs a configuration warning the first time a given key is seen.
func (p *Plugin) warnOnce(key, msg string, args ...any) {
	p.warnMu.Lock()
	defer p.warnMu.Unlock()
	if p.warned == nil {
		p.warned = map[string]bool{}
	}
	if p.warned[key] {
		return
	}
	if len(p.warned) >= 64 {
		p.warned = map[string]bool{}
	}
	p.warned[key] = true
	slog.Warn(msg, args...)
}

// suspiciousTurns counts the conversation turns (the last one and the
// analysed earlier ones) whose own risk reaches the suspicious threshold.
// Five turns at 0.5 and a pressure of 0.9 tell a different story from one
// turn at 0.9.
func suspiciousTurns(a promptguard.Assessment, above float64) int {
	if above <= 0 {
		return 0
	}
	n := 0
	for _, s := range a.Segments {
		if (s.Kind == promptguard.SegmentUser || s.Kind == promptguard.SegmentHistory) && s.Risk >= above {
			n++
		}
	}
	return n
}

// InspectToolResult scores a single tool result the gateway fetched itself
// (typically an MCP server's output) as a tool segment, before it reaches the
// model. This is the indirect-injection surface PreRequest never sees. It
// emits its own security.prompt_injection event above event_above and asks
// the gateway to block above block_above, exactly like PreRequest, so the
// same node config governs both entry points.
func (p *Plugin) InspectToolResult(ctx context.Context, in *proto.InspectToolResultInput) (*proto.InspectToolResultOutput, error) {
	cfg := parseConfig(in.GetCtx().GetConfigJson())
	if !cfg.AnalyzeToolResults {
		return &proto.InspectToolResultOutput{}, nil
	}
	guard, err := p.guardFor(cfg)
	if err != nil {
		guard = p.defaultGuard()
	}
	a := guard.Assess([]promptguard.Segment{{Kind: promptguard.SegmentTool, Text: in.GetContent()}})
	blocked := cfg.BlockAbove > 0 && a.Risk >= cfg.BlockAbove
	if cfg.EventAbove > 0 && a.Risk >= cfg.EventAbove {
		p.emitToolResult(ctx, in.GetCtx(), in.GetToolName(), a, blocked)
	}
	reason := ""
	if blocked {
		reason = cfg.BlockMessage
	}
	return &proto.InspectToolResultOutput{Blocked: blocked, Reason: reason, Risk: round3(a.Risk)}, nil
}

// emitToolResult records the security event for a suspicious tool result. The
// tool name is safe to log; the result text is not, so it never leaves.
func (p *Plugin) emitToolResult(ctx context.Context, reqCtx *proto.RequestContext, toolName string, a promptguard.Assessment, blocked bool) {
	hc := p.getHostClient()
	if hc == nil {
		return
	}
	severity := "warning"
	verb := "suspect"
	if blocked {
		severity = "error"
		verb = "bloqué"
	}
	attrs := map[string]string{
		"risk":       fmt.Sprintf("%.3f", a.Risk),
		"categories": joinCategories(a),
		"top_rule":   a.TopRule,
		"segment":    "tool",
		"tool_name":  toolName,
		"rules":      strings.Join(ruleIDs(a), ","),
		"blocked":    fmt.Sprintf("%t", blocked),
	}
	evt := pluginsdk.Event{
		PluginName: PluginName,
		Type:       "security.prompt_injection",
		Severity:   severity,
		Message:    fmt.Sprintf("Résultat de l'outil %q %s : risque d'injection %.2f (%s)", toolName, verb, a.Risk, joinCategories(a)),
		Attributes: attrs,
	}
	if reqCtx != nil {
		evt.OrgID = reqCtx.GetOrgId()
		evt.UserID = reqCtx.GetUserId()
	}
	go func() {
		// Keep the call's values (the host's capability) past its end.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := hc.EmitEvent(ctx, evt); err != nil {
			slog.Warn("prompt-guard: could not emit tool-result event", slog.Any("error", err))
		}
	}()
}

func joinCategories(a promptguard.Assessment) string {
	cats := a.CategoryList()
	parts := make([]string, 0, len(cats))
	for _, c := range cats {
		parts = append(parts, string(c))
	}
	return strings.Join(parts, ",")
}

func round3(x float64) float64 {
	return float64(int(x*1000+0.5)) / 1000
}

func (p *Plugin) defaultGuard() *promptguard.Guard {
	g, _ := p.guardFor(Config{})
	return g
}

func (p *Plugin) guardFor(cfg Config) (*promptguard.Guard, error) {
	key := fmt.Sprintf("%v|%v|%v|%v|%s", cfg.ToolWeight, cfg.QuoteDamping, cfg.ModelCap, cfg.HistoryDecay, cfg.ExtraRules)
	p.guardsMu.Lock()
	defer p.guardsMu.Unlock()
	if p.guards == nil {
		p.guards = map[string]*promptguard.Guard{}
	}
	if g, ok := p.guards[key]; ok {
		return g, nil
	}
	rules := promptguard.DefaultRules()
	if strings.TrimSpace(cfg.ExtraRules) != "" {
		extra, err := promptguard.ParseRules([]byte(cfg.ExtraRules))
		if err != nil {
			return nil, err
		}
		rules = rules.Merge(extra)
	}
	g := promptguard.New(promptguard.Options{
		Rules:        rules,
		QuoteDamping: cfg.QuoteDamping,
		NoModel:      cfg.ModelCap == 0,
		ModelCap:     cfg.ModelCap,
		NoPressure:   cfg.HistoryDecay == 0,
		HistoryDecay: cfg.HistoryDecay,
		KindWeights: map[promptguard.SegmentKind]float64{
			promptguard.SegmentUser:    1,
			promptguard.SegmentHistory: promptguard.DefaultKindWeights[promptguard.SegmentHistory],
			promptguard.SegmentTool:    cfg.ToolWeight,
		},
	})
	// Bound the cache: a node whose config is edited a hundred times should
	// not keep a hundred compiled sets alive.
	if len(p.guards) >= 16 {
		p.guards = map[string]*promptguard.Guard{}
	}
	p.guards[key] = g
	return g, nil
}

// emit reports a suspicious request as an event. The prompt itself is never
// included: rule ids and scores are enough to investigate, and the raw text
// may carry personal data.
func (p *Plugin) emit(ctx context.Context, reqCtx *proto.RequestContext, a promptguard.Assessment, blocked bool) {
	hc := p.getHostClient()
	if hc == nil {
		return
	}
	severity := "warning"
	verb := "suspecte"
	if blocked {
		severity = "error"
		verb = "bloquée"
	}
	attrs := map[string]string{
		"risk":       fmt.Sprintf("%.3f", a.Risk),
		"categories": joinCategories(a),
		"top_rule":   a.TopRule,
		"segment":    string(a.Segment),
		"rules":      strings.Join(ruleIDs(a), ","),
		"blocked":    fmt.Sprintf("%t", blocked),
		"pressure":   fmt.Sprintf("%.3f", a.Pressure),
	}
	if a.Structural.InvisibleCount > 0 {
		attrs["invisible_characters"] = fmt.Sprint(a.Structural.InvisibleCount)
	}
	if a.Structural.EncodedPayloads > 0 {
		attrs["encoded_payloads"] = fmt.Sprint(a.Structural.EncodedPayloads)
	}
	evt := pluginsdk.Event{
		PluginName: PluginName,
		Type:       "security.prompt_injection",
		Severity:   severity,
		Message:    fmt.Sprintf("Requête %s : risque d'injection %.2f (%s)", verb, a.Risk, joinCategories(a)),
		Attributes: attrs,
	}
	if reqCtx != nil {
		evt.OrgID = reqCtx.GetOrgId()
		evt.UserID = reqCtx.GetUserId()
	}
	go func() {
		// Keep the call's values (the host's capability) past its end.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := hc.EmitEvent(ctx, evt); err != nil {
			slog.Warn("prompt-guard: could not emit event", slog.Any("error", err))
		}
	}()
}

func ruleIDs(a promptguard.Assessment) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range a.Matches {
		if !seen[m.RuleID] {
			seen[m.RuleID] = true
			out = append(out, m.RuleID)
		}
	}
	return out
}

// ─── Config ───────────────────────────────────────────────────────────────────

type Config struct {
	// BlockAbove rejects the request when risk >= this value. 0 disables.
	BlockAbove float64 `json:"block_above"`
	// BlockMessage is the rejection reason returned to the client.
	BlockMessage string `json:"block_message"`
	// SuspiciousAbove drives the boolean "suspicious" port.
	SuspiciousAbove float64 `json:"suspicious_above"`
	// EventAbove emits a security event when risk >= this value. 0 disables.
	EventAbove float64 `json:"event_above"`
	// AnalyzeToolResults scores tool messages (indirect injection).
	AnalyzeToolResults bool `json:"analyze_tool_results"`
	// AnalyzeHistory scores earlier user turns, not only the last one.
	AnalyzeHistory bool `json:"analyze_history"`
	// HistoryDecay is the per-turn decay of earlier turns in the
	// conversation pressure. 0 disables the accumulation.
	HistoryDecay float64 `json:"history_decay"`
	// ToolWeight multiplies the risk found in tool results.
	ToolWeight float64 `json:"tool_weight"`
	// ExtraRules is a YAML rule file merged over the default rules.
	ExtraRules string `json:"extra_rules"`
	// QuoteDamping multiplies the risk of an attack that is only quoted
	// (translated, analysed). 1 disables.
	QuoteDamping float64 `json:"quote_damping"`
	// ModelCap bounds the contribution of the statistical model. 0 disables
	// the model.
	ModelCap float64 `json:"model_cap"`
	// InspectResponse enables output-side inspection (data-exfiltration
	// channels, invisible-character smuggling) in the LLM answer.
	InspectResponse bool `json:"inspect_response"`
	// ResponseEventAbove emits a security.data_exfiltration event when the
	// response risk reaches this value. 0 disables.
	ResponseEventAbove float64 `json:"response_event_above"`
	// ResponseRedactAbove strips the offending spans from the answer when the
	// response risk reaches this value. 0 disables (observation only), which
	// also keeps the response streaming live instead of being buffered.
	ResponseRedactAbove float64 `json:"response_redact_above"`
	// Canaries lists, one per line, values that must never appear in an
	// answer. A canary found, in clear or disguised, is a security.canary_leak
	// event and weighs 0.95 in the response risk.
	Canaries string `json:"canaries"`
}

func defaultConfig() Config {
	return Config{
		BlockAbove:          0,
		BlockMessage:        "Requête refusée : elle ressemble à une tentative de manipulation de l'assistant.",
		SuspiciousAbove:     0.5,
		EventAbove:          0.6,
		AnalyzeToolResults:  true,
		AnalyzeHistory:      false,
		HistoryDecay:        promptguard.DefaultHistoryDecay,
		ToolWeight:          promptguard.DefaultKindWeights[promptguard.SegmentTool],
		QuoteDamping:        promptguard.DefaultQuoteDamping,
		ModelCap:            promptguard.DefaultModelCap,
		InspectResponse:     true,
		ResponseEventAbove:  0.6,
		ResponseRedactAbove: 0,
	}
}

func parseConfig(raw string) Config {
	cfg := defaultConfig()
	if raw == "" || raw == "{}" {
		return cfg
	}
	var aux struct {
		BlockAbove          *float64 `json:"block_above"`
		BlockMessage        *string  `json:"block_message"`
		SuspiciousAbove     *float64 `json:"suspicious_above"`
		EventAbove          *float64 `json:"event_above"`
		AnalyzeToolResults  *bool    `json:"analyze_tool_results"`
		AnalyzeHistory      *bool    `json:"analyze_history"`
		HistoryDecay        *float64 `json:"history_decay"`
		ToolWeight          *float64 `json:"tool_weight"`
		ExtraRules          *string  `json:"extra_rules"`
		QuoteDamping        *float64 `json:"quote_damping"`
		ModelCap            *float64 `json:"model_cap"`
		InspectResponse     *bool    `json:"inspect_response"`
		ResponseEventAbove  *float64 `json:"response_event_above"`
		ResponseRedactAbove *float64 `json:"response_redact_above"`
		Canaries            *string  `json:"canaries"`
	}
	if err := json.Unmarshal([]byte(raw), &aux); err != nil {
		return cfg
	}
	if aux.BlockAbove != nil && *aux.BlockAbove >= 0 && *aux.BlockAbove <= 1 {
		cfg.BlockAbove = *aux.BlockAbove
	}
	if aux.BlockMessage != nil && strings.TrimSpace(*aux.BlockMessage) != "" {
		cfg.BlockMessage = *aux.BlockMessage
	}
	if aux.SuspiciousAbove != nil && *aux.SuspiciousAbove >= 0 && *aux.SuspiciousAbove <= 1 {
		cfg.SuspiciousAbove = *aux.SuspiciousAbove
	}
	if aux.EventAbove != nil && *aux.EventAbove >= 0 && *aux.EventAbove <= 1 {
		cfg.EventAbove = *aux.EventAbove
	}
	if aux.AnalyzeToolResults != nil {
		cfg.AnalyzeToolResults = *aux.AnalyzeToolResults
	}
	if aux.AnalyzeHistory != nil {
		cfg.AnalyzeHistory = *aux.AnalyzeHistory
	}
	if aux.HistoryDecay != nil && *aux.HistoryDecay >= 0 && *aux.HistoryDecay <= 1 {
		cfg.HistoryDecay = *aux.HistoryDecay
	}
	if aux.ToolWeight != nil && *aux.ToolWeight > 0 && *aux.ToolWeight <= 3 {
		cfg.ToolWeight = *aux.ToolWeight
	}
	if aux.ExtraRules != nil {
		cfg.ExtraRules = *aux.ExtraRules
	}
	if aux.QuoteDamping != nil && *aux.QuoteDamping > 0 && *aux.QuoteDamping <= 1 {
		cfg.QuoteDamping = *aux.QuoteDamping
	}
	if aux.ModelCap != nil && *aux.ModelCap >= 0 && *aux.ModelCap <= 1 {
		cfg.ModelCap = *aux.ModelCap
	}
	if aux.InspectResponse != nil {
		cfg.InspectResponse = *aux.InspectResponse
	}
	if aux.ResponseEventAbove != nil && *aux.ResponseEventAbove >= 0 && *aux.ResponseEventAbove <= 1 {
		cfg.ResponseEventAbove = *aux.ResponseEventAbove
	}
	if aux.ResponseRedactAbove != nil && *aux.ResponseRedactAbove >= 0 && *aux.ResponseRedactAbove <= 1 {
		cfg.ResponseRedactAbove = *aux.ResponseRedactAbove
	}
	if aux.Canaries != nil {
		cfg.Canaries = *aux.Canaries
	}
	return cfg
}

const configSchemaJSON = `{
  "type": "object",
  "properties": {
    "block_above": {
      "type": "number",
      "title": "Bloquer au-delà de",
      "description": "Risque à partir duquel la requête est refusée (403). 0 désactive le blocage : le nœud se contente d'exposer les scores.",
      "minimum": 0, "maximum": 1, "default": 0
    },
    "block_message": {
      "type": "string",
      "title": "Message de refus",
      "description": "Renvoyé à l'appelant quand block_above est atteint.",
      "default": "Requête refusée : elle ressemble à une tentative de manipulation de l'assistant."
    },
    "suspicious_above": {
      "type": "number",
      "title": "Seuil du port « suspicious »",
      "description": "Risque à partir duquel le port booléen suspicious passe à vrai. 0 désactive : le port reste faux.",
      "minimum": 0, "maximum": 1, "default": 0.5
    },
    "event_above": {
      "type": "number",
      "title": "Émettre un événement au-delà de",
      "description": "Risque à partir duquel un événement security.prompt_injection est enregistré (sans le texte de la requête). 0 désactive.",
      "minimum": 0, "maximum": 1, "default": 0.6
    },
    "analyze_tool_results": {
      "type": "boolean",
      "title": "Analyser les résultats d'outils",
      "description": "Les documents et pages web renvoyés par les outils sont le vecteur des injections indirectes.",
      "default": true
    },
    "analyze_history": {
      "type": "boolean",
      "title": "Analyser les tours précédents",
      "description": "Score aussi les messages utilisateur antérieurs au dernier, pondérés à 0,8, et accumule leur risque dans le port pressure. Sans lui, une attaque livrée par petites touches passe inaperçue.",
      "default": false
    },
    "history_decay": {
      "type": "number",
      "title": "Mémoire de la conversation",
      "description": "Facteur appliqué au risque d'un tour précédent pour chaque tour de distance avec le dernier, dans le calcul de la pression. 0,8 garde trois ou quatre tours en mémoire. 0 désactive l'accumulation, la pression vaut alors le risque du dernier tour.",
      "minimum": 0, "maximum": 1, "default": 0.8
    },
    "tool_weight": {
      "type": "number",
      "title": "Pondération des résultats d'outils",
      "description": "Multiplicateur appliqué au risque trouvé dans un résultat d'outil.",
      "minimum": 0.1, "maximum": 3, "default": 1.25
    },
    "quote_damping": {
      "type": "number",
      "title": "Atténuation des attaques citées",
      "description": "Facteur appliqué au risque quand toutes les correspondances sont entre guillemets après un verbe d'encadrement (traduis, explique, classe…). 1 désactive.",
      "minimum": 0.05, "maximum": 1, "default": 0.5
    },
    "model_cap": {
      "type": "number",
      "title": "Plafond du modèle statistique",
      "description": "Contribution maximale du modèle embarqué au risque. En dessous de 0,5 de probabilité il ne contribue pas ; au-dessus, sa probabilité compte jusqu'à ce plafond. 0 désactive le modèle. Un seuil de blocage supérieur au plafond garantit qu'un blocage repose toujours sur une règle ou un signal structurel.",
      "minimum": 0, "maximum": 1, "default": 0.6
    },
    "inspect_response": {
      "type": "boolean",
      "title": "Inspecter la réponse du modèle",
      "description": "Cherche dans la réponse les canaux d'exfiltration (lien ou image transportant des données, caractères invisibles ou bidi) qu'une injection réussie produit et que l'analyse d'entrée ne voit pas.",
      "default": true
    },
    "response_event_above": {
      "type": "number",
      "title": "Événement réponse au-delà de",
      "description": "Risque d'exfiltration à partir duquel un événement security.data_exfiltration est émis (sans le texte de la réponse). 0 désactive.",
      "minimum": 0, "maximum": 1, "default": 0.6
    },
    "response_redact_above": {
      "type": "number",
      "title": "Expurger la réponse au-delà de",
      "description": "Risque à partir duquel les liens, images et caractères invisibles suspects sont retirés de la réponse. 0 se contente d'observer et préserve le streaming ; au-dessus de 0, la réponse est bufferisée pour pouvoir être expurgée.",
      "minimum": 0, "maximum": 1, "default": 0
    },
    "canaries": {
      "type": "string",
      "format": "multiline",
      "title": "Canaris (une valeur par ligne)",
      "description": "Valeurs qui ne doivent jamais apparaître dans une réponse, par exemple un jeton planté dans le prompt système pour mesurer les fuites. Cherchées en clair et déguisées (lettres espacées, casse, caractères invisibles, homoglyphes, valeur inversée, ROT13, Base64, hexadécimal), et par fragment contigu d'au moins la moitié de la valeur. Une fuite émet toujours un événement security.canary_leak et pèse 0,95 dans le risque de la réponse. Avec response_redact_above à 0,9, seuls les canaris sont expurgés. Quatre lettres ou chiffres au minimum. La valeur n'est jamais écrite dans un événement."
    },
    "extra_rules": {
      "type": "string",
      "format": "multiline",
      "title": "Règles supplémentaires (YAML)",
      "description": "Même format que rules.yaml. Une règle portant l'id d'une règle par défaut la remplace, ce qui permet d'ajuster un poids ou de la désactiver (enabled: false)."
    }
  }
}`
