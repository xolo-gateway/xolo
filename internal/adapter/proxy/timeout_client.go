package proxy

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/bornholm/genai/llm"
	"github.com/pkg/errors"
)

// errUpstreamTimeout is the cancellation cause set when the watchdog fires,
// which tells a context error apart from a client that went away. It says it
// is a timeout, so that the traces and the request logs, which sort errors
// through pipeline.ClassifyError, record it as one rather than as the 504 the
// client receives.
var errUpstreamTimeout error = upstreamTimeoutError{}

type upstreamTimeoutError struct{}

func (upstreamTimeoutError) Error() string { return "upstream timeout" }
func (upstreamTimeoutError) Timeout() bool { return true }

// timeoutClient bounds the time spent waiting on the upstream provider.
//
// A plain completion, an embeddings or a transcription call gets a deadline on
// its whole duration. A streamed completion gets a watchdog instead: it fires
// when the first chunk, or the next one, takes longer than the timeout, so a
// long answer that keeps flowing is never cut. Either way the caller receives
// an llm.HTTPError with status 504 that the proxy turns into an explicit
// gateway timeout, rather than letting the reverse proxy in front of Xolo cut
// the connection with an opaque error.
//
// It is meant to be the outermost wrapper of the client chain: the timeout
// then bounds the whole call, retries included, and a timeout is never
// retried.
type timeoutClient struct {
	inner   llm.Client
	timeout time.Duration
}

// newTimeoutClient wraps inner; a zero or negative timeout returns inner
// unchanged.
func newTimeoutClient(inner llm.Client, timeout time.Duration) llm.Client {
	if timeout <= 0 {
		return inner
	}
	return &timeoutClient{inner: inner, timeout: timeout}
}

// timeoutError is the 504 the client receives. It also wraps
// errUpstreamTimeout, so that the request logs tell the gateway's own
// timeout apart from a 504 the provider answered: the provider sent nothing.
func (c *timeoutClient) timeoutError() error {
	return fmt.Errorf("%w: %w", errUpstreamTimeout,
		llm.NewHTTPError(http.StatusGatewayTimeout, fmt.Sprintf("upstream provider did not answer within %s", c.timeout)))
}

// translate replaces the context error raised by the watchdog with the 504.
// Any other error, a client cancellation included, is returned as is.
func (c *timeoutClient) translate(callCtx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(context.Cause(callCtx), errUpstreamTimeout) && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
		return c.timeoutError()
	}
	return err
}

func (c *timeoutClient) ChatCompletion(ctx context.Context, funcs ...llm.ChatCompletionOptionFunc) (llm.ChatCompletionResponse, error) {
	callCtx, cancel := context.WithTimeoutCause(ctx, c.timeout, errUpstreamTimeout)
	defer cancel()

	res, err := c.inner.ChatCompletion(callCtx, funcs...)
	if err != nil {
		return nil, c.translate(callCtx, err)
	}
	return res, nil
}

func (c *timeoutClient) ChatCompletionStream(ctx context.Context, funcs ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	return c.watch(ctx, func(callCtx context.Context) (<-chan llm.StreamChunk, error) {
		return c.inner.ChatCompletionStream(callCtx, funcs...)
	})
}

// RelayMessages implements llm.MessagesRelayClient under the same watchdog as
// a streamed completion.
func (c *timeoutClient) RelayMessages(ctx context.Context, body []byte, header http.Header) (<-chan llm.StreamChunk, error) {
	return c.watch(ctx, func(callCtx context.Context) (<-chan llm.StreamChunk, error) {
		return llm.RelayMessages(callCtx, c.inner, body, header)
	})
}

// SupportsMessagesRelay reports on the wrapped client, see
// llm.SupportsMessagesRelay.
func (c *timeoutClient) SupportsMessagesRelay() bool {
	return llm.SupportsMessagesRelay(c.inner)
}

// Decision implements llm.DecisionClient under a deadline on the whole call,
// like a plain completion.
func (c *timeoutClient) Decision(ctx context.Context, state any, questions llm.Questions, funcs ...llm.DecisionOptionFunc) (llm.DecisionResponse, error) {
	callCtx, cancel := context.WithTimeoutCause(ctx, c.timeout, errUpstreamTimeout)
	defer cancel()

	res, err := llm.Decide(callCtx, c.inner, state, questions, funcs...)
	if err != nil {
		return nil, c.translate(callCtx, err)
	}
	return res, nil
}

// SupportsDecision reports on the wrapped client, see llm.SupportsDecision.
func (c *timeoutClient) SupportsDecision() bool {
	return llm.SupportsDecision(c.inner)
}

// watch opens a stream under the watchdog described on timeoutClient.
func (c *timeoutClient) watch(ctx context.Context, open func(context.Context) (<-chan llm.StreamChunk, error)) (<-chan llm.StreamChunk, error) {
	callCtx, cancel := context.WithCancelCause(ctx)
	watchdog := time.AfterFunc(c.timeout, func() { cancel(errUpstreamTimeout) })

	stream, err := open(callCtx)
	if err != nil {
		watchdog.Stop()
		cancel(nil)
		return nil, c.translate(callCtx, err)
	}

	out := make(chan llm.StreamChunk)

	go func() {
		defer close(out)
		defer cancel(nil)
		defer watchdog.Stop()

		reported := false

		for chunk := range stream {
			watchdog.Reset(c.timeout)

			if chunkErr := chunk.Error(); chunkErr != nil {
				if translated := c.translate(callCtx, chunkErr); translated != chunkErr {
					chunk = llm.NewErrorStreamChunk(translated)
				}
				reported = true
			}

			select {
			case out <- chunk:
			case <-ctx.Done():
				return
			}
		}

		// The inner stream may close silently once its context is canceled:
		// the client must still learn why the answer stopped.
		if !reported && errors.Is(context.Cause(callCtx), errUpstreamTimeout) {
			select {
			case out <- llm.NewErrorStreamChunk(c.timeoutError()):
			case <-ctx.Done():
			}
		}
	}()

	return out, nil
}

func (c *timeoutClient) Embeddings(ctx context.Context, inputs []string, funcs ...llm.EmbeddingsOptionFunc) (llm.EmbeddingsResponse, error) {
	callCtx, cancel := context.WithTimeoutCause(ctx, c.timeout, errUpstreamTimeout)
	defer cancel()

	res, err := c.inner.Embeddings(callCtx, inputs, funcs...)
	if err != nil {
		return nil, c.translate(callCtx, err)
	}
	return res, nil
}

func (c *timeoutClient) Transcription(ctx context.Context, audio []byte, funcs ...llm.TranscriptionOptionFunc) (llm.TranscriptionResponse, error) {
	callCtx, cancel := context.WithTimeoutCause(ctx, c.timeout, errUpstreamTimeout)
	defer cancel()

	res, err := c.inner.Transcription(callCtx, audio, funcs...)
	if err != nil {
		return nil, c.translate(callCtx, err)
	}
	return res, nil
}

var (
	_ llm.Client              = (*timeoutClient)(nil)
	_ llm.MessagesRelayClient = (*timeoutClient)(nil)
)
