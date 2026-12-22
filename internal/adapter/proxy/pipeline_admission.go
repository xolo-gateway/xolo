package proxy

import (
	"context"

	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/xolo-gateway/xolo/internal/pipeline"
)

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
}

var _ pipeline.ModelAdmission = &requestAdmission{}

// Admit returns the refusal the gateway would answer for a request served by
// the named model, or nil when it would let it through. A model the checks
// cannot resolve, or a check that fails on its store, is admitted: the hooks
// that follow the pipeline decide, and report the error.
func (a *requestAdmission) Admit(ctx context.Context, name string) *genaiProxy.ProxyResponse {
	candidate := candidateRequest(a.req, name)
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
	return &requestAdmission{req: req, quota: a.quotaEnforcer, subscription: a.subscriptionEnforcer}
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
