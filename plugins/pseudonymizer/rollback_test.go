package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/bornholm/go-anon/pkg/anonymizer"
	"github.com/bornholm/go-anon/pkg/ner"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// directly runs fn as is: the unit tests of the rewriting functions have no
// session to roll back.
func directly(fn func() error) error { return fn() }

// failingMarker makes failingRecognizer fail on the text that holds it.
const failingMarker = "FAILS-HERE"

var emailPattern = regexp.MustCompile(`[\w.]+@[\w.]+\.\w+`)

// failingRecognizer finds email addresses and fails on a text holding
// failingMarker, to break a block in the middle.
type failingRecognizer struct{}

func (failingRecognizer) Recognize(_ context.Context, text string) ([]ner.Entity, error) {
	if strings.Contains(text, failingMarker) {
		return nil, errors.New("recognizer down")
	}
	var entities []ner.Entity
	for _, loc := range emailPattern.FindAllStringIndex(text, -1) {
		entities = append(entities, ner.Entity{Text: text[loc[0]:loc[1]], Type: "EMAIL", Start: loc[0], End: loc[1], Confidence: 1})
	}
	return entities, nil
}

// onceFailingRecognizer fails the first time it reads a text holding
// failingMarker and succeeds afterwards: the anonymization fails, the
// read-only scan of what then leaves in clear does not.
type onceFailingRecognizer struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (r *onceFailingRecognizer) Recognize(ctx context.Context, text string) ([]ner.Entity, error) {
	r.mu.Lock()
	first := strings.Contains(text, failingMarker) && !r.seen[text]
	if r.seen == nil {
		r.seen = map[string]bool{}
	}
	r.seen[text] = true
	r.mu.Unlock()
	if first {
		return nil, errors.New("recognizer down")
	}
	return failingRecognizer{}.Recognize(ctx, strings.ReplaceAll(text, failingMarker, strings.Repeat(" ", len(failingMarker))))
}

func preRequestFailing(t *testing.T, messages []map[string]any) (*proto.PreRequestOutput, *captureHost) {
	t.Helper()
	return preRequestWithRecognizer(t, failingRecognizer{}, messages)
}

func preRequestWithRecognizer(t *testing.T, recognizer anonymizer.Recognizer, messages []map[string]any) (*proto.PreRequestOutput, *captureHost) {
	t.Helper()
	cfg := attachmentConfig(t)
	host := &captureHost{HostClient: newFakeUIHost()}
	p := newPlugin()
	host.attachTo(p)
	if _, err := p.ensureStore(cfg); err != nil {
		t.Fatalf("ensure store: %v", err)
	}
	p.mu.Lock()
	p.anons[cfg.Language] = anonymizer.New(recognizer, anonymizer.Config{Strategy: anonymizer.TagReplace, ConsistentMap: true})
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
	return out, host
}

// A block that fails after its first leaves leaves in clear, and leaves
// nothing behind in the session: no placeholder is announced nor counted for
// a value the provider receives in clear (#22).
func TestPreRequest_FailedBlockLeavesNoPlaceholderBehind(t *testing.T) {
	for name, failed := range map[string]map[string]any{
		"tool_use": {"role": "assistant", "content": []any{map[string]any{
			"type": "tool_use", "id": "toolu_1", "name": "send",
			// Keys are walked in sorted order: "a" is rewritten before "b" fails.
			"input": map[string]any{"a": "alice@example.com", "b": failingMarker},
		}}},
		"tool_calls": {"role": "assistant", "tool_calls": []any{map[string]any{
			"id": "call_1", "type": "function",
			"function": map[string]any{"name": "send", "arguments": `{"a":"alice@example.com","b":"` + failingMarker + `"}`},
		}}},
	} {
		t.Run(name, func(t *testing.T) {
			out, _ := preRequestFailing(t, []map[string]any{failed})
			if !out.Allowed {
				t.Fatalf("request refused: %+v", out)
			}
			if got := out.ModifiedMessagesJson; !strings.Contains(got, "alice@example.com") || strings.Contains(got, "⟦") {
				t.Errorf("want the failed block forwarded as it came and no placeholder instruction: %s", got)
			}

			out, host := preRequestFailing(t, []map[string]any{
				failed,
				{"role": "user", "content": "Et écris aussi à bob@example.com."},
			})
			if strings.Contains(out.ModifiedMessagesJson, "bob@example.com") {
				t.Errorf("the next message was not pseudonymized: %s", out.ModifiedMessagesJson)
			}
			evt := host.waitForEventOfType(t, "sensitive-data.detected")
			if evt.Attributes["entities"] != "1" || evt.Attributes["types"] != "EMAIL:1" {
				t.Errorf("event attributes = %v, want bob alone counted", evt.Attributes)
			}
			// The arguments of an OpenAI call are one string, which the scan
			// fails on as a whole: only the tool_use leaves are scanned apart.
			if name == "tool_use" && evt.Attributes["leak_entities"] != "1" {
				t.Errorf("event attributes = %v, want alice, sent in clear, reported as a leak", evt.Attributes)
			}
		})
	}
}

// The calls rewritten before the one that fails keep their placeholders,
// with the session they wrote to: only the failed call is rolled back.
func TestPreRequest_FailedToolCallRollsBackItselfAlone(t *testing.T) {
	out, host := preRequestFailing(t, []map[string]any{{"role": "assistant", "tool_calls": []any{
		map[string]any{"id": "call_1", "type": "function",
			"function": map[string]any{"name": "send", "arguments": `{"to":"bob@example.com"}`}},
		map[string]any{"id": "call_2", "type": "function",
			"function": map[string]any{"name": "send", "arguments": `{"a":"alice@example.com","b":"` + failingMarker + `"}`}},
	}}})
	got := out.ModifiedMessagesJson
	if strings.Contains(got, "bob@example.com") || !strings.Contains(got, "alice@example.com") {
		t.Errorf("want the first call rewritten and the failed one in clear: %s", got)
	}
	evt := host.waitForEventOfType(t, "sensitive-data.detected")
	if evt.Attributes["entities"] != "1" || evt.Attributes["types"] != "EMAIL:1" {
		t.Errorf("event attributes = %v, want bob alone pseudonymized", evt.Attributes)
	}
}

// A text that fails leaves as it came, and leaves nothing in the session
// either: no instruction for a placeholder the model never sees.
func TestPreRequest_FailedTextLeavesNoPlaceholderBehind(t *testing.T) {
	for name, msg := range map[string]map[string]any{
		"string": {"role": "user", "content": "alice@example.com " + failingMarker},
		"text part": {"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "alice@example.com " + failingMarker},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			out, host := preRequestWithRecognizer(t, &onceFailingRecognizer{}, []map[string]any{msg})
			if got := out.ModifiedMessagesJson; !strings.Contains(got, "alice@example.com") || strings.Contains(got, "⟦") {
				t.Errorf("want the text forwarded as it came and no placeholder instruction: %s", got)
			}
			if evt := host.waitForEventOfType(t, "passthrough"); evt.Type == "" {
				t.Error("the failure was not reported")
			}
			// The scan of the text left in clear finds the address.
			evt := host.waitForEventOfType(t, "sensitive-data.detected")
			if evt.Attributes["leak_entities"] != "1" || evt.Attributes["entities"] != "0" {
				t.Errorf("event attributes = %v, want alice reported as a leak and nothing pseudonymized", evt.Attributes)
			}
		})
	}
}

// A tool_result that fails after a payload was replaced by a notice leaves as
// it came, image included: the replacement is not counted either.
func TestPreRequest_FailedToolResultCountsNoReplacement(t *testing.T) {
	out, host := preRequestFailing(t, []map[string]any{
		{"role": "user", "content": []any{map[string]any{
			"type": "tool_result", "tool_use_id": "toolu_1",
			"content": []any{
				map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}},
				map[string]any{"type": "text", "text": failingMarker},
			},
		}}},
		{"role": "user", "content": "Écris à bob@example.com."},
	})
	if !strings.Contains(out.ModifiedMessagesJson, "iVBORw0KGgo=") {
		t.Errorf("want the failed block forwarded as it came: %s", out.ModifiedMessagesJson)
	}
	evt := host.waitForEventOfType(t, "sensitive-data.detected")
	if got := evt.Attributes["replaced_tool_payloads"]; got != "0" {
		t.Errorf("replaced_tool_payloads = %q, want 0: the image was forwarded", got)
	}
}

// A search_result that fails after its first text block leaves as it came, and
// leaves nothing behind in the session: only the next message is counted.
func TestPreRequest_FailedSearchResultLeavesNoPlaceholderBehind(t *testing.T) {
	out, host := preRequestFailing(t, []map[string]any{
		{"role": "user", "content": []any{map[string]any{
			"type": "search_result", "source": "https://example.com/annuaire", "title": "Annuaire",
			"content": []any{
				map[string]any{"type": "text", "text": "alice@example.com"},
				map[string]any{"type": "text", "text": failingMarker},
			},
		}}},
		{"role": "user", "content": "Écris à bob@example.com."},
	})
	if !out.Allowed {
		t.Fatalf("request refused: %+v", out)
	}
	if !strings.Contains(out.ModifiedMessagesJson, "alice@example.com") {
		t.Errorf("want the failed block forwarded as it came: %s", out.ModifiedMessagesJson)
	}
	evt := host.waitForEventOfType(t, "sensitive-data.detected")
	if evt.Attributes["entities"] != "1" || evt.Attributes["types"] != "EMAIL:1" {
		t.Errorf("event attributes = %v, want bob alone pseudonymized", evt.Attributes)
	}
	// The block left in clear is scanned: alice is reported as a leak.
	if evt.Attributes["leak_entities"] != "1" {
		t.Errorf("event attributes = %v, want alice, sent in clear, reported as a leak", evt.Attributes)
	}
}
