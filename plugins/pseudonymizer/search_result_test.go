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
		"text source":      {map[string]any{"source": map[string]any{"type": "text", "data": "hello"}}, true},
		"file.file_data":   {map[string]any{"file": map[string]any{"file_data": "data:text/plain;base64,aGVsbG8="}}, true},
		"bare file_data":   {map[string]any{"file_data": "data:text/plain;base64,aGVsbG8="}, true},
		"input_audio":      {map[string]any{"type": "input_audio", "input_audio": map[string]any{"data": "aGVsbG8=", "format": "wav"}}, true},
		"input_video":      {map[string]any{"type": "input_video", "input_video": map[string]any{"data": "aGVsbG8=", "format": "mp4"}}, true},
		"nested no data":   {map[string]any{"type": "input_video", "input_video": map[string]any{"url": "https://exemple.fr/v.mp4"}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := carriesFile(tc.part); got != tc.want {
				t.Errorf("carriesFile = %v, want %v", got, tc.want)
			}
		})
	}
}

// What a search_result forwards as it came, its source and the citations of
// its text blocks, is scanned for leaks; a bare string in its content is pseudonymized as text.
func TestPreRequest_SearchResultScansWhatItKeeps(t *testing.T) {
	block := map[string]any{
		"type":    "search_result",
		"source":  "https://intranet.exemple.fr/annuaire?mail=" + toolPartSecret,
		"title":   "Annuaire",
		"content": []any{"contact : " + toolPartSecret, map[string]any{
			"type": "text", "text": "rien ici",
			"citations": []any{map[string]any{"cited_text": "écrire à jean.dupont@exemple.fr"}},
		}},
	}
	out, host := preRequestPartsWithHost(t, attachmentConfig(t), []any{block})
	got, _ := userMessageParts(t, out)[0].(map[string]any)
	content, _ := got["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("content = %#v, want two elements", got["content"])
	}
	if text, _ := content[0].(string); strings.Contains(text, toolPartSecret) || !strings.Contains(text, "contact :") {
		t.Errorf("want the bare string pseudonymized, got %#v", content[0])
	}
	if got["source"] != block["source"] {
		t.Errorf("source = %v, want it kept as written", got["source"])
	}
	evt := host.waitForEventOfType(t, "sensitive-data.detected")
	if evt.Attributes["leak_entities"] != "2" {
		t.Errorf("event attributes = %v, want the addresses in the source and in the citation reported as leaks", evt.Attributes)
	}
}

// An unlisted type carrying its payload in an object named after it, as
// input_audio does, follows the attachment policy too.
func TestPreRequest_UnlistedNestedPayloadFollowsTheAttachmentPolicy(t *testing.T) {
	cfg := attachmentConfig(t)
	cfg.UnsupportedAttachments = "block"
	video := map[string]any{
		"type":        "input_video",
		"input_video": map[string]any{"data": base64.StdEncoding.EncodeToString([]byte("not really a video")), "format": "mp4"},
	}
	out, _ := preRequestPartsWithHost(t, cfg, []any{video})
	if out.Allowed {
		t.Fatalf("an unreadable file of an unlisted type went through: %s", out.ModifiedMessagesJson)
	}
}
