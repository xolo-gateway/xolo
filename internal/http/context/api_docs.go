package context

import "context"

const keyAPIDocs contextKey = "apiDocs"

// APIDocs reports whether the instance serves the page browsing the OpenAPI
// description of its API, at /api/docs: the web UI then links to it.
func APIDocs(ctx context.Context) bool {
	enabled, _ := ctx.Value(keyAPIDocs).(bool)
	return enabled
}

func SetAPIDocs(ctx context.Context, enabled bool) context.Context {
	return context.WithValue(ctx, keyAPIDocs, enabled)
}
