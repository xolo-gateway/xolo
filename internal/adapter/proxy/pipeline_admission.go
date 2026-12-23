package proxy

import (
	"context"

	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/pipeline"
)

// candidateModelResolver resolves a model name of a candidate to the model it
// designates, as the model resolver of the pipeline reads it.
type candidateModelResolver interface {
	ResolveNamedModel(ctx context.Context, orgID model.OrgID, proxyName string) (model.LLMModel, error)
}

// requestAdmission answers, for a model name a pipeline's model_fallback node
// considers, whether the gateway would accept a request served by it: the
// same quota and subscription checks XoloQuotaEnforcer and
// XoloSubscriptionEnforcer run after the pipeline, read on a copy of the
// request naming that model (#61).
//
// A candidate the gateway would refuse is dropped from the fallback chain, so
// the primary the chain picks is the first one the hooks will let through
// instead of the first of the list. When every candidate is refused, the
// model_fallback node answers the first refusal, which is the 429 a plain
// model node would have returned.
type requestAdmission struct {
	req          *genaiProxy.ProxyRequest
	quota        *XoloQuotaEnforcer
	subscription *XoloSubscriptionEnforcer
	models       candidateModelResolver
}

var _ pipeline.ModelAdmission = &requestAdmission{}

// Admit returns the refusal the gateway would answer for a request served by
// the named model, or nil when it would let it through. A model the checks
// cannot resolve, or a check that fails on its store, is admitted: the hooks
// that follow the pipeline decide, and report the error.
func (a *requestAdmission) Admit(ctx context.Context, name string) *genaiProxy.ProxyResponse {
	candidate := candidateRequest(a.req, name)
	// The enforcers read the billing mode and cost of a model by ID when they
	// have it: resolve the candidate's model so a bare name of an org pipeline
	// ("gpt") is read like the elected model, instead of being unresolvable.
	if a.models != nil {
		modelID, ok := a.candidateModelID(ctx, name)
		if !ok {
			// The name designates no model the request can reach (unknown
			// model, foreign org, personal model): resolve() will fail on it
			// and report it. Consulting the enforcers without the ID would
			// let them fall back to a same-named model of the requesting org
			// and judge the candidate on that other model's billing mode.
			return nil
		}
		candidate.Metadata[MetaModelID] = string(modelID)
	}
	if a.quota != nil {
		result, err := a.quota.Admit(ctx, candidate)
		if err == nil && result != nil && result.Response != nil {
			return result.Response
		}
	}
	if a.subscription != nil {
		result, err := a.subscription.Admit(ctx, candidate)
		if err == nil && result != nil && result.Response != nil {
			return result.Response
		}
	}
	return nil
}

// candidateModelID resolves the candidate name to the model it designates in
// the requesting organization. ok is false when the name resolves to no
// model, leaving the answer to the hooks that follow the pipeline.
func (a *requestAdmission) candidateModelID(ctx context.Context, name string) (model.LLMModelID, bool) {
	orgID := OrgIDFromMeta(a.req.Metadata)
	if orgID == "" {
		return "", false
	}
	llmModel, err := a.models.ResolveNamedModel(ctx, orgID, name)
	if err != nil || llmModel == nil {
		return "", false
	}
	return llmModel.ID(), true
}

// WithModelAdmission lets model_fallback nodes drop the candidates the
// gateway would refuse (quota, subscription cooldown) and elect the first one
// it accepts. Without it every candidate is admitted and the hooks decide on
// the first of the list, as before.
func (a *PipelineHookAdapter) WithModelAdmission(quota *XoloQuotaEnforcer, subscription *XoloSubscriptionEnforcer) *PipelineHookAdapter {
	a.quotaEnforcer = quota
	a.subscriptionEnforcer = subscription
	return a
}

// admissionFor returns the admission consulted by the model_fallback nodes of
// the forward pass of req, or nil when no enforcer is wired.
func (a *PipelineHookAdapter) admissionFor(req *genaiProxy.ProxyRequest) pipeline.ModelAdmission {
	if a.quotaEnforcer == nil && a.subscriptionEnforcer == nil {
		return nil
	}
	var models candidateModelResolver
	if a.orgModelRouter != nil {
		models = a.orgModelRouter
	}
	return &requestAdmission{req: req, quota: a.quotaEnforcer, subscription: a.subscriptionEnforcer, models: models}
}

// candidateRequest is the request as it would be if the client had asked for
// name: same identity, headers, body and metadata, with the model name
// replaced and the pipeline's model metadata cleared, since those describe
// the requested model and not this candidate.
func candidateRequest(req *genaiProxy.ProxyRequest, name string) *genaiProxy.ProxyRequest {
	c := *req
	c.Model = name
	c.Metadata = make(map[string]any, len(req.Metadata))
	for k, v := range req.Metadata {
		switch k {
		case MetaModelID, MetaResolvedModel, MetaOriginalModel:
			continue
		}
		c.Metadata[k] = v
	}
	return &c
}
