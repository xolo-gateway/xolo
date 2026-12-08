package proxy

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"sync"

	"github.com/bornholm/genai/llm"
	"github.com/pkg/errors"
)

// reasoningRequestFields lists the top-level request fields through which a
// client asks for reasoning: reasoning_effort (OpenAI), reasoning
// (OpenRouter), thinking (Anthropic, and some OpenAI-compatible servers) and
// enable_thinking (Qwen and the servers that host it).
var reasoningRequestFields = []string{"reasoning_effort", "reasoning", "thinking", "enable_thinking"}

// reasoningFilterClient wraps the client of a model without the Reasoning
// capability and removes the client's reasoning instructions from every
// request: a virtual model may route a request asking for reasoning to such a
// model, whose provider can reject instructions it does not know (Mistral
// answers 400 to the prompt_mode genai derives from them).
//
// Only top-level instructions are removed: the reasoning blocks of the
// conversation history are content and stay. It wraps the extraFieldsClient
// of the model, so that the ExtraBody configured by the operator, applied
// after the filter, is kept even when it holds one of these fields.
type reasoningFilterClient struct {
	inner llm.Client
	model string
	// warned makes the first removal a warning, once per built client, so
	// that an operator sees a mis-declared capability without a log per
	// request. The router caches a client per model and API key for an hour
	// at most, and rebuilds it when the model changes: the warning comes
	// back at that pace.
	warned sync.Once
}

// newReasoningFilterClient returns a client filtering the reasoning
// instructions when the model does not support reasoning, and the inner client
// unchanged when it does.
func newReasoningFilterClient(inner llm.Client, modelName string, supportsReasoning bool) llm.Client {
	if supportsReasoning {
		return inner
	}
	return &reasoningFilterClient{inner: inner, model: modelName}
}

func (c *reasoningFilterClient) withoutReasoning(ctx context.Context, funcs []llm.ChatCompletionOptionFunc) []llm.ChatCompletionOptionFunc {
	out := make([]llm.ChatCompletionOptionFunc, 0, len(funcs)+1)
	out = append(out, funcs...)
	out = append(out, func(opts *llm.ChatCompletionOptions) {
		var removed []string
		if opts.Reasoning != nil {
			opts.Reasoning = nil
			removed = append(removed, "reasoning options")
		}
		for _, field := range reasoningRequestFields {
			if _, ok := opts.ExtraFields[field]; ok {
				delete(opts.ExtraFields, field)
				removed = append(removed, field)
			}
		}
		c.logRemoved(ctx, removed)
	})
	return out
}

func (c *reasoningFilterClient) logRemoved(ctx context.Context, removed []string) {
	if len(removed) == 0 {
		return
	}
	c.warned.Do(func() {
		slog.WarnContext(ctx, "reasoning instructions are removed from the requests of a model without the reasoning capability; enable the capability if the model reasons",
			slog.String("model", c.model),
			slog.Any("removed", removed),
		)
	})
	slog.DebugContext(ctx, "removed reasoning instructions for a model without the reasoning capability",
		slog.String("model", c.model),
		slog.Any("removed", removed),
	)
}

func (c *reasoningFilterClient) ChatCompletion(ctx context.Context, funcs ...llm.ChatCompletionOptionFunc) (llm.ChatCompletionResponse, error) {
	return c.inner.ChatCompletion(ctx, c.withoutReasoning(ctx, funcs)...)
}

func (c *reasoningFilterClient) ChatCompletionStream(ctx context.Context, funcs ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	return c.inner.ChatCompletionStream(ctx, c.withoutReasoning(ctx, funcs)...)
}

func (c *reasoningFilterClient) Embeddings(ctx context.Context, inputs []string, funcs ...llm.EmbeddingsOptionFunc) (llm.EmbeddingsResponse, error) {
	return c.inner.Embeddings(ctx, inputs, funcs...)
}

// RelayMessages implements llm.MessagesRelayClient: the reasoning instructions
// are removed from the top level of the relayed body, the rest of it reaching
// the upstream as sent. A body that is not a JSON object holds no instruction
// to remove and is relayed as is, for the upstream to answer.
func (c *reasoningFilterClient) RelayMessages(ctx context.Context, body []byte, header http.Header) (<-chan llm.StreamChunk, error) {
	filtered, removed, err := removeBodyFields(body, reasoningRequestFields)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	c.logRemoved(ctx, removed)
	return llm.RelayMessages(ctx, c.inner, filtered, header)
}

// SupportsMessagesRelay reports on the wrapped client, see
// llm.SupportsMessagesRelay.
func (c *reasoningFilterClient) SupportsMessagesRelay() bool {
	return llm.SupportsMessagesRelay(c.inner)
}

// Transcription is passed through unchanged: it carries no reasoning.
func (c *reasoningFilterClient) Transcription(ctx context.Context, audio []byte, funcs ...llm.TranscriptionOptionFunc) (llm.TranscriptionResponse, error) {
	return c.inner.Transcription(ctx, audio, funcs...)
}

// removeBodyFields removes top-level fields of a JSON request body and returns
// the names of those it held. A body holding none of them, or that is not a
// JSON object (empty, null, an array…), is returned as is, byte for byte.
func removeBodyFields(body []byte, fields []string) ([]byte, []string, error) {
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(body, &decoded); err != nil || decoded == nil {
		return body, nil, nil
	}
	var removed []string
	for key := range decoded {
		if slices.Contains(fields, key) {
			delete(decoded, key)
			removed = append(removed, key)
		}
	}
	if len(removed) == 0 {
		return body, nil, nil
	}
	slices.Sort(removed)
	encoded, err := encodeJSON(decoded)
	if err != nil {
		return nil, nil, errors.WithStack(err)
	}
	return encoded, removed, nil
}

var (
	_ llm.Client              = (*reasoningFilterClient)(nil)
	_ llm.MessagesRelayClient = (*reasoningFilterClient)(nil)
)
