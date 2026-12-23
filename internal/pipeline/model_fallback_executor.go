package pipeline

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/bornholm/genai/llm"
	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
)

// ModelFallbackExecutor handles NodeTypeModelFallback: an ordered list of real
// models where the next one is called when the previous fails. Resolution is
// eager for the elected model, so a misconfigured primary fails at pipeline
// time like a plain model node, and lazy for the others, which are only looked
// up when they are needed. When the gateway turns a candidate down before the
// call, the first admitted candidate that resolves is elected instead.
//
// Candidates are real models of the org, not virtual models: a virtual model
// carries its own pipeline, whose post-response nodes could not run from
// inside a fallback chain.
type ModelFallbackExecutor struct {
	noopBackwardExecutor
	resolver          ModelResolver
	drainTimeout      time.Duration
	firstChunkTimeout time.Duration
}

func NewModelFallbackExecutor(resolver ModelResolver) *ModelFallbackExecutor {
	return &ModelFallbackExecutor{
		resolver:     resolver,
		drainTimeout: 30 * time.Second,
	}
}

// WithDrainTimeout bounds draining abandoned streams. Zero or less means no limit.
func (e *ModelFallbackExecutor) WithDrainTimeout(timeout time.Duration) *ModelFallbackExecutor {
	e.drainTimeout = timeout
	return e
}

// WithFirstChunkTimeout bounds how long a fallback candidate may wait for its
// first stream chunk. Zero or less means no additional limit.
func (e *ModelFallbackExecutor) WithFirstChunkTimeout(timeout time.Duration) *ModelFallbackExecutor {
	e.firstChunkTimeout = timeout
	return e
}

func (e *ModelFallbackExecutor) Forward(ctx context.Context, node model.PipelineNode, inputs map[string]interface{}, ec ExecutionContext) (*ForwardResult, error) {
	var data model.ModelFallbackNodeData
	if err := decodeNodeData(node, &data); err != nil {
		return nil, errors.Wrap(err, "model_fallback node: invalid data")
	}
	candidates := make([]string, 0, len(data.Models)+1)
	// A connected model_name port is tried first, ahead of the configured list.
	if name, ok := inputs["model_name"].(string); ok && name != "" {
		candidates = append(candidates, name)
	}
	for _, m := range data.Models {
		if m != "" {
			candidates = append(candidates, m)
		}
	}
	if len(candidates) == 0 {
		return nil, errors.Errorf("model_fallback node %s: no model configured", node.ID)
	}

	orgID := model.OrgID(ec.OrgID)
	resolve := func(ctx context.Context, name string) (llm.Client, string, model.LLMModelID, error) {
		if err := ec.checkModelAccess(ctx, name); err != nil {
			return nil, "", "", err
		}
		return e.resolver.ResolveRealModel(ctx, orgID, ec.withoutTeam(name))
	}

	// Drop the candidates the gateway itself would refuse (budget exhausted,
	// plan in cooldown): the hooks after the pipeline run on the elected model
	// only, so a refused one would turn the whole request down before any call
	// instead of letting the chain fall through to the next candidate (#61).
	// The candidates admitted here are resolved eagerly, one after the other,
	// see below.
	admitted := candidates
	var firstRefusal *genaiProxy.ProxyResponse
	if ec.Admission != nil {
		admitted = make([]string, 0, len(candidates))
		for _, name := range candidates {
			refusal := ec.Admission.Admit(ctx, ec.withoutTeam(name))
			if refusal == nil {
				admitted = append(admitted, name)
				continue
			}
			if firstRefusal == nil {
				firstRefusal = refusal
			}
			slog.InfoContext(ctx, "model fallback: candidate refused by the gateway, skipping",
				slog.String("node", node.ID), slog.String("model", name))
		}
		if len(admitted) == 0 {
			// Answer the refusal of the first candidate, as if the node were a
			// plain model node: the client sees the 429 it would have seen.
			return nil, &ModelRefusalError{NodeID: node.ID, Response: firstRefusal}
		}
	}

	// Resolve the elected model eagerly: the hooks after the pipeline run on
	// it alone, so the node fails here when its primary cannot be resolved,
	// as a plain model node would. Once the gateway has turned a candidate
	// down (budget exhausted, plan in cooldown), a candidate it could not
	// judge because the name designates no model reachable from the request
	// (unknown model, foreign org, personal model, team forbidden) must not
	// take the place of a usable one further down the chain: the first that
	// resolves is elected, and when none does the node answers the refusal of
	// the first candidate the gateway turned down (#61). A store failure is
	// not such a refusal: it is reported as the technical error it is, never
	// as a 429. A model of another kind is a configuration mistake the runtime
	// chain skips, so the walk skips it too; its error is still reported when
	// nothing resolves, rather than being masked by the budget refusal.
	elected := 0
	var wrongKindErr error
	primary, realModel, modelID, resolveErr := resolve(ctx, admitted[0])
	if resolveErr != nil && firstRefusal != nil && (candidateRefusal(resolveErr) || errors.Is(resolveErr, model.ErrNotAConversationModel)) {
		for i := 1; i < len(admitted); i++ {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			c, real, id, err := resolve(ctx, admitted[i])
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				if candidateRefusal(err) {
					slog.WarnContext(ctx, "model fallback: candidate does not resolve, skipping",
						slog.String("node", node.ID), slog.String("model", admitted[i]), slog.Any("error", err))
					continue
				}
				if !errors.Is(err, model.ErrNotAConversationModel) {
					return nil, errors.Wrapf(err, "model_fallback node %s: could not resolve fallback model %q", node.ID, admitted[i])
				}
				if wrongKindErr == nil {
					wrongKindErr = err
				}
				slog.WarnContext(ctx, "model fallback: candidate holds no conversation, skipping",
					slog.String("node", node.ID), slog.String("model", admitted[i]), slog.Any("error", err))
				continue
			}
			primary, realModel, modelID, elected, resolveErr = c, real, id, i, nil
			break
		}
	}
	if resolveErr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if wrongKindErr != nil && !errors.Is(resolveErr, model.ErrNotAConversationModel) {
			return nil, errors.Wrapf(wrongKindErr, "model_fallback node %s: a fallback model holds no conversation", node.ID)
		}
		if firstRefusal != nil && candidateRefusal(resolveErr) {
			return nil, &ModelRefusalError{NodeID: node.ID, Response: firstRefusal}
		}
		return nil, errors.Wrapf(resolveErr, "model_fallback node %s: could not resolve primary model %q", node.ID, admitted[0])
	}

	fc := &fallbackClient{
		candidates:        admitted[elected:],
		resolve:           resolve,
		nodeID:            node.ID,
		drainTimeout:      e.drainTimeout,
		firstChunkTimeout: e.firstChunkTimeout,
		resolved:          map[int]*resolvedCandidate{0: {client: primary, realModel: realModel, modelID: modelID}},
	}

	return &ForwardResult{
		ResolvedClient:  fc,
		ResolvedModel:   realModel,
		ResolvedModelID: modelID,
		ModelOutcome:    fc,
		OutputValues:    map[string]interface{}{"response": ""},
	}, nil
}

// candidateRefusal reports whether err says the candidate name designates no
// model reachable from the request, as opposed to a failure to look it up or a
// model of another kind (a configuration mistake that keeps its own refusal):
// only such a refusal lets the chain move to its next candidate.
func candidateRefusal(err error) bool {
	var access *ModelAccessError
	if errors.As(err, &access) {
		return true
	}
	return errors.Is(err, model.ErrModelNotAvailable)
}

type resolvedCandidate struct {
	client    llm.Client
	realModel string
	modelID   model.LLMModelID
}

// fallbackClient tries each candidate in turn. A candidate fails when its call
// returns an error or its stream closes or errors before its first chunk.
// Cancellation is not retried. The first non-error chunk commits the stream,
// including a preamble or usage-only chunk, to avoid splicing two answers.
// The first chunk has a per-candidate timeout when configured. Once a non-error
// chunk arrives, the stream continues under the request context. Cancellation
// is not retried. Usage on an abandoned error chunk is not forwarded or
// attributed to the successful model.
type fallbackClient struct {
	candidates        []string
	resolve           func(ctx context.Context, name string) (llm.Client, string, model.LLMModelID, error)
	nodeID            string
	drainTimeout      time.Duration
	firstChunkTimeout time.Duration

	mu       sync.Mutex
	resolved map[int]*resolvedCandidate
	used     *resolvedCandidate
}

// UsedModel implements UsedModelReporter.
func (c *fallbackClient) UsedModel() (string, model.LLMModelID, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.used == nil {
		return "", "", false
	}
	return c.used.realModel, c.used.modelID, true
}

func (c *fallbackClient) candidate(ctx context.Context, i int) (*resolvedCandidate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if rc := c.resolved[i]; rc != nil {
		return rc, nil
	}
	name := c.candidates[i]
	client, realModel, modelID, err := c.resolve(ctx, name)
	if err != nil {
		return nil, errors.Wrapf(err, "resolve fallback model %q", name)
	}
	rc := &resolvedCandidate{client: client, realModel: realModel, modelID: modelID}
	c.resolved[i] = rc
	return rc, nil
}

func (c *fallbackClient) markUsed(rc *resolvedCandidate) {
	c.mu.Lock()
	c.used = rc
	c.mu.Unlock()
}

func (c *fallbackClient) ChatCompletion(ctx context.Context, funcs ...llm.ChatCompletionOptionFunc) (llm.ChatCompletionResponse, error) {
	var lastErr, resolveErr error
	for i := range c.candidates {
		if ctx.Err() != nil {
			break
		}
		candidateCtx, span := StartSpan(ctx, model.TraceSpanModelCandidate, c.candidates[i], nil)
		rc, err := c.candidate(ctx, i)
		if err != nil {
			span.EndWith(model.TraceSpanError, "unresolved")
			resolveErr = err
			if ctx.Err() != nil {
				break
			}
			slog.WarnContext(ctx, "model fallback: could not resolve candidate", slog.String("node", c.nodeID), slog.String("model", c.candidates[i]), slog.Any("error", err))
			continue
		}
		resp, err := rc.client.ChatCompletion(candidateCtx, funcs...)
		span.End(err)
		if err == nil {
			c.markUsed(rc)
			return resp, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
		slog.WarnContext(ctx, "model fallback: candidate failed, trying next",
			slog.String("model", c.candidates[i]), slog.Any("error", err))
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if lastErr == nil {
		lastErr = resolveErr
	}
	return nil, errors.Wrap(lastErr, "all fallback models failed")
}

func (c *fallbackClient) ChatCompletionStream(ctx context.Context, funcs ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	var lastErr, resolveErr error
	for i := range c.candidates {
		if ctx.Err() != nil {
			break
		}
		// The span of a streamed candidate covers the wait for its first
		// chunk: that is when the fallback commits to it or moves on.
		spanCtx, span := StartSpan(ctx, model.TraceSpanModelCandidate, c.candidates[i], nil)
		rc, err := c.candidate(ctx, i)
		if err != nil {
			span.EndWith(model.TraceSpanError, "unresolved")
			resolveErr = err
			if ctx.Err() != nil {
				break
			}
			slog.WarnContext(ctx, "model fallback: could not resolve candidate", slog.String("node", c.nodeID), slog.String("model", c.candidates[i]), slog.Any("error", err))
			continue
		}
		candidateCtx, cancel := context.WithCancel(spanCtx)
		ch, err := rc.client.ChatCompletionStream(candidateCtx, funcs...)
		if err == nil {
			var firstChunkTimer *time.Timer
			var firstChunkTimeout <-chan time.Time
			if c.firstChunkTimeout > 0 {
				firstChunkTimer = time.NewTimer(c.firstChunkTimeout)
				firstChunkTimeout = firstChunkTimer.C
			}
			select {
			case <-ctx.Done():
				cancel()
				if firstChunkTimer != nil {
					firstChunkTimer.Stop()
				}
				span.End(ctx.Err())
				go llm.DrainStream(ch, c.drainTimeout)
				return nil, ctx.Err()
			case <-firstChunkTimeout:
				cancel()
				go llm.DrainStream(ch, c.drainTimeout)
				err = errors.Wrap(context.DeadlineExceeded, "timed out waiting for first chunk")
			case first, ok := <-ch:
				if !ok {
					err = errors.New("stream closed before the first chunk")
				} else if first.Error() == nil {
					c.markUsed(rc)
					out := make(chan llm.StreamChunk, 1)
					out <- first
					go func() {
						defer close(out)
						defer func() {
							cancel()
							llm.DrainStream(ch, c.drainTimeout)
						}()
						for {
							select {
							case <-ctx.Done():
								return
							case chunk, ok := <-ch:
								if !ok || !llm.SendChunk(ctx, out, chunk) {
									return
								}
							}
						}
					}()
					if firstChunkTimer != nil {
						firstChunkTimer.Stop()
					}
					span.End(nil)
					return out, nil
				} else {
					err = first.Error()
					go llm.DrainStream(ch, c.drainTimeout)
				}
			}
			if firstChunkTimer != nil {
				firstChunkTimer.Stop()
			}
		}
		cancel()
		span.End(err)
		lastErr = err
		if ctx.Err() != nil {
			break
		}
		slog.WarnContext(ctx, "model fallback: candidate failed to start stream, trying next",
			slog.String("model", c.candidates[i]), slog.Any("error", err))
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if lastErr == nil {
		lastErr = resolveErr
	}
	return nil, errors.Wrap(lastErr, "all fallback models failed")
}

func (c *fallbackClient) Embeddings(ctx context.Context, input []string, funcs ...llm.EmbeddingsOptionFunc) (llm.EmbeddingsResponse, error) {
	rc, err := c.candidate(ctx, 0)
	if err != nil {
		return nil, err
	}
	c.markUsed(rc)
	return rc.client.Embeddings(ctx, input, funcs...)
}

func (c *fallbackClient) Transcription(ctx context.Context, audio []byte, funcs ...llm.TranscriptionOptionFunc) (llm.TranscriptionResponse, error) {
	rc, err := c.candidate(ctx, 0)
	if err != nil {
		return nil, err
	}
	c.markUsed(rc)
	return rc.client.Transcription(ctx, audio, funcs...)
}

var _ llm.Client = &fallbackClient{}
var _ UsedModelReporter = &fallbackClient{}
