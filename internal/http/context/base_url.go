package context

import (
	"context"
	"net/url"

	"github.com/pkg/errors"
)

const keyBaseURL contextKey = "baseURL"

func BaseURL(ctx context.Context) *url.URL {
	rawBaseURL, ok := ctx.Value(keyBaseURL).(string)
	if !ok {
		panic(errors.New("no base url in context"))
	}

	baseURL, err := url.Parse(rawBaseURL)
	if err != nil {
		panic(errors.WithStack(err))
	}

	return baseURL
}

func SetBaseURL(ctx context.Context, baseURL string) context.Context {
	return context.WithValue(ctx, keyBaseURL, baseURL)
}

// LookupBaseURL is BaseURL for callers that have a fallback, such as a handler
// also served outside the server that sets the base URL.
func LookupBaseURL(ctx context.Context) (*url.URL, bool) {
	rawBaseURL, ok := ctx.Value(keyBaseURL).(string)
	if !ok {
		return nil, false
	}
	baseURL, err := url.Parse(rawBaseURL)
	if err != nil {
		return nil, false
	}
	return baseURL, true
}
