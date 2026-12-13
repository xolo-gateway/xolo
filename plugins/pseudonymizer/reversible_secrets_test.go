package main

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// fakeGitHubToken has the shape the built-in secret patterns detect.
const fakeGitHubToken = "ghp_ZzZz0011223344556677889900aabbccddef"

var apiKeyPlaceholder = regexp.MustCompile(`⟦API_KEY_[A-Za-z0-9_]+⟧`)

// readConfigFile is an agent turn: the tool read a config file holding a key.
func readConfigFile() []map[string]any {
	return []map[string]any{
		{"role": "assistant", "content": []any{map[string]any{
			"type": "tool_use", "id": "toolu_1", "name": "Read", "input": map[string]any{"path": ".env"},
		}}},
		{"role": "user", "content": []any{map[string]any{
			"type": "tool_result", "tool_use_id": "toolu_1",
			"content": "GITHUB_TOKEN=" + fakeGitHubToken + "\n",
		}}},
	}
}

// With reversible_secrets, the key reaches the model as a token, and the
// response restores it: the agent rewriting the file writes the key back (#19).
func TestReversibleSecrets_AgentRewritesTheKeyBack(t *testing.T) {
	cfg := attachmentConfig(t)
	cfg.ReversibleSecrets = true
	out, _ := preRequestMessagesWithHost(t, cfg, readConfigFile())
	if !out.Allowed {
		t.Fatalf("request refused: %s", out.RejectionReason)
	}
	sent := out.ModifiedMessagesJson
	if strings.Contains(sent, fakeGitHubToken) || strings.Contains(sent, "_REDACTED") {
		t.Fatalf("want the key replaced by a restorable token: %s", sent)
	}
	placeholder := apiKeyPlaceholder.FindString(sent)
	if placeholder == "" {
		t.Fatalf("no API_KEY token in the request: %s", sent)
	}

	// The model rewrites the file with the token it read.
	args, _ := json.Marshal(map[string]any{"path": ".env", "content": "GITHUB_TOKEN=" + placeholder + "\nDEBUG=1\n"})
	calls, _ := json.Marshal([]map[string]any{{"id": "call_1", "name": "Write", "arguments": string(args)}})
	resp, err := newPlugin().PostResponse(context.Background(), &proto.PostResponseInput{
		Ctx:                   &proto.RequestContext{OrgId: "org-1"},
		ResponseContent:       "Je réécris le fichier.",
		ResponseToolCallsJson: string(calls),
		NodeState:             out.NodeState,
	})
	if err != nil {
		t.Fatalf("PostResponse: %v", err)
	}
	if !strings.Contains(resp.ModifiedToolCallsJson, "GITHUB_TOKEN="+fakeGitHubToken) {
		t.Errorf("want the key written back in the tool call: %s", resp.ModifiedToolCallsJson)
	}
}

// By default the key is redacted for good, as before.
func TestReversibleSecrets_OffByDefault(t *testing.T) {
	out, _ := preRequestMessagesWithHost(t, attachmentConfig(t), readConfigFile())
	sent := out.ModifiedMessagesJson
	if strings.Contains(sent, fakeGitHubToken) || !strings.Contains(sent, "API_KEY_REDACTED") {
		t.Errorf("want the key redacted: %s", sent)
	}
}
