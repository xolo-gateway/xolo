// Copyright The Xolo Authors
// SPDX-License-Identifier: Apache-2.0

package pluginsdk

import (
	"encoding/json"
	"net/textproto"

	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// RequestHeaders returns the incoming request headers the instance lets
// plugins read, keyed by their canonical name ("X-Xolo-Project"). It returns
// an empty map when none is allowed or present, and when HeadersJson cannot
// be read.
//
// Look a header up by its canonical name, or through RequestHeader, which
// canonicalizes the name it is given.
func RequestHeaders(ctx *proto.RequestContext) map[string]string {
	headers := map[string]string{}
	raw := ctx.GetHeadersJson()
	if raw == "" {
		return headers
	}
	var decoded map[string]string
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		return headers
	}
	for name, value := range decoded {
		headers[textproto.CanonicalMIMEHeaderKey(name)] = value
	}
	return headers
}

// RequestHeader returns the value of an allowed request header, whatever the
// case of name, and whether the request carried it.
func RequestHeader(ctx *proto.RequestContext, name string) (string, bool) {
	value, ok := RequestHeaders(ctx)[textproto.CanonicalMIMEHeaderKey(name)]
	return value, ok
}
