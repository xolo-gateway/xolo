package proxy

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"strings"
	"time"

	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/pkg/errors"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	"github.com/xolo-gateway/xolo/internal/estimator"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/metrics"
	"github.com/xolo-gateway/xolo/internal/telemetry"
)

// XoloUsageTracker is a PostResponseHook that records one UsageRecord per
// successful proxy call with cost frozen from the model's pricing, converted
// to the organization's base currency, and an ErrorHook that records the
// calls the provider failed.
type XoloUsageTracker struct {
	usageStore           port.UsageStore
	providerStore        port.ProviderStore
	orgStore             port.OrgStore
	exchangeRateService  *service.ExchangeRateService
	failureRecordTimeout time.Duration
}

// UsageTrackerOption configures a XoloUsageTracker.
type UsageTrackerOption func(*XoloUsageTracker)

// WithFailureRecordTimeout bounds the write of a request failure, which runs
// before the error response is sent: it is how long a slow store may delay
// that response. A zero or negative timeout keeps the default.
func WithFailureRecordTimeout(timeout time.Duration) UsageTrackerOption {
	return func(t *XoloUsageTracker) {
		if timeout > 0 {
			t.failureRecordTimeout = timeout
		}
	}
}

func NewXoloUsageTracker(
	usageStore port.UsageStore,
	providerStore port.ProviderStore,
	orgStore port.OrgStore,
	exchangeRateService *service.ExchangeRateService,
	options ...UsageTrackerOption,
) *XoloUsageTracker {
	tracker := &XoloUsageTracker{
		usageStore:           usageStore,
		providerStore:        providerStore,
		orgStore:             orgStore,
		exchangeRateService:  exchangeRateService,
		failureRecordTimeout: defaultFailureRecordTimeout,
	}
	for _, option := range options {
		option(tracker)
	}
	return tracker
}

func (t *XoloUsageTracker) Name() string  { return "xolo.usage-tracker" }
func (t *XoloUsageTracker) Priority() int { return 100 }

// PostResponse implements proxy.PostResponseHook.
func (t *XoloUsageTracker) PostResponse(ctx context.Context, req *genaiProxy.ProxyRequest, res *genaiProxy.ProxyResponse) (*genaiProxy.HookResult, error) {
	if res.TokensUsed == nil || req.UserID == "" {
		return nil, nil
	}

	PopulateMetaFromContext(ctx, req.Metadata)

	orgID := OrgIDFromMeta(req.Metadata)
	if orgID == "" {
		return nil, nil
	}

	modelID := ModelIDFromMeta(req.Metadata)
	if modelID == "" {
		return nil, nil
	}

	// Get original and resolved model names from metadata.
	originalModel := req.Model
	resolvedModel := req.Model
	if v, ok := req.Metadata[MetaOriginalModel].(string); ok && v != "" {
		originalModel = v
	}
	if v, ok := req.Metadata[MetaResolvedModel].(string); ok && v != "" {
		resolvedModel = v
	}

	authTokenID := AuthTokenIDFromMeta(req.Metadata)
	applicationID := ApplicationIDFromMeta(req.Metadata)

	llmModel, err := t.providerStore.GetLLMModelByID(ctx, modelID)
	if err != nil {
		slog.ErrorContext(ctx, "usage tracker: could not load LLM model", slog.Any("error", err), slog.String("modelID", string(modelID)))
		return nil, nil
	}

	p, err := t.providerStore.GetProviderByID(ctx, llmModel.ProviderID())
	if err != nil {
		slog.ErrorContext(ctx, "usage tracker: could not load provider", slog.Any("error", err), slog.String("providerID", string(llmModel.ProviderID())))
		return nil, nil
	}

	promptTokens := res.TokensUsed.PromptTokens
	cachedTokens := res.TokensUsed.CachedTokens
	cacheCreationTokens := res.TokensUsed.CacheCreationTokens
	completionTokens := res.TokensUsed.CompletionTokens

	status := usageStatus(ctx, res)

	// The metric counts every interruption, whatever status it maps to: the
	// cause is already a label, and the point of the counter is to make the
	// interruption rate measurable.
	if res.Interruption != nil {
		metrics.StreamInterrupted.With(prometheus.Labels{
			metrics.LabelOrg:   string(orgID),
			metrics.LabelModel: llmModel.ProxyName(),
			metrics.LabelCause: string(res.Interruption.Cause),
		}).Inc()
	}

	// An interrupted stream whose provider never published its usage leaves
	// TokensUsed at zero, which means "unknown", not "free". Recording it as
	// free would hand the customer a free request and hide the provider's own
	// bill — the loss issue #43 exists to close. The counts are estimated
	// instead, and cost_source says so.
	estimatedUsage := false
	if res.Interruption != nil && !res.Interruption.PartialUsage {
		promptTokens, completionTokens = estimateInterruptedTokens(req, res.Interruption)
		cachedTokens, cacheCreationTokens = 0, 0
		estimatedUsage = true
	}

	metrics.ChatCompletionRequests.With(prometheus.Labels{
		metrics.LabelOrg: string(orgID),
	}).Inc()

	metrics.CompletionTokens.With(prometheus.Labels{
		metrics.LabelOrg: string(orgID),
	}).Add(float64(completionTokens))

	metrics.PromptTokens.With(prometheus.Labels{
		metrics.LabelOrg: string(orgID),
	}).Add(float64(promptTokens))

	var (
		providerCost     int64
		providerCurrency string
		costSource       model.CostSource
	)
	planCovered := p.BillingMode() == model.BillingModeSubscription

	if res.TokensUsed.Cost != nil && !estimatedUsage && !zeroPlanCost(planCovered, *res.TokensUsed.Cost, promptTokens+completionTokens) {
		// Provider reported the actual billed cost (e.g. OpenRouter usage.cost).
		providerCost = int64(math.Round(*res.TokensUsed.Cost * 1_000_000))
		providerCurrency = res.TokensUsed.CostCurrency
		costSource = model.CostSourceProvider
	} else {
		// The prompt tokens include those read from the cache of the provider
		// and those written to it, each billed at its own rate.
		nonCachedPrompt := max(promptTokens-cachedTokens-cacheCreationTokens, 0)
		providerCost = (int64(nonCachedPrompt) * llmModel.PromptCostPer1KTokens() / 1000) +
			(int64(cachedTokens) * llmModel.CachedPromptCostPer1KTokens() / 1000) +
			(int64(cacheCreationTokens) * llmModel.CacheWritePromptCostPer1KTokens() / 1000) +
			(int64(completionTokens) * llmModel.CompletionCostPer1KTokens() / 1000)
		providerCurrency = p.Currency()
		costSource = model.CostSourceComputed
		if estimatedUsage {
			costSource = model.CostSourceEstimated
		}
	}

	recordCost := providerCost
	recordCurrency := providerCurrency

	// Convert to org's base currency
	org, err := t.orgStore.GetOrgByID(ctx, orgID)
	if err != nil {
		slog.WarnContext(ctx, "usage tracker: could not load org, using provider currency", slog.Any("error", errors.WithStack(err)), slog.String("orgID", string(orgID)))
	} else {
		orgCurrency := org.Currency()
		if orgCurrency == "" {
			orgCurrency = model.DefaultCurrency
		}
		converted, convertErr := t.exchangeRateService.Convert(ctx, providerCost, providerCurrency, orgCurrency)
		if convertErr != nil {
			slog.WarnContext(ctx, "usage tracker: currency conversion failed, using provider currency", slog.Any("error", convertErr))
		} else {
			recordCost = converted
			recordCurrency = orgCurrency
		}

		// Display the org-facing model name (proxyName), not the raw name
		// forwarded to the upstream provider (llmModel.RealModel()), which is
		// what MetaResolvedModel carries after pipeline resolution.
		resolvedModel = org.Slug() + "/" + llmModel.ProxyName()
	}

	record := model.NewUsageRecord(
		model.UserID(req.UserID),
		applicationID,
		orgID,
		TeamIDFromMeta(req.Metadata),
		llmModel.ProviderID(),
		modelID,
		originalModel,
		authTokenID,
		promptTokens,
		cachedTokens,
		completionTokens,
		recordCost,
		recordCurrency,
		costSource,
		resolvedModel,
	)
	record.SetCacheCreationTokens(cacheCreationTokens)
	record.SetPlanCovered(planCovered)
	record.SetProviderCost(providerCost)
	record.SetStatus(status)
	timing := usageTiming(req.Timing)
	record.SetTiming(timing)
	record.SetFinishReason(string(res.FinishReason))
	record.SetStreamed(req.Stream)
	record.SetSessionID(req.SessionID)
	record.SetTrace(keptTrace(req))
	observeTiming(string(orgID), p.Name(), llmModel.ProxyName(), timing, completionTokens, estimatedUsage)
	// The energy is estimated once, as the request is recorded, with the
	// model it ran on as it is now: the usage pages read it from the daily
	// sums instead of estimating every request of their period again.
	if wh, co2, ok := estimator.RequestEnergy(estimator.CloudTier(p.CloudTier()), llmModel.ActiveParams(),
		llmModel.TokensPerSecLow(), llmModel.TokensPerSecHigh(), promptTokens, completionTokens); ok {
		record.SetEnergy(model.UsageEnergy{Wh: wh, CO2Grams: co2})
	}
	// The key the request went through, which a plan spread over several keys
	// is metered on. Checked against the provider: the metadata describes the
	// requested model, which a pipeline may have replaced.
	if key := usedKey(req); key != model.PrimaryProviderKey {
		if _, ok := model.ProviderKeyByID(p, key); ok {
			record.SetProviderKeyID(key)
		}
	}

	record.SetTraceID(telemetry.TraceID(ctx))
	telemetry.ExchangeFrom(ctx).Record(telemetry.Outcome{
		Operation:      operationName(req.Type),
		RequestedModel: originalModel,
		ResolvedModel:  resolvedModel,
		ProviderName:   string(model.ModelAPIType(llmModel, p)),
		InputTokens:    promptTokens,
		OutputTokens:   completionTokens,
		FinishReason:   string(res.FinishReason),
		HTTPStatus:     res.StatusCode,
		Status:         string(status),
		TenantID:       string(httpCtx.TenantID(ctx)),
		OrgID:          string(orgID),
		TeamID:         string(record.TeamID()),
		RequestID:      string(record.ID()),
		ReceivedAt:     req.Timing.ReceivedAt,
		Trace:          existingRequestTrace(req.Metadata).usageTrace(req.Timing.ReceivedAt),
	})

	if err := t.usageStore.RecordUsage(ctx, record); err != nil {
		slog.ErrorContext(ctx, "usage tracker: could not record usage", slog.Any("error", errors.WithStack(err)))
	}

	return nil, nil
}

// operationName is the GenAI operation of a request of type t.
func operationName(t genaiProxy.RequestType) string {
	if requestKind(t) == model.ModelKindEmbeddings {
		return "embeddings"
	}
	return "chat"
}

// zeroPlanCost reports whether a provider-reported cost is the zero a
// subscription provider bills a call its plan covers. That zero says nothing
// of the call's value, which is what the plan budgets meter: taking it as is
// would let the plan be consumed without its budgets ever moving. The cost is
// computed from the model's pricing instead, which stays zero for a free
// model.
func zeroPlanCost(planCovered bool, cost float64, tokens int) bool {
	return planCovered && cost == 0 && tokens > 0
}

var _ genaiProxy.PostResponseHook = &XoloUsageTracker{}

// defaultFailureRecordTimeout bounds the write of a request failure unless
// WithFailureRecordTimeout says otherwise. The error hooks run on the
// request's context, which a client hanging up cancels: the write is detached
// from it, and this keeps a stuck store from holding the handler. The write
// runs before the error response is sent, as the usage of a successful request
// does before its answer: the bound is the latency a slow store may add to it.
const defaultFailureRecordTimeout = 5 * time.Second

// OnError implements proxy.ErrorHook: it records a call the provider failed
// before answering anything, so that the request logs show the failures of a
// provider beside its answers. It never answers in the client's stead.
//
// Only a call that reached the provider is recorded here. A refusal of the
// gateway itself — a quota, an access rule, an unknown model — fails before
// the upstream call starts and says nothing of the providers; a client
// hanging up is not the provider's failure either. The refusals of a pipeline
// are recorded apart, see RecordRejection: they are the organization's own
// routing, which the request logs and the graph of a pipeline show.
func (t *XoloUsageTracker) OnError(ctx context.Context, req *genaiProxy.ProxyRequest, err error) (*genaiProxy.HookResult, error) {
	if err == nil || req.UserID == "" || req.Timing.UpstreamStartAt.IsZero() || errors.Is(err, context.Canceled) {
		return nil, nil
	}

	failure := t.newFailure(ctx, req)
	if failure == nil {
		return nil, nil
	}
	failure.HTTPStatus, failure.ErrorClass = classifyUpstreamError(err)
	t.recordFailure(ctx, req, failure)
	return nil, nil
}

// RecordRejection implements RejectionRecorder: it records a request the
// pipeline refused, a block node or a plugin rejecting it, or a
// model_fallback node whose every candidate the gateway turned down before
// the call, with its trace. It reached no provider, so it has neither
// provider nor model; status is the HTTP status the refusal was answered
// with (zero when the refusal carried none, a 429 for a fallback refused on
// budget or plan) and is kept on the record.
func (t *XoloUsageTracker) RecordRejection(ctx context.Context, req *genaiProxy.ProxyRequest, status int) {
	if req.UserID == "" {
		return
	}
	failure := t.newFailure(ctx, req)
	if failure == nil {
		return
	}
	// The refusal reached no provider, whatever model the metadata already
	// names: a plugin refusing late finds one resolved.
	failure.ErrorClass = "rejected"
	failure.HTTPStatus = status
	failure.ModelID, failure.ProviderKeyID, failure.ProviderID = "", "", ""
	t.recordFailure(ctx, req, failure)
}

var _ RejectionRecorder = &XoloUsageTracker{}

// newFailure describes the failed request req, nil when it belongs to no
// organization.
func (t *XoloUsageTracker) newFailure(ctx context.Context, req *genaiProxy.ProxyRequest) *model.RequestFailure {
	PopulateMetaFromContext(ctx, req.Metadata)
	orgID := OrgIDFromMeta(req.Metadata)
	if orgID == "" {
		return nil
	}

	failure := model.NewRequestFailure()
	failure.UserID = model.UserID(req.UserID)
	failure.ApplicationID = ApplicationIDFromMeta(req.Metadata)
	failure.OrgID = orgID
	failure.TeamID = TeamIDFromMeta(req.Metadata)
	failure.ModelID = ModelIDFromMeta(req.Metadata)
	failure.ProxyModelName = req.Model
	if v, ok := req.Metadata[MetaOriginalModel].(string); ok && v != "" {
		failure.ProxyModelName = v
	}
	failure.AuthTokenID = AuthTokenIDFromMeta(req.Metadata)
	failure.ProviderKeyID = usedKey(req)
	failure.Timing = usageTiming(req.Timing)
	failure.Streamed = req.Stream
	failure.SessionID = req.SessionID
	failure.Trace = keptTrace(req)
	return failure
}

// providerHTTPStatus is the status the provider answered for the failed
// request, zero when it answered nothing. A gateway refusal (the "rejected"
// class) never reached a provider: its 429 is the gateway's, kept on the
// failure record and the HTTP span, and must not be exported as the provider's
// status.
func providerHTTPStatus(failure *model.RequestFailure) int {
	if failure.ErrorClass == "rejected" {
		return 0
	}
	return failure.HTTPStatus
}

// recordFailure writes failure, within the failure record timeout, and hands
// it to the trace of the request.
func (t *XoloUsageTracker) recordFailure(ctx context.Context, req *genaiProxy.ProxyRequest, failure *model.RequestFailure) {
	failure.TraceID = telemetry.TraceID(ctx)
	telemetry.ExchangeFrom(ctx).Record(telemetry.Outcome{
		Operation:      operationName(req.Type),
		RequestedModel: failure.ProxyModelName,
		Status:         "failed",
		ErrorClass:     failure.ErrorClass,
		HTTPStatus:     providerHTTPStatus(failure),
		TenantID:       string(httpCtx.TenantID(ctx)),
		OrgID:          string(failure.OrgID),
		TeamID:         string(failure.TeamID),
		RequestID:      string(failure.ID),
		ReceivedAt:     req.Timing.ReceivedAt,
		Trace:          existingRequestTrace(req.Metadata).usageTrace(req.Timing.ReceivedAt),
	})

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), t.failureRecordTimeout)
	defer cancel()

	if failure.ModelID != "" {
		if llmModel, err := t.providerStore.GetLLMModelByID(writeCtx, failure.ModelID); err == nil {
			failure.ProviderID = llmModel.ProviderID()
		} else {
			slog.WarnContext(ctx, "usage tracker: could not load the LLM model of a failed request", slog.Any("error", err), slog.String("modelID", string(failure.ModelID)))
		}
	}

	if err := t.usageStore.RecordRequestFailure(writeCtx, failure); err != nil {
		slog.ErrorContext(ctx, "usage tracker: could not record a request failure", slog.Any("error", errors.WithStack(err)))
	}
}

var _ genaiProxy.ErrorHook = &XoloUsageTracker{}

// usageTiming keeps the stages of the exchange the proxy measured.
func usageTiming(timing genaiProxy.ExchangeTiming) model.UsageTiming {
	optional := func(d time.Duration, ok bool) *time.Duration {
		if !ok {
			return nil
		}
		return &d
	}
	return model.UsageTiming{
		Routing:     optional(timing.RoutingDuration()),
		FirstOutput: optional(timing.TimeToFirstOutput()),
		Upstream:    optional(timing.UpstreamDuration()),
	}
}

// keptTrace returns the trace kept with the usage record of req: only one that
// says more than the record does, the nodes of a pipeline or several upstream
// attempts. A single attempt is the record's own timing.
func keptTrace(req *genaiProxy.ProxyRequest) *model.UsageTrace {
	trace := existingRequestTrace(req.Metadata).usageTrace(req.Timing.ReceivedAt)
	if !trace.HasDetail() {
		return nil
	}
	return trace
}

// observeTiming feeds the provider latency and throughput histograms. Token
// counts the proxy estimated are left out of the throughput: they are an order
// of magnitude, and an interrupted stream would skew it.
func observeTiming(orgID, provider, modelName string, timing model.UsageTiming, completionTokens int, estimated bool) {
	labels := prometheus.Labels{
		metrics.LabelOrg:      orgID,
		metrics.LabelProvider: provider,
		metrics.LabelModel:    modelName,
	}
	if timing.FirstOutput != nil {
		metrics.ProxyTimeToFirstOutput.With(labels).Observe(timing.FirstOutput.Seconds())
	}
	if estimated {
		return
	}
	if throughput, ok := model.Throughput(timing, completionTokens); ok {
		metrics.ProxyOutputThroughput.With(labels).Observe(throughput)
	}
}

// usageStatus maps how the proxy reported the exchange ending onto the status
// stored on the record. A stream cut short still produced and delivered tokens
// the provider billed, so it is recorded like any other call; the status is
// what keeps it distinguishable afterwards.
//
// An unknown cause is recorded as interrupted rather than as a completed call:
// a cause added upstream is more likely to be another way a stream breaks than
// a new way for it to succeed, and a wrong "ok" is invisible.
func usageStatus(ctx context.Context, res *genaiProxy.ProxyResponse) model.UsageStatus {
	if res.Interruption == nil {
		return model.UsageStatusOK
	}
	switch res.Interruption.Cause {
	case genaiProxy.StreamInterruptionUpstream:
		return model.UsageStatusInterrupted
	case genaiProxy.StreamInterruptionClientGone:
		return model.UsageStatusClientGone
	case genaiProxy.StreamInterruptionWriteFailed:
		return model.UsageStatusWriteFailed
	case genaiProxy.StreamInterruptionTruncated:
		return model.UsageStatusTruncated
	default:
		slog.WarnContext(ctx, "usage tracker: unknown stream interruption cause, recording as interrupted",
			slog.String("cause", string(res.Interruption.Cause)))
		return model.UsageStatusInterrupted
	}
}

// charsPerToken is the ratio used to turn request text into a token count when
// no tokenizer is available. Tokenizers differ per model and none is shipped
// here; four characters per token is the usual rule of thumb for English prose
// and lands within a factor of two for the rest.
const charsPerToken = 4

// estimateInterruptedTokens derives token counts for a stream the provider
// never reported usage for.
//
// The prompt is whatever the client sent, and the provider charged it in full
// the moment it started generating, so it is estimated from the request text.
// The completion is only known through ChunksEmitted: an OpenAI-style stream
// carries roughly one token per content chunk, which is the closest measure of
// the volume produced that is always available.
//
// Both are approximations, and the record says so through
// model.CostSourceEstimated. Estimating beats recording a zero, which would
// assert that an answer the client received cost nothing.
func estimateInterruptedTokens(req *genaiProxy.ProxyRequest, interruption *genaiProxy.StreamInterruption) (promptTokens, completionTokens int) {
	return estimatePromptTokens(req.Body), interruption.ChunksEmitted
}

// estimatePromptTokens counts the text of the messages carried by an
// OpenAI-compatible request body. A body it cannot parse falls back to its
// whole length, which overestimates by the weight of the JSON scaffolding
// rather than reporting nothing.
func estimatePromptTokens(body []byte) int {
	if len(body) == 0 {
		return 0
	}

	var parsed struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || len(parsed.Messages) == 0 {
		return len(body) / charsPerToken
	}

	chars := 0
	for _, message := range parsed.Messages {
		chars += len(messageText(message.Content))
	}
	return chars / charsPerToken
}

// messageText extracts the text of one message content, which the OpenAI
// schema allows to be either a plain string or a list of typed parts.
func messageText(content json.RawMessage) string {
	if len(content) == 0 {
		return ""
	}

	var text string
	if err := json.Unmarshal(content, &text); err == nil {
		return text
	}

	var parts []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(content, &parts); err != nil {
		return string(content)
	}

	var builder strings.Builder
	for _, part := range parts {
		builder.WriteString(part.Text)
	}
	return builder.String()
}
