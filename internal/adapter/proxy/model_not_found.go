package proxy

import (
	"net/http"

	genaiProxy "github.com/bornholm/genai/proxy"
)

// modelNotFound refuses a model the caller can not use: unknown, of another
// organization than the key's, of an inactive one, or not granted. It is a
// client error, which clients neither retry nor count as a gateway failure,
// and the answer is the same in every case, so that it tells nothing about
// the models of other organizations (#277). It names the model as the client
// sent it, team segment included, whichever hook refuses it.
func modelNotFound(req *genaiProxy.ProxyRequest) *genaiProxy.APIError {
	name := RequestedModelFromMeta(req.Metadata)
	if name == "" {
		name = req.Model
	}
	return &genaiProxy.APIError{
		StatusCode: http.StatusNotFound,
		Type:       "invalid_request_error",
		Message:    "The model `" + name + "` does not exist or you do not have access to it.",
		Code:       "model_not_found",
	}
}

// organizationRequired refuses a request whose key belongs to no
// organization: every model is one of an organization's.
func organizationRequired() *genaiProxy.APIError {
	return &genaiProxy.APIError{
		StatusCode: http.StatusForbidden,
		Type:       "permission_error",
		Message:    "This API key is not scoped to an organization: use a key of the organization the model belongs to.",
		Code:       "organization_required",
	}
}

// apiErrorResult is err as the response of a hook. Its body is the OpenAI
// error envelope, which the proxy rewrites for Anthropic clients.
func apiErrorResult(err *genaiProxy.APIError) *genaiProxy.HookResult {
	return &genaiProxy.HookResult{
		Response: &genaiProxy.ProxyResponse{
			StatusCode: err.StatusCode,
			Body:       genaiProxy.ErrorResponse{Error: *err},
		},
	}
}

// modelNotFoundResult is modelNotFound as the response of a hook.
func modelNotFoundResult(req *genaiProxy.ProxyRequest) *genaiProxy.HookResult {
	return apiErrorResult(modelNotFound(req))
}
