package pipeline

import (
	"context"
	"log/slog"
	"strconv"

	"github.com/bornholm/genai/llm"
	"github.com/xolo-gateway/xolo/internal/core/model"
)

// DefaultToolLoopMaxIterations bounds the number of LLM round-trips a
// ToolLoopClient will perform before giving up, in case a model keeps
// requesting tool calls indefinitely. This is a hard safety net, distinct
// from (and larger than) DefaultMaxConsecutiveToolCalls.
const DefaultToolLoopMaxIterations = 8

// DefaultMaxConsecutiveToolCalls bounds how many consecutive tool-resolution
// rounds are allowed before the next LLM call is forced to ToolChoiceNone,
// so the model answers using whatever results it already gathered instead
// of looping further.
const DefaultMaxConsecutiveToolCalls = 2

// ToolLoopClient wraps an llm.Client, intercepting tool calls matching its
// known tools and resolving them (via llm.ExecuteToolCall) before continuing
// the conversation, so the caller never sees these tool_calls. If a turn's
// tool_calls contain even one name unknown to this client, the response is
// returned unmodified — the unresolved tool_calls are left for the upstream
// caller (e.g. normal client-side function calling) to handle.
//
// After maxConsecutiveToolCalls rounds, the next call forces
// ToolChoiceNone instead of erroring out: the model is asked for a final
// answer using whatever tool results it already has. maxIterations remains
// a hard backstop in case a model still returns tool_calls despite
// ToolChoiceNone.
type ToolLoopClient struct {
	inner                   llm.Client
	tools                   []llm.Tool
	maxIterations           int
	maxConsecutiveToolCalls int
	inspectors              *ToolInspectorSet
	// ec carries the caller identity and the conversation's key, which the
	// placeholders of a conversation tool's arguments are filled from.
	ec ExecutionContext
	// conversation holds the tools to resolve before the first model call and
	// the values to inject with them. Nil injects nothing.
	conversation *ConversationTools
}

// NewToolLoopClient creates a ToolLoopClient. maxIterations <= 0 falls back
// to DefaultToolLoopMaxIterations; maxConsecutiveToolCalls <= 0 falls back
// to DefaultMaxConsecutiveToolCalls.
func NewToolLoopClient(inner llm.Client, tools []llm.Tool, maxIterations int, maxConsecutiveToolCalls int, inspectors *ToolInspectorSet) *ToolLoopClient {
	if maxIterations <= 0 {
		maxIterations = DefaultToolLoopMaxIterations
	}
	if maxConsecutiveToolCalls <= 0 {
		maxConsecutiveToolCalls = DefaultMaxConsecutiveToolCalls
	}
	return &ToolLoopClient{
		inner:                   inner,
		tools:                   tools,
		maxIterations:           maxIterations,
		maxConsecutiveToolCalls: maxConsecutiveToolCalls,
		inspectors:              inspectors,
	}
}

// WithConversationTools makes the loop resolve these tools once, before the
// first model call, and inject their results (plus the resolved values) into
// the conversation. ec supplies the identity the arguments are mapped from.
func (c *ToolLoopClient) WithConversationTools(conversation *ConversationTools, ec ExecutionContext) *ToolLoopClient {
	c.conversation = conversation
	c.ec = ec
	return c
}

// injectPrefetched places the prefetched block in the conversation.
//
// It is merged into the trailing user turn rather than appended as its own
// message: a second consecutive user message is rejected by providers enforcing
// strict alternation (Anthropic Messages among them) and silently folded into the
// user's text by the others. The block then reads as context attached to the
// request, which is what it is.
//
// With no trailing user turn to attach it to, it becomes a user message of its
// own: the alternative is dropping what the operator configured.
func injectPrefetched(messages []llm.Message, block string) []llm.Message {
	if block == "" {
		return messages
	}
	if n := len(messages); n > 0 && messages[n-1].Role() == llm.RoleUser {
		merged := &prefetchAppendedMessage{original: messages[n-1], content: messages[n-1].Content() + "\n\n" + block}
		out := make([]llm.Message, len(messages))
		copy(out, messages)
		out[n-1] = merged
		return out
	}
	return append(messages, llm.NewMessage(llm.RoleUser, block))
}

// prefetchAppendedMessage is the trailing user turn with the prefetched block
// appended to its text.
//
// It wraps the original instead of building a plain text message: Content() is
// only the text projection, so rebuilding would drop the attachments a
// multimodal request carries (an image, a file) the moment a prefetch or a
// configured resource is active. The proxy does the same when it rewrites a
// message (see modifiedMessage), for the same reason.
type prefetchAppendedMessage struct {
	original llm.Message
	content  string
}

func (m *prefetchAppendedMessage) Role() llm.Role                { return m.original.Role() }
func (m *prefetchAppendedMessage) Content() string               { return m.content }
func (m *prefetchAppendedMessage) Attachments() []llm.Attachment { return m.original.Attachments() }

func (c *ToolLoopClient) toolByName(name string) llm.Tool {
	for _, t := range c.tools {
		if t.Name() == name {
			return t
		}
	}
	return nil
}

// allKnown returns true if every tool call name matches a known tool.
func (c *ToolLoopClient) allKnown(calls []llm.ToolCall) bool {
	for _, tc := range calls {
		if c.toolByName(tc.Name()) == nil {
			return false
		}
	}
	return true
}

func mergeTools(ctx context.Context, requested []llm.Tool, own []llm.Tool) []llm.Tool {
	if len(own) == 0 {
		return requested
	}
	owned := make(map[string]bool, len(own))
	for _, t := range own {
		owned[t.Name()] = true
	}
	merged := make([]llm.Tool, 0, len(requested)+len(own))
	for _, t := range requested {
		// A tool of the client named like one of the pipeline is dropped:
		// the loop runs every call of that name itself, so the client would
		// never receive one, and the model would see the name twice (#300).
		if owned[t.Name()] {
			slog.WarnContext(ctx, "pipeline: a tool of the request is named like a tool of the pipeline, the pipeline's is kept",
				slog.String("tool", t.Name()))
			continue
		}
		merged = append(merged, t)
	}
	merged = append(merged, own...)
	return merged
}

// toolChoiceFuncs returns a WithToolChoice override forcing "auto" when
// tools are offered and the caller didn't explicitly request a non-default
// choice. Without this, llm.NewChatCompletionOptions' zero-value default
// (ToolChoiceNone) silently prevents the provider from ever using the tools
// we just injected.
func toolChoiceFuncs(opts *llm.ChatCompletionOptions, tools []llm.Tool) []llm.ChatCompletionOptionFunc {
	if len(tools) == 0 || opts.ToolChoice != llm.ToolChoiceNone {
		return nil
	}
	return []llm.ChatCompletionOptionFunc{llm.WithToolChoice(llm.ToolChoiceAuto)}
}

// ChatCompletion implements llm.Client. Once ctx is done, the loop runs no
// further tool or model turn and returns ctx's error, even when the tool
// results gathered so far could have produced an answer.
func (c *ToolLoopClient) ChatCompletion(ctx context.Context, funcs ...llm.ChatCompletionOptionFunc) (llm.ChatCompletionResponse, error) {
	opts := llm.NewChatCompletionOptions(funcs...)
	messages := opts.Messages
	tools := mergeTools(ctx, opts.Tools, c.tools)

	prefetched, err := c.prefetchConversationTools(ctx, messages)
	if err != nil {
		return nil, err
	}
	messages = injectPrefetched(messages, prefetched)

	for i := 0; i < c.maxIterations; i++ {
		// A caller gone during a tool round needs no further turn.
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		forceFinal := i >= c.maxConsecutiveToolCalls

		callFuncs := append(append([]llm.ChatCompletionOptionFunc{}, funcs...), llm.WithMessages(messages...), llm.WithTools(tools...))
		if forceFinal {
			callFuncs = append(callFuncs, llm.WithToolChoice(llm.ToolChoiceNone))
		} else {
			callFuncs = append(callFuncs, toolChoiceFuncs(opts, tools)...)
		}

		turnCtx, turn := StartSpan(ctx, model.TraceSpanModelTurn, strconv.Itoa(i+1), nil)
		resp, err := c.inner.ChatCompletion(turnCtx, callFuncs...)
		turn.End(err)
		if err != nil {
			return nil, err
		}

		if forceFinal {
			return resp, nil
		}

		toolCalls := resp.ToolCalls()
		if len(toolCalls) == 0 || !c.allKnown(toolCalls) {
			return resp, nil
		}

		messages = append(messages, llm.NewToolCallsMessage(toolCalls...))
		for _, tc := range toolCalls {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			toolMsg, blocked, reason := c.runTool(ctx, tc)
			if blocked {
				return nil, &RejectionError{Reason: reason}
			}
			messages = append(messages, toolMsg)
		}
	}

	return nil, errTooManyToolIterations
}

// runTool executes a tool call and inspects its result, under a span named
// after the tool. blocked reports a result an inspector refused, with its
// reason.
func (c *ToolLoopClient) runTool(ctx context.Context, tc llm.ToolCall) (msg llm.ToolMessage, blocked bool, reason string) {
	toolCtx, span := StartSpan(ctx, model.TraceSpanToolCall, tc.Name(), nil)
	msg, err := executeToolCallResilient(toolCtx, tc, c.tools)
	if blocked, reason = c.inspectToolResult(ctx, tc.Name(), msg.Content()); blocked {
		span.EndWith(model.TraceSpanRejected, "rejected")
		return msg, true, reason
	}
	span.End(err)
	return msg, false, ""
}

// streamTurnError returns the error a buffered stream turn ended on, nil when
// it ended normally.
func streamTurnError(chunks []llm.StreamChunk) error {
	for _, chunk := range chunks {
		if err := chunk.Error(); err != nil {
			return err
		}
	}
	return nil
}

// inspectToolResult runs the registered inspectors on a fetched tool result.
func (c *ToolLoopClient) inspectToolResult(ctx context.Context, toolName, content string) (bool, string) {
	if c.inspectors == nil || content == "" {
		return false, ""
	}
	return c.inspectors.Inspect(ctx, toolName, content)
}

// executeToolCallResilient runs the tool call and always returns a tool
// result message, even on failure (e.g. a rate-limited or unreachable MCP
// server): the error is surfaced to the LLM as the tool's result text
// instead of aborting the whole chat completion with a 500. This lets the
// model react (apologize, retry differently, answer without the tool)
// rather than the request failing outright on a transient backend hiccup.
//
// The error is returned alongside the message, for the trace to record the
// failure the model only reads about.
func executeToolCallResilient(ctx context.Context, tc llm.ToolCall, tools []llm.Tool) (llm.ToolMessage, error) {
	toolMsg, err := llm.ExecuteToolCall(ctx, tc, tools...)
	if err != nil {
		return llm.NewToolMessage(tc.ID(), llm.NewToolResult("Tool \""+tc.Name()+"\" failed: "+err.Error())), err
	}
	return toolMsg, nil
}

// ChatCompletionStream implements llm.Client. Each turn is fully buffered;
// only the final turn (no further tool calls to resolve) is replayed to the
// caller, so intermediate tool-resolution turns stay invisible.
//
// Once ctx is done, the loop runs no further tool or model turn and sends
// nothing more, error chunks included: the stream then ends without an error
// chunk, possibly empty. The caller that cancelled is gone and reads none of
// it.
func (c *ToolLoopClient) ChatCompletionStream(ctx context.Context, funcs ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	opts := llm.NewChatCompletionOptions(funcs...)
	messages := opts.Messages
	tools := mergeTools(ctx, opts.Tools, c.tools)

	outCh := make(chan llm.StreamChunk, 8)

	// The prefetched context is resolved here rather than in the goroutine
	// below: its failure is the request's, and a caller reading a stream has
	// to be told before any chunk is sent.
	prefetched, err := c.prefetchConversationTools(ctx, messages)
	if err != nil {
		return nil, err
	}
	messages = injectPrefetched(messages, prefetched)

	// emit gives up once the caller is gone, instead of blocking this
	// goroutine on a channel nobody reads anymore. The context is checked
	// first: a select would otherwise pick at random between a free slot in
	// the buffer and the cancellation.
	emit := func(chunk llm.StreamChunk) bool {
		if ctx.Err() != nil {
			return false
		}
		select {
		case outCh <- chunk:
			return true
		case <-ctx.Done():
			return false
		}
	}

	go func() {
		defer close(outCh)

		for i := 0; i < c.maxIterations; i++ {
			// A caller gone during a tool round needs no further turn.
			if ctx.Err() != nil {
				return
			}

			forceFinal := i >= c.maxConsecutiveToolCalls

			callFuncs := append(append([]llm.ChatCompletionOptionFunc{}, funcs...), llm.WithMessages(messages...), llm.WithTools(tools...))
			if forceFinal {
				callFuncs = append(callFuncs, llm.WithToolChoice(llm.ToolChoiceNone))
			} else {
				callFuncs = append(callFuncs, toolChoiceFuncs(opts, tools)...)
			}

			turnCtx, turn := StartSpan(ctx, model.TraceSpanModelTurn, strconv.Itoa(i+1), nil)
			sourceCh, err := c.inner.ChatCompletionStream(turnCtx, callFuncs...)
			if err != nil {
				turn.End(err)
				emit(llm.NewErrorStreamChunk(err))
				return
			}

			chunks, toolCalls := bufferStreamTurn(sourceCh)
			turn.End(streamTurnError(chunks))

			if forceFinal || len(toolCalls) == 0 || !c.allKnown(toolCalls) {
				for _, ch := range chunks {
					if !emit(ch) {
						return
					}
				}
				return
			}

			messages = append(messages, llm.NewToolCallsMessage(toolCalls...))
			blockedInLoop := false
			for _, tc := range toolCalls {
				if ctx.Err() != nil {
					return
				}
				toolMsg, blocked, reason := c.runTool(ctx, tc)
				if blocked {
					emit(llm.NewErrorStreamChunk(&RejectionError{Reason: reason}))
					blockedInLoop = true
					break
				}
				messages = append(messages, toolMsg)
			}
			if blockedInLoop {
				return
			}
		}

		emit(llm.NewErrorStreamChunk(errTooManyToolIterations))
	}()

	return outCh, nil
}

// Embeddings implements llm.Client.
func (c *ToolLoopClient) Embeddings(ctx context.Context, inputs []string, funcs ...llm.EmbeddingsOptionFunc) (llm.EmbeddingsResponse, error) {
	return c.inner.Embeddings(ctx, inputs, funcs...)
}

// Transcription implements llm.Client. The tool loop only applies to chat
// completions, so transcriptions are passed through unchanged.
func (c *ToolLoopClient) Transcription(ctx context.Context, audio []byte, funcs ...llm.TranscriptionOptionFunc) (llm.TranscriptionResponse, error) {
	return c.inner.Transcription(ctx, audio, funcs...)
}

var _ llm.Client = (*ToolLoopClient)(nil)

// bufferStreamTurn drains sourceCh, accumulating tool call deltas (by index)
// into complete ToolCall values, and returns every chunk seen alongside the
// assembled tool calls (empty if the turn carried none).
//
// It reads the turn to its end even once the caller is gone: the inner
// client streams under the same context, so it closes sourceCh promptly, and
// leaving early would park its goroutine on a send nobody reads.
func bufferStreamTurn(sourceCh <-chan llm.StreamChunk) ([]llm.StreamChunk, []llm.ToolCall) {
	var chunks []llm.StreamChunk
	assembled := map[int]*assembledToolCall{}
	var order []int

	for chunk := range sourceCh {
		chunks = append(chunks, chunk)
		d := chunk.Delta()
		if d == nil {
			continue
		}
		for _, tcd := range d.ToolCalls() {
			a, ok := assembled[tcd.Index()]
			if !ok {
				a = &assembledToolCall{}
				assembled[tcd.Index()] = a
				order = append(order, tcd.Index())
			}
			if tcd.ID() != "" {
				a.id = tcd.ID()
			}
			if tcd.Name() != "" {
				a.name = tcd.Name()
			}
			a.argumentsJSON += tcd.ParametersDelta()
		}
	}

	if len(order) == 0 {
		return chunks, nil
	}

	toolCalls := make([]llm.ToolCall, 0, len(order))
	for _, idx := range order {
		a := assembled[idx]
		toolCalls = append(toolCalls, llm.NewToolCall(a.id, a.name, a.argumentsJSON))
	}
	return chunks, toolCalls
}

type assembledToolCall struct {
	id            string
	name          string
	argumentsJSON string
}

var errTooManyToolIterations = toolLoopError("tool loop: max iterations exceeded")

type toolLoopError string

func (e toolLoopError) Error() string { return string(e) }
