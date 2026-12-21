package proxy

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bornholm/genai/llm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/pipeline"
)

// relayingClient relays a fixed list of Anthropic stream events.
type relayingClient struct {
	multiChunkClient
	events []string
	// failed makes the last event the error chunk a provider ends a failed
	// stream on, carrying this error.
	failed error
}

func (c *relayingClient) RelayMessages(context.Context, []byte, http.Header) (<-chan llm.StreamChunk, error) {
	ch := make(chan llm.StreamChunk, len(c.events))
	for i, event := range c.events {
		last := i == len(c.events)-1
		if last && c.failed != nil {
			ch <- llm.NewRawEventErrorChunk([]byte(event), c.failed, llm.NewChatCompletionUsage(10, 5, 15))
			continue
		}
		// As the Anthropic relay does, only message_stop completes the
		// stream: a stream cut before it has no completion chunk.
		complete := parseRelayedEvent([]byte(event)).Type == "message_stop"
		ch <- llm.NewRawEventChunk([]byte(event), llm.NewChatCompletionUsage(10, 5, 15), complete)
	}
	close(ch)
	return ch, nil
}

// lingeringRelayClient relays its events, then holds the stream open until
// the caller is gone and closes it: the provider stopping because the request
// was canceled.
type lingeringRelayClient struct {
	multiChunkClient
	events []string
}

func (c *lingeringRelayClient) RelayMessages(ctx context.Context, _ []byte, _ http.Header) (<-chan llm.StreamChunk, error) {
	ch := make(chan llm.StreamChunk, len(c.events))
	for _, event := range c.events {
		complete := parseRelayedEvent([]byte(event)).Type == "message_stop"
		ch <- llm.NewRawEventChunk([]byte(event), llm.NewChatCompletionUsage(10, 5, 15), complete)
	}
	go func() {
		<-ctx.Done()
		close(ch)
	}()
	return ch, nil
}

// A relayed answer is whole from message_delta on, on the passthrough relay
// as on the restoring one: a caller leaving between message_delta and
// message_stop leaves a whole answer, one leaving before it a partial one.
func TestPipelineWrappedClient_RelayMessages_CallerLeavesHadError(t *testing.T) {
	// The turn up to message_delta: the upstream never gets to message_stop.
	closed := pseudonymizedTurn[:len(pseudonymizedTurn)-1]
	for name, tc := range map[string]struct {
		passthrough bool
		events      []string
		hadErr      bool
	}{
		"passthrough after message_delta":  {passthrough: true, events: closed},
		"passthrough before message_delta": {passthrough: true, events: closed[:len(closed)-1], hadErr: true},
		"restoring after message_delta":    {events: closed},
		"restoring before message_delta":   {events: closed[:len(closed)-1], hadErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			exec := &recordingExecutor{done: make(chan struct{})}
			registry := pipeline.NewRegistry()
			if tc.passthrough {
				registry.Register("rewrite", passiveRecordingExecutor{exec})
			} else {
				registry.Register("rewrite", exec)
			}
			wrapped := NewPipelineWrappedClient(&lingeringRelayClient{events: tc.events}, pipeline.NewEngine(registry), newTestForwardExecution(), pipeline.ExecutionContext{})

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ch, err := wrapped.RelayMessages(ctx, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			// The caller reads up to message_delta when the stream has one,
			// message_start alone otherwise, and leaves.
			for chunk := range ch {
				raw, ok := chunk.(llm.RawEventChunk)
				if !ok {
					t.Fatalf("chunk %T is not a relayed event", chunk)
				}
				if tc.hadErr || parseRelayedEvent(raw.RawEvent()).Type == "message_delta" {
					break
				}
			}
			cancel()

			select {
			case <-exec.done:
			case <-time.After(2 * time.Second):
				t.Fatal("the backward pass did not run")
			}
			if exec.hadErr != tc.hadErr {
				t.Errorf("backward pass hadError = %v, want %v", exec.hadErr, tc.hadErr)
			}
		})
	}
}

func sse(eventType, data string) string {
	return "event: " + eventType + "\ndata: " + data + "\n\n"
}

// pseudonymizedTurn is a text block and a tool call whose placeholder is split
// across deltas, as the API streams them, followed by the safety verdict
// Claude Code needs back untouched.
var pseudonymizedTurn = []string{
	sse("message_start", `{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":10}}}`),
	sse("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
	sse("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi PER"}}`),
	sse("ping", `{"type":"ping"}`),
	sse("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"SON_1 <3"}}`),
	sse("content_block_stop", `{"type":"content_block_stop","index":0}`),
	sse("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_01","name":"Bash","input":{}}}`),
	sse("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"command\":\"ls /home/PER"}}`),
	sse("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"SON_1\"}"}}`),
	sse("content_block_stop", `{"type":"content_block_stop","index":1}`),
	sse("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","safeguard_results":[{"type":"dangerous_tool_use","status":{"type":"available","tool_uses":{"toolu_01":{"type":"evaluated","outcome":"not_flagged"}}}}]},"usage":{"output_tokens":5}}`),
	sse("message_stop", `{"type":"message_stop"}`),
}

func relayedEvents(t *testing.T, ch <-chan llm.StreamChunk) []string {
	t.Helper()
	var events []string
	for chunk := range ch {
		raw, ok := chunk.(llm.RawEventChunk)
		if !ok {
			t.Fatalf("chunk %T is not a relayed event", chunk)
		}
		events = append(events, string(raw.RawEvent()))
	}
	return events
}

func TestPipelineWrappedClient_RelayMessages_RestoresHeldContent(t *testing.T) {
	inner := &relayingClient{events: pseudonymizedTurn}
	wrapped := NewPipelineWrappedClient(inner, newTestEngine("PERSON_1", "Alice"), newTestForwardExecution(), pipeline.ExecutionContext{})

	if !llm.SupportsMessagesRelay(wrapped) {
		t.Fatal("the pipeline wrapper must pass the relay on")
	}
	ch, err := wrapped.RelayMessages(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	events := relayedEvents(t, ch)

	// message_start and the ping are not held back.
	if events[0] != pseudonymizedTurn[0] || events[1] != pseudonymizedTurn[3] {
		t.Errorf("message_start and ping must go through first, got:\n%s\n%s", events[0], events[1])
	}
	// The verdict and the end of the message come after the content, as sent.
	n := len(events)
	if events[n-2] != pseudonymizedTurn[10] || events[n-1] != pseudonymizedTurn[11] {
		t.Errorf("message_delta / message_stop altered:\n%s\n%s", events[n-2], events[n-1])
	}

	var text, input strings.Builder
	for _, event := range events {
		parsed := parseRelayedEvent([]byte(event))
		text.WriteString(parsed.Delta.Text)
		input.WriteString(parsed.Delta.PartialJSON)
		if strings.Contains(event, "PERSON_1") {
			t.Errorf("placeholder left in:\n%s", event)
		}
	}
	if text.String() != "Hi Alice <3" {
		t.Errorf("text = %q", text.String())
	}
	if input.String() != `{"command":"ls /home/Alice"}` {
		t.Errorf("tool input = %q", input.String())
	}
	if !strings.Contains(strings.Join(events, ""), `"id":"toolu_01"`) {
		t.Error("the tool_use id the verdict is keyed by must survive")
	}
}

func TestPipelineWrappedClient_RelayMessages_UnchangedContentIsForwardedAsIs(t *testing.T) {
	inner := &relayingClient{events: pseudonymizedTurn}
	wrapped := NewPipelineWrappedClient(inner, newTestEngine("NOT_THERE", "x"), newTestForwardExecution(), pipeline.ExecutionContext{})

	ch, err := wrapped.RelayMessages(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	events := relayedEvents(t, ch)

	// Only the ping moves, ahead of the held content.
	want := append([]string{pseudonymizedTurn[0], pseudonymizedTurn[3]}, pseudonymizedTurn[1:3]...)
	want = append(want, pseudonymizedTurn[4:]...)
	if strings.Join(events, "") != strings.Join(want, "") {
		t.Errorf("events rewritten although nothing changed:\n%s", strings.Join(events, ""))
	}
}

func TestPipelineWrappedClient_RelayMessages_ObserverSeesRelayedText(t *testing.T) {
	obs := &observerExecutor{}
	registry := pipeline.NewRegistry()
	registry.Register("observer", obs)
	exec := &pipeline.ForwardExecution{ExecutedNodes: []pipeline.ExecutedNode{{Node: model.PipelineNode{ID: "observer", Type: "observer"}}}}
	wrapped := NewPipelineWrappedClient(&relayingClient{events: pseudonymizedTurn}, pipeline.NewEngine(registry), exec, pipeline.ExecutionContext{})

	ch, err := wrapped.RelayMessages(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(relayedEvents(t, ch), ""); got != strings.Join(pseudonymizedTurn, "") {
		t.Errorf("a pass-through relay must not touch the events:\n%s", got)
	}
	if content, called := obs.seen(); !called || content != "Hi PERSON_1 <3" {
		t.Errorf("observer saw %q (called=%v)", content, called)
	}
}

func TestPipelineWrappedClient_SupportsMessagesRelay_FollowsInner(t *testing.T) {
	wrapped := NewPipelineWrappedClient(&multiChunkClient{}, newTestEngine("a", "b"), newTestForwardExecution(), pipeline.ExecutionContext{})
	if llm.SupportsMessagesRelay(wrapped) {
		t.Error("a pipeline over a non-relaying client must not claim the relay")
	}
}

// countingRewriter is rewriteExecutor counting its backward passes and
// recording whether the last one was told the response had an error.
type countingRewriter struct {
	rewriteExecutor
	mu       sync.Mutex
	passes   int
	hadError bool
	ctxErr   error
	bounded  bool
}

func (e *countingRewriter) Backward(ctx context.Context, in pipeline.BackwardInput) (*pipeline.BackwardResult, error) {
	e.mu.Lock()
	e.passes++
	e.hadError = in.HadError
	e.ctxErr = ctx.Err()
	_, e.bounded = ctx.Deadline()
	e.mu.Unlock()
	return e.rewriteExecutor.Backward(ctx, in)
}

func (e *countingRewriter) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.passes
}

func (e *countingRewriter) sawError() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hadError
}

// relayedTexts is the text of each content block of relayed events, by index.
func relayedTexts(events []string) map[int]string {
	texts := map[int]string{}
	for _, event := range events {
		parsed := parseRelayedEvent([]byte(event))
		texts[parsed.Index] += parsed.Delta.Text
	}
	return texts
}

// eventTypes is the type of each relayed event, in order.
func eventTypes(events []string) []string {
	types := make([]string, len(events))
	for i, event := range events {
		types[i] = parseRelayedEvent([]byte(event)).Type
	}
	return types
}

func newCountingRelay(events []string) (*PipelineWrappedClient, *countingRewriter) {
	rewriter := &countingRewriter{rewriteExecutor: rewriteExecutor{from: "PERSON_1", to: "Alice"}}
	registry := pipeline.NewRegistry()
	registry.Register("rewrite", rewriter)
	return NewPipelineWrappedClient(&relayingClient{events: events}, pipeline.NewEngine(registry), newTestForwardExecution(), pipeline.ExecutionContext{}), rewriter
}

func TestPipelineWrappedClient_RelayMessages_RestoresEachTextBlockInPlace(t *testing.T) {
	events := []string{
		sse("message_start", `{"type":"message_start","message":{"id":"msg_1"}}`),
		sse("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		sse("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Looking up PERSON_1."}}`),
		sse("content_block_stop", `{"type":"content_block_stop","index":0}`),
		sse("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"server_tool_use","id":"srvtoolu_01","name":"web_search","input":{}}}`),
		sse("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"PERSON_1\"}"}}`),
		sse("content_block_stop", `{"type":"content_block_stop","index":1}`),
		sse("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`),
		sse("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"PERSON_1 is "}}`),
		sse("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"found."}}`),
		sse("content_block_stop", `{"type":"content_block_stop","index":2}`),
		sse("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`),
		sse("message_stop", `{"type":"message_stop"}`),
	}
	wrapped, rewriter := newCountingRelay(events)

	ch, err := wrapped.RelayMessages(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := relayedEvents(t, ch)

	texts := relayedTexts(got)
	var serverInput string
	for _, event := range got {
		if parsed := parseRelayedEvent([]byte(event)); parsed.Index == 1 {
			serverInput += parsed.Delta.PartialJSON
		}
	}
	if texts[0] != "Looking up Alice." || texts[2] != "Alice is found." {
		t.Errorf("text blocks = %q / %q, want each restored in its own block", texts[0], texts[2])
	}
	if serverInput != `{"query":"PERSON_1"}` {
		t.Errorf("server tool input = %q: restoring it would send the real value upstream next turn", serverInput)
	}
	if rewriter.count() != 1 {
		t.Errorf("backward passes = %d, want 1", rewriter.count())
	}
}

func TestPipelineWrappedClient_RelayMessages_BackwardPassRunsOnce(t *testing.T) {
	cases := map[string]struct {
		events   []string
		text     string
		hadError bool
	}{
		"error before any content": {
			events: []string{
				sse("message_start", `{"type":"message_start","message":{"id":"msg_1"}}`),
				sse("error", `{"type":"error","error":{"type":"overloaded_error"}}`),
			},
			hadError: true,
		},
		"unknown event amid the content": {
			events: []string{
				sse("message_start", `{"type":"message_start","message":{"id":"msg_1"}}`),
				sse("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
				sse("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi PERSON_1"}}`),
				sse("future_event", `{"type":"future_event"}`),
				sse("content_block_stop", `{"type":"content_block_stop","index":0}`),
				sse("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`),
				sse("message_stop", `{"type":"message_stop"}`),
			},
			text: "Hi Alice",
		},
		// The upstream drops the connection mid text block: no
		// content_block_stop, message_delta, message_stop nor error. Only the
		// fallback once the source closes delivers what was held back.
		"upstream closes mid text block": {
			events: []string{
				sse("message_start", `{"type":"message_start","message":{"id":"msg_1"}}`),
				sse("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
				sse("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi PER"}}`),
				sse("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"SON_1, here"}}`),
			},
			text:     "Hi Alice, here",
			hadError: true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			wrapped, rewriter := newCountingRelay(tc.events)
			ch, err := wrapped.RelayMessages(context.Background(), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := relayedEvents(t, ch)
			if rewriter.count() != 1 {
				t.Errorf("backward passes = %d, want 1", rewriter.count())
			}
			if rewriter.sawError() != tc.hadError {
				t.Errorf("backward pass hadError = %v, want %v", rewriter.sawError(), tc.hadError)
			}
			if text := relayedTexts(got)[0]; text != tc.text {
				t.Errorf("text = %q, want %q", text, tc.text)
			}
			// The restored text keeps its place among the other events. A
			// text block's extra deltas are dropped, its restored text riding
			// on the first one, so they are left out of the comparison.
			want := slices.Compact(eventTypes(tc.events))
			if gotTypes := slices.Compact(eventTypes(got)); !slices.Equal(gotTypes, want) {
				t.Errorf("event order = %v, want %v", gotTypes, want)
			}
		})
	}
}

// The provider ends the stream on an error chunk amid the content: the client
// gets what was held back, restored, then the error, and the backward pass is
// told the answer is partial, as on the two other streaming paths.
func TestPipelineWrappedClient_RelayMessages_ErrorChunkHadError(t *testing.T) {
	events := []string{
		sse("message_start", `{"type":"message_start","message":{"id":"msg_1"}}`),
		sse("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		sse("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi PERSON_1, here"}}`),
		sse("error", `{"type":"error","error":{"type":"overloaded_error"}}`),
	}
	upstream := errors.New("upstream overloaded")
	rewriter := &countingRewriter{rewriteExecutor: rewriteExecutor{from: "PERSON_1", to: "Alice"}}
	registry := pipeline.NewRegistry()
	registry.Register("rewrite", rewriter)
	wrapped := NewPipelineWrappedClient(&relayingClient{events: events, failed: upstream}, pipeline.NewEngine(registry), newTestForwardExecution(), pipeline.ExecutionContext{})

	ch, err := wrapped.RelayMessages(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	var streamErr error
	for chunk := range ch {
		if raw, ok := chunk.(llm.RawEventChunk); ok {
			got = append(got, string(raw.RawEvent()))
		}
		if chunk.Error() != nil {
			streamErr = chunk.Error()
		}
	}

	if rewriter.count() != 1 || !rewriter.sawError() {
		t.Errorf("backward passes = %d, hadError = %v, want 1 pass told the answer is partial", rewriter.count(), rewriter.sawError())
	}
	if text := relayedTexts(got)[0]; text != "Hi Alice, here" {
		t.Errorf("text = %q, want the partial answer restored", text)
	}
	if !errors.Is(streamErr, upstream) {
		t.Errorf("stream error = %v, want %v", streamErr, upstream)
	}
}

// translatedRelayClient relays chunks that are not relayed events, as a
// client falling back on a translated stream would.
type translatedRelayClient struct {
	multiChunkClient
	chunks []llm.StreamChunk
}

func translatedDelta(text string) llm.StreamChunk {
	return llm.NewStreamChunk(llm.NewStreamDelta(llm.RoleAssistant, text))
}

func (c *translatedRelayClient) RelayMessages(context.Context, []byte, http.Header) (<-chan llm.StreamChunk, error) {
	ch := make(chan llm.StreamChunk, len(c.chunks))
	for _, chunk := range c.chunks {
		ch <- chunk
	}
	close(ch)
	return ch, nil
}

// A chunk that is not a relayed event closes the content, and tells by itself
// whether the answer is whole: a delta does not, a completion chunk does. The
// pass runs once, on that first chunk: a delta followed by its completion is
// told partial on purpose, the relay expecting no translated stream.
func TestPipelineWrappedClient_RelayMessages_TranslatedChunkHadError(t *testing.T) {
	completion := llm.NewCompleteStreamChunk(llm.NewChatCompletionUsage(10, 5, 15))
	for name, tc := range map[string]struct {
		chunks   []llm.StreamChunk
		hadError bool
	}{
		"delta":                 {chunks: []llm.StreamChunk{translatedDelta("Hi")}, hadError: true},
		"completion":            {chunks: []llm.StreamChunk{completion}},
		"delta then completion": {chunks: []llm.StreamChunk{translatedDelta("Hi"), completion}, hadError: true},
	} {
		t.Run(name, func(t *testing.T) {
			rewriter := &countingRewriter{rewriteExecutor: rewriteExecutor{from: "PERSON_1", to: "Alice"}}
			registry := pipeline.NewRegistry()
			registry.Register("rewrite", rewriter)
			client := &translatedRelayClient{chunks: tc.chunks}
			wrapped := NewPipelineWrappedClient(client, pipeline.NewEngine(registry), newTestForwardExecution(), pipeline.ExecutionContext{})

			ch, err := wrapped.RelayMessages(context.Background(), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			for range ch {
			}
			if rewriter.count() != 1 || rewriter.sawError() != tc.hadError {
				t.Errorf("backward passes = %d, hadError = %v, want 1 pass with hadError = %v", rewriter.count(), rewriter.sawError(), tc.hadError)
			}
		})
	}
}

func TestPipelineWrappedClient_RelayMessages_BackwardPassRunsWhenTheClientLeaves(t *testing.T) {
	wrapped, rewriter := newCountingRelay(pseudonymizedTurn)
	ctx, cancel := context.WithCancel(context.Background())

	ch, err := wrapped.RelayMessages(ctx, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-ch // message_start, then the client goes away
	cancel()

	deadline := time.After(2 * time.Second)
	for rewriter.count() == 0 {
		select {
		case <-deadline:
			t.Fatal("the backward pass never ran after the client left")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if rewriter.count() != 1 {
		t.Errorf("backward passes = %d, want 1", rewriter.count())
	}
	rewriter.mu.Lock()
	defer rewriter.mu.Unlock()
	if rewriter.ctxErr != nil {
		t.Errorf("the backward pass saw a canceled context (%v): PostResponse would fail on it", rewriter.ctxErr)
	}
	if !rewriter.bounded {
		t.Error("the backward pass has no deadline: a hanging node would hold the relay forever")
	}
}

// TestPipelineWrappedClient_RelayMessages_AbandonedCallIsNotRecordedOK asserts
// that a client leaving while the relay still writes the answer ends the model
// call as canceled, not as a call that succeeded. The pings fill the output
// buffer nobody reads, so the relay is blocked writing when the client leaves.
func TestPipelineWrappedClient_RelayMessages_AbandonedCallIsNotRecordedOK(t *testing.T) {
	events := []string{sse("message_start", `{"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":10}}}`)}
	for range 16 {
		events = append(events, sse("ping", `{"type":"ping"}`))
	}
	events = append(events, pseudonymizedTurn[1:]...)
	wrapped, rewriter := newCountingRelay(events)
	metadata := map[string]any{}
	trace := requestTraceOf(metadata)
	wrapped.WithTracer(trace)
	ctx, cancel := context.WithCancel(context.Background())

	if _, err := wrapped.RelayMessages(ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond) // the relay fills its buffer and blocks
	cancel()

	deadline := time.After(2 * time.Second)
	for rewriter.count() == 0 {
		select {
		case <-deadline:
			t.Fatal("the backward pass never ran after the client left")
		case <-time.After(10 * time.Millisecond):
		}
	}
	calls := callSpans(trace)
	if len(calls) != 1 || calls[0].Status != model.TraceSpanError || calls[0].ErrorClass != "canceled" {
		t.Errorf("model call spans = %+v, want one ended canceled", calls)
	}
}
