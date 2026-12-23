package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/genai/llm"
	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/xolo-gateway/xolo/internal/core/model"
)

// failingClient fails every call.
type failingClient struct{ dummyClient }

type chunksClient struct {
	dummyClient
	chunks []llm.StreamChunk
}

type errorClient struct {
	dummyClient
	err error
}

func (c *errorClient) ChatCompletion(context.Context, ...llm.ChatCompletionOptionFunc) (llm.ChatCompletionResponse, error) {
	return nil, c.err
}

type waitingClient struct{ dummyClient }

func (waitingClient) ChatCompletionStream(context.Context, ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	return make(chan llm.StreamChunk), nil
}

type cancellableWaitingClient struct {
	dummyClient
	canceled chan struct{}
}

func (c *cancellableWaitingClient) ChatCompletionStream(ctx context.Context, _ ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	ch := make(chan llm.StreamChunk)
	go func() {
		<-ctx.Done()
		close(c.canceled)
		close(ch)
	}()
	return ch, nil
}

type abandonedClient struct {
	dummyClient
	done chan struct{}
}

type delayedAbandonedClient struct {
	dummyClient
	release chan struct{}
	stop    chan struct{}
	sent    chan struct{}
	done    chan struct{}
}

func (c *delayedAbandonedClient) ChatCompletionStream(context.Context, ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	ch := make(chan llm.StreamChunk)
	go func() {
		defer close(c.done)
		defer close(ch)
		ch <- llm.NewErrorStreamChunk(errors.New("upstream"))
		select {
		case <-c.release:
		case <-c.stop:
			return
		}
		select {
		case ch <- llm.NewCompleteStreamChunk(nil):
			close(c.sent)
		case <-c.stop:
		}
	}()
	return ch, nil
}

func (c *abandonedClient) ChatCompletionStream(context.Context, ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	ch := make(chan llm.StreamChunk)
	go func() {
		defer close(c.done)
		defer close(ch)
		ch <- llm.NewErrorStreamChunk(errors.New("upstream"))
		ch <- llm.NewCompleteStreamChunk(nil)
	}()
	return ch, nil
}

func (c *chunksClient) ChatCompletionStream(_ context.Context, _ ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	ch := make(chan llm.StreamChunk, len(c.chunks))
	for _, chunk := range c.chunks {
		ch <- chunk
	}
	close(ch)
	return ch, nil
}

func (failingClient) ChatCompletion(context.Context, ...llm.ChatCompletionOptionFunc) (llm.ChatCompletionResponse, error) {
	return nil, errors.New("upstream down")
}

func (failingClient) ChatCompletionStream(context.Context, ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	return nil, errors.New("upstream down")
}

type fakeResolver struct {
	clients  map[string]llm.Client
	resolved []string
	// failures injects a technical resolution error for a name, as a store
	// that could not answer would.
	failures map[string]error
}

func (r *fakeResolver) ResolveRealModel(_ context.Context, _ model.OrgID, proxyName string) (llm.Client, string, model.LLMModelID, error) {
	r.resolved = append(r.resolved, proxyName)
	c, ok := r.clients[proxyName]
	if !ok {
		if err, failed := r.failures[proxyName]; failed {
			return nil, "", "", err
		}
		return nil, "", "", fmt.Errorf("unknown model %s: %w", proxyName, model.ErrModelNotAvailable)
	}
	return c, "real-" + proxyName, model.LLMModelID("id-" + proxyName), nil
}

func fallbackNode(models ...string) model.PipelineNode {
	data, _ := json.Marshal(model.ModelFallbackNodeData{Models: models})
	return model.PipelineNode{ID: "fb", Type: model.NodeTypeModelFallback, Data: data}
}

func TestModelFallback_PrimaryAnswers(t *testing.T) {
	r := &fakeResolver{clients: map[string]llm.Client{"a": newDummyClient("from a"), "b": newDummyClient("from b")}}
	res, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "b"), nil, ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	if res.ResolvedModel != "real-a" || res.ResolvedModelID != "id-a" {
		t.Errorf("primary must be reported as resolved model: %s %s", res.ResolvedModel, res.ResolvedModelID)
	}
	resp, err := res.ResolvedClient.ChatCompletion(context.Background())
	if err != nil || resp.Message().Content() != "from a" {
		t.Fatalf("expected the primary answer, got %v %v", resp, err)
	}
	if len(r.resolved) != 1 {
		t.Errorf("secondary must not be resolved when unused, resolved: %v", r.resolved)
	}
	if real, id, ok := res.ModelOutcome.UsedModel(); !ok || real != "real-a" || id != "id-a" {
		t.Errorf("used model: %s %s %v", real, id, ok)
	}
}

func TestModelFallback_SwitchesOnFailure(t *testing.T) {
	r := &fakeResolver{clients: map[string]llm.Client{"a": &failingClient{}, "b": &failingClient{}, "c": newDummyClient("from c")}}
	res, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "b", "c"), nil, ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := res.ResolvedClient.ChatCompletion(context.Background())
	if err != nil || resp.Message().Content() != "from c" {
		t.Fatalf("expected the third model to answer, got %v %v", resp, err)
	}
	if real, id, ok := res.ModelOutcome.UsedModel(); !ok || real != "real-c" || id != "id-c" {
		t.Errorf("usage must be attributed to the model that answered: %s %s %v", real, id, ok)
	}
	// Streaming follows the same chain.
	ch, err := res.ResolvedClient.ChatCompletionStream(context.Background())
	if err != nil || ch == nil {
		t.Fatalf("stream fallback: %v", err)
	}
}

func TestModelFallback_AllFail(t *testing.T) {
	r := &fakeResolver{clients: map[string]llm.Client{"a": &failingClient{}}}
	res, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "missing"), nil, ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := res.ResolvedClient.ChatCompletion(context.Background()); err == nil {
		t.Error("expected an error when every candidate fails")
	}
	if _, _, ok := res.ModelOutcome.UsedModel(); ok {
		t.Error("no model must be reported as used")
	}
}

// admissionFunc adapts a function to ModelAdmission in tests.
type admissionFunc func(name string) *genaiProxy.ProxyResponse

func (f admissionFunc) Admit(_ context.Context, name string) *genaiProxy.ProxyResponse {
	return f(name)
}

func TestModelFallback_SkipsCandidateRefusedByGateway(t *testing.T) {
	r := &fakeResolver{clients: map[string]llm.Client{"a": newDummyClient("from a"), "b": newDummyClient("from b"), "c": newDummyClient("from c")}}
	var asked []string
	adm := admissionFunc(func(name string) *genaiProxy.ProxyResponse {
		asked = append(asked, name)
		if name == "a" {
			return &genaiProxy.ProxyResponse{StatusCode: 429, Body: map[string]any{"error": "refused a"}}
		}
		return nil
	})
	res, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "b", "c"), nil, ExecutionContext{Admission: adm})
	if err != nil {
		t.Fatal(err)
	}
	if res.ResolvedModel != "real-b" || res.ResolvedModelID != "id-b" {
		t.Errorf("the first admitted candidate must be elected, got %s %s", res.ResolvedModel, res.ResolvedModelID)
	}
	if len(r.resolved) != 1 || r.resolved[0] != "b" {
		t.Errorf("the refused candidate must not be resolved, resolved: %v", r.resolved)
	}
	if len(asked) != 3 || asked[0] != "a" || asked[1] != "b" || asked[2] != "c" {
		t.Errorf("every candidate is checked once, asked: %v", asked)
	}
	resp, err := res.ResolvedClient.ChatCompletion(context.Background())
	if err != nil || resp.Message().Content() != "from b" {
		t.Fatalf("expected the admitted candidate to answer, got %v %v", resp, err)
	}
}

func TestModelFallback_AllCandidatesRefusedAnswersFirstRefusal(t *testing.T) {
	r := &fakeResolver{clients: map[string]llm.Client{"a": newDummyClient("a"), "b": newDummyClient("b")}}
	first := &genaiProxy.ProxyResponse{StatusCode: 429, Body: map[string]any{"error": "refused a"}}
	adm := admissionFunc(func(name string) *genaiProxy.ProxyResponse {
		if name == "a" {
			return first
		}
		return &genaiProxy.ProxyResponse{StatusCode: 429, Body: map[string]any{"error": "refused b"}}
	})
	_, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "b"), nil, ExecutionContext{Admission: adm})
	var refusal *ModelRefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("expected a ModelRefusalError, got %v", err)
	}
	if refusal.NodeID != "fb" || refusal.Response != first {
		t.Errorf("expected the first refusal carried out, got node %q response %v", refusal.NodeID, refusal.Response)
	}
	if len(r.resolved) != 0 {
		t.Errorf("no candidate must be resolved when all are refused, resolved: %v", r.resolved)
	}
}

// An admitted candidate the gateway could not judge (unknown model, foreign
// org, personal model, team forbidden) must not be elected when a usable one
// follows: the first that resolves is elected instead, as the runtime chain
// already skips an unresolvable candidate.
func TestModelFallback_SkipsAdmittedCandidateThatDoesNotResolve(t *testing.T) {
	r := &fakeResolver{clients: map[string]llm.Client{"a": newDummyClient("from a"), "c": newDummyClient("from c")}}
	adm := admissionFunc(func(name string) *genaiProxy.ProxyResponse {
		if name == "a" {
			return &genaiProxy.ProxyResponse{StatusCode: 429, Body: map[string]any{"error": "refused a"}}
		}
		return nil
	})
	res, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "missing", "c"), nil, ExecutionContext{Admission: adm})
	if err != nil {
		t.Fatalf("expected the resolvable candidate to be elected, got error %v", err)
	}
	if res.ResolvedModel != "real-c" || res.ResolvedModelID != "id-c" {
		t.Errorf("the first resolvable admitted candidate must be elected, got %s %s", res.ResolvedModel, res.ResolvedModelID)
	}
	resp, err := res.ResolvedClient.ChatCompletion(context.Background())
	if err != nil || resp.Message().Content() != "from c" {
		t.Fatalf("expected the resolvable candidate to answer, got %v %v", resp, err)
	}
}

// When no admitted candidate resolves after a refusal, the node answers the
// refusal of the first candidate the gateway turned down, not a resolution
// error.
func TestModelFallback_NoResolvableCandidateAfterRefusalAnswersRefusal(t *testing.T) {
	r := &fakeResolver{clients: map[string]llm.Client{"a": newDummyClient("a")}}
	first := &genaiProxy.ProxyResponse{StatusCode: 429, Body: map[string]any{"error": "refused a"}}
	adm := admissionFunc(func(name string) *genaiProxy.ProxyResponse {
		if name == "a" {
			return first
		}
		return nil
	})
	_, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "missing", "gone"), nil, ExecutionContext{Admission: adm})
	var refusal *ModelRefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("expected a ModelRefusalError, got %v", err)
	}
	if refusal.Response != first {
		t.Errorf("expected the first refusal carried out, got %v", refusal.Response)
	}
}

// Without any refusal, an unresolvable primary still fails eagerly like a
// plain model node.
func TestModelFallback_FirstCandidateDoesNotResolveWithoutRefusalStillFails(t *testing.T) {
	r := &fakeResolver{clients: map[string]llm.Client{"b": newDummyClient("from b")}}
	_, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("missing", "b"), nil, ExecutionContext{})
	if err == nil {
		t.Fatal("expected a resolution error")
	}
	if _, ok := err.(*ModelRefusalError); ok {
		t.Errorf("a resolution error must not be turned into a model refusal")
	}
}

func TestModelFallback_PortFirstAndValidation(t *testing.T) {
	r := &fakeResolver{clients: map[string]llm.Client{"port": newDummyClient("p"), "cfg": newDummyClient("c")}}
	res, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("cfg"), map[string]interface{}{"model_name": "port"}, ExecutionContext{})
	if err != nil || res.ResolvedModel != "real-port" {
		t.Errorf("connected model_name must come first: %v %v", res, err)
	}
	if _, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode(), nil, ExecutionContext{}); err == nil {
		t.Error("no model must fail")
	}
	if _, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("missing", "cfg"), nil, ExecutionContext{}); err == nil {
		t.Error("an unresolvable primary must fail at pipeline time")
	}
}

func TestModelFallback_StreamFirstErrorFallsBack(t *testing.T) {
	upstream := errors.New("upstream 429")
	r := &fakeResolver{clients: map[string]llm.Client{
		"a": &chunksClient{chunks: []llm.StreamChunk{llm.NewErrorStreamChunk(upstream)}},
		"b": newDummyClient("from b"),
	}}
	res, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "missing", "b"), nil, ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := res.ResolvedClient.ChatCompletionStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	first := <-ch
	if first == nil || first.Delta() == nil || first.Delta().Content() != "from b" {
		t.Fatalf("first chunk = %v", first)
	}
	for range ch {
	}
	if real, _, ok := res.ModelOutcome.UsedModel(); !ok || real != "real-b" {
		t.Fatalf("used model = %q, %v", real, ok)
	}
}

func TestModelFallback_EmptyStreamFallsBack(t *testing.T) {
	r := &fakeResolver{clients: map[string]llm.Client{"a": &chunksClient{}, "b": newDummyClient("from b")}}
	res, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "b"), nil, ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := res.ResolvedClient.ChatCompletionStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first := <-ch; first.Delta().Content() != "from b" {
		t.Fatalf("first chunk = %v", first)
	}
	for range ch {
	}
	if real, _, ok := res.ModelOutcome.UsedModel(); !ok || real != "real-b" {
		t.Fatalf("used model = %q, %v", real, ok)
	}
}

func TestModelFallback_AllEmptyStreamsFail(t *testing.T) {
	r := &fakeResolver{clients: map[string]llm.Client{"a": &chunksClient{}, "b": &chunksClient{}}}
	res, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "b"), nil, ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = res.ResolvedClient.ChatCompletionStream(context.Background())
	if err == nil || !strings.Contains(err.Error(), "stream closed before the first chunk") {
		t.Fatalf("error = %v", err)
	}
	if _, _, ok := res.ModelOutcome.UsedModel(); ok {
		t.Fatal("empty stream attributed to a model")
	}
}

func TestModelFallback_StreamErrorAfterContentDoesNotSwitch(t *testing.T) {
	upstream := errors.New("late error")
	r := &fakeResolver{clients: map[string]llm.Client{
		"a": &chunksClient{chunks: []llm.StreamChunk{llm.NewStreamChunk(llm.NewStreamDelta(llm.RoleAssistant, "partial")), llm.NewErrorStreamChunk(upstream)}},
		"b": newDummyClient("from b"),
	}}
	res, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "b"), nil, ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := res.ResolvedClient.ChatCompletionStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	first, second := <-ch, <-ch
	if first.Delta().Content() != "partial" || !errors.Is(second.Error(), upstream) {
		t.Fatal("stream was not forwarded intact")
	}
	if len(r.resolved) != 1 {
		t.Fatalf("unexpected fallback: %v", r.resolved)
	}
}

func TestModelFallback_ProviderErrorSurvivesResolutionFailure(t *testing.T) {
	upstream := llm.NewHTTPError(429, "overloaded")
	r := &fakeResolver{clients: map[string]llm.Client{"a": &chunksClient{chunks: []llm.StreamChunk{llm.NewErrorStreamChunk(upstream)}}}}
	res, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "missing"), nil, ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = res.ResolvedClient.ChatCompletionStream(context.Background())
	if !errors.Is(err, upstream) {
		t.Fatalf("got %v, want upstream error", err)
	}
	var httpErr *llm.HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != 429 {
		t.Fatalf("lost HTTP status: %v", err)
	}
}

func TestModelFallback_NonStreamSkipsResolutionFailure(t *testing.T) {
	upstream := errors.New("upstream 429")
	r := &fakeResolver{clients: map[string]llm.Client{"a": &errorClient{err: upstream}, "b": newDummyClient("from b")}}
	res, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "missing", "b"), nil, ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		resp, err := res.ResolvedClient.ChatCompletion(context.Background())
		if err != nil || resp.Message().Content() != "from b" {
			t.Fatalf("response = %v, error = %v", resp, err)
		}
	}
	res, err = NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "missing"), nil, ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = res.ResolvedClient.ChatCompletion(context.Background())
	if !errors.Is(err, upstream) {
		t.Fatalf("got %v, want upstream error", err)
	}
}

func TestModelFallback_StreamWaitHonorsCancellation(t *testing.T) {
	r := &fakeResolver{clients: map[string]llm.Client{"a": &waitingClient{}, "b": newDummyClient("from b")}}
	res, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "b"), nil, ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := res.ResolvedClient.ChatCompletionStream(ctx); done <- err }()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if len(r.resolved) != 1 {
		t.Fatalf("unexpected fallback: %v", r.resolved)
	}
}

func TestModelFallback_StreamWaitTimesOutWithoutUpstreamDeadline(t *testing.T) {
	primary := &cancellableWaitingClient{canceled: make(chan struct{})}
	r := &fakeResolver{clients: map[string]llm.Client{"a": primary, "b": newDummyClient("from b")}}
	executor := NewModelFallbackExecutor(r).WithFirstChunkTimeout(50 * time.Millisecond)
	res, err := executor.Forward(context.Background(), fallbackNode("a", "b"), nil, ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}

	type streamResult struct {
		stream <-chan llm.StreamChunk
		err    error
	}
	started := make(chan streamResult, 1)
	go func() {
		stream, err := res.ResolvedClient.ChatCompletionStream(context.Background())
		started <- streamResult{stream: stream, err: err}
	}()

	var result streamResult
	select {
	case result = <-started:
	case <-time.After(time.Second):
		t.Fatal("fallback did not advance after the first-chunk timeout")
	}
	if result.err != nil {
		t.Fatal(result.err)
	}
	first, ok := <-result.stream
	if !ok || first.Error() != nil || first.Delta().Content() != "from b" {
		t.Fatalf("unexpected fallback chunk: %v", first)
	}
	for range result.stream {
	}
	select {
	case <-primary.canceled:
	case <-time.After(time.Second):
		t.Fatal("timed-out candidate was not canceled")
	}
	if real, _, ok := res.ModelOutcome.UsedModel(); !ok || real != "real-b" {
		t.Fatalf("used model = %q, %v", real, ok)
	}
}

func TestModelFallback_NonPositiveFirstChunkTimeoutWaitsForCancellation(t *testing.T) {
	for _, timeout := range []time.Duration{0, -time.Second} {
		t.Run(timeout.String(), func(t *testing.T) {
			r := &fakeResolver{clients: map[string]llm.Client{"a": &waitingClient{}}}
			executor := NewModelFallbackExecutor(r).WithFirstChunkTimeout(timeout)
			res, err := executor.Forward(context.Background(), fallbackNode("a"), nil, ExecutionContext{})
			if err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { _, err := res.ResolvedClient.ChatCompletionStream(ctx); done <- err }()
			time.Sleep(20 * time.Millisecond)
			cancel()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("got %v, want context cancellation", err)
			}
		})
	}
}

func TestModelFallback_DrainsAbandonedStream(t *testing.T) {
	a := &abandonedClient{done: make(chan struct{})}
	r := &fakeResolver{clients: map[string]llm.Client{"a": a, "b": newDummyClient("from b")}}
	res, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "b"), nil, ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := res.ResolvedClient.ChatCompletionStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	select {
	case <-a.done:
	case <-time.After(2 * time.Second):
		t.Fatal("abandoned producer did not finish")
	}
}

func TestModelFallback_ConfiguredDrainTimeout(t *testing.T) {
	a := &delayedAbandonedClient{release: make(chan struct{}), stop: make(chan struct{}), sent: make(chan struct{}), done: make(chan struct{})}
	t.Cleanup(func() { close(a.stop); <-a.done })
	r := &fakeResolver{clients: map[string]llm.Client{"a": a, "b": newDummyClient("from b")}}
	res, err := NewModelFallbackExecutor(r).WithDrainTimeout(3*time.Second).Forward(context.Background(), fallbackNode("a", "b"), nil, ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := res.ResolvedClient.ChatCompletionStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	time.Sleep(1200 * time.Millisecond)
	close(a.release)
	select {
	case <-a.sent:
	case <-time.After(time.Second):
		t.Fatal("configured drain did not consume delayed chunk")
	}
}

func TestModelFallback_ConfiguredDrainTimeoutStopsWaiting(t *testing.T) {
	a := &delayedAbandonedClient{release: make(chan struct{}), stop: make(chan struct{}), sent: make(chan struct{}), done: make(chan struct{})}
	t.Cleanup(func() { close(a.stop); <-a.done })
	r := &fakeResolver{clients: map[string]llm.Client{"a": a, "b": newDummyClient("from b")}}
	res, err := NewModelFallbackExecutor(r).WithDrainTimeout(50*time.Millisecond).Forward(context.Background(), fallbackNode("a", "b"), nil, ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := res.ResolvedClient.ChatCompletionStream(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	time.Sleep(200 * time.Millisecond)
	close(a.release)
	select {
	case <-a.sent:
		t.Fatal("drain consumed a chunk after its configured timeout")
	case <-time.After(200 * time.Millisecond):
	}
}

// A store failure while resolving an admitted candidate is not a refusal of
// the name: the node reports it as the technical error it is instead of
// answering the gateway's 429.
func TestModelFallback_StoreFailureWhileResolvingIsNotARefusal(t *testing.T) {
	storeErr := errors.New("database is down")
	r := &fakeResolver{
		clients:  map[string]llm.Client{"c": newDummyClient("from c")},
		failures: map[string]error{"missing": storeErr},
	}
	adm := admissionFunc(func(name string) *genaiProxy.ProxyResponse {
		if name == "a" {
			return &genaiProxy.ProxyResponse{StatusCode: 429, Body: map[string]any{"error": "refused a"}}
		}
		return nil
	})
	_, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "missing", "c"), nil, ExecutionContext{Admission: adm})
	if err == nil {
		t.Fatal("expected the store failure to be reported")
	}
	if !errors.Is(err, storeErr) {
		t.Errorf("expected the store error to be wrapped, got %v", err)
	}
	var refusal *ModelRefusalError
	if errors.As(err, &refusal) {
		t.Errorf("a store failure must not be answered as a model refusal")
	}
}

// The same holds for the primary candidate: a store failure resolving it is
// reported as such, not as the refusal of the first candidate.
func TestModelFallback_StoreFailureOnPrimaryIsNotARefusal(t *testing.T) {
	storeErr := errors.New("database is down")
	r := &fakeResolver{
		clients:  map[string]llm.Client{"a": newDummyClient("from a")},
		failures: map[string]error{"b": storeErr},
	}
	adm := admissionFunc(func(name string) *genaiProxy.ProxyResponse {
		if name == "a" {
			return &genaiProxy.ProxyResponse{StatusCode: 429, Body: map[string]any{"error": "refused a"}}
		}
		return nil
	})
	_, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "b"), nil, ExecutionContext{Admission: adm})
	if err == nil || !errors.Is(err, storeErr) {
		t.Fatalf("expected the store error to be reported, got %v", err)
	}
	var refusal *ModelRefusalError
	if errors.As(err, &refusal) {
		t.Errorf("a store failure must not be answered as a model refusal")
	}
}

// A candidate of another kind than conversation is a configuration mistake
// the runtime chain skips: when a later candidate resolves it is elected,
// and the wrong-kind candidate never masks it.
func TestModelFallback_WrongKindCandidateIsSkipped(t *testing.T) {
	kindErr := fmt.Errorf("model 'vectors' is a embeddings model and cannot serve a conversation: %w", model.ErrNotAConversationModel)
	r := &fakeResolver{
		clients:  map[string]llm.Client{"c": newDummyClient("from c")},
		failures: map[string]error{"vectors": kindErr},
	}
	adm := admissionFunc(func(name string) *genaiProxy.ProxyResponse {
		if name == "a" {
			return &genaiProxy.ProxyResponse{StatusCode: 429, Body: map[string]any{"error": "refused a"}}
		}
		return nil
	})
	res, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "vectors", "c"), nil, ExecutionContext{Admission: adm})
	if err != nil {
		t.Fatalf("expected the resolvable candidate to be elected, got %v", err)
	}
	if res.ResolvedModel != "real-c" {
		t.Errorf("expected model c to be elected, got %q", res.ResolvedModel)
	}
}

// When nothing resolves, a wrong-kind candidate keeps its own refusal instead
// of being answered as the budget refusal of the first candidate.
func TestModelFallback_WrongKindCandidateKeepsItsOwnRefusal(t *testing.T) {
	kindErr := fmt.Errorf("model 'vectors' is a embeddings model and cannot serve a conversation: %w", model.ErrNotAConversationModel)
	r := &fakeResolver{
		failures: map[string]error{"vectors": kindErr},
	}
	adm := admissionFunc(func(name string) *genaiProxy.ProxyResponse {
		if name == "a" {
			return &genaiProxy.ProxyResponse{StatusCode: 429, Body: map[string]any{"error": "refused a"}}
		}
		return nil
	})
	_, err := NewModelFallbackExecutor(r).Forward(context.Background(), fallbackNode("a", "vectors"), nil, ExecutionContext{Admission: adm})
	if !errors.Is(err, model.ErrNotAConversationModel) {
		t.Fatalf("expected the wrong-kind refusal, got %v", err)
	}
	var refusal *ModelRefusalError
	if errors.As(err, &refusal) {
		t.Errorf("a wrong-kind model must not be answered as a budget refusal")
	}
}

// A request cancelled during the election walk answers the cancellation, not
// the first candidate's 429, as the runtime chain already does.
func TestModelFallback_CancelledDuringElectionAnswersCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r := &cancellingResolver{cancel: cancel}
	adm := admissionFunc(func(name string) *genaiProxy.ProxyResponse {
		if name == "a" {
			return &genaiProxy.ProxyResponse{StatusCode: 429, Body: map[string]any{"error": "refused a"}}
		}
		return nil
	})
	_, err := NewModelFallbackExecutor(r).Forward(ctx, fallbackNode("a", "missing", "c"), nil, ExecutionContext{Admission: adm})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected the cancellation, got %v", err)
	}
	var refusal *ModelRefusalError
	if errors.As(err, &refusal) {
		t.Errorf("a cancelled request must not be answered as a model refusal")
	}
}

// candledResolver cancels the request while resolving a non-primary candidate
// of the election walk (cancelled name configured in cancelledName).
type cancellingResolver struct {
	cancel context.CancelFunc
}

func (r *cancellingResolver) ResolveRealModel(_ context.Context, _ model.OrgID, proxyName string) (llm.Client, string, model.LLMModelID, error) {
	if proxyName == "missing" {
		r.cancel()
	}
	return nil, "", "", fmt.Errorf("unknown model %s: %w", proxyName, model.ErrModelNotAvailable)
}
