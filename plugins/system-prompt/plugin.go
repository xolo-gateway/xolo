package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"

	"github.com/bornholm/genai/proxy"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

type Plugin struct {
	proto.UnimplementedXoloPluginServer
}

func (p *Plugin) Describe(_ context.Context, _ *proto.DescribeRequest) (*proto.PluginDescriptor, error) {
	return &proto.PluginDescriptor{
		Name:         "system-prompt",
		Version:      "0.1.0",
		Description:  "Ajoute un prompt système à la requête, ou remplace celui de l'appelant : rôle de l'assistant, consignes, ton, périmètre. Se place sur le chemin de la requête.",
		Capabilities: []proto.PluginDescriptor_Capability{proto.PluginDescriptor_PRE_REQUEST},
		InputPorts:   []*proto.PortDescriptor{{Name: "request", PortType: "request", Description: "La requête dont le prompt système est à changer."}},
		OutputPorts:  []*proto.PortDescriptor{{Name: "request", PortType: "request", Description: "La requête avec son nouveau prompt système. À relier au nœud suivant, sinon la modification est perdue."}},
		ConfigSchema: configSchemaJSON,
	}, nil
}

func (p *Plugin) PreRequest(ctx context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {

	cfg := parseConfig(in.GetCtx().GetConfigJson())
	if cfg.SystemPrompt == "" {
		slog.Info("system-prompt: no system prompt configured, skipping")
		return &proto.PreRequestOutput{Allowed: true}, nil
	}

	messagesJSON := pluginsdk.PreRequestMessages(in)
	var messages []map[string]interface{}
	if err := json.Unmarshal([]byte(messagesJSON), &messages); err != nil {
		// Malformed MessagesJson: pass the request through untouched so the
		// client conversation is not silently replaced by a single system
		// message in replace mode. The configured prompt is skipped for this
		// call; the warning lets an operator see it happened.
		slog.WarnContext(ctx, "system-prompt: malformed messages, passing the request through", slog.Any("error", err))
		return &proto.PreRequestOutput{Allowed: true}, nil
	}

	modified, clientSystemCount := rewriteSystemPrompt(ctx, messages, cfg)

	b, _ := json.Marshal(modified)
	slog.InfoContext(ctx, "system-prompt: pre-request handled",
		slog.String("org_id", in.GetCtx().GetOrgId()),
		slog.Int("original_messages_count", len(messages)),
		slog.Int("modified_messages_count", len(modified)),
		slog.Int("client_system_messages_count", clientSystemCount),
		slog.Int("original_messages_bytes", len(messagesJSON)),
		slog.Int("modified_messages_bytes", len(b)),
		slog.Bool("append", cfg.Append),
	)

	return &proto.PreRequestOutput{
		Allowed:              true,
		ModifiedMessagesJson: string(b),
	}, nil
}

// systemPromptSeparator joins the system prompts folded into a single message.
const systemPromptSeparator = "\n\n"

// rewriteSystemPrompt returns the conversation with exactly one system
// message, at its head, whatever the mode and however many system messages
// the client sent. Both modes share this invariant so that every provider
// (some accept a single, leading system prompt only) and every downstream
// adapter see the same shape:
//
//   - replace: the system message is the configured prompt alone;
//   - append: it is every client system prompt, in order, followed by the
//     configured prompt, so the configured prompt has the last word.
//
// A client system message sent in the middle of the conversation therefore
// moves to its head. It also returns how many client system messages were
// folded or dropped.
func rewriteSystemPrompt(ctx context.Context, messages []map[string]interface{}, cfg Config) ([]map[string]interface{}, int) {
	clientSystem, rest := splitSystemMessages(messages)

	var content interface{} = cfg.SystemPrompt
	if cfg.Append {
		// Only append mode reads the client system prompts: replace drops
		// them, so converting their content there would be wasted work on
		// the request path.
		content = appendedContent(ctx, clientSystem, cfg.SystemPrompt)
	}

	systemMsg := map[string]interface{}{
		"role":    "system",
		"content": content,
	}
	return append([]map[string]interface{}{systemMsg}, rest...), len(clientSystem)
}

// appendedContent returns the content of the system message in append mode:
// the client system prompts, in order, followed by the configured prompt.
//
// It is a single text, the prompts joined by a blank line, unless a client
// prompt carries a cache breakpoint (cache_control). It is then an array of
// text blocks, one per client part plus one for the configured prompt, each
// client block keeping its breakpoint: flattened, the client's prompt would
// silently lose its upstream cache. On the Messages route this is the shape
// of the top-level system field a client such as an agent sends. The blocks
// are separated by their boundary only: no blank line is added to their text,
// so that the client's blocks reach the provider as written.
func appendedContent(ctx context.Context, clientSystem []map[string]interface{}, configured string) interface{} {
	if !hasCacheControl(clientSystem) {
		prompts := make([]string, 0, len(clientSystem)+1)
		for _, msg := range clientSystem {
			if text := textContent(ctx, msg["content"]); text != "" {
				prompts = append(prompts, text)
			}
		}
		return strings.Join(append(prompts, configured), systemPromptSeparator)
	}

	var blocks []interface{}
	skipped := 0
	for _, msg := range clientSystem {
		switch c := msg["content"].(type) {
		case string:
			if c != "" {
				blocks = append(blocks, textBlock(c))
			}
		case []interface{}:
			for _, part := range c {
				// Read part by part, as textContent does, so that a part the
				// proxy cannot convert costs that part only.
				text, err := systemText([]interface{}{part})
				if err != nil {
					skipped++
					continue
				}
				if text == "" {
					continue
				}
				block := textBlock(text)
				if p, ok := part.(map[string]interface{}); ok && p["cache_control"] != nil {
					block["cache_control"] = p["cache_control"]
				}
				blocks = append(blocks, block)
			}
		}
	}
	if skipped > 0 {
		slog.WarnContext(ctx, "system-prompt: skipped client system content parts the proxy cannot convert",
			slog.Int("skipped_parts_count", skipped))
	}
	return append(blocks, textBlock(configured))
}

// hasCacheControl reports whether a part of the given system messages carries
// a cache breakpoint.
func hasCacheControl(messages []map[string]interface{}) bool {
	for _, msg := range messages {
		parts, ok := msg["content"].([]interface{})
		if !ok {
			continue
		}
		for _, part := range parts {
			if p, ok := part.(map[string]interface{}); ok && p["cache_control"] != nil {
				return true
			}
		}
	}
	return false
}

// textBlock returns a text content block.
func textBlock(text string) map[string]interface{} {
	return map[string]interface{}{"type": "text", "text": text}
}

// splitSystemMessages separates the system messages from the rest of the
// conversation, keeping the order of both. It does not read their content.
func splitSystemMessages(messages []map[string]interface{}) (system, rest []map[string]interface{}) {
	rest = make([]map[string]interface{}, 0, len(messages))
	for _, msg := range messages {
		if msg["role"] == "system" {
			system = append(system, msg)
		} else {
			rest = append(rest, msg)
		}
	}
	return system, rest
}

// textContent returns the text of a system message content: the same text the
// proxy's OpenAI conversion (genai's ConvertOpenAIMessagesJSON) yields for
// that message, a plain string or the concatenated text of its content parts,
// whatever their dialect (typed, untyped, inlined text documents...).
// Attachments (images, audio, binary files) carry no text and are left out.
//
// The plugin does not know the route of the request. This text matches the
// proxy's Anthropic conversion, used on /v1/messages, except for a few
// structural block types that only one of them skips: "refusal" on the OpenAI
// side, "server_tool_use" and "web_search_tool_result" on the Anthropic side.
// Such a block carrying a "text" field is folded on one route and not on the
// other; none of them belongs in a system message.
//
// The proxy has already parsed the client body before the pipeline runs, so
// the conversion only fails on messages rewritten by an upstream node. The
// parts are then read one by one and those that do not convert are skipped,
// rather than losing the whole client prompt.
func textContent(ctx context.Context, content interface{}) string {
	if content == nil {
		return ""
	}
	if text, err := systemText(content); err == nil {
		return text
	}
	parts, ok := content.([]interface{})
	if !ok {
		return ""
	}
	var b strings.Builder
	skipped := 0
	for _, part := range parts {
		text, err := systemText([]interface{}{part})
		if err != nil {
			skipped++
			continue
		}
		b.WriteString(text)
	}
	if skipped > 0 {
		slog.WarnContext(ctx, "system-prompt: skipped client system content parts the proxy cannot convert",
			slog.Int("skipped_parts_count", skipped))
	}
	return b.String()
}

// systemText converts a single system message holding content through the
// proxy's conversion and returns its text.
func systemText(content interface{}) (string, error) {
	raw, err := json.Marshal([]map[string]interface{}{{"role": "system", "content": content}})
	if err != nil {
		return "", err
	}
	msgs, err := proxy.ConvertOpenAIMessagesJSON(raw)
	if err != nil {
		return "", err
	}
	if len(msgs) != 1 {
		return "", nil
	}
	return msgs[0].Content(), nil
}
