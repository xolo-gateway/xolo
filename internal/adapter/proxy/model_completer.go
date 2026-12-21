package proxy

import (
	"context"
	"strings"

	"github.com/bornholm/genai/llm"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/pipeline"
	"github.com/xolo-gateway/xolo/internal/plugin"
)

// Complete implements plugin.ModelCompleter: it resolves the requested model
// for the org (real or virtual, with the same recursion a model node applies)
// and runs a single non-streaming chat completion.
//
// The call is made on behalf of a plugin, outside of the proxied request's
// hook chain: it is therefore neither quota-checked nor recorded as usage.
// Callers should point it at cheap models. The model is held to req.Access,
// the access of the request the plugin serves, as a model node picking a name
// at run time is.
func (a *PipelineHookAdapter) Complete(ctx context.Context, req plugin.ModelCompletionRequest) (*plugin.ModelCompletionResult, error) {
	if a.modelExecutor == nil {
		return nil, errors.New("model executor not configured")
	}

	// A model held to the access of a request is resolved with that request's
	// values, its tenant included, and the slug of its organization: the
	// access check reads a qualified name that way, and the resolution must
	// read it the same way, or a name it let through as another
	// organization's would resolve in the request's own.
	var orgSlug string
	if req.Access != nil {
		ctx = pipeline.WithRequestValues(ctx, req.Access)
		org, err := a.orgStore.GetOrgByID(ctx, req.OrgID)
		if err != nil {
			return nil, errors.Wrapf(err, "resolve model %q", req.ProxyName)
		}
		orgSlug = org.Slug()
	}

	// No HTTP request reaches the gateway here: the plugins of a virtual
	// model resolved below get no request header (HeadersJSON stays empty).
	ec := pipeline.ExecutionContext{
		SecretScopeID:   string(req.OrgID),
		OrgID:           string(req.OrgID),
		OrgSlug:         orgSlug,
		UserID:          string(req.UserID),
		Access:          req.Access,
		VisitedVMs:      map[model.VirtualModelID]struct{}{},
		PersonalVMStore: a.personalVMStore,
	}

	client, realModel, outcome, err := a.modelExecutor.ResolveClient(ctx, req.ProxyName, ec)
	if err != nil {
		return nil, errors.Wrapf(err, "resolve model %q", req.ProxyName)
	}

	messages := make([]llm.Message, 0, len(req.Messages))
	for _, m := range req.Messages {
		messages = append(messages, llm.NewMessage(llm.Role(strings.ToLower(m.Role)), m.Content))
	}

	opts := []llm.ChatCompletionOptionFunc{llm.WithMessages(messages...)}
	if req.Temperature != nil {
		opts = append(opts, llm.WithTemperature(*req.Temperature))
	}
	if req.MaxTokens != nil {
		opts = append(opts, llm.WithMaxCompletionTokens(*req.MaxTokens))
	}
	if req.JSONResponse {
		opts = append(opts, llm.WithResponseFormat(llm.ResponseFormatJSON))
	}
	// The call runs outside the proxy, which gives a request its session: a
	// gateway such as OpenCode Go refuses a request without one.
	opts = append(opts, llm.WithSessionID(conversationSessionID(string(req.UserID), string(req.OrgID), "", opts)))

	resp, err := client.ChatCompletion(ctx, opts...)
	if err != nil {
		return nil, errors.Wrapf(err, "chat completion on %q", req.ProxyName)
	}

	// A fallback chain answers with a candidate other than the eagerly
	// resolved one: report the model that actually answered (#361).
	if outcome != nil {
		if used, _, ok := outcome.UsedModel(); ok && used != "" {
			realModel = used
		}
	}

	res := &plugin.ModelCompletionResult{ResolvedModel: realModel}
	if msg := resp.Message(); msg != nil {
		res.Content = msg.Content()
	}
	if usage := resp.Usage(); usage != nil {
		res.PromptTokens = usage.PromptTokens()
		res.CompletionTokens = usage.CompletionTokens()
	}
	return res, nil
}

var _ plugin.ModelCompleter = &PipelineHookAdapter{}
