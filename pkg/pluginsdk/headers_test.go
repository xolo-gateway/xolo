// Copyright The Xolo Authors
// SPDX-License-Identifier: Apache-2.0

package pluginsdk_test

import (
	"testing"

	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

func TestRequestHeaders(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want map[string]string
	}{
		"none":      {"", map[string]string{}},
		"invalid":   {"{", map[string]string{}},
		"not a map": {`["X-Xolo-Project"]`, map[string]string{}},
		"canonical": {`{"x-xolo-project":"p"}`, map[string]string{"X-Xolo-Project": "p"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := pluginsdk.RequestHeaders(&proto.RequestContext{HeadersJson: tc.raw})
			if len(got) != len(tc.want) {
				t.Fatalf("RequestHeaders = %v, want %v", got, tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Fatalf("RequestHeaders[%q] = %q, want %q", k, got[k], v)
				}
			}
		})
	}
	if got := pluginsdk.RequestHeaders(nil); len(got) != 0 {
		t.Fatalf("RequestHeaders(nil) = %v, want empty", got)
	}
}

func TestRequestHeader(t *testing.T) {
	ctx := &proto.RequestContext{HeadersJson: `{"X-Xolo-Project":"xolo-gateway/xolo"}`}
	if v, ok := pluginsdk.RequestHeader(ctx, "x-xolo-project"); !ok || v != "xolo-gateway/xolo" {
		t.Fatalf("RequestHeader = %q, %t", v, ok)
	}
	if _, ok := pluginsdk.RequestHeader(ctx, "Authorization"); ok {
		t.Fatal("RequestHeader found a header the host did not send")
	}
}
