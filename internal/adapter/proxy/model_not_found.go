package proxy

import (
	"net/http"

	genaiProxy "github.com/bornholm/genai/proxy"
)

// modelNotFound refuses a model the caller can not use: unknown, of another
// organization, of an inactive one, or not granted. It is a client error,
// which clients neither retry nor count as a gateway failure, and the answer
// is the same in every case, so that it tells nothing about the models of
// other organizations (#277).
func modelNotFound(name string) *genaiProxy.APIError {
	return &genaiProxy.APIError{
		StatusCode: http.StatusNotFound,
		Type:       "invalid_request_error",
		Message:    "The model `" + name + "` does not exist or you do not have access to it.",
		Code:       "model_not_found",
	}
}

// modelNotFoundResult is modelNotFound as the response of a hook. Its body is
// the OpenAI error envelope, which the proxy rewrites for Anthropic clients.
func modelNotFoundResult(name string) *genaiProxy.HookResult {
	err := modelNotFound(name)
	return &genaiProxy.HookResult{
		Response: &genaiProxy.ProxyResponse{
			StatusCode: err.StatusCode,
			Body:       genaiProxy.ErrorResponse{Error: *err},
		},
	}
}
