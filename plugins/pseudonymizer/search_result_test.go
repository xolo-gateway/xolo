package main

import (
	"encoding/base64"
	"strings"
	"testing"
)

func searchResult(text string) map[string]any {
	return map[string]any{
		"type":          "search_result",
		"source":        "https://intranet.exemple.fr/fiches/42",
		"title":         "Fiche de " + toolPartSecret,
		"content":       []any{map[string]any{"type": "text", "text": "contact : " + text}},
		"citations":     map[string]any{"enabled": true},
		"cache_control": ephemeral,
	}
}

func checkSearchResult(t *testing.T, block map[string]any) {
	t.Helper()
	if block["type"] != "search_result" || block["source"] != "https://intranet.exemple.fr/fiches/42" || block["citations"] == nil || block["cache_control"] == nil {
		t.Errorf("the block lost its shape: %#v", block)
	}
	title, _ := block["title"].(string)
	content, _ := block["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("content = %#v, want one text block", block["content"])
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	if strings.Contains(title, toolPartSecret) || strings.Contains(text, toolPartSecret) {
		t.Errorf("the search result left in clear: title %q, text %q", title, text)
	}
	if !strings.Contains(text, "contact :") || !strings.Contains(title, "Fiche de") {
		t.Errorf("the readable text was dropped: title %q, text %q", title, text)
	}
}

// A search_result the client supplies is pseudonymized rather than forwarded
// in clear and reported as a leak (#40).
func TestPreRequest_SearchResultIsPseudonymized(t *testing.T) {
	out, _ := preRequestPartsWithHost(t, attachmentConfig(t), []any{searchResult(toolPartSecret)})
	if !out.Allowed {
		t.Fatalf("request refused: %s", out.RejectionReason)
	}
	block, _ := userMessageParts(t, out)[0].(map[string]any)
	checkSearchResult(t, block)
}

// The same inside a tool_result, where a retrieval tool returns it, instead
// of the notice.
func TestPreRequest_SearchResultInToolResultIsPseudonymized(t *testing.T) {
	content, _ := preRequestToolResult(t, attachmentConfig(t), []any{searchResult(toolPartSecret)})
	checkSearchResult(t, onlyBlock(t, content))
}

// A part of a type nobody listed that carries a file inline goes the way of
// an attachment, not through in clear: here refused under "block" (#40).
func TestPreRequest_UnlistedTypeCarryingAFileFollowsTheAttachmentPolicy(t *testing.T) {
	cfg := attachmentConfig(t)
	cfg.UnsupportedAttachments = "block"
	video := map[string]any{
		"type":   "input_video",
		"source": map[string]any{"type": "base64", "media_type": "video/mp4", "data": base64.StdEncoding.EncodeToString([]byte("not really a video"))},
	}
	out, _ := preRequestPartsWithHost(t, cfg, []any{video})
	if out.Allowed {
		t.Fatalf("an unreadable file of an unlisted type went through: %s", out.ModifiedMessagesJson)
	}

	// One that carries a text file is read like an attachment.
	cfg.UnsupportedAttachments = "remove"
	doc := map[string]any{
		"type":   "input_document",
		"source": map[string]any{"type": "text", "media_type": "text/plain", "data": "contact : " + toolPartSecret},
	}
	out, _ = preRequestPartsWithHost(t, cfg, []any{doc})
	if !out.Allowed || strings.Contains(out.ModifiedMessagesJson, toolPartSecret) || !strings.Contains(out.ModifiedMessagesJson, "contact :") {
		t.Errorf("want the file read and pseudonymized: %+v", out)
	}
}

func TestCarriesFile(t *testing.T) {
	for name, tc := range map[string]struct {
		part map[string]any
		want bool
	}{
		"base64 source":    {map[string]any{"source": map[string]any{"type": "base64", "data": "aGVsbG8="}}, true},
		"data URI":         {map[string]any{"image_url": map[string]any{"url": "data:image/png;base64,aGVsbG8="}}, true},
		"remote URL":       {map[string]any{"image_url": map[string]any{"url": "https://exemple.fr/a.png"}}, false},
		"string source":    {map[string]any{"source": "https://exemple.fr"}, false},
		"file_id only":     {map[string]any{"file_id": "file_1"}, false},
		"oversized base64": {map[string]any{"source": map[string]any{"type": "base64", "data": strings.Repeat("A", 400)}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := carriesFile(tc.part, 100); got != tc.want {
				t.Errorf("carriesFile = %v, want %v", got, tc.want)
			}
		})
	}
}
