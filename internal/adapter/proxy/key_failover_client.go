package proxy

import (
	"context"
	"net/http"
	"time"

	"github.com/bornholm/genai/llm"
	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/pipeline"
)

// Request metadata naming the API key of the provider a request goes through,
// when the provider spreads its subscription plan over several keys.
const (
	// MetaProviderKey is the key the subscription enforcer chose
	// (model.ProviderKeyID).
	MetaProviderKey = "xolo.provider.key"
	// metaProviderKeyFallbacks are the other keys the request may move to when
	// the chosen one turns out exhausted upstream ([]model.ProviderKeyID).
	metaProviderKeyFallbacks = "xolo.provider.key.fallbacks"
	// metaProviderKeyClosed is why the other keys of the pool are closed to
	// the user (string), set when the chosen one is the only one left open.
	metaProviderKeyClosed = "xolo.provider.key.closed"
	// MetaProviderKeyUsed is the key the request last went through, the one its
	// usage is recorded on (model.ProviderKeyID).
	MetaProviderKeyUsed = "xolo.provider.key.used"
)

// KeyExhaustionHandler is told that an API key of a provider answered an
// upstream 429 the request then moved away from, so that the key is put in
// cooldown like one the request had ended on.
type KeyExhaustionHandler func(ctx context.Context, metadata map[string]any, key model.ProviderKeyID, header http.Header)

// KeyRefusalHandler is told that the provider refused an API key, with the
// status it answered, and that the key is held at fault, not the request:
// another key served the same request, or the status can only be about the key.
// The key is put in cooldown.
type KeyRefusalHandler func(ctx context.Context, metadata map[string]any, key model.ProviderKeyID, status int)

// keyedClient is the client of one API key.
type keyedClient struct {
	key    model.ProviderKeyID
	client llm.Client
}

// keyFailoverClient sends a request through the first key of a list and moves
// it to the next one when a key answers that its plan is exhausted, so that a
// user whose key runs out keeps being served, without an error, by another key
// with room left. A key the provider refuses, revoked or unpaid, moves the
// request too (#457). Any other error, a capacity 429 of the provider
// included, is the provider's whatever the key.
//
// A refusal can also come from the request, such as a content the provider
// does not allow: it is held against the key only once another key served the
// same request.
//
// When the only key open to the user is refused, they are told why the others
// are closed, their share used up for instance (see closedKeysError): the
// provider's refusal is about a key they know nothing of. No other key being
// there to tell the key from the request, the key is held at fault on a 401 or
// a 402 only: leaving it aside on a 403 due to the content of one request could
// close the plan to everyone.
//
// A stream moves until its first chunk: most providers open the stream before
// they send the request, and carry a refusal in the first chunk. Past it, part
// of the answer has reached the client and an error ends the request, the error
// hooks putting an exhausted key in cooldown for the next one.
type keyFailoverClient struct {
	clients  []keyedClient
	metadata map[string]any
	keyFailoverOptions
}

// keyFailoverOptions holds what is told of the keys left behind, each
// optional, and how long an abandoned stream is drained for.
type keyFailoverOptions struct {
	// closed is why the other keys of the pool are closed to the user when
	// the list holds the only one left open, empty otherwise.
	closed       string
	exhausted    KeyExhaustionHandler
	refused      KeyRefusalHandler
	drainTimeout time.Duration
}

func newKeyFailoverClient(clients []keyedClient, metadata map[string]any, opts keyFailoverOptions) llm.Client {
	if len(clients) == 1 && opts.closed == "" {
		return clients[0].client
	}
	return &keyFailoverClient{clients: clients, metadata: metadata, keyFailoverOptions: opts}
}

// try runs call on each key in turn until one answers neither an exhaustion
// nor a refusal of the key.
// Each call is recorded as an upstream attempt in the trace of the request,
// which is kept with its usage when it moved from one key to another.
func try[T any](ctx context.Context, c *keyFailoverClient, call func(llm.Client) (T, error)) (T, error) {
	var (
		res T
		err error
	)
	type refusal struct {
		key    model.ProviderKeyID
		status int
	}
	var refusals []refusal
	trace := requestTraceOf(c.metadata)
	for i, kc := range c.clients {
		c.metadata[MetaProviderKeyUsed] = kc.key
		start := time.Now()
		res, err = call(kc.client)
		// Under the span the call runs in, a fallback candidate's or the
		// model call's of a pipeline; at the top of the trace otherwise.
		span := upstreamAttemptSpan(kc.key, err)
		span.Parent = pipeline.SpanParent(ctx)
		trace.add(span, start, time.Now())
		header, exhausted := planExhaustion(err)
		status, refused := keyRefusal(err)
		if refused {
			refusals = append(refusals, refusal{kc.key, status})
		}
		last := i == len(c.clients)-1
		closed := last && refused && c.closed != ""
		if c.refused != nil {
			for _, r := range refusals {
				if err == nil || closed && r.status != http.StatusForbidden {
					c.refused(ctx, c.metadata, r.key, r.status)
				}
			}
		}
		if closed {
			return res, &closedKeysError{message: c.closed, err: err}
		}
		if !exhausted && !refused || last {
			return res, err
		}
		if refused {
			continue
		}
		if c.exhausted != nil {
			c.exhausted(ctx, c.metadata, kc.key, header)
		}
	}
	return res, err
}

// closedKeysError is the refusal of the only key open to a user whose other
// keys are closed to them. It wraps the provider's error, which the usage and
// the events record; message is what the user is told instead.
type closedKeysError struct {
	message string
	err     error
}

func (e *closedKeysError) Error() string { return e.err.Error() }

func (e *closedKeysError) Unwrap() error { return e.err }

// ClosedKeysHook answers a request that ended on a closedKeysError with why
// the keys are closed to the user. The first error hook that answers ends the
// chain, so it comes after those recording the failure.
type ClosedKeysHook struct{}

func (h *ClosedKeysHook) Name() string  { return "xolo.closed-keys" }
func (h *ClosedKeysHook) Priority() int { return 120 } // after the usage tracker (100) and the event emitter (110)

// OnError implements genaiProxy.ErrorHook.
func (h *ClosedKeysHook) OnError(_ context.Context, _ *genaiProxy.ProxyRequest, err error) (*genaiProxy.HookResult, error) {
	var closed *closedKeysError
	if !errors.As(err, &closed) {
		return nil, nil
	}
	return &genaiProxy.HookResult{Response: planExhaustedResponse(closed.message)}, nil
}

var _ genaiProxy.ErrorHook = &ClosedKeysHook{}

// planExhaustion reports whether err is an upstream 429 putting the refusal
// on the plan, with the headers that say when to come back.
func planExhaustion(err error) (http.Header, bool) {
	var httpErr *llm.HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusTooManyRequests || isUpstreamCapacityError(httpErr.Body) {
		return nil, false
	}
	return httpErr.Header, true
}

// keyRefusal reports whether err is an upstream refusal the API key can be the
// cause of, with its status: an unknown or revoked key, an unpaid
// subscription, a key without access to the model.
func keyRefusal(err error) (int, bool) {
	var httpErr *llm.HTTPError
	if !errors.As(err, &httpErr) {
		return 0, false
	}
	switch httpErr.StatusCode {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden:
		return httpErr.StatusCode, true
	}
	return 0, false
}

func (c *keyFailoverClient) ChatCompletion(ctx context.Context, funcs ...llm.ChatCompletionOptionFunc) (llm.ChatCompletionResponse, error) {
	return try(ctx, c, func(client llm.Client) (llm.ChatCompletionResponse, error) {
		return client.ChatCompletion(ctx, funcs...)
	})
}

func (c *keyFailoverClient) ChatCompletionStream(ctx context.Context, funcs ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	return try(ctx, c, func(client llm.Client) (<-chan llm.StreamChunk, error) {
		return c.openStream(ctx, client, funcs...)
	})
}

// openStream opens a stream and waits for its first chunk, returning the error
// it carries as the error of the call. The proxy waits for that chunk too
// before it answers, and treats both errors alike.
func (c *keyFailoverClient) openStream(ctx context.Context, client llm.Client, funcs ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	streamCtx, cancel := context.WithCancel(ctx)
	chunks, err := client.ChatCompletionStream(streamCtx, funcs...)
	if err != nil {
		cancel()
		return nil, err
	}
	abandon := func() {
		cancel()
		llm.DrainStream(chunks, c.drainTimeout)
	}

	var first llm.StreamChunk
	select {
	case <-ctx.Done():
		go abandon()
		return nil, errors.WithStack(ctx.Err())
	case chunk, ok := <-chunks:
		if !ok {
			cancel()
			return nil, errors.New("stream closed with no data")
		}
		first = chunk
	}
	if err := first.Error(); err != nil {
		go abandon()
		return nil, err
	}

	out := make(chan llm.StreamChunk, 1)
	out <- first
	go func() {
		defer abandon()
		defer close(out)
		for chunk := range chunks {
			if !llm.SendChunk(ctx, out, chunk) {
				return
			}
		}
	}()
	return out, nil
}

func (c *keyFailoverClient) Embeddings(ctx context.Context, inputs []string, funcs ...llm.EmbeddingsOptionFunc) (llm.EmbeddingsResponse, error) {
	return try(ctx, c, func(client llm.Client) (llm.EmbeddingsResponse, error) {
		return client.Embeddings(ctx, inputs, funcs...)
	})
}

func (c *keyFailoverClient) Transcription(ctx context.Context, audio []byte, funcs ...llm.TranscriptionOptionFunc) (llm.TranscriptionResponse, error) {
	return try(ctx, c, func(client llm.Client) (llm.TranscriptionResponse, error) {
		return client.Transcription(ctx, audio, funcs...)
	})
}

// RelayMessages implements llm.MessagesRelayClient. The relay returns a refusal
// as an error, before any chunk.
func (c *keyFailoverClient) RelayMessages(ctx context.Context, body []byte, header http.Header) (<-chan llm.StreamChunk, error) {
	return try(ctx, c, func(client llm.Client) (<-chan llm.StreamChunk, error) {
		return llm.RelayMessages(ctx, client, body, header)
	})
}

// SupportsMessagesRelay reports on the wrapped client, see
// llm.SupportsMessagesRelay. A request that may move between keys is
// translated.
func (c *keyFailoverClient) SupportsMessagesRelay() bool {
	return len(c.clients) == 1 && llm.SupportsMessagesRelay(c.clients[0].client)
}

// Decision implements llm.DecisionClient.
func (c *keyFailoverClient) Decision(ctx context.Context, state any, questions llm.Questions, funcs ...llm.DecisionOptionFunc) (llm.DecisionResponse, error) {
	return try(ctx, c, func(client llm.Client) (llm.DecisionResponse, error) {
		return llm.Decide(ctx, client, state, questions, funcs...)
	})
}

// SupportsDecision reports on the wrapped client, see llm.SupportsDecision. A
// decision does not move between keys.
func (c *keyFailoverClient) SupportsDecision() bool {
	return len(c.clients) == 1 && llm.SupportsDecision(c.clients[0].client)
}

var (
	_ llm.Client              = &keyFailoverClient{}
	_ llm.MessagesRelayClient = &keyFailoverClient{}
	_ llm.DecisionClient      = &keyFailoverClient{}
)
