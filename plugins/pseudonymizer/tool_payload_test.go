package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/bornholm/go-anon/pkg/anonymizer"
	"github.com/bornholm/go-anon/pkg/ner"
	"github.com/xolo-gateway/xolo/internal/pipeline/pipelinetest"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// preRequestToolResult runs PreRequest on a user message holding one
// tool_result whose content is content, and returns the rewritten content
// with the host that received the events.
func preRequestToolResult(t *testing.T, cfg Config, content any) (any, *captureHost) {
	t.Helper()
	return preRequestToolBlock(t, cfg, pipelinetest.NewRegexAnonymizer(), map[string]any{
		"type": "tool_result", "tool_use_id": "toolu_1", "content": content,
	})
}

// preRequestToolBlock runs PreRequest with anon on a user message holding
// block, and returns the content of the tool block that comes out, once every
// event is emitted.
func preRequestToolBlock(t *testing.T, cfg Config, anon *anonymizer.Anonymizer, block map[string]any) (any, *captureHost) {
	t.Helper()
	out, host := preRequestWith(t, cfg, anon, []map[string]any{{"role": "user", "content": []any{block}}})
	if !out.Allowed {
		t.Fatalf("a tool_result must never refuse the request: %s", out.RejectionReason)
	}
	return toolResultPart(t, userMessageParts(t, out))["content"], host
}

// preRequestWith runs PreRequest with anon on messages, and returns once
// every event is emitted.
func preRequestWith(t *testing.T, cfg Config, anon *anonymizer.Anonymizer, messages []map[string]any) (*proto.PreRequestOutput, *captureHost) {
	t.Helper()
	host := &captureHost{HostClient: newFakeUIHost()}
	p := newPlugin()
	host.attachTo(p)
	if _, err := p.ensureStore(cfg); err != nil {
		t.Fatalf("ensure store: %v", err)
	}
	p.mu.Lock()
	p.anons[cfg.Language] = anon
	p.mu.Unlock()

	cfgJSON, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ := json.Marshal(messages)
	out, err := p.PreRequest(context.Background(), &proto.PreRequestInput{
		Ctx:          &proto.RequestContext{OrgId: "org-1", UserId: "user-1", NodeId: "node-1", ConfigJson: string(cfgJSON)},
		MessagesJson: string(msgs),
	})
	if err != nil {
		t.Fatalf("PreRequest: %v", err)
	}
	p.emitting.Wait()
	return out, host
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

// downRecognizer fails on every text, as a detection backend that is down.
type downRecognizer struct{}

func (downRecognizer) Recognize(context.Context, string) ([]ner.Entity, error) {
	return nil, errors.New("recognizer down")
}

// A file a tool returned whose text cannot be anonymized is replaced by the
// notice: the block must not leave as it came, the file in it.
func TestPreRequest_ToolResultDocumentIsNotForwardedWhenAnonymizationFails(t *testing.T) {
	down := anonymizer.New(downRecognizer{}, anonymizer.Config{Strategy: anonymizer.TagReplace, ConsistentMap: true})
	content, host := preRequestToolBlock(t, attachmentConfig(t), down, map[string]any{
		"type": "tool_result", "tool_use_id": "toolu_1", "content": []any{textDocument("Contact : " + toolPartSecret)},
	})

	block := onlyBlock(t, content)
	if block["text"] != nonTextToolPayloadNotice || block["source"] != nil {
		t.Errorf("want the notice in place of the file, got %#v", block)
	}
	evts := host.eventsOfType("sensitive-data.detected")
	if len(evts) != 1 || evts[0].Attributes["replaced_tool_payload_types"] != "tool_result/document:1" {
		t.Errorf("want the replacement reported, got %v", evts)
	}
}

// A file cut at the bound counts like any other cut tool output, and is
// announced in English like the other notices the model reads.
func TestPreRequest_ToolResultDocumentCutIsCounted(t *testing.T) {
	cfg := attachmentConfig(t)
	cfg.MaxAttachmentChars = 30
	content, host := preRequestToolResult(t, cfg, []any{
		textDocument("Contact : " + toolPartSecret + " " + strings.Repeat("y", 100)),
		map[string]any{"type": "text", "text": "voir " + toolPartSecret},
	})

	blocks, _ := content.([]any)
	text, _ := blocks[0].(map[string]any)["text"].(string)
	if !strings.HasPrefix(text, `[Content of the file "notes.txt"`) || !strings.Contains(text, "truncated by the pseudonymizer") {
		t.Errorf("want the English wrapper and the cut announced, got %q", text)
	}
	evts := host.eventsOfType("sensitive-data.detected")
	if len(evts) != 1 || evts[0].Attributes["truncated_tool_outputs"] != "1" {
		t.Errorf("want the cut counted, got %v", evts)
	}
}

// A cut alone does not raise the event an operator watches for sensitive
// data: nothing was detected.
func TestPreRequest_ToolOutputCutAloneRaisesNoEvent(t *testing.T) {
	cfg := attachmentConfig(t)
	cfg.MaxAttachmentChars = 10
	_, host := preRequestToolResult(t, cfg, strings.Repeat("z", 50))
	if evts := host.eventsOfType("sensitive-data.detected"); len(evts) != 0 {
		t.Errorf("want no event for a cut alone, got %v", evts)
	}
}

// stdout and stderr are bounded too, and a content of a shape nobody
// describes is reported by its shape.
func TestPreRequest_CodeExecutionOutputIsBoundedAndShapesAreReported(t *testing.T) {
	cfg := attachmentConfig(t)
	cfg.MaxAttachmentChars = 30
	content, host := preRequestToolBlock(t, cfg, pipelinetest.NewRegexAnonymizer(), map[string]any{
		"type": "bash_code_execution_tool_result", "tool_use_id": "toolu_1",
		"content": map[string]any{"type": "bash_code_execution_result", "return_code": 0, "stderr": "",
			"stdout": toolPartSecret + " " + strings.Repeat("w", 100)},
	})
	stdout, _ := content.(map[string]any)["stdout"].(string)
	if strings.Contains(stdout, toolPartSecret) || strings.Contains(stdout, strings.Repeat("w", 50)) || !strings.Contains(stdout, "truncated by the pseudonymizer") {
		t.Errorf("want stdout pseudonymized and cut, got %q", stdout)
	}
	if evts := host.eventsOfType("sensitive-data.detected"); len(evts) != 1 || evts[0].Attributes["truncated_tool_outputs"] != "1" {
		t.Errorf("want the cut counted, got %v", evts)
	}

	for shape, raw := range map[string]any{"object": map[string]any{"x": 1}, "scalar": 42} {
		_, host := preRequestToolResult(t, attachmentConfig(t), raw)
		evts := host.eventsOfType("sensitive-data.detected")
		if len(evts) != 1 || evts[0].Attributes["replaced_tool_payload_types"] != "tool_result/"+shape+":1" {
			t.Errorf("%s: want the replacement reported by its shape, got %v", shape, evts)
		}
	}
}

func TestReportedPayloadType(t *testing.T) {
	for in, want := range map[string]string{
		"":                             "unknown",
		"image":                        "image",
		"document":                     "document",
		"search_result":                "search_result",
		"x" + strings.Repeat("y", 500): "other",
	} {
		if got := reportedPayloadType(in); got != want {
			t.Errorf("reportedPayloadType(%.10q) = %q, want %q", in, got, want)
		}
	}
}

// A leak the blocking verification finds in a file a tool returned refuses
// the request, as it does for an attachment.
func TestPreRequest_ToolResultDocumentLeakIsBlocked(t *testing.T) {
	cfg := attachmentConfig(t)
	cfg.Verification = true
	cfg.VerificationStrict = true
	cfg.VerificationOnLeak = "block"
	blind := anonymizer.New(blindRecognizer{}, anonymizer.Config{Strategy: anonymizer.TagReplace, ConsistentMap: true})
	out, _ := preRequestWith(t, cfg, blind, []map[string]any{{"role": "user", "content": []any{map[string]any{
		"type": "tool_result", "tool_use_id": "toolu_1", "content": []any{textDocument("Écrire à jean.dupont@example.com demain.")},
	}}}})
	if out.Allowed {
		t.Errorf("a leak in a tool file went through: %s", out.ModifiedMessagesJson)
	}
}

// The title of a file a tool returned is pseudonymized in the header the model
// reads, as the file's content is.
func TestPreRequest_ToolResultDocumentTitleIsPseudonymized(t *testing.T) {
	doc := textDocument("Rien de personnel.")
	doc["title"] = "Fiche " + toolPartSecret
	content, _ := preRequestToolResult(t, attachmentConfig(t), []any{doc})
	text, _ := onlyBlock(t, content)["text"].(string)
	if strings.Contains(text, toolPartSecret) || !strings.Contains(text, "Fiche") {
		t.Errorf("want the title pseudonymized in the header, got %q", text)
	}
}

// An OpenAI tool result, a message of role "tool", is bounded like a
// tool_result.
func TestPreRequest_ToolRoleMessageIsBounded(t *testing.T) {
	cfg := attachmentConfig(t)
	cfg.MaxAttachmentChars = 40
	long := toolPartSecret + " " + strings.Repeat("v", 200)
	for name, content := range map[string]any{
		"string":     long,
		"text parts": []any{map[string]any{"type": "text", "text": long}},
	} {
		t.Run(name, func(t *testing.T) {
			out, host := preRequestWith(t, cfg, pipelinetest.NewRegexAnonymizer(), []map[string]any{
				{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_1", "type": "function", "function": map[string]any{"name": "read", "arguments": "{}"}}}},
				{"role": "tool", "tool_call_id": "call_1", "content": content},
			})
			got := out.ModifiedMessagesJson
			if strings.Contains(got, toolPartSecret) || strings.Contains(got, strings.Repeat("v", 100)) || !strings.Contains(got, "truncated by the pseudonymizer") {
				t.Errorf("want the tool output pseudonymized and cut: %s", got)
			}
			if evts := host.eventsOfType("sensitive-data.detected"); len(evts) != 1 || evts[0].Attributes["truncated_tool_outputs"] != "1" {
				t.Errorf("want the cut counted, got %v", evts)
			}
		})
	}
}

// A leak the blocking verification finds in the title alone refuses the
// request as well.
func TestPreRequest_ToolResultDocumentTitleLeakIsBlocked(t *testing.T) {
	cfg := attachmentConfig(t)
	cfg.Verification = true
	cfg.VerificationStrict = true
	cfg.VerificationOnLeak = "block"
	blind := anonymizer.New(blindRecognizer{}, anonymizer.Config{Strategy: anonymizer.TagReplace, ConsistentMap: true})
	doc := textDocument("Rien de personnel.")
	doc["title"] = "jean.dupont@example.com"
	for name, part := range map[string]map[string]any{
		"tool file":  {"type": "tool_result", "tool_use_id": "toolu_1", "content": []any{doc}},
		"attachment": doc,
	} {
		t.Run(name, func(t *testing.T) {
			out, _ := preRequestWith(t, cfg, blind, []map[string]any{{"role": "user", "content": []any{part}}})
			if out.Allowed {
				t.Errorf("a leak in a file title went through: %s", out.ModifiedMessagesJson)
			}
		})
	}
}
