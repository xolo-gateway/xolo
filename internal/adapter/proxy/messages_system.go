package proxy

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/bornholm/genai/llm"
	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/pkg/errors"
)

// On the Anthropic Messages route the client's system prompt is a top-level
// field of the body, outside the messages array. The pipeline works on the
// messages only, so the host folds that field into them, as a leading system
// message holding its value as sent (a string or an array of blocks,
// cache_control included). Every node then reads, rewrites or drops it as it
// does on the chat completions route, where the system prompt is an ordinary
// message. Once the pipeline has run, the leading system messages are the
// system prompt: they replace the top-level field (withPipelineMessages,
// convertAnthropicPipelineMessages), the body's own value is never added back.

// pipelineMessages returns the messages a pipeline starts from, and those of
// the request body. They differ on the Messages route only, when the request
// carries a system prompt.
func pipelineMessages(ctx context.Context, req *genaiProxy.ProxyRequest) (messages, bodyMessages string) {
	bodyMessages = extractMessagesJSON(req.Body)
	if req.Type != genaiProxy.RequestTypeMessage {
		return bodyMessages, bodyMessages
	}

	messages, err := foldSystemPrompt(req.Body, bodyMessages)
	if err != nil {
		// Not reachable on this route: the Messages handler runs
		// ParseMessagesRequest on the same body before any hook, and answers
		// 400 on a malformed body or a system prompt that is neither a string
		// nor an array. The pipeline then works on the messages alone, and the
		// prompt reaches the provider only if no node rewrites them.
		slog.WarnContext(ctx, "pipeline: could not hand the top-level system prompt to the pipeline",
			slog.String("model", req.Model),
			slog.Any("error", err))
		return bodyMessages, bodyMessages
	}
	return messages, bodyMessages
}

// foldSystemPrompt returns bodyMessages, the messages of a Messages request
// body, preceded by a system message holding the body's top-level system
// prompt. It returns bodyMessages unchanged when the request has none.
func foldSystemPrompt(body []byte, bodyMessages string) (string, error) {
	if len(body) == 0 {
		return bodyMessages, nil
	}

	var envelope struct {
		System json.RawMessage `json:"system"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return "", errors.Wrap(err, "request body is not a JSON object")
	}
	blocks, err := systemBlocks(envelope.System)
	if err != nil {
		return "", errors.WithStack(err)
	}
	if len(blocks) == 0 {
		return bodyMessages, nil
	}

	var messages []json.RawMessage
	if err := json.Unmarshal([]byte(bodyMessages), &messages); err != nil {
		return "", errors.Wrap(err, "request messages are not a JSON array")
	}
	system, err := encodeJSON(systemMessage{Role: "system", Content: envelope.System})
	if err != nil {
		return "", errors.WithStack(err)
	}
	folded, err := encodeJSON(append([]json.RawMessage{system}, messages...))
	if err != nil {
		return "", errors.WithStack(err)
	}
	return string(folded), nil
}

// convertAnthropicPipelineMessages converts the messages a pipeline returned
// on the Messages route into llm.Message values. The leading system messages
// are converted as the top-level system prompt they stand for, one message per
// block as for an untouched request, so that a cache breakpoint set on one of
// them stays on it.
func convertAnthropicPipelineMessages(messagesJSON string) ([]llm.Message, error) {
	system, rest, err := splitLeadingSystem(messagesJSON)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	var out []llm.Message
	for _, raw := range system {
		content, err := messageContent(raw)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		msgs, err := genaiProxy.ConvertAnthropicSystemJSON(content)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		out = append(out, msgs...)
	}

	restJSON, err := encodeJSON(rest)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	msgs, err := genaiProxy.ConvertAnthropicMessagesJSON(restJSON)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return append(out, msgs...), nil
}

// systemMessage is a system message holding a raw content, written as is.
type systemMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}
