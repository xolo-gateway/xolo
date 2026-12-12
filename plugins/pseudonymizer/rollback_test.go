package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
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

func preRequestFailing(t *testing.T, messages []map[string]any) (*proto.PreRequestOutput, *captureHost) {
	t.Helper()
	cfg := attachmentConfig(t)
	host := &captureHost{HostClient: newFakeUIHost()}
	p := newPlugin()
	host.attachTo(p)
	if _, err := p.ensureStore(cfg); err != nil {
		t.Fatalf("ensure store: %v", err)
	}
	p.mu.Lock()
	p.anons[cfg.Language] = anonymizer.New(failingRecognizer{}, anonymizer.Config{Strategy: anonymizer.TagReplace, ConsistentMap: true})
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
		})
	}
}

// The calls rewritten before the one that fails keep their placeholders: their
// values are in the session and the model is told to reuse them.
func TestAnonymizeToolCalls_RollsBackOnlyTheFailedCall(t *testing.T) {
	var undone int
	atomically := func(fn func() error) error {
		err := fn()
		if err != nil {
			undone++
		}
		return err
	}
	calls := []any{
		map[string]any{"function": map[string]any{"name": "f", "arguments": `{"q":"ok"}`}},
		map[string]any{"function": map[string]any{"name": "g", "arguments": `{"q":"` + failingMarker + `"}`}},
	}
	out, _, err := anonymizeToolCalls(calls, func(s string) (string, error) {
		if s == failingMarker {
			return "", errors.New("down")
		}
		return strings.ToUpper(s), nil
	}, atomically)
	if err == nil || undone != 1 {
		t.Fatalf("err = %v, undone = %d, want the failed call undone alone", err, undone)
	}
	first, _ := out[0].(map[string]any)["function"].(map[string]any)
	if first["arguments"] != `{"q":"OK"}` {
		t.Errorf("first call = %v, want it rewritten", first["arguments"])
	}
}
