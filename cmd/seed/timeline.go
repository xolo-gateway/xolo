package main

import (
	"fmt"
	"time"

	"github.com/pkg/errors"

	gormadapter "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
)

// latencyProfile is how a provider answers: the time to its first output, and
// the pace of its generation.
type latencyProfile struct {
	firstOutputMin, firstOutputMax   time.Duration
	tokensPerSecMin, tokensPerSecMax int
}

// latencyProfiles are drawn from the published figures of each kind of
// provider, loosely: the point is a believable spread, not a benchmark.
var latencyProfiles = map[string]latencyProfile{
	"openai":    {250 * time.Millisecond, 900 * time.Millisecond, 60, 140},
	"mistral":   {200 * time.Millisecond, 700 * time.Millisecond, 80, 200},
	"anthropic": {600 * time.Millisecond, 2 * time.Second, 50, 90},
}

// between draws a duration in [min, max).
func (s *seeder) between(min, max time.Duration) time.Duration {
	return min + time.Duration(s.timelineRand.Int63n(int64(max-min)))
}

func micros(d time.Duration) *int64 {
	us := d.Microseconds()
	return &us
}

// timeline fills the timing, the finish reason, the streaming flag and the
// session of a request, the way the proxy records them, and returns its trace
// when it would keep one: the Acme guardrails middleware applies to every
// model of Acme, so their requests ran a pipeline.
func (s *seeder) timeline(record *gormadapter.UsageRecord, m llmModel, provider *gormadapter.Provider, sessions map[string]string) (*gormadapter.UsageTrace, error) {
	routing := s.between(2*time.Millisecond, 15*time.Millisecond)
	record.RoutingUs = micros(routing)

	var upstream time.Duration
	switch {
	case m.entity.Kind == string(model.ModelKindEmbeddings):
		upstream = s.between(80*time.Millisecond, 300*time.Millisecond)
	default:
		profile, ok := latencyProfiles[provider.Type]
		if !ok {
			profile = latencyProfiles["openai"]
		}
		firstOutput := s.between(profile.firstOutputMin, profile.firstOutputMax)
		pace := profile.tokensPerSecMin + s.timelineRand.Intn(profile.tokensPerSecMax-profile.tokensPerSecMin+1)
		generation := time.Duration(float64(record.CompletionTokens) / float64(pace) * float64(time.Second))
		upstream = firstOutput + generation

		// Coding agents stream; a few scripts do not.
		record.Streamed = s.timelineRand.Intn(10) < 8
		if record.Streamed {
			record.FirstOutputUs = micros(firstOutput)
		}

		switch draw := s.timelineRand.Intn(100); {
		case draw < 3:
			record.FinishReason = "length"
		case draw < 15:
			record.FinishReason = "tool_calls"
		default:
			record.FinishReason = "stop"
		}

		// One streamed answer in a hundred is cut by the client leaving.
		if record.Streamed && s.timelineRand.Intn(100) == 0 {
			record.Status = string(model.UsageStatusClientGone)
			record.FinishReason = ""
			upstream = firstOutput + generation/3
		}
	}
	record.UpstreamUs = micros(upstream)

	// The users with an API token work from coding agents, which send a
	// session: a session runs for a few requests.
	if record.AuthTokenID != "" && record.UserID != "" {
		key := record.UserID
		if sessions[key] == "" || s.timelineRand.Intn(6) == 0 {
			sessions[key] = fmt.Sprintf("sess-%s-%04d", record.UserID[len(record.UserID)-4:], s.timelineRand.Intn(10000))
		}
		record.SessionID = sessions[key]
	}

	if record.OrgID != orgAcme {
		return nil, nil
	}
	return s.seedTrace(record, routing, upstream, provider)
}

// seedTrace writes the trace of an Acme request: the guardrails middleware's
// nodes, the call to the model under its model node, and, now and then, an
// API key of the subscription refused before another one answered.
func (s *seeder) seedTrace(record *gormadapter.UsageRecord, routing, upstream time.Duration, provider *gormadapter.Provider) (*gormadapter.UsageTrace, error) {
	node := func(id, nodeType, phase string, start, duration time.Duration) model.TraceSpan {
		return model.TraceSpan{
			Kind: model.TraceSpanPipelineNode, Name: nodeType, Parent: -1,
			Start: start, Duration: duration, Status: model.TraceSpanOK,
			Attributes: map[string]string{
				"node_id": id, "node_type": nodeType, "phase": phase,
				model.TraceAttributeGraph: model.PipelineGraphRef{Kind: model.PipelineGraphMiddleware, ID: middlewareAcme}.String(),
			},
		}
	}
	spans := []model.TraceSpan{
		node("gen", string(model.NodeTypeGenerator), "forward", routing*2/5, 40*time.Microsecond),
		node("llm", string(model.NodeTypeModel), "forward", routing/2, routing/3),
	}
	call := model.TraceSpan{
		Kind: model.TraceSpanModelCall, Name: record.ResolvedModelName, Parent: 1,
		Start: routing, Duration: upstream, Status: model.TraceSpanOK,
	}
	if record.Status == string(model.UsageStatusClientGone) {
		call.Status, call.ErrorClass = model.TraceSpanError, "canceled"
	}
	spans = append(spans, call)

	if provider.BillingMode == string(model.BillingModeSubscription) && s.timelineRand.Intn(12) == 0 {
		refused := s.between(30*time.Millisecond, 90*time.Millisecond)
		spans = append(spans,
			model.TraceSpan{
				Kind: model.TraceSpanUpstreamAttempt, Name: "primary", Parent: 2,
				Start: routing, Duration: refused, Status: model.TraceSpanError,
				HTTPStatus: 429, ErrorClass: "http_429",
			},
			model.TraceSpan{
				Kind: model.TraceSpanUpstreamAttempt, Name: "key-2", Parent: 2,
				Start: routing + refused, Duration: upstream - refused, Status: model.TraceSpanOK,
			},
		)
	}

	end := routing + upstream
	spans = append(spans,
		node("llm", string(model.NodeTypeModel), "backward", end, 60*time.Microsecond),
		node("gen", string(model.NodeTypeGenerator), "backward", end+60*time.Microsecond, 20*time.Microsecond),
	)

	data, err := gormadapter.EncodeTraceSpans(spans)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return &gormadapter.UsageTrace{
		UsageRecordID: record.ID,
		OrgID:         record.OrgID,
		UserID:        record.UserID,
		CreatedAt:     record.CreatedAt,
		Spans:         data,
	}, nil
}

// failureClasses are the ways a provider fails a request, with their weight.
var failureClasses = []struct {
	status int
	class  string
	weight int
}{
	{429, "http_429", 5},
	{502, "http_502", 2},
	{503, "http_503", 2},
	{0, "timeout", 1},
}

// maybeFail records, two times in a hundred, a request to the same model that
// the provider failed before answering, just before the one that succeeded:
// the caller retried.
func (s *seeder) maybeFail(record *gormadapter.UsageRecord) *gormadapter.RequestFailure {
	if s.timelineRand.Intn(50) != 0 {
		return nil
	}
	total := 0
	for _, c := range failureClasses {
		total += c.weight
	}
	draw := s.timelineRand.Intn(total)
	class := failureClasses[0]
	for _, c := range failureClasses {
		if draw < c.weight {
			class = c
			break
		}
		draw -= c.weight
	}

	upstream := s.between(150*time.Millisecond, 1500*time.Millisecond)
	if class.class == "timeout" {
		upstream = 5 * time.Minute
	}
	s.requestFailures++
	return &gormadapter.RequestFailure{
		ID:             fmt.Sprintf("fail-%06d", s.requestFailures),
		CreatedAt:      record.CreatedAt.Add(-upstream - 2*time.Second),
		UserID:         record.UserID,
		ApplicationID:  record.ApplicationID,
		OrgID:          record.OrgID,
		ProviderID:     record.ProviderID,
		ModelID:        record.ModelID,
		ProxyModelName: record.ProxyModelName,
		AuthTokenID:    record.AuthTokenID,
		HTTPStatus:     class.status,
		ErrorClass:     class.class,
		RoutingUs:      micros(s.between(2*time.Millisecond, 15*time.Millisecond)),
		UpstreamUs:     micros(upstream),
		Streamed:       record.Streamed,
		SessionID:      record.SessionID,
	}
}
