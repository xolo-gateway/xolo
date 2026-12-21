package proxy

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/bornholm/genai/llm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/pipeline"
)

// DefaultBackwardTimeout bounds the backward pass of a response unless
// XOLO_PROXY_PIPELINE_BACKWARD_TIMEOUT says otherwise. The pass runs detached
// from the request, so the caller leaving cannot cut it short: a node that
// hangs would otherwise hold its goroutine forever. A pass cut by the timeout
// fails like any other, and the response goes out unmodified.
const DefaultBackwardTimeout = 30 * time.Second

// detachedBackwardContext returns the context a backward pass runs on: it
// keeps ctx's values, outlives the caller and ends after the backward timeout
// of the client, never when it is zero. Create it when the pass starts, not
// before: the timeout bounds the pass, not the response it follows.
func (c *PipelineWrappedClient) detachedBackwardContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if c.backwardTimeout <= 0 {
		return context.WithCancel(context.WithoutCancel(ctx))
	}
	return context.WithTimeout(context.WithoutCancel(ctx), c.backwardTimeout)
}

// PipelineWrappedClient wraps an llm.Client to run the pipeline's backward pass
// (post-response processing) after each LLM call.
type PipelineWrappedClient struct {
	inner       llm.Client
	engine      *pipeline.Engine
	forwardExec *pipeline.ForwardExecution
	ec          pipeline.ExecutionContext

	backwardTimeout time.Duration
	// tracer receives the spans of the call to the model and of the
	// backward pass; nil traces nothing.
	tracer pipeline.Tracer
}

// WithTracer sends the spans of the call and of the backward pass to tracer.
func (c *PipelineWrappedClient) WithTracer(tracer pipeline.Tracer) *PipelineWrappedClient {
	c.tracer = tracer
	return c
}

// startCall returns the context the backward pass derives from, at the top
// of the trace, and the one the call to the model runs on, under the span of
// the node that resolved the model.
func (c *PipelineWrappedClient) startCall(ctx context.Context) (base context.Context, call context.Context, span *callSpan) {
	if c.tracer == nil {
		return ctx, ctx, &callSpan{}
	}
	base = pipeline.WithTracer(ctx, c.tracer)
	call, s := pipeline.StartSpan(pipeline.WithSpanParent(base, c.forwardExec.ModelSpan), model.TraceSpanModelCall, c.forwardExec.ResolvedModel, nil)
	return base, call, &callSpan{span: s}
}

// callSpan is the span of a call to the model, closed once whichever path ends
// it first: the end of the stream, or the goroutine reading it giving up.
type callSpan struct {
	once sync.Once
	span *pipeline.Span
	err  error
}

// observe keeps the first error a chunk carries, which the span ends on.
func (s *callSpan) observe(chunk llm.StreamChunk) {
	if s.err == nil && chunk != nil {
		s.err = chunk.Error()
	}
}

// incompleteStream is what a stream that ended without its completion failed
// on: the caller leaving, or the provider stopping short.
func incompleteStream(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return pipeline.ErrStreamTruncated
}

// fail keeps err as what the span ends on, unless an error was seen first.
func (s *callSpan) fail(err error) {
	if s.err == nil {
		s.err = err
	}
}

func (s *callSpan) end() {
	s.once.Do(func() { s.span.End(s.err) })
}

// answerState follows a streamed answer to tell the backward pass whether it
// is whole. It is the one rule behind BackwardInput.HadError on the streaming
// paths: the answer is partial when the provider reported an error, or when
// the stream ended without its completion. The caller leaving is not part of
// it: an answer the provider finished is whole, whether someone reads it or
// not.
type answerState struct {
	failed   bool
	complete bool
}

// observe records what chunk tells of the answer. An error that follows the
// completion, a provider reporting the cancellation of a request it had
// already answered for one, leaves the answer whole.
func (a *answerState) observe(chunk llm.StreamChunk) {
	a.observeRelayed(chunk, relayedEvent{})
}

// observeRelayed is observe on a stream that may relay the upstream's events,
// event being the one chunk relays, if any. A relayed answer is whole from
// the event closing its content, see relayedEvent.closesAnswer, though the
// chunk completing the stream comes later: both relay paths read it here.
func (a *answerState) observeRelayed(chunk llm.StreamChunk, event relayedEvent) {
	if !a.complete && chunk.Error() != nil {
		a.failed = true
	}
	a.complete = a.complete || chunk.IsComplete() || (chunk.Error() == nil && event.closesAnswer())
}

// partial reports whether the answer is not whole.
func (a answerState) partial() bool {
	return a.failed || !a.complete
}

// NewPipelineWrappedClient creates a PipelineWrappedClient.
func NewPipelineWrappedClient(
	inner llm.Client,
	engine *pipeline.Engine,
	forwardExec *pipeline.ForwardExecution,
	ec pipeline.ExecutionContext,
) *PipelineWrappedClient {
	return &PipelineWrappedClient{inner: inner, engine: engine, forwardExec: forwardExec, ec: ec, backwardTimeout: DefaultBackwardTimeout}
}

// WithBackwardTimeout bounds the backward pass of each response, see
// DefaultBackwardTimeout. Zero leaves it unbounded.
func (c *PipelineWrappedClient) WithBackwardTimeout(timeout time.Duration) *PipelineWrappedClient {
	c.backwardTimeout = timeout
	return c
}

// ChatCompletion calls the inner client and runs the backward pass on the
// result, on a context the caller leaving cannot cancel, as on the streaming
// paths.
func (c *PipelineWrappedClient) ChatCompletion(ctx context.Context, funcs ...llm.ChatCompletionOptionFunc) (llm.ChatCompletionResponse, error) {
	ctx, callCtx, call := c.startCall(ctx)
	resp, err := c.inner.ChatCompletion(callCtx, funcs...)
	call.fail(err)
	call.end()
	if err != nil {
		c.runBackwardDetached(ctx, "", nil, true)
		return resp, err
	}

	content := ""
	if msg := resp.Message(); msg != nil {
		content = msg.Content()
	}
	tokens := extractResponseTokens(resp)

	backCtx, cancelBack := c.detachedBackwardContext(ctx)
	defer cancelBack()
	outcome, backErr := c.engine.RunBackwardWithToolCalls(backCtx, c.forwardExec, content, encodeToolCalls(resp.ToolCalls()), tokens, false)
	if backErr != nil {
		slog.WarnContext(ctx, "pipeline backward pass failed", slog.Any("error", backErr))
		return resp, nil
	}

	rewrittenCalls := decodeToolCalls(ctx, outcome.ToolCallsJSON, resp.ToolCalls())
	if outcome.ResponseContent != content || rewrittenCalls != nil {
		return &wrappedChatCompletionResponse{
			inner:             resp,
			modifiedContent:   outcome.ResponseContent,
			modifiedToolCalls: rewrittenCalls,
		}, nil
	}
	return resp, nil
}

// ChatCompletionStream runs the pipeline's backward pass over the streamed
// response.
//
// When no executed node can rewrite the response content, chunks are forwarded
// to the caller as they arrive and the backward pass runs once the stream ends:
// the client keeps a real token-by-token stream. Only when a node may rewrite
// the text — a plugin with the POST_RESPONSE capability, e.g. the
// pseudonymizer's de-anonymization step — is the stream buffered, since the
// rewrite needs the whole text before anything can be emitted.
func (c *PipelineWrappedClient) ChatCompletionStream(ctx context.Context, funcs ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	ctx, callCtx, call := c.startCall(ctx)
	sourceCh, err := c.inner.ChatCompletionStream(callCtx, funcs...)
	if err != nil {
		call.fail(err)
		call.end()
		return nil, err
	}

	if !c.engine.MayModifyResponse(ctx, c.forwardExec) {
		return c.streamPassthrough(ctx, sourceCh, call), nil
	}

	outCh := make(chan llm.StreamChunk, 8)
	go func() {
		defer close(outCh)
		defer call.end()

		var chunks []llm.StreamChunk
		var buf bytes.Buffer
		var lastTokens *pipeline.TokensUsed
		calls := &streamedToolCalls{}
		var answer answerState
		var usage llm.ChatCompletionUsage

		for chunk := range sourceCh {
			call.observe(chunk)
			answer.observe(chunk)
			chunks = append(chunks, chunk)
			if d := chunk.Delta(); d != nil {
				buf.WriteString(d.Content())
				calls.collect(d.ToolCalls())
			}
			if u := chunk.Usage(); u != nil {
				usage = u
				lastTokens = &pipeline.TokensUsed{
					Prompt:     u.PromptTokens(),
					Completion: u.CompletionTokens(),
				}
			}
		}
		// The call ends with the stream, before the backward pass and the
		// emission of the buffered answer.
		if !answer.complete {
			call.fail(incompleteStream(ctx))
		}
		call.end()

		content := buf.String()

		// The backward pass runs on a context that outlives the request: a
		// caller leaving mid-pass would otherwise fail the nodes' PostResponse
		// with "context canceled", and nodes that record state would miss the
		// response.
		backCtx, cancelBack := c.detachedBackwardContext(ctx)
		defer cancelBack()

		// The caller went away: nothing will read the answer. The backward
		// pass still runs so nodes that record state see it, told partial
		// only when the provider did not finish it, see answerState: the
		// caller leaving and the answer being cut are two things.
		if ctx.Err() != nil {
			if _, err := c.engine.RunBackwardWithToolCalls(backCtx, c.forwardExec, content, calls.json(), lastTokens, answer.partial()); err != nil {
				slog.WarnContext(ctx, "pipeline backward pass (stream) failed", slog.Any("error", err))
			}
			// The proxy still needs one chunk: on a stream closed empty it
			// runs its error hooks only, and the usage the provider billed
			// would never be recorded. One chunk carrying that usage lands in
			// the empty buffer; the proxy then finds the caller gone and runs
			// its post-response hooks with it. The send never blocks: the
			// caller's context is dead, so emit would drop it, and a full
			// buffer must not hold this goroutine with no reader.
			last := llm.NewStreamChunkWithUsage(llm.NewStreamDelta(llm.RoleAssistant, ""), usage)
			if answer.complete {
				last = llm.NewCompleteStreamChunk(usage)
			}
			select {
			case outCh <- last:
			default:
				slog.WarnContext(ctx, "pipeline: no room for the usage chunk of an abandoned stream")
			}
			return
		}

		// A provider error chunk, or a stream that stopped short, still leaves
		// what was produced for the caller: the nodes are told it is partial
		// and rewrite it all the same, since it is delivered.
		outcome, backErr := c.engine.RunBackwardWithToolCalls(backCtx, c.forwardExec, content, calls.json(), lastTokens, answer.partial())
		modified := content
		rewrittenCalls := []llm.ToolCallDelta(nil)
		if backErr != nil {
			slog.WarnContext(ctx, "pipeline backward pass (stream) failed", slog.Any("error", backErr))
		} else {
			modified = outcome.ResponseContent
			rewrittenCalls = calls.rewritten(ctx, outcome.ToolCallsJSON)
		}

		// emit gives up once the caller is gone, instead of blocking this
		// goroutine on a channel nobody reads anymore. The context is checked
		// first: a select would otherwise pick at random between a free slot
		// in the buffer and the cancellation.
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

		if modified == content && rewrittenCalls == nil {
			for _, ch := range chunks {
				if !emit(ch) {
					return
				}
			}
			return
		}

		// Re-emit chunks with the modified content: the full modified text is
		// placed on the first delta chunk carrying content, and subsequent
		// content deltas are emptied. Rewritten tool calls follow the same rule
		// — the whole argument payload rides on the first chunk that carried
		// tool call deltas, which the Anthropic and OpenAI stream writers both
		// accept, and the later ones carry none. Other chunk types (usage,
		// reasoning, complete…) are passed through unchanged.
		replaced := false
		toolCallsEmitted := false
		for _, ch := range chunks {
			d := ch.Delta()
			if d == nil {
				if !emit(ch) {
					return
				}
				continue
			}
			hasToolCalls := rewrittenCalls != nil && len(d.ToolCalls()) > 0
			if d.Content() == "" && !hasToolCalls {
				if !emit(ch) {
					return
				}
				continue
			}

			override := &contentOverrideDelta{StreamDelta: d, content: d.Content()}
			if d.Content() != "" {
				if !replaced {
					override.content = modified
					replaced = true
				} else {
					override.content = ""
				}
			}
			if hasToolCalls {
				override.overrideToolCalls = true
				if !toolCallsEmitted {
					override.toolCalls = rewrittenCalls
					toolCallsEmitted = true
				}
			}
			if !emit(&contentOverrideChunk{StreamChunk: ch, delta: override}) {
				return
			}
		}
	}()

	return outCh, nil
}

// streamPassthrough forwards every chunk as it arrives while accumulating the
// content and token usage needed by the backward pass, which runs once the
// source stream is exhausted. Nothing is held back, so the caller sees the
// provider's own streaming cadence.
func (c *PipelineWrappedClient) streamPassthrough(ctx context.Context, sourceCh <-chan llm.StreamChunk, call *callSpan) <-chan llm.StreamChunk {
	outCh := make(chan llm.StreamChunk, 8)

	go func() {
		defer close(outCh)
		defer call.end()

		var buf bytes.Buffer
		var lastTokens *pipeline.TokensUsed
		var answer answerState

		for chunk := range sourceCh {
			call.observe(chunk)
			// A relayed event is parsed once, for the text it carries and
			// for what it tells of the answer.
			event, relayed := relayedEventOf(chunk)
			answer.observeRelayed(chunk, event)
			buf.WriteString(chunkText(chunk, event, relayed))
			if u := chunk.Usage(); u != nil {
				lastTokens = &pipeline.TokensUsed{
					Prompt:     u.PromptTokens(),
					Completion: u.CompletionTokens(),
				}
			}

			select {
			case outCh <- chunk:
			case <-ctx.Done():
				// The caller is gone. Still run the backward pass below so
				// nodes that record state (usage, quotas…) see the response
				// instead of nothing: partial, unless the chunk the caller
				// did not wait for was the one completing it.
				if !answer.complete {
					call.fail(ctx.Err())
				}
				call.end()
				c.runBackwardDetached(ctx, buf.String(), lastTokens, answer.partial())
				return
			}
		}
		if !answer.complete {
			call.fail(incompleteStream(ctx))
		}
		call.end()

		// The response was already delivered: a rewrite here would be ignored,
		// which is exactly why this path was chosen.
		//
		// The tool calls are not accumulated here and the backward pass sees
		// none. That costs nothing to a node that rewrites them, since a
		// rewrite is ignored on this path anyway, but a node that only observes
		// them — audit, metrics — sees them on the two other paths and not on
		// this one. Worth revisiting the day such a node exists.
		//
		// The caller may leave right after the last chunk: the backward pass
		// outlives it, as on the other paths. A caller leaving earlier makes
		// the provider stop, and the source then ends without its completion
		// chunk: the nodes are told the answer is partial, as they are when
		// the provider itself fails or stops short, see answerState.
		c.runBackwardDetached(ctx, buf.String(), lastTokens, answer.partial())
	}()

	return outCh
}

// Embeddings is passed through unchanged.
func (c *PipelineWrappedClient) Embeddings(ctx context.Context, inputs []string, funcs ...llm.EmbeddingsOptionFunc) (llm.EmbeddingsResponse, error) {
	return c.inner.Embeddings(ctx, inputs, funcs...)
}

// Transcription is passed through unchanged: the pipeline's backward pass
// operates on chat completion content only.
func (c *PipelineWrappedClient) Transcription(ctx context.Context, audio []byte, funcs ...llm.TranscriptionOptionFunc) (llm.TranscriptionResponse, error) {
	return c.inner.Transcription(ctx, audio, funcs...)
}

func (c *PipelineWrappedClient) runBackward(ctx context.Context, content string, tokens *pipeline.TokensUsed, hadError bool) {
	if _, err := c.engine.RunBackward(ctx, c.forwardExec, content, tokens, hadError); err != nil {
		slog.WarnContext(ctx, "pipeline backward pass failed", slog.Any("error", err))
	}
}

// runBackwardDetached runs the backward pass on a context detached from the
// caller, see detachedBackwardContext.
func (c *PipelineWrappedClient) runBackwardDetached(ctx context.Context, content string, tokens *pipeline.TokensUsed, hadError bool) {
	backCtx, cancel := c.detachedBackwardContext(ctx)
	defer cancel()
	c.runBackward(backCtx, content, tokens, hadError)
}

func extractResponseTokens(resp llm.ChatCompletionResponse) *pipeline.TokensUsed {
	if resp == nil {
		return nil
	}
	u := resp.Usage()
	if u == nil {
		return nil
	}
	return &pipeline.TokensUsed{Prompt: u.PromptTokens(), Completion: u.CompletionTokens()}
}

// wrappedChatCompletionResponse replaces the message content while keeping
// everything else from the original response.
type wrappedChatCompletionResponse struct {
	inner             llm.ChatCompletionResponse
	modifiedContent   string
	modifiedToolCalls []llm.ToolCall
}

func (r *wrappedChatCompletionResponse) Message() llm.Message {
	msg := &modifiedMessage{
		original: r.inner.Message(),
		content:  r.modifiedContent,
	}
	// Only a response that actually carries calls hands them to the message.
	// Attaching an empty slice would make every wrapped message answer to a
	// tool-calls type assertion, including plain text ones, which is a change
	// of shape nothing here asked for.
	if calls := r.ToolCalls(); len(calls) > 0 {
		msg.toolCalls = calls
	}
	return msg
}

// Reasoning and ReasoningDetails are delegated so that wrapping a response
// does not drop its reasoning: genai only fills reasoning_content when the
// response satisfies llm.ReasoningChatCompletionResponse, and a pure tool turn
// now gets wrapped even when its text was left alone.
func (r *wrappedChatCompletionResponse) Reasoning() string {
	if rr, ok := r.inner.(llm.ReasoningChatCompletionResponse); ok {
		return rr.Reasoning()
	}
	return ""
}

func (r *wrappedChatCompletionResponse) ReasoningDetails() []llm.ReasoningDetail {
	if rr, ok := r.inner.(llm.ReasoningChatCompletionResponse); ok {
		return rr.ReasoningDetails()
	}
	return nil
}

func (r *wrappedChatCompletionResponse) ToolCalls() []llm.ToolCall {
	if r.modifiedToolCalls != nil {
		return r.modifiedToolCalls
	}
	return r.inner.ToolCalls()
}
func (r *wrappedChatCompletionResponse) Usage() llm.ChatCompletionUsage { return r.inner.Usage() }

// FinishReason is delegated so that wrapping a response does not hide why the
// model stopped: the proxy would otherwise tell the client "stop" for an
// answer cut by the token limit.
func (r *wrappedChatCompletionResponse) FinishReason() llm.FinishReason {
	return llm.FinishReasonOf(r.inner)
}

// modifiedMessage replaces Content() while delegating everything else.
type modifiedMessage struct {
	original  llm.Message
	content   string
	toolCalls []llm.ToolCall
}

func (m *modifiedMessage) Role() llm.Role  { return m.original.Role() }
func (m *modifiedMessage) Content() string { return m.content }

// ToolCalls keeps the message a llm.ToolCallsMessage when the original was one,
// carrying the rewritten calls rather than the ones the provider sent. It is
// left nil for a message that carried none, so such a message keeps the
// interface shape it had.
func (m *modifiedMessage) ToolCalls() []llm.ToolCall { return m.toolCalls }
func (m *modifiedMessage) Attachments() []llm.Attachment {
	if a, ok := m.original.(interface{ Attachments() []llm.Attachment }); ok {
		return a.Attachments()
	}
	return nil
}

// contentOverrideChunk replaces the Delta() of a StreamChunk while delegating
// everything else (type, usage, error, completion flag).
type contentOverrideChunk struct {
	llm.StreamChunk
	delta llm.StreamDelta
}

func (c *contentOverrideChunk) Delta() llm.StreamDelta { return c.delta }

// FinishReason is delegated: the embedded llm.StreamChunk interface does not
// carry it, and a provider may report its reason on a delta chunk.
func (c *contentOverrideChunk) FinishReason() llm.FinishReason {
	return llm.FinishReasonOf(c.StreamChunk)
}

// contentOverrideDelta replaces the Content() of a StreamDelta while
// delegating role, tool calls, reasoning and audio fields to the original.
type contentOverrideDelta struct {
	llm.StreamDelta
	content string
	// overrideToolCalls tells ToolCalls to answer with toolCalls — possibly
	// none — instead of delegating. A nil slice and "do not override" are two
	// different answers here.
	overrideToolCalls bool
	toolCalls         []llm.ToolCallDelta
}

func (d *contentOverrideDelta) Content() string { return d.content }

func (d *contentOverrideDelta) ToolCalls() []llm.ToolCallDelta {
	if d.overrideToolCalls {
		return d.toolCalls
	}
	return d.StreamDelta.ToolCalls()
}

func (d *contentOverrideDelta) Reasoning() string {
	if r, ok := d.StreamDelta.(llm.ReasoningStreamDelta); ok {
		return r.Reasoning()
	}
	return ""
}

func (d *contentOverrideDelta) ReasoningDetails() []llm.ReasoningDetail {
	if r, ok := d.StreamDelta.(llm.ReasoningStreamDelta); ok {
		return r.ReasoningDetails()
	}
	return nil
}

var _ llm.Client = (*PipelineWrappedClient)(nil)
var _ llm.ReasoningStreamDelta = (*contentOverrideDelta)(nil)
