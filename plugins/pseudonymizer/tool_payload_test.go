package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/pipeline/pipelinetest"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// preRequestToolResult runs PreRequest on a user message holding one
// tool_result whose content is content, and returns the rewritten content
// with the host that received the events.
func preRequestToolResult(t *testing.T, cfg Config, content any) (any, *captureHost) {
	t.Helper()
	host := &captureHost{HostClient: newFakeUIHost()}
	p := newPlugin()
	host.attachTo(p)
	if _, err := p.ensureStore(cfg); err != nil {
		t.Fatalf("ensure store: %v", err)
	}
	p.mu.Lock()
	p.anons[cfg.Language] = pipelinetest.NewRegexAnonymizer()
	p.mu.Unlock()

	cfgJSON, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ := json.Marshal([]map[string]any{{"role": "user", "content": []any{map[string]any{
		"type": "tool_result", "tool_use_id": "toolu_1", "content": content,
	}}}})
	out, err := p.PreRequest(context.Background(), &proto.PreRequestInput{
		Ctx:          &proto.RequestContext{OrgId: "org-1", UserId: "user-1", NodeId: "node-1", ConfigJson: string(cfgJSON)},
		MessagesJson: string(msgs),
	})
	if err != nil {
		t.Fatalf("PreRequest: %v", err)
	}
	if !out.Allowed {
		t.Fatalf("a tool_result must never refuse the request: %s", out.RejectionReason)
	}
	return toolResultPart(t, userMessageParts(t, out))["content"], host
}

var ephemeral = map[string]any{"type": "ephemeral"}

// textDocument is a document a tool returned inline, as a client would put a
// file it read in a tool_result.
func textDocument(text string) map[string]any {
	return map[string]any{
		"type":          "document",
		"title":         "notes.txt",
		"source":        map[string]any{"type": "base64", "media_type": "text/plain", "data": base64.StdEncoding.EncodeToString([]byte(text))},
		"cache_control": ephemeral,
	}
}

func onlyBlock(t *testing.T, content any) map[string]any {
	t.Helper()
	blocks, ok := content.([]any)
	if !ok || len(blocks) != 1 {
		t.Fatalf("want one block, got %#v", content)
	}
	block, _ := blocks[0].(map[string]any)
	return block
}

// A file a tool returned is read and pseudonymized like an attachment, rather
// than thrown away, and keeps the client's cache breakpoint (#23).
func TestPreRequest_ToolResultDocumentIsRead(t *testing.T) {
	content, _ := preRequestToolResult(t, attachmentConfig(t), []any{textDocument("Contact : " + toolPartSecret)})

	block := onlyBlock(t, content)
	text, _ := block["text"].(string)
	if block["type"] != "text" || text == nonTextToolPayloadNotice || !strings.Contains(text, "Contact") {
		t.Errorf("want the document read as text, got %#v", block)
	}
	if strings.Contains(text, toolPartSecret) {
		t.Errorf("the document was not pseudonymized: %q", text)
	}
	if _, kept := block["source"]; kept {
		t.Errorf("the file itself was forwarded: %#v", block)
	}
	if block["cache_control"] == nil {
		t.Errorf("the cache breakpoint was dropped: %#v", block)
	}
}

// process_attachments: false keeps files away from the model, from a tool as
// from a human (#18).
func TestPreRequest_ToolResultDocumentFollowsProcessAttachments(t *testing.T) {
	cfg := attachmentConfig(t)
	cfg.ProcessAttachments = false
	content, host := preRequestToolResult(t, cfg, []any{textDocument("Contact : " + toolPartSecret)})

	block := onlyBlock(t, content)
	if block["text"] != nonTextToolPayloadNotice || block["cache_control"] == nil {
		t.Errorf("want the notice with the cache breakpoint, got %#v", block)
	}
	evt := host.waitForEventOfType(t, "sensitive-data.detected")
	if evt.Attributes["replaced_tool_payloads"] != "1" || evt.Attributes["replaced_tool_payload_types"] != "tool_result/document:1" {
		t.Errorf("event attributes = %v, want the replacement reported", evt.Attributes)
	}
}

// A payload replaced by the notice keeps its cache breakpoint and is reported:
// an operator could not tell otherwise that an agent runs blind on its
// screenshots (#21, #23).
func TestPreRequest_ReplacedToolPayloadIsReported(t *testing.T) {
	image := map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}, "cache_control": ephemeral}
	content, host := preRequestToolResult(t, attachmentConfig(t), []any{image})

	block := onlyBlock(t, content)
	if block["text"] != nonTextToolPayloadNotice || block["cache_control"] == nil {
		t.Errorf("want the notice with the cache breakpoint, got %#v", block)
	}
	evt := host.waitForEventOfType(t, "sensitive-data.detected")
	if evt.Attributes["replaced_tool_payloads"] != "1" || evt.Attributes["replaced_tool_payload_types"] != "tool_result/image:1" {
		t.Errorf("event attributes = %v, want the replacement reported", evt.Attributes)
	}
	if !strings.Contains(evt.Message, "remplacé") {
		t.Errorf("event message = %q, want the replacement named", evt.Message)
	}
}

// A tool output is cut at max_attachment_chars before the recognizer reads
// it, and the model is told (#18).
func TestPreRequest_ToolOutputIsBounded(t *testing.T) {
	cfg := attachmentConfig(t)
	cfg.MaxAttachmentChars = 40
	long := toolPartSecret + " " + strings.Repeat("x", 200) + " pierre.martin@exemple.fr"

	for name, content := range map[string]any{
		"string":     long,
		"text block": []any{map[string]any{"type": "text", "text": long}},
	} {
		t.Run(name, func(t *testing.T) {
			got, host := preRequestToolResult(t, cfg, content)
			raw, _ := json.Marshal(got)
			text := string(raw)
			if strings.Contains(text, "pierre.martin") || strings.Contains(text, strings.Repeat("x", 100)) {
				t.Errorf("the output was not cut: %s", text)
			}
			if strings.Contains(text, toolPartSecret) || !strings.Contains(text, "truncated by the pseudonymizer") {
				t.Errorf("want the beginning pseudonymized and the cut announced: %s", text)
			}
			evt := host.waitForEventOfType(t, "sensitive-data.detected")
			if evt.Attributes["truncated_tool_outputs"] != "1" {
				t.Errorf("event attributes = %v, want the cut reported", evt.Attributes)
			}
		})
	}
}

// A tool's arguments are the model's own and are not cut.
func TestToolRewriter_DoesNotBoundArguments(t *testing.T) {
	r := toolRewriter{anonymize: func(s string) (string, error) { return s, nil }, maxChars: 3}
	out, err := r.anonymizeToolPart(map[string]any{"type": "tool_use", "id": "t", "input": map[string]any{"q": "longer than three"}})
	if err != nil {
		t.Fatal(err)
	}
	if out["input"].(map[string]any)["q"] != "longer than three" {
		t.Errorf("the arguments were cut: %#v", out["input"])
	}
}

// An attachment a human sent keeps its cache breakpoint too.
func TestPreRequest_AttachmentKeepsCacheControl(t *testing.T) {
	doc := textDocument("Contact : " + toolPartSecret)
	out := preRequestWithParts(t, attachmentConfig(t), []any{doc})
	parts := userMessageParts(t, out)
	block, _ := parts[0].(map[string]any)
	if block["type"] != "text" || block["cache_control"] == nil {
		t.Errorf("want the document as text with its cache breakpoint, got %#v", block)
	}
}
