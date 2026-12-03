package proxy

import (
	"bytes"
	"encoding/json"

	"github.com/pkg/errors"
)

// withPipelineMessages returns a Messages request body carrying the
// conversation a pipeline rewrote, for a request relayed as is.
//
// The system messages the conversation starts with are the system prompt: the
// client's own, which the host folded into the messages (see
// foldSystemPrompt), as the nodes left it, and those a node put in front of
// the conversation (the pseudonymizer's placeholder instruction, the
// system-prompt plugin). They replace the top-level system field, the only
// place the Messages API takes system instructions, and the translated path
// reads them the same way. A node that dropped every system message removes
// the field.
func withPipelineMessages(body []byte, finalMessagesJSON string) ([]byte, error) {
	system, rest, err := splitLeadingSystem(finalMessagesJSON)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	prompt, err := hoistSystemPrompt(system)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	// A nil value removes the field.
	return setBodyFields(body, map[string]any{"messages": rest, "system": prompt})
}

// splitLeadingSystem separates the system messages a conversation starts with
// from the rest of it.
func splitLeadingSystem(messagesJSON string) (system, rest []json.RawMessage, err error) {
	var messages []json.RawMessage
	if err := json.Unmarshal([]byte(messagesJSON), &messages); err != nil {
		return nil, nil, errors.Wrap(err, "pipeline messages are not a JSON array")
	}
	n := leadingSystemMessages(messages)
	// Never nil, so that an empty conversation is written as an array.
	rest = append([]json.RawMessage{}, messages[n:]...)
	return messages[:n], rest, nil
}

// hoistSystemPrompt returns the top-level system prompt the given system
// messages make, nil when they hold none. When a single message holds text,
// the others being empty, its content is kept as written, a string staying a
// string, so that a prompt no node touched reaches the upstream in the shape
// the client sent; several are joined as an array of blocks.
func hoistSystemPrompt(messages []json.RawMessage) (json.RawMessage, error) {
	var (
		blocks   []json.RawMessage
		contents []json.RawMessage
	)
	for _, raw := range messages {
		content, err := messageContent(raw)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		contentBlocks, err := systemBlocks(content)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		if len(contentBlocks) == 0 {
			continue
		}
		contents = append(contents, content)
		blocks = append(blocks, contentBlocks...)
	}
	switch len(contents) {
	case 0:
		return nil, nil
	case 1:
		return contents[0], nil
	}
	prompt, err := encodeJSON(blocks)
	return prompt, errors.WithStack(err)
}

// messageContent returns the raw content of a message.
func messageContent(raw json.RawMessage) (json.RawMessage, error) {
	var msg struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		return nil, errors.Wrap(err, "message is not a JSON object")
	}
	return msg.Content, nil
}

// leadingSystemMessages counts the system messages a conversation starts with.
func leadingSystemMessages(messages []json.RawMessage) int {
	for i, raw := range messages {
		var msg struct {
			Role string `json:"role"`
		}
		if json.Unmarshal(raw, &msg) != nil || msg.Role != "system" {
			return i
		}
	}
	return len(messages)
}

// systemBlocks reads a system prompt or a message content, a string or an
// array of blocks, as an array of blocks.
func systemBlocks(raw json.RawMessage) ([]json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		if text == "" {
			return nil, nil
		}
		block, err := encodeJSON(struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}{"text", text})
		return []json.RawMessage{block}, errors.WithStack(err)
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, errors.Wrap(err, "system content is neither a string nor an array of blocks")
	}
	return blocks, nil
}

// setBodyFields sets top-level fields of a JSON request body, removes those
// given a nil value, and leaves the others as they were. HTML escaping is off
// so that the conversation keeps its bytes: a relayed request is meant to
// reach the upstream as sent.
func setBodyFields(body []byte, fields map[string]any) ([]byte, error) {
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, errors.Wrap(err, "request body is not a JSON object")
	}
	for key, value := range fields {
		if isNil(value) {
			delete(decoded, key)
			continue
		}
		encoded, err := encodeJSON(value)
		if err != nil {
			return nil, errors.Wrapf(err, "could not encode field %q", key)
		}
		decoded[key] = encoded
	}
	return encodeJSON(decoded)
}

// isNil reports whether a field value stands for its removal.
func isNil(value any) bool {
	if value == nil {
		return true
	}
	raw, ok := value.(json.RawMessage)
	return ok && raw == nil
}

// encodeJSON is json.Marshal without HTML escaping, which json.Marshal also
// applies inside json.RawMessage values.
func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, errors.WithStack(err)
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
