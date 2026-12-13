package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bornholm/go-anon/pkg/ner"
)

const (
	// partTypeText is how the Messages and Chat Completions routes name a text
	// part; partTypeInputText and partTypeOutputText are the OpenAI Responses
	// spellings, for the user turn and the assistant turn of the same
	// thing, carrying its text in the same `text` field.
	partTypeText      = "text"
	partTypeInputText = "input_text"
	// partTypeOutputText is the assistant's own text replayed in a Responses
	// history. Left out, the model's restatement of a personal detail travels
	// in clear on the next turn while the user's question that prompted it was
	// pseudonymized.
	partTypeOutputText = "output_text"

	partTypeToolUse    = "tool_use"
	partTypeToolResult = "tool_result"

	// Server-side and MCP tools follow the same call/result shapes as a
	// client-side tool_use/tool_result — only the type name differs.
	partTypeServerToolUse       = "server_tool_use"
	partTypeMCPToolUse          = "mcp_tool_use"
	partTypeWebSearchToolResult = "web_search_tool_result"
	partTypeMCPToolResult       = "mcp_tool_result"

	// partTypeCodeExecutionToolResult is the legacy code execution tool's
	// result type (code_execution_20250522 and earlier). Current tool
	// versions (code_execution_20250825 and later) split it in two, neither
	// of which is named "code_execution_tool_result":
	// partTypeBashCodeExecutionToolResult covers running a command;
	// text_editor_code_execution_tool_result covers file operations (view,
	// create, str_replace) and is not handled here — its content shape
	// differs by command and none of its fields are consistently free text,
	// so isAttachmentPart returns false for it and it falls through to
	// PreRequest's catch-all default:, which forwards it untouched (scanned
	// read-only for visibility) rather than guessed at.
	partTypeCodeExecutionToolResult     = "code_execution_tool_result"
	partTypeBashCodeExecutionToolResult = "bash_code_execution_tool_result"

	// partTypeSearchResult is a search result the client supplies, for the
	// model to cite: a title and a list of text blocks, all of it free text.
	// It comes on its own in a user message or inside a tool_result.
	partTypeSearchResult = "search_result"

	partTypeThinking         = "thinking"
	partTypeRedactedThinking = "redacted_thinking"
)

// roleTool is the role of an OpenAI tool result message, whose content is
// the tool's output.
const roleTool = "tool"

// callShapedToolParts carries its payload in "input", correlated to its
// result by "id".
var callShapedToolParts = map[string]bool{
	partTypeToolUse:       true,
	partTypeServerToolUse: true,
	partTypeMCPToolUse:    true,
}

// resultShapedToolParts carries its payload in "content", correlated to its
// call by "tool_use_id", and actually gets that content rewritten.
var resultShapedToolParts = map[string]bool{
	partTypeToolResult:                  true,
	partTypeCodeExecutionToolResult:     true,
	partTypeBashCodeExecutionToolResult: true,
	partTypeMCPToolResult:               true,
}

// passthroughToolParts are agent tool blocks recognized as such — so
// isToolPart is true and they never reach the attachment path — but forwarded
// byte for byte instead of rewritten.
//
// web_search_tool_result's content is a list of `web_search_result` blocks —
// url, title, page_age, and an encrypted_content the API requires back
// unchanged on the next turn, the same provider-signature contract as
// encrypted `thinking` — or, on failure, a
// {"type":"web_search_tool_result_error",...} object. Neither shape is a
// `text` block, and the documentation asks for the assistant's content blocks
// to round-trip as a whole rather than field by field, so even `title`, which
// is free text, is not singled out for rewriting.
//
// PreRequest owns these: it intercepts them before anonymizeToolPart, which
// has no way to scan what it forwards. They are listed apart from
// resultShapedToolParts so that map's members are exactly the ones that take
// the "content" rewrite path.
var passthroughToolParts = map[string]bool{
	partTypeWebSearchToolResult: true,
}

// codeExecutionResultTypes carries {type, stdout, stderr, return_code,
// content} — or, on failure, {type, error_code} — as an object, not a list,
// under both the legacy and the current bash tool. return_code must stay a
// number and type/error_code are protocol enums, not user text; stdout and
// stderr are the only free-text fields.
var codeExecutionResultTypes = map[string]bool{
	partTypeCodeExecutionToolResult:     true,
	partTypeBashCodeExecutionToolResult: true,
}

// isTextPart reports whether a content part is a plain text block, under any
// of the spellings the routes use for it.
func isTextPart(partType string) bool {
	return partType == partTypeText || partType == partTypeInputText || partType == partTypeOutputText
}

// nonTextToolPayloadNotice replaces a tool payload the plugin cannot read.
//
// A REPLACEMENT AND NOT A REMOVAL, because a `tool_result` is half of a pair.
// Dropping it leaves the matching `tool_use` alone in the previous assistant
// message, and the Messages API answers 400 on the unpaired id — so an image
// returned by one tool would break the whole session rather than that one call.
// The notice keeps the pairing and tells the agent what happened, which is more
// useful to it than a block that silently vanished.
//
// In English because its reader is the model, not the operator.
const nonTextToolPayloadNotice = "[non-textual content removed by the pseudonymizer]"

// isToolPart reports whether a message part is an agent tool block rather than
// a document attached by a human — a client tool call/result, a server-side
// tool (web search, code execution), or an MCP tool.
//
// The distinction matters because these look alike to the attachment path —
// none carries inline file bytes — but they are not the same thing. A
// `tool_result` is text the model itself asked for, which the pseudonymizer can
// rewrite like any other message content. Treating it as an unreadable
// attachment removes it, and an agent whose read tools return nothing keeps
// working blind.
func isToolPart(partType string) bool {
	return callShapedToolParts[partType] || resultShapedToolParts[partType] || passthroughToolParts[partType]
}

// isUnrewritableThinkingPart reports whether a message part is a `thinking` or
// `redacted_thinking` block.
//
// Both are provider-signed: the model must receive the exact bytes it
// produced on a later turn, or it rejects them as tampered. `redacted_thinking`
// carries no plaintext at all — its `data` is an opaque encrypted blob. A
// `thinking` block does carry readable text, but rewriting it invalidates the
// `signature` field alongside it just as surely as touching the signature
// itself would; there is no way to pseudonymize the visible half of a
// signed pair. Such a block is passed through unmodified rather than routed to
// the attachment path, which would refuse or strip it and break the
// conversation for any client using extended thinking.
func isUnrewritableThinkingPart(partType string) bool {
	return partType == partTypeThinking || partType == partTypeRedactedThinking
}

// toolTruncationNotice ends a tool output cut at the character bound. In
// English for the same reason as nonTextToolPayloadNotice.
const toolTruncationNotice = "\n[…] (tool output truncated by the pseudonymizer: the rest was not forwarded)"

// toolRewriter rewrites the agent tool blocks of one request.
type toolRewriter struct {
	anonymize func(string) (string, error)
	// readDocument returns the pseudonymized text of a file a tool returned,
	// under the limits of an attachment, ok false when it cannot be read. Nil
	// reads none: every file gets the notice.
	readDocument func(block map[string]any) (text string, ok bool, err error)
	// maxChars bounds each text a tool returned before it is anonymized, 0
	// for no bound (#18). The arguments of a call are the model's own and
	// are not bounded.
	maxChars int
	// replaced, when set, is told of every payload replaced by the notice:
	// the type of the tool block and of what it replaced (#21).
	replaced func(blockType, payloadType string)
	// truncated, when set, is told of every text cut at maxChars.
	truncated func(blockType string)
	// scan, when set, reads for leaks what a rewrite forwards as it came.
	scan func(v any)
}

// anonymizeToolPart returns a copy of an agent tool block with its textual
// leaves rewritten.
//
// Nothing is ever dropped here: what cannot be read is replaced by
// nonTextToolPayloadNotice, so the block keeps its shape and its place in the
// call/result pairing.
func (r toolRewriter) anonymizeToolPart(part map[string]any) (map[string]any, error) {
	updated := maps.Clone(part)

	partType, _ := part["type"].(string)
	switch {
	case callShapedToolParts[partType]:
		// Only the arguments are rewritten. `id` and `name` correlate the call
		// with its result: renaming them would break the pairing the model
		// relies on to read its own history.
		input, ok := part["input"]
		if !ok {
			return updated, nil
		}
		walked, err := rewriteLeaves(input, r.anonymize)
		if err != nil {
			return nil, err
		}
		updated["input"] = walked
		return updated, nil

	case resultShapedToolParts[partType]:
		switch c := part["content"].(type) {
		case nil:
			return updated, nil
		case string:
			text, err := r.anonymizeOutput(partType, c)
			if err != nil {
				return nil, err
			}
			updated["content"] = text
			return updated, nil
		case []any:
			out := make([]any, 0, len(c))
			for _, sub := range c {
				replaced, err := r.anonymizeToolResultBlock(partType, sub)
				if err != nil {
					return nil, err
				}
				out = append(out, replaced)
			}
			updated["content"] = out
			return updated, nil
		case map[string]any:
			if !codeExecutionResultTypes[partType] {
				// An object where the spec describes a list (a plain
				// tool_result, say). Not a shape this switch knows how to
				// read, so — same answer as the default case below — it is
				// not forwarded either.
				r.replace(partType, "object")
				updated["content"] = nonTextToolPayloadNotice
				return updated, nil
			}
			// Only stdout/stderr are free text, so only those are rewritten.
			// Replacing the whole object with a string, as the default case
			// below does, would itself violate the schema.
			rewritten := maps.Clone(c)
			for _, field := range []string{"stdout", "stderr"} {
				text, ok := c[field].(string)
				if !ok {
					continue
				}
				anonText, err := r.anonymizeOutput(partType, text)
				if err != nil {
					return nil, err
				}
				rewritten[field] = anonText
			}
			updated["content"] = rewritten
			return updated, nil
		default:
			// A bare number, bool — not a shape the spec describes. It is not
			// read, so it is not forwarded either.
			r.replace(partType, "scalar")
			updated["content"] = nonTextToolPayloadNotice
			return updated, nil
		}
	}

	return updated, nil
}

// anonymizeOutput anonymizes a text a tool returned, cut first at maxChars:
// a tool reading a whole file would otherwise send it through the recognizer
// on every turn of the session, unbounded where an attachment is not (#18).
// The cut is the same on every turn, so the history keeps its prefix.
func (r toolRewriter) anonymizeOutput(blockType, text string) (string, error) {
	cut := r.maxChars > 0 && utf8.RuneCountInString(text) > r.maxChars
	if cut {
		text = truncateChars(text, r.maxChars)
	}
	anonText, err := r.anonymize(text)
	if err != nil {
		return "", err
	}
	if cut {
		if r.truncated != nil {
			r.truncated(blockType)
		}
		anonText += toolTruncationNotice
	}
	return anonText, nil
}

func (r toolRewriter) replace(blockType, payloadType string) {
	if r.replaced != nil {
		r.replaced(blockType, payloadType)
	}
}

// anonymizeToolResultBlock handles one element of a `tool_result` content list.
//
// A bare string is not valid per the spec but costs nothing to handle, and it
// sits next to the case below: both are elements of the same list, and leaving
// one untouched while replacing the other would be two opposite answers to the
// same question.
//
// A file the attachment path can read (a document with inline data) is read
// the same way, under the same limits, rather than thrown away (#23). What is
// replaced keeps its sibling fields, `cache_control` among them, so a client's
// cache breakpoint on a tool result survives.
func (r toolRewriter) anonymizeToolResultBlock(blockType string, sub any) (any, error) {
	switch block := sub.(type) {
	case string:
		return r.anonymizeOutput(blockType, block)
	case map[string]any:
		subType, _ := block["type"].(string)
		if subType == partTypeSearchResult {
			return r.anonymizeSearchResult(block)
		}
		if subType == partTypeText {
			text, _ := block["text"].(string)
			anonText, err := r.anonymizeOutput(blockType, text)
			if err != nil {
				return nil, err
			}
			copied := maps.Clone(block)
			copied["text"] = anonText
			return copied, nil
		}
		if readableToolFileTypes[subType] && r.readDocument != nil {
			text, ok, err := r.readDocument(block)
			if err != nil {
				return nil, err
			}
			if ok {
				return textBlockFrom(block, text), nil
			}
		}
		r.replace(blockType, reportedPayloadType(subType))
		return textBlockFrom(block, nonTextToolPayloadNotice), nil
	default:
		r.replace(blockType, "unknown")
		return textBlock(nonTextToolPayloadNotice), nil
	}
}

// readableToolFileTypes are the sub-blocks of a tool_result that can carry a
// file the attachment path reads. An image or a sound is replaced by the
// notice without decoding it first: no text could come out of it.
var readableToolFileTypes = map[string]bool{
	"document":   true,
	"file":       true,
	"input_file": true,
}

// reportedPayloadType names a replaced payload in the event: its type when it
// is one of the known content types, "other" otherwise. The type is the
// client's, and an event attribute is not the place for whatever string it
// chose.
func reportedPayloadType(subType string) string {
	switch {
	case subType == "":
		return "unknown"
	case isAttachmentPart(subType), isTextPart(subType), subType == partTypeSearchResult:
		return subType
	default:
		return "other"
	}
}

// anonymizeSearchResult returns a copy of a search_result block with its
// title and its text rewritten (#40), each bounded as a tool output. Its
// `source` stays as written: the model cites it and the client resolves the
// citation against it. A block of its content that is not text is replaced
// by the notice, as in a tool_result. What is forwarded as it came, `source`
// first, is scanned for leaks.
func (r toolRewriter) anonymizeSearchResult(block map[string]any) (map[string]any, error) {
	updated := maps.Clone(block)
	kept := maps.Clone(block)
	delete(kept, "type")
	if title, ok := block["title"].(string); ok {
		anonTitle, err := r.anonymizeOutput(partTypeSearchResult, title)
		if err != nil {
			return nil, err
		}
		updated["title"] = anonTitle
		delete(kept, "title")
	}
	switch content := block["content"].(type) {
	case string:
		// Not valid per the spec, but free text all the same.
		anonText, err := r.anonymizeOutput(partTypeSearchResult, content)
		if err != nil {
			return nil, err
		}
		updated["content"] = anonText
		delete(kept, "content")
	case []any:
		out := make([]any, 0, len(content))
		for _, sub := range content {
			rewritten, err := r.anonymizeSearchResultBlock(sub)
			if err != nil {
				return nil, err
			}
			out = append(out, rewritten)
		}
		updated["content"] = out
		delete(kept, "content")
	}
	if r.scan != nil {
		r.scan(kept)
	}
	return updated, nil
}

// anonymizeSearchResultBlock rewrites one element of a search_result content
// list: a text block or a bare string is pseudonymized, anything else is
// replaced by the notice.
func (r toolRewriter) anonymizeSearchResultBlock(sub any) (any, error) {
	switch block := sub.(type) {
	case string:
		return r.anonymizeOutput(partTypeSearchResult, block)
	case map[string]any:
		subType := stringField(block, "type")
		if subType == partTypeText {
			anonText, err := r.anonymizeOutput(partTypeSearchResult, stringField(block, "text"))
			if err != nil {
				return nil, err
			}
			copied := maps.Clone(block)
			copied["text"] = anonText
			// Its other fields, citations among them, leave as they came.
			if r.scan != nil {
				rest := maps.Clone(block)
				delete(rest, "type")
				delete(rest, "text")
				r.scan(rest)
			}
			return copied, nil
		}
		r.replace(partTypeSearchResult, reportedPayloadType(subType))
		return textBlockFrom(block, nonTextToolPayloadNotice), nil
	default:
		r.replace(partTypeSearchResult, reportedPayloadType(""))
		return textBlock(nonTextToolPayloadNotice), nil
	}
}

func textBlock(text string) map[string]any {
	return map[string]any{"type": "text", "text": text}
}

// textBlockFrom returns a text block standing in for block. It carries over
// what a text block accepts and the client set on the original, which is its
// `cache_control` breakpoint: the payload fields (`source`, `data`…) are what
// is being replaced, and the others (`title`, `citations`…) do not mean the
// same thing, or anything, on a text block.
func textBlockFrom(block map[string]any, text string) map[string]any {
	out := textBlock(text)
	if cc, ok := block["cache_control"]; ok {
		out["cache_control"] = cc
	}
	return out
}

// rewriteLeaves walks a decoded JSON value and rewrites every string it
// contains, leaving the shape untouched.
//
// Map KEYS are left alone on purpose: they are the tool's parameter names, part
// of a schema the model and the client agreed on. Rewriting them would produce
// a call the client cannot execute.
//
// Keys are walked in sorted order. The session numbers entities in the order it
// meets them, and Go's map order changes from one run to the next: two new
// names in two fields of the same tool input could swap numbers between turns,
// which rewrites the history and breaks the upstream prompt cache (#85).
func rewriteLeaves(v any, rewrite func(string) (string, error)) (any, error) {
	switch value := v.(type) {
	case string:
		return rewrite(value)
	case map[string]any:
		out := make(map[string]any, len(value))
		for _, k := range slices.Sorted(maps.Keys(value)) {
			sub := value[k]
			walked, err := rewriteLeaves(sub, rewrite)
			if err != nil {
				return nil, err
			}
			out[k] = walked
		}
		return out, nil
	case []any:
		out := make([]any, 0, len(value))
		for _, sub := range value {
			walked, err := rewriteLeaves(sub, rewrite)
			if err != nil {
				return nil, err
			}
			out = append(out, walked)
		}
		return out, nil
	default:
		return v, nil
	}
}

// keepDetectedTypes drops from a Detect result the entity types the operator
// disabled through `skip_types`, PER and PERSON standing for each other as in
// anonymizerConfig.
//
// Detect does not do this itself: it returns the recognizer's raw output,
// where Anonymize first filters on the EntityTypes the node fills in from
// `skip_types`. Without the same filter on the read-only path, a disabled type
// would be absent from `types` and present in `leak_types`, and the two
// counters — which the event presents side by side — would be measuring
// different sets.
func keepDetectedTypes(entities []ner.Entity, skipTypes []string) []ner.Entity {
	if len(skipTypes) == 0 || len(entities) == 0 {
		return entities
	}
	kept := make([]ner.Entity, 0, len(entities))
	for _, e := range entities {
		if !typeSkipped(skipTypes, e.Type) {
			kept = append(kept, e)
		}
	}
	return kept
}

// opaqueLeafKeys are the field names that never hold free text: an encrypted
// blob, a signature, a protocol enum, an identifier. Running the recognizer
// over them finds nothing, and an agentic conversation re-scans its whole
// history every turn, so a web search result's several kilobytes of
// `encrypted_content` would be read again on every request for no answer.
//
// `url` and `title` are deliberately absent: a URL path can carry a name and a
// title routinely does. The skip applies to string values only, so an object
// that happens to sit under one of these names is still walked.
var opaqueLeafKeys = map[string]bool{
	"encrypted_content": true,
	"data":              true,
	"signature":         true,
	"type":              true,
	"id":                true,
	"tool_use_id":       true,
	"file_id":           true,
}

// detectLeaves walks a decoded JSON value read-only, running detect over
// every string leaf and folding what it finds into counts, without rewriting
// anything. Counting happens in detect, once per distinct value, so there is
// nothing to total here.
//
// The counterpart to anonymizeLeaves for content this plugin forwards
// unpseudonymized on purpose (a thinking block, an unrecognized part type):
// there is no mapping to build and nothing to reuse a placeholder for, only
// a leak an operator should not have to infer from a debug log.
func detectLeaves(v any, detect func(string) ([]ner.Entity, error)) error {
	switch value := v.(type) {
	case string:
		if value == "" {
			return nil
		}
		_, err := detect(value)
		return err
	case map[string]any:
		// A leaf the scan fails on does not stop it: the others still leave
		// in clear, and are still counted. The first error is returned.
		var first error
		for key, sub := range value {
			// Only a string leaf is skipped. `data` and `id` are generic
			// enough that an object can sit under them, and skipping the whole
			// subtree on the name alone would blind the scan exactly where the
			// catch-all needs it: an unrecognized block type is where free
			// text hides under a name nobody has classified yet.
			if _, isString := sub.(string); isString && opaqueLeafKeys[key] {
				continue
			}
			if err := detectLeaves(sub, detect); err != nil && first == nil {
				first = err
			}
		}
		return first
	case []any:
		var first error
		for _, sub := range value {
			if err := detectLeaves(sub, detect); err != nil && first == nil {
				first = err
			}
		}
		return first
	default:
		return nil
	}
}

// fieldToolCalls is where an OpenAI-compatible client puts the assistant's tool
// calls: a sibling of `content`, not one of its parts.
const fieldToolCalls = "tool_calls"

// anonymizeToolCalls rewrites the arguments of OpenAI-shaped tool calls,
// returning the rewritten list and whether anything was there to rewrite.
//
// The Anthropic equivalent (`tool_use.input`) is a JSON object inside the
// message content, which the part loop reaches. `tool_calls` sits outside
// `content` entirely and would otherwise travel in clear — the same data, one
// shape protected and the other not.
//
// `id`, `type` and the function `name` are left alone for the same reason as in
// a `tool_use` block: they pair the call with its result.
//
// Each call is rewritten through atomically, which undoes what a failed call
// added to the session: the calls before it keep their placeholders, the one
// that failed leaves in clear without leaving any behind. inClear holds that
// call and the ones after it, for the caller to scan.
func anonymizeToolCalls(raw any, anonymize func(string) (string, error), atomically func(func() error) error) (out []any, changed bool, inClear []any, err error) {
	calls, ok := raw.([]any)
	if !ok || len(calls) == 0 {
		return nil, false, nil, nil
	}

	out = make([]any, 0, len(calls))
	for _, call := range calls {
		callMap, ok := call.(map[string]any)
		if !ok {
			out = append(out, call)
			continue
		}
		fn, ok := callMap["function"].(map[string]any)
		if !ok {
			out = append(out, call)
			continue
		}
		var rewritten any
		err := atomically(func() (err error) {
			rewritten, err = anonymizeArgumentsValue(fn["arguments"], anonymize)
			return err
		})
		if err != nil {
			// The calls already rewritten are handed back with the error: their
			// values are in the session mapping, so dropping them here would
			// send them in clear under a placeholder the model is told to
			// reuse.
			inClear = calls[len(out):]
			out = append(out, inClear...)
			return out, true, inClear, err
		}
		if rewritten == nil {
			out = append(out, call)
			continue
		}

		copiedFn := make(map[string]any, len(fn))
		for k, v := range fn {
			copiedFn[k] = v
		}
		copiedFn["arguments"] = rewritten

		copiedCall := make(map[string]any, len(callMap))
		for k, v := range callMap {
			copiedCall[k] = v
		}
		copiedCall["function"] = copiedFn
		out = append(out, copiedCall)
	}

	return out, true, nil, nil
}

// rewriteToolArguments rewrites the string leaves of a tool call's `arguments`,
// which is a JSON document carried as a string.
//
// Both directions go through here. Pseudonymizing on the way to the provider
// and restoring on the way back are the same walk with a different rewrite, and
// they were written twice before, which is how one of them ended up keeping a
// precision fix the other had not received yet.
//
// A payload that does not parse is handed to rewrite as the plain text it then
// is, rather than forwarded untouched.
func rewriteToolArguments(args string, rewrite func(string) (string, error)) (string, error) {
	var decoded any
	dec := json.NewDecoder(strings.NewReader(args))
	// Without this, every number becomes a float64 and is re-encoded from it.
	// A 19-digit identifier or a nanosecond timestamp does not survive that
	// trip: 9223372036854775807 comes back as 9223372036854776000, and the tool
	// runs against something the model never asked for. json.Number keeps the
	// literal as it was written, and being a named type it falls through the
	// `case string` of rewriteLeaves untouched.
	dec.UseNumber()
	if err := dec.Decode(&decoded); err != nil {
		return rewrite(args)
	}

	walked, err := rewriteLeaves(decoded, rewrite)
	if err != nil {
		return "", err
	}

	return encodeToolJSON(walked)
}

// encodeToolJSON marshals a value without escaping HTML characters: the result
// is read by a tool, not by a browser, and turning `<`, `>` or `&` into an
// escape would alter a payload the client has to execute verbatim.
func encodeToolJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}

// anonymizeArgumentsValue rewrites the `arguments` of one call, whatever shape
// it arrived in, and returns nil when there is nothing to rewrite.
//
// The spec says a string, and that is what the field holds in practice. An SDK
// that pre-parses it into an object is the other shape seen in the wild, and
// forwarding that one untouched would be the very leak this file exists to
// close, so it is walked in place instead.
func anonymizeArgumentsValue(raw any, anonymize func(string) (string, error)) (any, error) {
	switch args := raw.(type) {
	case nil:
		return nil, nil
	case string:
		if args == "" {
			return nil, nil
		}
		return rewriteToolArguments(args, anonymize)
	default:
		return rewriteLeaves(args, anonymize)
	}
}

// leakKey identifies a detected entity for deduplication, without keeping the
// value itself.
//
// The surface form is normalized the way go-anon normalizes it before reusing
// a placeholder — trimmed and lowercased — so that a leak and a pseudonymized
// entity count as one value on both sides of the event: "Marc Durand" and
// "marc durand" are the same leak, as they would be the same mapping entry.
//
// The form is then hashed. Deduplicating needs equality, not the text, and a
// map of detected personal data held for the life of the request is a thing to
// avoid when nothing requires it.
func leakKey(e ner.Entity) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(e.Text))))
	return string(e.Type) + "\x00" + hex.EncodeToString(sum[:8])
}

// leakTypesOf counts the distinct leaked values per entity type.
//
// Derived from the same set the total is derived from, so the two can never
// disagree: reporting one leaked value next to a type count of five was the
// contradiction this replaces.
func leakTypesOf(values map[string]bool) map[string]int {
	counts := make(map[string]int, len(values))
	for key := range values {
		entityType, _, found := strings.Cut(key, "\x00")
		if !found {
			continue
		}
		counts[entityType]++
	}
	return counts
}
