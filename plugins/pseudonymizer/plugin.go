package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	goanon "github.com/bornholm/go-anon"
	"github.com/bornholm/go-anon/pkg/anonymizer"
	"github.com/bornholm/go-anon/pkg/modelstore"
	"github.com/bornholm/go-anon/pkg/ner"
	"github.com/bornholm/indecis-ner/recognizer"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// Plugin implémente proto.XoloPluginServer.
type Plugin struct {
	proto.UnimplementedXoloPluginServer

	mu         sync.Mutex
	store      *modelstore.Store
	anons      map[string]*anonymizer.Anonymizer
	detector   goanon.LanguageDetector
	candidates []string
	lastCfgKey string

	// models holds the indecis models, loaded once per directory and bias
	// whatever the config changes: see models.
	models models

	// detections outlives the anonymizers, dropped whenever another
	// configuration comes in: two nodes configured differently would keep
	// emptying it.
	detections *detectionCache

	// verifications keeps the reports of the verification across
	// anonymizers and configurations: the report only depends on the
	// material it was computed from, which go-anon's key covers. A request
	// only reads the entries of its sender: see verificationsOf.
	verifications goanon.VerificationCache

	hostMu     sync.Mutex
	hostClient pluginsdk.HostClient

	indexKeys indexKeys

	// emitting counts the emitEvent calls still under way, for a test to
	// assert an event was not emitted without guessing how long to wait.
	emitting sync.WaitGroup
}

// SetHostClient implémente pluginsdk.HostClientSetter : le runtime l'appelle une
// fois la connexion au XoloHostService établie (dans Initialize).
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

// emitEvent émet un événement de façon non bloquante (l'appel gRPC vers l'hôte
// ne doit pas ralentir le traitement de la requête).
func (p *Plugin) emitEvent(ctx context.Context, evt pluginsdk.Event) {
	hc := p.getHostClient()
	if hc == nil {
		return
	}
	p.emitting.Add(1)
	go func() {
		defer p.emitting.Done()
		// Keep the call's values (the host's capability) past its end.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := hc.EmitEvent(ctx, evt); err != nil {
			slog.Warn("pseudonymizer: could not emit event", slog.Any("error", err))
		}
	}()
}

// countEntities accumule dans counts le nombre d'entités détectées par type.
func countEntities(counts map[string]int, entities []ner.Entity) {
	for _, e := range entities {
		counts[string(e.Type)]++
	}
}

// summarizeEntities met en forme le décompte par type ("LOC:1,PER:2"), trié
// pour rester stable d'un événement à l'autre.
func summarizeEntities(counts map[string]int) string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s:%d", k, counts[k]))
	}
	return strings.Join(parts, ",")
}

// Motifs d'un échec de pseudonymisation, publiés dans l'événement associé.
const (
	passthroughConfigError     = "configuration invalide"
	passthroughRequestParse    = "corps de requête illisible"
	passthroughMessagesParse   = "messages illisibles"
	passthroughAnonymizerInit  = "anonymiseur indisponible"
	passthroughMarshalMessages = "sérialisation des messages impossible"
)

// onFailure decides of a request the node could not pseudonymize: refused when
// block is set, forwarded in clear otherwise. Either way an event says so, or
// nothing would tell that personal data may have reached the model, or why the
// request was refused. The error is published as is: it never holds user
// content.
func (p *Plugin) onFailure(ctx context.Context, in *proto.PreRequestInput, block bool, reason string, err error) *proto.PreRequestOutput {
	if block {
		return p.blockOnFailure(ctx, in, reason, err)
	}
	slog.WarnContext(ctx, "pseudonymizer: "+reason+", passing through", slog.Any("error", err))
	p.emitFailureEvent(ctx, in, "passthrough", "Requête transmise sans pseudonymisation : "+reason, reason, err)
	return passthroughOutput()
}

// blockOnFailure refuses a request the node could not pseudonymize. The
// caller is told the reason, not the error, which may name a path or an
// address of the server.
func (p *Plugin) blockOnFailure(ctx context.Context, in *proto.PreRequestInput, reason string, err error) *proto.PreRequestOutput {
	slog.WarnContext(ctx, "pseudonymizer: request blocked, "+reason, slog.Any("error", err))
	p.emitFailureEvent(ctx, in, "request.blocked", "Requête refusée, pseudonymisation impossible : "+reason, reason, err)
	return &proto.PreRequestOutput{
		Allowed: false,
		RejectionReason: "Requête refusée : elle n'a pas pu être pseudonymisée (" + reason + "), et rien n'a été transmis au modèle. " +
			"Si le refus persiste, contactez l'administrateur de l'organisation.",
	}
}

func (p *Plugin) emitFailureEvent(ctx context.Context, in *proto.PreRequestInput, eventType, message, reason string, err error) {
	attrs := map[string]string{"reason": reason}
	if err != nil {
		attrs["error"] = err.Error()
	}
	p.emitEvent(ctx, pluginsdk.Event{
		PluginName: "pseudonymizer",
		OrgID:      in.GetCtx().GetOrgId(),
		UserID:     in.GetCtx().GetUserId(),
		Type:       eventType,
		Severity:   "error",
		Message:    message,
		Attributes: attrs,
	})
}

func newPlugin() *Plugin {
	return &Plugin{
		anons:         make(map[string]*anonymizer.Anonymizer),
		detections:    newDetectionCache(maxDetectionCacheBytes, detectionCacheTTL),
		verifications: goanon.NewVerificationCache(maxVerificationCacheBytes, verificationCacheTTL),
	}
}

func (p *Plugin) Describe(_ context.Context, _ *proto.DescribeRequest) (*proto.PluginDescriptor, error) {
	return &proto.PluginDescriptor{
		Name:        "pseudonymizer",
		Version:     "0.1.0",
		Description: "Remplace les données personnelles et les secrets (noms, lieux, organisations, adresses électroniques, téléphones, IBAN, clés d'API…) par des jetons avant l'appel au modèle, puis rétablit les valeurs d'origine dans la réponse. À employer quand le modèle est hébergé hors de l'organisation. Se place sur le chemin de la requête, après les nœuds qui y ajoutent du texte et juste avant le modèle.",
		Capabilities: []proto.PluginDescriptor_Capability{
			proto.PluginDescriptor_PRE_REQUEST,
			proto.PluginDescriptor_POST_RESPONSE,
		},
		InputPorts: []*proto.PortDescriptor{
			{Name: "request", PortType: "request", Required: true, Description: "La requête à pseudonymiser."},
		},
		OutputPorts: []*proto.PortDescriptor{
			{Name: "request", PortType: "request", Description: "La requête pseudonymisée. À relier au nœud suivant : seul ce qui passe par cette sortie est protégé."},
		},
		ConfigSchema:    configSchemaJSON,
		DefaultRequired: true,
	}, nil
}

// passthroughOutput lets the request through untouched. No state is stashed, so
// PostResponse has nothing to restore: the host is told it can stream the
// response live rather than buffer it.
func passthroughOutput() *proto.PreRequestOutput {
	return &proto.PreRequestOutput{Allowed: true, NoResponseRewrite: true}
}

// newSession returns the anonymization session of one request, with a
// placeholder nonce derived from who sends it through which node.
//
// go-anon draws a random nonce per session by default, so the same history
// came out as ⟦PERSON_1_769a07⟧ on one turn and ⟦PERSON_1_f59c52⟧ on the next.
// Every turn then rewrote the whole conversation, and the upstream prompt cache
// never reached past the client's system prompt (#85). The numbering already
// follows the order of appearance, so with a stable nonce an append-only
// conversation keeps the prefix it sent on the previous turn.
//
// A derived nonce does not weaken the protection against injected
// placeholders: any ⟦…⟧ already present in the content is neutralized before
// anonymization, whatever its nonce, so nothing restores it. The nonce is
// predictable from the org, user and node IDs and the same across a sender's
// conversations, which tells the provider nothing it does not already know
// from the API key the request comes with.
func newSession(ctx context.Context, reqCtx *proto.RequestContext) *anonymizer.Session {
	if reqCtx.GetUserId() == "" && reqCtx.GetOrgId() == "" {
		// The host always resolves a user before a pipeline runs, so this
		// should not happen. If it does, every turn gets a new nonce and the
		// upstream prompt cache breaks again: say so rather than hide it.
		slog.WarnContext(ctx, "pseudonymizer: request without org nor user, falling back to a random placeholder nonce")
		return anonymizer.NewSession()
	}

	digest := sha256.Sum256([]byte(reqCtx.GetOrgId() + "\x00" + reqCtx.GetUserId() + "\x00" + reqCtx.GetNodeId()))
	session, err := anonymizer.NewSessionFromState(anonymizer.SessionState{
		Version: anonymizer.SessionStateVersion,
		Nonce:   hex.EncodeToString(digest[:3]),
	})
	if err != nil {
		// Unreachable while the state carries the current version. Logged all
		// the same: a random nonce would break the prompt cache on every turn.
		slog.WarnContext(ctx, "pseudonymizer: could not derive the placeholder nonce, falling back to a random one", slog.Any("error", err))
		return anonymizer.NewSession()
	}
	return session
}

func (p *Plugin) PreRequest(ctx context.Context, in *proto.PreRequestInput) (reqOut *proto.PreRequestOutput, reqErr error) {
	cfg, err := parseConfig(in.GetCtx().GetConfigJson())
	if err != nil {
		return p.onFailure(ctx, in, unreadableConfigBlocks(in.GetCtx().GetConfigJson()), passthroughConfigError, err), nil
	}

	// Resolve request body: prefer from input port, fall back to Model (full request body JSON).
	requestJSON := ""
	if inputs, err := pluginsdk.PreRequestInputs(in); err == nil {
		if v, ok := inputs["request"].(string); ok {
			requestJSON = v
		}
	}
	if requestJSON == "" {
		requestJSON = in.Model
	}

	// Parse full request body to modify the messages field and rebuild it.
	var requestBody map[string]any
	if requestJSON != "" {
		if err := json.Unmarshal([]byte(requestJSON), &requestBody); err != nil {
			return p.onFailure(ctx, in, cfg.blocksOnFailure(), passthroughRequestParse, err), nil
		}
	}

	messagesJSON := pluginsdk.PreRequestMessages(in)

	var messages []map[string]any
	if err := json.Unmarshal([]byte(messagesJSON), &messages); err != nil {
		return p.onFailure(ctx, in, cfg.blocksOnFailure(), passthroughMessagesParse, err), nil
	}

	// Resolve the language of the conversation (explicit config or automatic
	// detection on the raw, not-yet-anonymized text) and get the matching
	// anonymizer.
	language, anon, err := p.resolveAnonymizer(ctx, cfg, messages)
	if err != nil {
		return p.onFailure(ctx, in, cfg.blocksOnFailure(), passthroughAnonymizerInit, err), nil
	}

	slog.DebugContext(ctx, "pseudonymizer: anonymizing messages",
		slog.Int("count", len(messages)),
		slog.String("language", language),
		slog.Bool("language_auto", cfg.Language == LanguageAuto),
		slog.String("strategy", cfg.Strategy),
	)

	ctx = withDetectionScope(ctx, in.GetCtx().GetOrgId(), in.GetCtx().GetUserId())

	// Anonymize all text content using a shared session for consistent numbering.
	// Non-anonymizable attachments (documents, files…) are removed and tracked.
	session := newSession(ctx, in.GetCtx())
	anonymOpts, err := buildAnonymizeOptions(ctx, cfg, in.GetCtx(), p.getHostClient(), p.verifications)
	if err != nil {
		// Fail-closed: a hash strategy without a usable key cannot protect
		// anything, so the request is refused rather than forwarded in clear.
		slog.WarnContext(ctx, "pseudonymizer: request blocked, anonymization options unavailable", slog.Any("error", err))
		p.emitEvent(ctx, pluginsdk.Event{
			PluginName: "pseudonymizer",
			OrgID:      in.GetCtx().GetOrgId(),
			UserID:     in.GetCtx().GetUserId(),
			Type:       "request.blocked",
			Severity:   "error",
			Message:    "Requête refusée : " + err.Error(),
			Attributes: map[string]string{
				"reason":   "hash_key_missing",
				"error":    err.Error(),
				"strategy": cfg.Strategy,
			},
		})
		return &proto.PreRequestOutput{
			Allowed:         false,
			RejectionReason: "Requête refusée par le pseudonymiseur : " + err.Error() + ". Contactez l'administrateur de l'organisation.",
		}, nil
	}
	var keyStore indexKeyStore
	if host := p.getHostClient(); host != nil {
		keyStore = host
	}
	if indexOpt, err := p.indexKeys.indexKeyOption(ctx, cfg, in.GetCtx(), keyStore); err != nil {
		// The request is still served, its placeholders numbered in order of
		// appearance: a placeholder kept from an earlier turn may then be
		// restored to another entity (#56).
		slog.WarnContext(ctx, "pseudonymizer: placeholder indexes follow the order of appearance, no index key", slog.Any("error", err))
		p.emitEvent(ctx, pluginsdk.Event{
			PluginName: "pseudonymizer",
			OrgID:      in.GetCtx().GetOrgId(),
			UserID:     in.GetCtx().GetUserId(),
			Type:       eventIndexKeyUnavailable,
			Severity:   "warning",
			Message:    "Jetons numérotés dans l'ordre d'apparition, clé d'index indisponible : " + err.Error(),
			Attributes: map[string]string{
				"error":    err.Error(),
				"strategy": cfg.Strategy,
			},
		})
	} else if indexOpt != nil {
		anonymOpts = append(anonymOpts, indexOpt)
	}

	var (
		removedParts         []removedPart
		processedAttachments int
		// typeCounts compte par type les entités effectivement pseudonymisées,
		// pour l'événement — en cohérence avec len(session.Mapping).
		typeCounts = map[string]int{}
		// anonymizeFailures compte les contenus transmis tels quels parce que
		// leur anonymisation a échoué : ils ont pu porter des données
		// personnelles jusqu'au modèle.
		anonymizeFailures int
		lastAnonymizeErr  error
		// observedLeaks gathers what the verification found in the contents
		// it let through (verifyObserve), for one event per request. Keyed as
		// leakValues: one value repeated, or sent back with the history, is
		// one leak.
		observedLeaks = map[string]anonymizer.Leak{}
		// leakValues holds what Detect found in content deliberately forwarded
		// without rewriting (a thinking block, a web_search call, an
		// unrecognized block type). Never added to session.Mapping, so kept
		// apart from typeCounts, which stays about what was actually replaced.
		//
		// Keyed by entity type and a digest of the normalized surface form,
		// which does two things. Distinct values, because the event sets this
		// count beside `entities` — len(session.Mapping) — and one address
		// quoted five times in a thinking block is one leak, not five. And a
		// digest rather than the text, because deduplicating does not require
		// holding the personal data itself for the life of the request. The
		// normalization matches the session's, so the two sides count the same
		// unit: "Marc Durand" and "marc durand" are one value on both.
		leakValues = map[string]bool{}
		// neutralizedPlaceholders compte les placeholders du nœud trouvés
		// dans le contenu reçu et rendus inertes. Un contenu dont
		// l'anonymisation échoue part tel quel, placeholders compris : il
		// relève de anonymizeFailures, pas de ce compte.
		neutralizedPlaceholders int
		// replacedToolPayloads counts, by tool block and payload type
		// ("tool_result/image"), what a tool returned that the node could not
		// read and replaced by a note, and truncatedToolOutputs the tool
		// outputs cut at the character bound: neither refuses the request,
		// both are reported (#21, #18).
		replacedToolPayloads = map[string]int{}
		truncatedToolOutputs int
	)

	// The observed leaks are reported however the request ends, and say what
	// became of it: refused for another reason after a content was observed,
	// nothing reached the model.
	defer func() {
		if len(observedLeaks) == 0 {
			return
		}
		report := &anonymizer.VerificationReport{Leaks: slices.Collect(maps.Values(observedLeaks))}
		emitLeakEvent(ctx, in, report, leakAction(reqOut), p.getHostClient())
	}()

	// detectKept expose la détection en lecture seule sur laquelle s'appuient les
	// chemins qui transmettent un contenu sans le réécrire.
	detectKept := func(text string) ([]ner.Entity, error) {
		entities, err := anon.Detect(ctx, text)
		if err != nil {
			return nil, err
		}
		kept := keepDetectedTypes(entities, cfg.SkipTypes)
		for _, e := range kept {
			leakValues[leakKey(e)] = true
		}
		return kept, nil
	}

	// detectLeak scanne en lecture seule un contenu qui ne sera pas réécrit.
	// Le comptage se fait dans detectKept, une fois par valeur distincte.
	detectLeak := func(text string) {
		if text == "" {
			return
		}
		if _, err := detectKept(text); err != nil {
			slog.WarnContext(ctx, "pseudonymizer: failed to scan unpseudonymized content", slog.Any("error", err))
		}
	}

	// detectLeakIn fait le même travail sur une forme entière, quelle qu'elle
	// soit. Une feuille sur laquelle le scan échoue ne l'arrête pas : les
	// autres sont lues quand même, et detectKept inscrit chaque valeur au fil
	// de la descente.
	detectLeakIn := func(v any, partType string) {
		err := detectLeaves(v, detectKept)
		if err != nil {
			slog.WarnContext(ctx, "pseudonymizer: failed to scan unpseudonymized part",
				slog.String("type", partType),
				slog.Any("error", err),
			)
		}
	}

	// anonymize is the one entry point to the anonymizer for this request: it
	// shares the session, so a value always gets the same placeholder.
	//
	// go-anon refuses a text that already holds a placeholder, and a refused
	// content leaves in clear: one placeholder the model invented, kept by the
	// client in its history, switched pseudonymization off for the rest of
	// the conversation (#113). The placeholders are masked first, see
	// maskPlaceholders.
	ownPlaceholder := ownedBy(session.Nonce())
	// checkpoint, set by atomically while a block is rewritten, takes the
	// snapshot that block would roll back to: called before the first
	// anonymization of the block, so a block with nothing to rewrite costs
	// no copy of the mapping.
	var checkpoint func()
	anonymize := func(s string) (*anonymizer.Result, error) {
		if checkpoint != nil {
			checkpoint()
			checkpoint = nil
		}
		masked := maskPlaceholders(s, ownPlaceholder)
		result, err := anon.Anonymize(ctx, masked.Text, append(anonymOpts, anonymizer.WithSession(session))...)
		if err != nil {
			return nil, err
		}
		// Observing, go-anon keeps its report in the result rather than fail.
		if !result.Verification.OK() {
			for _, l := range result.Verification.Leaks {
				observedLeaks[observedLeakKey(masked.Text, result.Text, l)] = l
			}
		}
		var missing int
		result.Text, missing = masked.Unmask(result.Text)
		if missing > 0 {
			slog.WarnContext(ctx, "pseudonymizer: the anonymizer rewrote placeholders of another node, which cannot restore them",
				slog.Int("placeholders", missing),
			)
		}
		neutralizedPlaceholders += masked.Neutralized
		return result, nil
	}

	// anonymizeText also counts the entities it finds for the event.
	anonymizeText := func(s string) (string, error) {
		result, err := anonymize(s)
		if err != nil {
			return "", err
		}
		countEntities(typeCounts, result.Entities)
		return result.Text, nil
	}

	// atomically runs fn, which rewrites one unit leaf by leaf, and puts the
	// session and the counts back as they were when it fails (#22). A unit is
	// a tool block, one OpenAI tool call, a text, a string content or the
	// text of an attachment: a single text goes through it too, as a failed
	// Anonymize may have advanced the session's counters. The unit then
	// leaves in clear, and the placeholders its first leaves got would
	// otherwise stay in the mapping: listed in the event, counted as
	// pseudonymized, numbered before the next entity, while the provider
	// receives the values they stand for. The tool counts (payloads replaced,
	// outputs cut, files read) are put back as well.
	atomically := func(fn func() error) error {
		var (
			taken       bool
			state       anonymizer.SessionState
			counts      map[string]int
			neutralized int
		)
		// The tool counts move before the first Anonymize too (a payload
		// replaced by a notice, an output cut): saved upfront, and cheap.
		replaced := maps.Clone(replacedToolPayloads)
		truncated, processed := truncatedToolOutputs, processedAttachments
		checkpoint = func() {
			taken = true
			state = session.State()
			counts = maps.Clone(typeCounts)
			neutralized = neutralizedPlaceholders
		}
		err := fn()
		checkpoint = nil
		if err == nil {
			return nil
		}
		// The block leaves as it came: nothing in it was replaced, cut or
		// read.
		replacedToolPayloads, truncatedToolOutputs, processedAttachments = replaced, truncated, processed
		if !taken {
			return err
		}
		restored, restoreErr := anonymizer.NewSessionFromState(state)
		if restoreErr != nil {
			// Unreachable while the state is the session's own. The session
			// then keeps, for this block alone, the placeholders of content
			// that leaves in clear: the bug this rollback exists for, rather
			// than a request lost.
			slog.WarnContext(ctx, "pseudonymizer: could not roll back the session after a failed block", slog.Any("error", restoreErr))
			return err
		}
		session = restored
		// observedLeaks is kept: what the verification found in the block
		// describes values that now leave in clear, all the more a leak.
		typeCounts, neutralizedPlaceholders = counts, neutralized
		return err
	}

	// tools rewrites the agent tool blocks. A file a tool returned is read
	// like an attachment, under the same settings: process_attachments,
	// max_attachment_bytes and max_attachment_chars. The text a tool returned
	// is bounded by max_attachment_chars as well.
	tools := toolRewriter{
		anonymize: anonymizeText,
		readDocument: func(block map[string]any) (string, bool, error) {
			att := extractAttachment(block, cfg.MaxAttachmentBytes)
			text, truncated, err := attachmentText(cfg, att)
			if err != nil {
				slog.DebugContext(ctx, "pseudonymizer: file returned by a tool cannot be pseudonymized",
					slog.String("type", att.PartType),
					slog.String("name", att.Name),
					slog.Any("error", err),
				)
				return "", false, nil
			}
			anonText, err := anonymizeText(text)
			var verr *anonymizer.VerificationError
			if errors.As(err, &verr) {
				// A leak the verification blocks refuses the request, as
				// it does for an attachment.
				return "", false, err
			}
			if err != nil {
				// Not handed up: the tool block would then leave as it came,
				// the file in it. An attachment whose text could not be
				// anonymized is not forwarded in any shape, and neither is
				// this one: the caller replaces it by the notice.
				slog.WarnContext(ctx, "pseudonymizer: failed to anonymize a file returned by a tool",
					slog.String("type", att.PartType),
					slog.String("name", att.Name),
					slog.Any("error", err),
				)
				return "", false, nil
			}
			processedAttachments++
			if truncated {
				truncatedToolOutputs++
			}
			if att.Name, err = anonymizedName(att.Name, anonymizeText); err != nil {
				return "", false, err
			}
			return toolFileTextPart(att, anonText, truncated), true, nil
		},
		maxChars: attachmentCharLimit(cfg),
		replaced: func(blockType, payloadType string) {
			replacedToolPayloads[blockType+"/"+payloadType]++
			slog.DebugContext(ctx, "pseudonymizer: tool payload replaced by a notice",
				slog.String("type", blockType),
				slog.String("payload", payloadType),
			)
		},
		truncated: func(string) { truncatedToolOutputs++ },
		scan:      func(v any) { detectLeakIn(v, partTypeSearchResult) },
	}

	// refusal is the answer to a content that could not be anonymized and
	// would otherwise leave in clear: nil when it may.
	refusal := func(err error) *proto.PreRequestOutput {
		if out := handleVerificationError(ctx, in, err, p.getHostClient()); out != nil {
			return out
		}
		if cfg.blocksOnFailure() {
			return p.blockOnFailure(ctx, in, reasonAnonymizeFailed, err)
		}
		return nil
	}

	filtered := make([]map[string]any, 0, len(messages))
	for i, msg := range messages {
		role, _ := msg["role"].(string)

		// An OpenAI-compatible client carries the assistant's tool arguments in
		// `tool_calls`, outside `content`. They are handled first because a
		// message holding them usually has a null `content`, which the switch
		// below passes through untouched.
		calls, changed, inClear, err := anonymizeToolCalls(msg[fieldToolCalls], anonymizeText, atomically)
		if changed {
			// Assigned even when err is non-nil: anonymizeToolCalls hands back
			// what it managed to rewrite before failing.
			messages[i][fieldToolCalls] = calls
		}
		if err != nil {
			if out := refusal(err); out != nil {
				return out, nil
			}
			slog.WarnContext(ctx, "pseudonymizer: failed to anonymize tool calls",
				slog.String("role", role),
				slog.Any("error", err),
			)
			anonymizeFailures++
			lastAnonymizeErr = err
			// What leaves in clear is scanned read-only, as every other
			// content forwarded unrewritten.
			detectLeakIn(inClear, fieldToolCalls)
		}

		content, ok := msg["content"]
		if !ok {
			filtered = append(filtered, messages[i])
			continue
		}
		// rewriteText rewrites the text of the message. An OpenAI tool
		// result is a message of role "tool" whose content is the tool's
		// output: bounded as a tool_result is (#18).
		rewriteText := anonymizeText
		if role == roleTool {
			rewriteText = func(s string) (string, error) { return tools.anonymizeOutput(roleTool, s) }
		}
		switch c := content.(type) {
		case string:
			// Through atomically as well: a failed call may still have
			// advanced the session's counters.
			var text string
			err := atomically(func() (err error) {
				text, err = rewriteText(c)
				return err
			})
			if err != nil {
				if out := refusal(err); out != nil {
					return out, nil
				}
				slog.WarnContext(ctx, "pseudonymizer: failed to anonymize string content", slog.Any("error", err))
				anonymizeFailures++
				lastAnonymizeErr = err
				detectLeakIn(c, "string")
			} else {
				messages[i]["content"] = text
			}
			filtered = append(filtered, messages[i])
		case []any:
			var kept []any
			for _, part := range c {
				partMap, ok := part.(map[string]any)
				if !ok {
					kept = append(kept, part)
					continue
				}
				partType, _ := partMap["type"].(string)
				switch {
				case partType == partTypeSearchResult:
					// Free text the client supplies for the model to cite,
					// pseudonymized like a tool output rather than forwarded
					// in clear (#40). Through atomically: a block that fails
					// midway leaves nothing of its own in the session.
					var updated map[string]any
					err := atomically(func() (err error) {
						updated, err = tools.anonymizeSearchResult(partMap)
						return err
					})
					if err != nil {
						if out := refusal(err); out != nil {
							return out, nil
						}
						slog.WarnContext(ctx, "pseudonymizer: failed to anonymize search result", slog.Any("error", err))
						anonymizeFailures++
						lastAnonymizeErr = err
						detectLeakIn(partMap, partType)
						kept = append(kept, part)
						continue
					}
					kept = append(kept, updated)

				case isTextPart(partType):
					// Both spellings carry the text in a `text` field: "text" on
					// the Messages and Chat Completions routes, "input_text" on
					// OpenAI Responses. Matching only the first left Responses
					// traffic to the catch-all, forwarded in clear when it is
					// plainly rewritable.
					text, _ := partMap["text"].(string)
					var anonText string
					err := atomically(func() (err error) {
						anonText, err = rewriteText(text)
						return err
					})
					if err != nil {
						if out := refusal(err); out != nil {
							return out, nil
						}
						slog.WarnContext(ctx, "pseudonymizer: failed to anonymize text part", slog.Any("error", err))
						anonymizeFailures++
						lastAnonymizeErr = err
						detectLeakIn(text, partType)
						kept = append(kept, part)
					} else {
						updated := make(map[string]any, len(partMap))
						for k, v := range partMap {
							updated[k] = v
						}
						updated["text"] = anonText
						kept = append(kept, updated)
					}
				case isUnrewritableThinkingPart(partType):
					// A `thinking` block's text and `redacted_thinking`'s opaque
					// `data` are covered by a provider signature the model
					// verifies on a later turn: rewriting either invalidates it.
					// Passed through unmodified rather than routed to the
					// attachment path below, which has no inline bytes to find
					// here either and would refuse or strip the block — breaking
					// every conversation that uses extended thinking.
					//
					// `thinking` still carries readable text, so it is run
					// through the recognizer read-only — Detect, not Anonymize:
					// no session, no mapping, nothing rewritten — solely so a
					// leak here does not stay invisible to the operator.
					// `redacted_thinking` has no plaintext to scan.
					text, _ := partMap["thinking"].(string)
					detectLeak(text)
					slog.DebugContext(ctx, "pseudonymizer: thinking block left untouched",
						slog.String("role", role),
						slog.String("type", partType),
					)
					kept = append(kept, part)

				case partType == partTypeServerToolUse && stringField(partMap, "name") == "web_search":
					// The web search tool's documentation phrases the required
					// round-trip as returning the assistant's content blocks —
					// plural, the whole turn — exactly as received, not
					// encrypted_content alone. server_tool_use is part of that
					// same turn, so its query is left unrewritten too rather
					// than risk the same 400 the web_search_tool_result
					// passthrough below exists to avoid. Still scanned
					// read-only for visibility, same as thinking.
					//
					// Read as search-specific, on documentation wording alone:
					// if the constraint turns out to be turn-level, rewriting a
					// code_execution server_tool_use input or a
					// bash_code_execution_tool_result's stdout reopens the same
					// 400 on those turns. That needs a live test against the
					// provider to settle, not another reading of the docs.
					// The whole block, not just `input.query`: the web search
					// input also carries `user_location` with a city and a
					// region, and the allowed/blocked domain lists. All of it
					// leaves in clear, so all of it is counted.
					detectLeakIn(partMap, partType)
					slog.DebugContext(ctx, "pseudonymizer: web_search server_tool_use left untouched",
						slog.String("role", role),
					)
					kept = append(kept, part)

				case passthroughToolParts[partType]:
					// Recognized as a tool block — so never routed to the
					// attachment path — but forwarded byte for byte instead of
					// rewritten. Handled here rather than inside
					// anonymizeToolPart, which only ever gets an `anonymize`
					// closure and has no way to scan: every other clear-text
					// path reports what it forwarded, and this one was the last
					// that did not.
					detectLeakIn(partMap, partType)
					slog.DebugContext(ctx, "pseudonymizer: passthrough tool block left untouched",
						slog.String("role", role),
						slog.String("type", partType),
					)
					kept = append(kept, part)

				case isToolPart(partType):
					// An agent tool block is text the model asked for, not a
					// document someone attached. It carries no inline bytes
					// either, so the attachment path below would declare it
					// unreadable and drop it — leaving an agent whose read
					// tools return nothing, working blind.
					//
					// Nothing here ever reaches removedParts: a tool block is
					// half of a pair, and dropping it would answer 400 on the
					// unpaired id. What cannot be read is replaced in place.
					var updated map[string]any
					err := atomically(func() (err error) {
						updated, err = tools.anonymizeToolPart(partMap)
						return err
					})
					if err != nil {
						if out := refusal(err); out != nil {
							return out, nil
						}
						slog.WarnContext(ctx, "pseudonymizer: failed to anonymize tool part",
							slog.String("type", partType),
							slog.Any("error", err),
						)
						anonymizeFailures++
						lastAnonymizeErr = err
						detectLeakIn(partMap, partType)
						kept = append(kept, part)
						continue
					}
					kept = append(kept, updated)

				case isAttachmentPart(partType) || carriesFile(partMap):
					// An unclassified type reaches this case too when it
					// carries a file, recognized by its shape: the list above
					// is one release behind every provider, and a new type of
					// file must not go through in clear (#40). One that
					// carries none falls through to the default below.
					// Attachment: read it as text when the format allows,
					// anonymize that text and send it in place of the file.
					// The bytes themselves never reach the LLM.
					att := extractAttachment(partMap, cfg.MaxAttachmentBytes)
					text, truncated, err := attachmentText(cfg, att)
					if err != nil {
						removedParts = append(removedParts, removedPart{
							Role:   role,
							Type:   partType,
							Name:   partName(partMap),
							Reason: attachmentReason(err),
						})
						slog.DebugContext(ctx, "pseudonymizer: attachment cannot be pseudonymized",
							slog.String("role", role),
							slog.String("type", partType),
							slog.String("name", att.Name),
							slog.Any("error", err),
						)
						continue
					}

					var result *anonymizer.Result
					err = atomically(func() (err error) {
						result, err = anonymize(text)
						return err
					})
					if err != nil {
						if out := handleVerificationError(ctx, in, err, p.getHostClient()); out != nil {
							return out, nil
						}
						// An attachment whose text could not be anonymized must
						// not be forwarded in any shape.
						slog.WarnContext(ctx, "pseudonymizer: failed to anonymize attachment text",
							slog.String("name", att.Name),
							slog.Any("error", err),
						)
						removedParts = append(removedParts, removedPart{
							Role:   role,
							Type:   partType,
							Name:   partName(partMap),
							Reason: reasonAnonymizeFailed,
						})
						continue
					}

					countEntities(typeCounts, result.Entities)
					if att.Name, err = anonymizedName(att.Name, anonymizeText); err != nil {
						if out := handleVerificationError(ctx, in, err, p.getHostClient()); out != nil {
							return out, nil
						}
					}
					kept = append(kept, textBlockFrom(partMap, attachmentTextPart(att, partType, result.Text, truncated)))
					processedAttachments++
					slog.DebugContext(ctx, "pseudonymizer: attachment pseudonymized",
						slog.String("role", role),
						slog.String("type", partType),
						slog.String("name", att.Name),
						slog.Bool("truncated", truncated),
					)

				default:
					// A part type from neither list above — a new provider
					// feature the plugin does not yet recognize. It carries no
					// inline bytes for the attachment path to find any more than
					// a tool or thinking block does, so guessing it is one would
					// only refuse or strip a well-formed request the plugin never
					// actually read. Forwarded unmodified instead: unpseudonymized,
					// but this is exactly the regression narrowing the attachment
					// path to isAttachmentPart exists to avoid for every type
					// above, and the next one a provider ships.
					//
					// The whole part is walked read-only for visibility, same
					// principle as thinking: an unknown shape may still bury free
					// text anywhere in it (a
					// text_editor_code_execution_tool_result's file content), and
					// an operator on the "block" policy must not read the silence
					// as "nothing got through" when something did.
					detectLeakIn(partMap, partType)
					slog.DebugContext(ctx, "pseudonymizer: unrecognized part type left untouched",
						slog.String("role", role),
						slog.String("type", partType),
					)
					kept = append(kept, part)
				}
			}
			// Drop the message entirely if all its parts were removed.
			if len(kept) > 0 {
				messages[i]["content"] = kept
				filtered = append(filtered, messages[i])
			}
		default:
			filtered = append(filtered, messages[i])
		}
	}

	// An attachment the plugin cannot vouch for is a file the user believes was
	// analyzed. Under the "block" policy the request is refused rather than
	// answered from a silently amputated prompt.
	if len(removedParts) > 0 && cfg.UnsupportedAttachments == "block" {
		p.emitBlockedAttachmentsEvent(ctx, in, removedParts)
		slog.InfoContext(ctx, "pseudonymizer: request blocked, attachments cannot be pseudonymized",
			slog.Int("attachments", len(removedParts)),
		)
		return &proto.PreRequestOutput{
			Allowed:         false,
			RejectionReason: blockedAttachmentsReason(removedParts),
		}, nil
	}

	// Inject an instruction asking the LLM to keep placeholder tokens verbatim,
	// so they can be deanonymized in the response.
	filtered = injectPlaceholderInstruction(filtered, session.Mapping, cfg, language)

	// Serialize anonymized+filtered messages.
	modifiedMessagesJSON, err := json.Marshal(filtered)
	if err != nil {
		return p.onFailure(ctx, in, cfg.blocksOnFailure(), passthroughMarshalMessages, err), nil
	}

	// Rebuild the full request body with filtered messages for the output port.
	var outputsJSON string
	if requestBody != nil {
		requestBody["messages"] = filtered
		// On the Messages route the host folds the top-level system prompt
		// into the messages, pseudonymized above with the rest: the field
		// would hand downstream nodes the prompt in clear.
		delete(requestBody, "system")
		if b, err := json.Marshal(requestBody); err == nil {
			outputs := map[string]any{"request": string(b)}
			if ob, err := json.Marshal(outputs); err == nil {
				outputsJSON = string(ob)
			}
		}
	}

	// Serialize full state (mapping + removed parts) for PostResponse.
	state := pluginState{
		Mapping:      session.Mapping,
		RemovedParts: removedParts,
		Nonce:        session.Nonce(),
	}
	stateJSON, err := json.Marshal(state)
	if err != nil {
		slog.WarnContext(ctx, "pseudonymizer: failed to marshal state", slog.Any("error", err))
		stateJSON = []byte("{}")
	}

	slog.DebugContext(ctx, "pseudonymizer: anonymization done",
		slog.Int("entities", len(session.Mapping)),
		slog.Int("processed_attachments", processedAttachments),
		slog.Int("removed_attachments", len(removedParts)),
	)

	// Emit an event whenever sensitive data was detected (and pseudonymized),
	// found unpseudonymizable in content forwarded in clear (thinking, an
	// excluded web_search query, an unrecognized part type), or a
	// non-anonymizable attachment had to be removed.
	leakEntities := len(leakValues)
	leakTypeCounts := leakTypesOf(leakValues)
	replacedToolPayloadCount := 0
	for _, n := range replacedToolPayloads {
		replacedToolPayloadCount += n
	}
	// A cut alone does not raise the event: an agent reading large files
	// would set it off on every turn, with nothing detected. It is reported
	// beside the rest when the event fires for another reason.
	if len(session.Mapping) > 0 || len(removedParts) > 0 || leakEntities > 0 || replacedToolPayloadCount > 0 {
		var detected, handled []string
		if len(session.Mapping) > 0 {
			detected = append(detected, fmt.Sprintf("%d entité(s) pseudonymisée(s)", len(session.Mapping)))
		}
		if leakEntities > 0 {
			detected = append(detected, fmt.Sprintf("%d entité(s) détectée(s) mais transmise(s) en clair", leakEntities))
		}
		if len(removedParts) > 0 {
			handled = append(handled, fmt.Sprintf("%d pièce(s) jointe(s) non pseudonymisable(s) retirée(s)", len(removedParts)))
		}
		if replacedToolPayloadCount > 0 {
			handled = append(handled, fmt.Sprintf("%d contenu(s) d'outil illisible(s) remplacé(s) par une note", replacedToolPayloadCount))
		}
		if truncatedToolOutputs > 0 {
			handled = append(handled, fmt.Sprintf("%d sortie(s) d'outil tronquée(s)", truncatedToolOutputs))
		}
		var sentences []string
		if len(detected) > 0 {
			sentences = append(sentences, "Données sensibles détectées : "+strings.Join(detected, ", "))
		}
		if len(handled) > 0 {
			sentences = append(sentences, upperFirst(strings.Join(handled, ", ")))
		}
		message := strings.Join(sentences, ". ")
		p.emitEvent(ctx, pluginsdk.Event{
			PluginName: "pseudonymizer",
			OrgID:      in.GetCtx().GetOrgId(),
			UserID:     in.GetCtx().GetUserId(),
			Type:       "sensitive-data.detected",
			Severity:   "warning",
			Message:    message,
			Attributes: map[string]string{
				"entities":                    strconv.Itoa(len(session.Mapping)),
				"types":                       summarizeEntities(typeCounts),
				"processed_attachments":       strconv.Itoa(processedAttachments),
				"removed_attachments":         strconv.Itoa(len(removedParts)),
				"leak_entities":               strconv.Itoa(leakEntities),
				"leak_types":                  summarizeEntities(leakTypeCounts),
				"replaced_tool_payloads":      strconv.Itoa(replacedToolPayloadCount),
				"replaced_tool_payload_types": summarizeEntities(replacedToolPayloads),
				"truncated_tool_outputs":      strconv.Itoa(truncatedToolOutputs),
				"language":                    language,
			},
		})
	}

	// A content whose anonymization failed was forwarded as is: say so, since
	// nothing in the request itself tells the administrator the filter gave up.
	if anonymizeFailures > 0 {
		p.emitEvent(ctx, pluginsdk.Event{
			PluginName: "pseudonymizer",
			OrgID:      in.GetCtx().GetOrgId(),
			UserID:     in.GetCtx().GetUserId(),
			Type:       "passthrough",
			Severity:   "error",
			Message:    fmt.Sprintf("%d contenu(s) transmis sans pseudonymisation : échec de l'anonymisation", anonymizeFailures),
			Attributes: map[string]string{
				"reason":   reasonAnonymizeFailed,
				"error":    lastAnonymizeErr.Error(),
				"contents": strconv.Itoa(anonymizeFailures),
				"language": language,
			},
		})
	}

	// Informational: the invention was reported on the turn that produced it,
	// and the client sends its history back on every turn.
	if neutralizedPlaceholders > 0 {
		p.emitEvent(ctx, pluginsdk.Event{
			PluginName: "pseudonymizer",
			OrgID:      in.GetCtx().GetOrgId(),
			UserID:     in.GetCtx().GetUserId(),
			Type:       eventPlaceholdersNeutralized,
			Severity:   "info",
			Message:    fmt.Sprintf("%d placeholder(s) reçu(s) dans la requête rendu(s) inerte(s) avant pseudonymisation", neutralizedPlaceholders),
			Attributes: map[string]string{
				"direction":    "request",
				"placeholders": strconv.Itoa(neutralizedPlaceholders),
			},
		})
	}

	return &proto.PreRequestOutput{
		Allowed:              true,
		ModifiedMessagesJson: string(modifiedMessagesJSON),
		OutputsJson:          outputsJSON,
		NodeState:            stateJSON,
		// With nothing anonymized and no attachment removed, PostResponse has
		// nothing to restore. Saying so lets the host stream the response live
		// instead of buffering it whole, at the cost of skipping PostResponse:
		// so only when the model saw no placeholder of the node, live or inert,
		// and has no form to invent one from.
		NoResponseRewrite: len(session.Mapping) == 0 && len(removedParts) == 0 &&
			!mentionsNonce(string(modifiedMessagesJSON), session.Nonce()),
	}, nil
}

func (p *Plugin) PostResponse(ctx context.Context, in *proto.PostResponseInput) (*proto.PostResponseOutput, error) {
	if len(in.NodeState) == 0 {
		return &proto.PostResponseOutput{}, nil
	}

	var state pluginState
	if err := json.Unmarshal(in.NodeState, &state); err != nil {
		return &proto.PostResponseOutput{}, nil
	}

	// restore puts the original values back, then neutralizes the
	// placeholders of this node left over. The mapping holds every
	// placeholder of this node the request carried, so a leftover is one the
	// model made up, typically in place of a common noun once it has seen
	// many of them. Left as is, it reaches the client verbatim and comes back
	// in the history of the next turn.
	//
	// The placeholders of another pseudonymizer node of the pipeline are left
	// for that node, which restores them after this one. So are the markers
	// of redacted secrets: nothing restores them, by design.
	invented := 0
	ownPlaceholder := ownedBy(state.Nonce)
	restore := func(s string) string {
		restored, n := neutralizePlaceholders(deanonymize(s, state.Mapping), ownPlaceholder)
		invented += n
		return restored
	}

	restored := restore(in.ResponseContent)

	slog.Debug("pseudonymizer: deanonymization done",
		slog.Int("entities", len(state.Mapping)),
		slog.Bool("modified", restored != in.ResponseContent),
		slog.Int("removed_attachments", len(state.RemovedParts)),
	)

	if len(state.RemovedParts) > 0 {
		restored = removedPartsWarning(state.RemovedParts) + restored
	}

	// The model reads pseudonymized arguments in its own history and derives new
	// calls from what it read — Read(path="/home/⟦PERSON_1⟧/notes.md"). Left
	// alone, the placeholder reaches the client, which runs the call against a
	// path that does not exist.
	restoredToolCalls, err := deanonymizeToolCalls(in.ResponseToolCallsJson, restore)
	if err != nil {
		slog.Warn("pseudonymizer: could not restore the response tool calls",
			slog.Any("error", err),
		)
		restoredToolCalls = ""
	}

	if invented > 0 {
		p.emitEvent(ctx, pluginsdk.Event{
			PluginName: "pseudonymizer",
			OrgID:      in.GetCtx().GetOrgId(),
			UserID:     in.GetCtx().GetUserId(),
			Type:       eventPlaceholdersNeutralized,
			Severity:   "warning",
			Message:    fmt.Sprintf("%d placeholder(s) inventé(s) par le modèle rendu(s) inerte(s) dans la réponse", invented),
			Attributes: map[string]string{
				"direction":    "response",
				"placeholders": strconv.Itoa(invented),
			},
		})
	}

	return &proto.PostResponseOutput{
		ModifiedResponseContent: restored,
		ModifiedToolCallsJson:   restoredToolCalls,
	}, nil
}

// deanonymizeToolCalls applies restore to the arguments of the response tool
// calls, returning the rewritten JSON array or an empty string when there was
// nothing to restore.
//
// Only `arguments` is touched: the id and the name of a call pair it with its
// result, exactly as on the request side.
func deanonymizeToolCalls(toolCallsJSON string, restore func(string) string) (string, error) {
	if toolCallsJSON == "" {
		return "", nil
	}

	var calls []map[string]any
	if err := json.Unmarshal([]byte(toolCallsJSON), &calls); err != nil {
		return "", err
	}

	changed := false
	for _, call := range calls {
		switch args := call["arguments"].(type) {
		case string:
			if args == "" {
				continue
			}
			if restored := deanonymizeArguments(args, restore); restored != args {
				call["arguments"] = restored
				changed = true
			}
		case nil:
			continue
		default:
			// The host always sends `arguments` pre-serialized, but a decoded
			// object is the other reasonable reading of the field and skipping
			// it would leave placeholders in a call nobody can see went wrong.
			restored, err := rewriteLeaves(args, func(s string) (string, error) {
				return restore(s), nil
			})
			if err != nil {
				continue
			}
			before, beforeErr := encodeToolJSON(args)
			after, afterErr := encodeToolJSON(restored)
			if beforeErr != nil || afterErr != nil || before == after {
				continue
			}
			call["arguments"] = restored
			changed = true
		}
	}
	if !changed {
		return "", nil
	}

	return encodeToolJSON(calls)
}

// deanonymizeArguments applies restore to one call's arguments.
//
// The arguments are a JSON document, so the substitution happens on the decoded
// values and the document is re-encoded around them. Replacing the text of the
// encoded form instead would work until a restored value carries a backslash or
// a newline -- a Windows path, a two-line postal address -- and then the
// arguments stop being parseable and the client cannot run the call at all.
//
// Arguments that are not valid JSON fall back to the plain substitution:
// nothing can be lost that way, and a provider is free to send something else
// there.
func deanonymizeArguments(args string, restore func(string) string) string {
	restored, err := rewriteToolArguments(args, func(s string) (string, error) {
		return restore(s), nil
	})
	if err != nil {
		// The rewrite itself never fails here, so this is the encoder giving
		// up on a value it cannot represent. Plain substitution is the answer
		// that loses the least.
		return restore(args)
	}
	return restored
}

// injectPlaceholderInstruction tells the LLM to keep the pseudonymization
// placeholder tokens verbatim, so they can be restored in PostResponse. The
// instruction is written in language, the language resolved for the
// conversation. Returns messages unchanged if there is nothing to instruct
// about (no entities anonymized, or the strategy doesn't produce stable
// reusable tokens).
//
// The instruction sits in front of the whole conversation, so it must not
// break the upstream prompt cache. Its text never depends on mapping: an agent
// finds new entities on almost every turn, and a text listing them would
// change the prefix each time and send the whole conversation back at full
// price (#85). For the same reason it goes after the client's system prompt,
// never before, so the prefix the client cached stays byte-identical.
func injectPlaceholderInstruction(messages []map[string]any, mapping map[string]string, cfg Config, language string) []map[string]any {
	if !cfg.InjectInstruction || len(mapping) == 0 {
		return messages
	}
	if cfg.Strategy == "redact" {
		// Redacted blocks (████) carry no identifying token to preserve.
		return messages
	}

	instruction := instructionText(language)

	for i, msg := range messages {
		role, _ := msg["role"].(string)
		if role != "system" {
			continue
		}
		// Appended rather than given its own message: several chat templates
		// reject a system message that is not the first one.
		var content any
		switch c := msg["content"].(type) {
		case string:
			content = c + "\n\n" + instruction
		case []any:
			content = append(slices.Clone(c), map[string]any{"type": "text", "text": instruction})
		default:
			continue
		}
		updated := make(map[string]any, len(msg))
		maps.Copy(updated, msg)
		updated["content"] = content
		messages[i] = updated
		return messages
	}

	// No system prompt to append to: the instruction opens the conversation.
	// On the Messages route the host folds the client's top-level system
	// prompt into the messages, so a client that sent one has it above.
	systemMsg := map[string]any{"role": "system", "content": instruction}
	return append([]map[string]any{systemMsg}, messages...)
}

// instructionText returns the placeholder instruction in the conversation's
// language. It names the delimiters rather than any placeholder: see
// injectPlaceholderInstruction. It never writes them around a word, as in an
// example: the instruction is added after masking, so such a form would reach
// the model unmasked, as one more placeholder to reproduce.
func instructionText(language string) string {
	switch language {
	case "en":
		return "IMPORTANT: some personal or sensitive information in this conversation has been replaced " +
			"by placeholder tokens delimited by ⟦ and ⟧. These tokens will be automatically restored after " +
			"your reply. You MUST reproduce these tokens exactly as written (same delimiters, same case, " +
			"same characters), without translating, modifying, merging, splitting, or inventing new ones."
	case "es":
		return "IMPORTANTE: algunas informaciones personales o sensibles de esta conversación han sido " +
			"reemplazadas por marcadores delimitados por ⟦ y ⟧. Estos marcadores se restaurarán " +
			"automáticamente después de tu respuesta. DEBES reproducirlos exactamente tal cual (mismos " +
			"delimitadores, mismas mayúsculas, mismos caracteres), sin traducirlos, modificarlos, " +
			"fusionarlos, dividirlos ni inventar otros nuevos."
	}

	return "IMPORTANT : certaines informations personnelles ou sensibles de cette conversation ont été " +
		"remplacées par des jetons de substitution délimités par ⟦ et ⟧. Ces jetons seront " +
		"automatiquement restitués après ta réponse. Tu DOIS recopier ces jetons strictement à " +
		"l'identique (mêmes délimiteurs, même casse, mêmes caractères), sans les traduire, les modifier, " +
		"les fusionner, les scinder, ni en inventer de nouveaux."
}

// handleVerificationError convertit une erreur d'anonymisation en décision
// plugin. Si l'erreur n'est pas une *VerificationError, retourne nil (à
// traiter comme une autre erreur par l'appelant). Seule la vérification qui
// bloque en produit une (verificationMode) : la requête est refusée.
func handleVerificationError(ctx context.Context, in *proto.PreRequestInput, err error, host pluginsdk.HostClient) *proto.PreRequestOutput {
	var verr *anonymizer.VerificationError
	if !errors.As(err, &verr) {
		return nil
	}
	emitLeakEvent(ctx, in, verr.Report, leakBlocked, host)
	return &proto.PreRequestOutput{Allowed: false}
}

// emitBlockedAttachmentsEvent signale le refus d'une requête portant des
// pièces jointes non pseudonymisables. Comme les autres événements, il ne
// transporte que des noms de fichiers et des motifs, jamais de contenu.
func (p *Plugin) emitBlockedAttachmentsEvent(ctx context.Context, in *proto.PreRequestInput, parts []removedPart) {
	reasons := make([]string, 0, len(parts))
	for _, part := range parts {
		reasons = append(reasons, part.Reason)
	}
	p.emitEvent(ctx, pluginsdk.Event{
		PluginName: "pseudonymizer",
		OrgID:      in.GetCtx().GetOrgId(),
		UserID:     in.GetCtx().GetUserId(),
		Type:       "attachment.blocked",
		Severity:   "warning",
		Message:    fmt.Sprintf("Requête refusée : %d pièce(s) jointe(s) non pseudonymisable(s)", len(parts)),
		Attributes: map[string]string{
			"attachments": strconv.Itoa(len(parts)),
			"reasons":     strings.Join(reasons, ", "),
		},
	})
}

// observedLeakKey identifies a leak the verification found, as leakKey does a
// detected value: its kind, its type and a digest of its normalized surface
// form, never the text itself. Most leaks are located in output; a placeholder
// already present in the content is located in source, and invalid UTF-8
// spans the whole output, so it is one leak whatever the text.
func observedLeakKey(source, output string, l anonymizer.Leak) string {
	var surface string
	switch l.Kind {
	case anonymizer.LeakInvalidUTF8:
	case anonymizer.LeakResidualPlaceholderSource:
		surface = slice(source, l.Start, l.End)
	default:
		surface = slice(output, l.Start, l.End)
	}
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(surface))))
	return l.Kind.String() + "\x00" + string(l.Type) + "\x00" + hex.EncodeToString(sum[:8])
}

// slice returns text[start:end], or "" when the bounds do not fit text.
func slice(text string, start, end int) string {
	if start < 0 || end > len(text) || start >= end {
		return ""
	}
	return text[start:end]
}

// Ce que le nœud a fait de la requête où une fuite a été détectée, publié dans
// l'attribut action de l'événement.
const (
	// leakBlocked : la requête est refusée à cause de la fuite.
	leakBlocked = "blocked"
	// leakReported : la requête est partie pseudonymisée, avec la fuite.
	leakReported = "reported"
	// leakRefused : la fuite a été observée, mais la requête a été refusée
	// pour un autre motif ; rien n'a atteint le modèle.
	leakRefused = "refused"
	// leakPassedThrough : la fuite a été observée, puis la requête est partie
	// telle quelle, en clair, par le passe-plat d'une erreur.
	leakPassedThrough = "passthrough"
)

// leakAction dit ce qu'il est advenu d'une requête où la vérification a
// observé une fuite, d'après la sortie de PreRequest : seule une sortie
// réécrite porte les messages pseudonymisés, le passe-plat n'en porte pas.
func leakAction(out *proto.PreRequestOutput) string {
	switch {
	case out == nil || !out.Allowed:
		return leakRefused
	case out.ModifiedMessagesJson == "":
		return leakPassedThrough
	}
	return leakReported
}

// emitLeakEvent publie un événement décrivant la fuite détectée. Le rapport
// est sérialisé sans texte source (offsets et types seulement).
func emitLeakEvent(ctx context.Context, in *proto.PreRequestInput, report *anonymizer.VerificationReport, action string, host pluginsdk.HostClient) {
	if host == nil {
		return
	}
	counts := report.CountByKind()
	attrs := map[string]string{
		"leak_count": strconv.Itoa(len(report.Leaks)),
		"action":     action,
	}
	for k, n := range counts {
		attrs["leak_"+k.String()] = strconv.Itoa(n)
	}
	go func() {
		// Keep the call's values (the host's capability) past its end.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := host.EmitEvent(ctx, pluginsdk.Event{
			PluginName: "pseudonymizer",
			OrgID:      in.GetCtx().GetOrgId(),
			UserID:     in.GetCtx().GetUserId(),
			Type:       "sensitive-data.leak",
			Severity:   "error",
			Message:    fmt.Sprintf("Fuite(s) PII détectée(s) après anonymisation : %d", len(report.Leaks)),
			Attributes: attrs,
		}); err != nil {
			slog.Warn("pseudonymizer: could not emit leak event", slog.Any("error", err))
		}
	}()
}

// pluginState is the opaque blob stored in node_state between PreRequest and PostResponse.
type pluginState struct {
	Mapping      map[string]string `json:"mapping"`
	RemovedParts []removedPart     `json:"removed_parts,omitempty"`
	// Nonce is the one of this node's placeholders, which tells them from
	// those of another pseudonymizer node of the pipeline.
	Nonce string `json:"nonce,omitempty"`
}

// removedPart describes a content part that was stripped from the request
// because the plugin cannot anonymize it.
type removedPart struct {
	Role   string `json:"role"`
	Type   string `json:"type"`
	Name   string `json:"name,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// Reasons an attachment could not be pseudonymized. They are shown to the end
// user, so they say what happened, never what the file contained.
const (
	reasonDisabled        = "traitement des pièces jointes désactivé"
	reasonNoInlineData    = "fichier transmis par référence, contenu illisible pour le filtre"
	reasonUnsupported     = "format non pris en charge"
	reasonNoText          = "aucun texte extractible (document scanné ou vide)"
	reasonTooLarge        = "fichier trop volumineux"
	reasonUnreadable      = "fichier illisible ou corrompu"
	reasonAnonymizeFailed = "échec de la pseudonymisation du contenu"
)

// attachmentText resolves the text of an attachment to send in place of the
// file, or an error stating why it cannot be pseudonymized.
func attachmentText(cfg Config, att attachment) (text string, truncated bool, err error) {
	if !cfg.ProcessAttachments {
		return "", false, errors.New(reasonDisabled)
	}
	if att.Oversized {
		return "", false, fmt.Errorf("%w: above %d bytes", errTooLarge, cfg.MaxAttachmentBytes)
	}
	if len(att.Data) == 0 {
		return "", false, errors.New(reasonNoInlineData)
	}
	return extractText(att, cfg.MaxAttachmentBytes, attachmentCharLimit(cfg))
}

// attachmentCharLimit is the bound on the text of a file, and of a tool
// output: max_attachment_chars, its default when unset.
func attachmentCharLimit(cfg Config) int {
	if cfg.MaxAttachmentChars <= 0 {
		return defaultMaxAttachmentChars
	}
	return cfg.MaxAttachmentChars
}

// anonymizedName pseudonymizes the name of a file before it is written in the
// header the model reads: a title is free text, a tool's or a person's, and
// can name someone as well as the file's content can. A name that cannot be
// pseudonymized is left out rather than written in clear; a leak the
// verification blocks is handed up, to refuse the request as it would for
// the content.
func anonymizedName(name string, anonymize func(string) (string, error)) (string, error) {
	if name == "" {
		return "", nil
	}
	anonName, err := anonymize(name)
	var verr *anonymizer.VerificationError
	if errors.As(err, &verr) {
		return "", err
	}
	if err != nil {
		return "", nil
	}
	return anonName, nil
}

// toolFileTextPart wraps the pseudonymized text of a file a tool returned. In
// English, as the other notices of tool content, whose reader is the model.
func toolFileTextPart(att attachment, text string, truncated bool) string {
	name := att.Name
	if name == "" {
		name = "unnamed"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Content of the file %q", name)
	if att.MediaType != "" {
		fmt.Fprintf(&b, ", type %s", att.MediaType)
	}
	b.WriteString(", pseudonymized")
	if truncated {
		b.WriteString(", truncated")
	}
	b.WriteString("]\n")
	b.WriteString(text)
	if truncated {
		b.WriteString(toolTruncationNotice)
	}
	return b.String()
}

// upperFirst capitalizes the first letter of s.
func upperFirst(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}
	return string(unicode.ToUpper(r)) + s[size:]
}

// attachmentReason maps an extraction failure to the wording shown to the user.
func attachmentReason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errNoText):
		return reasonNoText
	case errors.Is(err, errTooLarge):
		return reasonTooLarge
	case strings.HasPrefix(err.Error(), "unsupported format"):
		return reasonUnsupported
	case strings.Contains(err.Error(), reasonDisabled),
		strings.Contains(err.Error(), reasonNoInlineData):
		return err.Error()
	default:
		return reasonUnreadable
	}
}

// attachmentTextPart wraps the pseudonymized text of a document in a text part,
// labelled so the LLM knows it is reading an attachment rather than a message,
// and told when the text is only the beginning of it.
func attachmentTextPart(att attachment, partType, text string, truncated bool) string {
	name := att.Name
	if name == "" {
		name = "sans nom"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "[Contenu de la pièce jointe « %s »", name)
	if att.MediaType != "" {
		fmt.Fprintf(&b, ", type %s", att.MediaType)
	} else if partType != "" {
		fmt.Fprintf(&b, ", part %s", partType)
	}
	b.WriteString(", pseudonymisé")
	if truncated {
		b.WriteString(", tronqué")
	}
	b.WriteString("]\n")
	b.WriteString(text)
	if truncated {
		b.WriteString("\n[…] (document tronqué : la suite n'a pas été transmise)")
	}
	return b.String()
}

// blockedAttachmentsReason builds the rejection message listing the
// attachments that made the request fail.
func blockedAttachmentsReason(parts []removedPart) string {
	var b strings.Builder
	b.WriteString("Requête refusée par le pseudonymiseur : ")
	if len(parts) == 1 {
		b.WriteString("une pièce jointe ne peut pas être pseudonymisée")
	} else {
		fmt.Fprintf(&b, "%d pièces jointes ne peuvent pas être pseudonymisées", len(parts))
	}
	b.WriteString(" et ne peut donc pas être transmise au modèle.\n")
	for _, p := range parts {
		name := p.Name
		if name == "" {
			name = "pièce jointe sans nom"
		}
		fmt.Fprintf(&b, "- %s", name)
		if p.Reason != "" {
			fmt.Fprintf(&b, " : %s", p.Reason)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// partName extracts a human-readable name from a content part map, checking
// common fields used by various providers (Anthropic, OpenAI…).
func partName(partMap map[string]any) string {
	for _, key := range []string{"title", "name", "filename", "file_id"} {
		if v, ok := partMap[key].(string); ok && v != "" {
			return v
		}
	}
	// Nested source object (Anthropic document format).
	if src, ok := partMap["source"].(map[string]any); ok {
		for _, key := range []string{"name", "filename"} {
			if v, ok := src[key].(string); ok && v != "" {
				return v
			}
		}
	}
	// Nested file object (OpenAI file format).
	if file, ok := partMap["file"].(map[string]any); ok {
		for _, key := range []string{"name", "filename", "file_id"} {
			if v, ok := file[key].(string); ok && v != "" {
				return v
			}
		}
	}
	return ""
}

// removedPartsWarning builds a markdown warning block to prepend to the
// LLM response when attachments were stripped from the request.
func removedPartsWarning(parts []removedPart) string {
	var b strings.Builder
	b.WriteString("> ⚠️ **Avertissement pseudonymiseur** : les pièces jointes suivantes n'ont pas pu être traitées par le filtre d'anonymisation et ont été automatiquement retirées de la requête :\n")
	for _, p := range parts {
		if p.Name != "" {
			fmt.Fprintf(&b, "> - **%s** (type : `%s`", p.Name, p.Type)
		} else {
			fmt.Fprintf(&b, "> - *pièce jointe sans nom* (type : `%s`", p.Type)
		}
		if p.Role != "" {
			fmt.Fprintf(&b, ", rôle : %s", p.Role)
		}
		if p.Reason != "" {
			fmt.Fprintf(&b, ", motif : %s", p.Reason)
		}
		b.WriteString(")\n")
	}
	b.WriteString("\n")
	return b.String()
}

// deanonymize replaces all placeholders in text with their original values from mapping.
func deanonymize(text string, mapping map[string]string) string {
	result := text
	for placeholder, original := range mapping {
		result = strings.ReplaceAll(result, placeholder, original)
	}
	return result
}

// getAnonymizer returns (creating if needed) the Anonymizer for cfg.Language.
// Thread-safe; recreates the store and anonymizers when config changes.
func (p *Plugin) getAnonymizer(ctx context.Context, cfg Config, language string) (*anonymizer.Anonymizer, error) {
	// The indecis model is downloaded and loaded before taking p.mu: its
	// first load can take minutes, and the requests whose anonymizer is
	// built must not wait for it. buildAnonymizer then finds it loaded.
	if cfg.Engine == engineIndecis {
		src, err := modelSourceFromConfig(cfg)
		if err != nil {
			return nil, err
		}
		if _, _, err := p.models.get(ctx, src, cfg.Bias); err != nil {
			return nil, fmt.Errorf("get indecis model: %w", err)
		}
	}

	// One critical section from the check of the config to the choice of the
	// anonymizer: between two, a request of a node configured differently
	// would put its own anonymizers there.
	p.mu.Lock()
	defer p.mu.Unlock()

	if _, err := p.ensureStore(cfg); err != nil {
		return nil, err
	}

	if anon, ok := p.anons[language]; ok {
		return anon, nil
	}

	anon, err := p.buildAnonymizer(ctx, cfg, language)
	if err != nil {
		return nil, err
	}
	p.anons[language] = anon
	return anon, nil
}

// resolveAnonymizer determines the language of the request — either the one
// pinned in the config, or the one detected on the raw message text — and
// returns the matching anonymizer. When a detected language cannot be served
// (missing model, download failure…), it falls back to the configured fallback
// language rather than letting the request through unpseudonymized.
func (p *Plugin) resolveAnonymizer(ctx context.Context, cfg Config, messages []map[string]any) (string, *anonymizer.Anonymizer, error) {
	fallback := cfg.FallbackLanguage
	if fallback == "" {
		fallback = defaultLanguage
	}

	language := cfg.Language
	detected := false
	if language == "" || language == LanguageAuto {
		detector, candidates, err := p.getDetector(ctx, cfg)
		if err != nil {
			return "", nil, err
		}
		language, detected = detectLanguage(ctx, detector, detectionSample(messages, maxDetectionSample), candidates, fallback)
	}

	anon, err := p.getAnonymizer(ctx, cfg, language)
	if err == nil {
		return language, anon, nil
	}

	if !detected || language == fallback {
		return "", nil, err
	}

	slog.WarnContext(ctx, "pseudonymizer: no anonymizer for detected language, falling back",
		slog.String("detected", language),
		slog.String("fallback", fallback),
		slog.Any("error", err),
	)

	anon, fallbackErr := p.getAnonymizer(ctx, cfg, fallback)
	if fallbackErr != nil {
		return "", nil, fallbackErr
	}
	return fallback, anon, nil
}

// ensureStore returns the model store for cfg, recreating it (and dropping the
// cached anonymizers and language detector) whenever the config changes. Must
// be called with p.mu held, and p.mu kept as long as what it prepared is read.
func (p *Plugin) ensureStore(cfg Config) (*modelstore.Store, error) {
	cfgKey := buildCfgKey(cfg)

	if p.store != nil && p.lastCfgKey == cfgKey {
		return p.store, nil
	}

	store, err := modelstore.New(storeOptionsFromConfig(cfg)...)
	if err != nil {
		return nil, fmt.Errorf("create model store: %w", err)
	}

	p.store = store
	p.anons = make(map[string]*anonymizer.Anonymizer)
	p.detector = nil
	p.candidates = nil
	p.lastCfgKey = cfgKey

	return p.store, nil
}

// getDetector returns the language detector and the languages it is restricted
// to. Both are built once per config: restricting the detector to the languages
// actually servable by the model store makes detection far more reliable on
// short texts.
func (p *Plugin) getDetector(ctx context.Context, cfg Config) (goanon.LanguageDetector, []string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if _, err := p.ensureStore(cfg); err != nil {
		return nil, nil, err
	}

	if p.detector == nil {
		p.candidates = supportedLanguages(ctx, p.store)
		if cfg.Engine == engineIndecis {
			// The indecis model reads every language: the language only
			// chooses the instruction, and the manifest is not consulted.
			p.candidates = goanon.SupportedLanguages()
		}
		p.detector = goanon.NewWhatlangDetector(p.candidates...)
		slog.DebugContext(ctx, "pseudonymizer: language detector ready",
			slog.Any("candidates", p.candidates),
		)
	}

	return p.detector, p.candidates, nil
}

// buildAnonymizer downloads the model and creates a new Anonymizer for language.
// Must be called with p.mu held.
func (p *Plugin) buildAnonymizer(ctx context.Context, cfg Config, language string) (*anonymizer.Anonymizer, error) {
	var rec goanon.Recognizer
	// model names what the recognizer loaded. The indecis model is loaded
	// once per process for a configuration, which is then enough to name it.
	model := engineIndecis
	var err error
	if cfg.Engine == engineIndecis {
		rec, err = p.indecisRecognizer(ctx, cfg)
	} else {
		rec, model, err = p.crfRecognizer(ctx, cfg, language)
	}
	if err != nil {
		return nil, err
	}
	if cfg.DetectionCache && p.detections != nil && model != "" {
		rec = cachingRecognizer{rec: rec, cache: p.detections, identity: recognizerIdentity(cfg, language, model)}
	}
	return goanon.NewAnonymizer(rec, anonymizerConfig(cfg)), nil
}

// anonymizerConfig returns the anonymizer config of cfg.
func anonymizerConfig(cfg Config) goanon.Config {
	// ConsistentMap is always true, matching the go-anon server behaviour.
	anonCfg := goanon.Config{
		Strategy:      strategyFromString(cfg.Strategy),
		ConsistentMap: true,
	}

	if len(cfg.SkipTypes) > 0 {
		// Never nil once a type is skipped: go-anon reads nil as "every
		// type", and skipping them all would then pseudonymize them all.
		anonCfg.EntityTypes = []goanon.EntityType{}
		for _, t := range allEntityTypes {
			if !typeSkipped(cfg.SkipTypes, t) {
				anonCfg.EntityTypes = append(anonCfg.EntityTypes, t)
			}
		}
	}
	return anonCfg
}

// indecisRecognizer reads with the indecis model of cfg, downloading it on
// first use. Identifiers and secrets by regular expression are added to the
// passages it masks, which take precedence over them.
func (p *Plugin) indecisRecognizer(ctx context.Context, cfg Config) (goanon.Recognizer, error) {
	src, err := modelSourceFromConfig(cfg)
	if err != nil {
		return nil, err
	}
	model, decisions, err := p.models.get(ctx, src, cfg.Bias)
	if err != nil {
		return nil, fmt.Errorf("get indecis model: %w", err)
	}

	var filters []goanon.EntityFilter
	if cfg.BuiltinRegexPatterns {
		filters = append(filters, goanon.RegexEntityFilter(builtinRegexPatterns(cfg)))
	}
	if cfg.BuiltinSecretPatterns {
		filters = append(filters, goanon.RegexEntityFilter(goanon.SecretPatterns()))
	}
	rec := recognizer.New(model, modelQuestions, append(filters, postFilters(cfg)...)...)
	// The recognizer's own threshold also drops the typed and sensitive
	// passages below it, which then neither type nor flag a mask.
	rec.MinConfidence = cfg.MinConfidence
	return gatedRecognizer{rec: rec, decisions: decisions, wait: maxDecisionWait}, nil
}

// crfRecognizer downloads the CRF model of language and builds go-anon's
// recognizer on it, with the gazetteers and clusters published with it. The
// returned string names the files it read: a new release of one of them, or one
// that could not be loaded, changes it. It is empty when they cannot be named.
func (p *Plugin) crfRecognizer(ctx context.Context, cfg Config, language string) (goanon.Recognizer, string, error) {
	modelPath, err := p.store.Get(ctx, language)
	if err != nil {
		return nil, "", fmt.Errorf("get model for language %q: %w", language, err)
	}

	f, err := os.Open(modelPath)
	if err != nil {
		return nil, "", fmt.Errorf("open model file: %w", err)
	}
	defer f.Close()

	model, err := goanon.LoadModel(f)
	if err != nil {
		return nil, "", fmt.Errorf("load model: %w", err)
	}
	files := map[string]string{"model": modelPath}

	// Load gazetteers (may be empty if not available).
	gazs, _ := p.store.GetGazetteers(ctx, language)
	loadedGazs, firstnamesGaz := loadGazetteers(ctx, gazs)
	for name := range loadedGazs {
		files["gazetteer:"+name] = gazs[name]
	}

	// Build recognizer options in the correct filter application order.
	var recOpts []goanon.RecognizerOption
	recOpts = append(recOpts, goanon.WithLanguage(language))

	if cfg.BuiltinRegexPatterns {
		recOpts = append(recOpts, goanon.WithRegexPatterns(builtinRegexPatterns(cfg)...))
	}
	if cfg.BuiltinSecretPatterns {
		recOpts = append(recOpts, goanon.WithBuiltinSecretPatterns())
	}
	if len(loadedGazs) > 0 {
		recOpts = append(recOpts, goanon.WithGazetteers(loadedGazs))
	}
	if clusters, path := loadClusters(ctx, p.store, language); clusters != nil {
		recOpts = append(recOpts, goanon.WithBrownClusters(clusters))
		files["clusters"] = path
	}

	var filters []goanon.EntityFilter
	if cfg.MinConfidence > 0 {
		filters = append(filters, goanon.MinConfidenceFilter(cfg.MinConfidence))
	}
	if filters = append(filters, postFilters(cfg)...); len(filters) > 0 {
		recOpts = append(recOpts, goanon.WithPostFilters(filters...))
	}
	if cfg.FirstNameReclassify && firstnamesGaz != nil {
		recOpts = append(recOpts, goanon.WithFirstNameReclassify(firstnamesGaz))
	}
	if cfg.Merge {
		recOpts = append(recOpts, goanon.WithMergePass())
	}
	if cfg.NameCompletion && firstnamesGaz != nil {
		recOpts = append(recOpts, goanon.WithNameCompletionPass(firstnamesGaz))
	}
	// Mirror server behaviour: WithFirstNameDetectionPass is applied alongside
	// WithFirstNameReclassify to detect first names not covered by the NER model.
	if cfg.FirstNameReclassify && firstnamesGaz != nil {
		recOpts = append(recOpts, goanon.WithFirstNameDetectionPass(firstnamesGaz))
	}

	rec, err := goanon.NewRecognizer(model, recOpts...)
	if err != nil {
		return nil, "", fmt.Errorf("create recognizer: %w", err)
	}

	// Warnings report mismatches between the model's training configuration and
	// the inference one (missing gazetteers, different language…). Each one
	// silently degrades detection quality, so surface them.
	for _, warning := range rec.Warnings() {
		slog.WarnContext(ctx, "pseudonymizer: recognizer configuration mismatch",
			slog.String("language", language),
			slog.String("warning", warning),
		)
	}

	identity, err := filesIdentity(files)
	if err != nil {
		// The recognizer works: only the cache does without it. An error here
		// would let the request through in clear.
		slog.WarnContext(ctx, "pseudonymizer: detections not cached, the model files could not be identified",
			slog.String("language", language),
			slog.Any("error", err),
		)
		return rec, "", nil
	}
	return rec, identity, nil
}

// postFilters builds the entity filters pruning the recognizer output, in
// application order: span size, then blocklists. The confidence threshold
// comes first, and is the engine's own: see buildAnonymizer.
func postFilters(cfg Config) []goanon.EntityFilter {
	var filters []goanon.EntityFilter
	if cfg.MinRunes > 0 {
		filters = append(filters, ner.MinRunesFilter(cfg.MinRunes))
	}
	if cfg.MaxTokens > 0 {
		filters = append(filters, goanon.MaxTokensFilter(cfg.MaxTokens))
	}
	for typeStr, words := range cfg.Blocklist {
		if len(words) > 0 {
			for _, alias := range typeAliases(typeStr) {
				filters = append(filters, goanon.BlocklistFilter(goanon.EntityType(alias), words...))
			}
		}
	}
	return filters
}

// typeAliases returns t and the type naming the same thing for the other
// engine: a person is PER for the CRF, PERSON for the indecis model, so that
// a config written for one keeps skipping and blocking the same with the other.
func typeAliases(t string) []string {
	switch goanon.EntityType(t) {
	case goanon.TypePER:
		return []string{t, string(typePerson)}
	case typePerson:
		return []string{t, string(goanon.TypePER)}
	}
	return []string{t}
}

// builtinRegexPatterns returns the builtin regex patterns to feed the
// recognizer with. IBAN, SIRET and SIREN are already validated against their
// control key by go-anon, which is what keeps a nine-digit reference number
// from being mistaken for a SIREN. SirenContextual goes one step further and
// swaps the SIREN pattern for the variant that also demands a textual marker
// upstream of the number.
func builtinRegexPatterns(cfg Config) []goanon.RegexPattern {
	patterns := make([]goanon.RegexPattern, 0, len(goanon.BuiltinRegexPatterns))
	for _, p := range goanon.BuiltinRegexPatterns {
		if cfg.SirenContextual && p.EntityType == goanon.TypeSIREN {
			p = ner.SIRENContextualPattern
		}
		patterns = append(patterns, p)
	}
	return patterns
}

// loadClusters fetches the Brown clusters published for language, if any.
//
// Missing clusters are not an error: a model published before the store
// started distributing them still works, only with a degraded feature set —
// Recognizer.Warnings() then reports the mismatch, which buildAnonymizer
// already relays.
//
// It also returns the path they were read from.
func loadClusters(ctx context.Context, store *modelstore.Store, language string) (*goanon.BrownClusters, string) {
	path, err := store.GetClusters(ctx, language)
	if err != nil {
		slog.WarnContext(ctx, "pseudonymizer: failed to get brown clusters",
			slog.String("language", language),
			slog.Any("error", err),
		)
		return nil, ""
	}
	if path == "" {
		return nil, ""
	}

	f, err := os.Open(path)
	if err != nil {
		slog.WarnContext(ctx, "pseudonymizer: failed to open brown clusters", slog.Any("error", err))
		return nil, ""
	}
	defer f.Close()

	clusters, err := goanon.LoadBrownClusters(f)
	if err != nil {
		slog.WarnContext(ctx, "pseudonymizer: failed to load brown clusters", slog.Any("error", err))
		return nil, ""
	}
	return clusters, path
}

// loadGazetteers opens and parses gazetteer files from the given path map.
func loadGazetteers(ctx context.Context, paths map[string]string) (map[string]*goanon.Gazetteer, *goanon.Gazetteer) {
	gazs := make(map[string]*goanon.Gazetteer, len(paths))
	var firstnamesGaz *goanon.Gazetteer
	for name, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			slog.WarnContext(ctx, "pseudonymizer: failed to open gazetteer", slog.String("name", name), slog.Any("error", err))
			continue
		}
		g, err := goanon.LoadGazetteer(name, f)
		f.Close()
		if err != nil {
			slog.WarnContext(ctx, "pseudonymizer: failed to load gazetteer", slog.String("name", name), slog.Any("error", err))
			continue
		}
		gazs[name] = g
		if name == "firstnames" {
			firstnamesGaz = g
		}
	}
	return gazs, firstnamesGaz
}

// storeOptionsFromConfig builds modelstore.Option list from Config.
func storeOptionsFromConfig(cfg Config) []modelstore.Option {
	var opts []modelstore.Option
	if cfg.CacheDir != "" {
		opts = append(opts, modelstore.WithCacheDir(cfg.CacheDir))
	}
	if cfg.ManifestURL != "" {
		opts = append(opts, modelstore.WithManifestURL(cfg.ManifestURL))
	}
	if cfg.Offline {
		opts = append(opts, modelstore.WithOfflineMode(true))
	}
	return opts
}

// buildCfgKey returns a string that changes whenever the config changes in a way
// that requires recreating the store or the anonymizers.
func buildCfgKey(cfg Config) string {
	b, _ := json.Marshal(cfg)
	return string(b)
}
