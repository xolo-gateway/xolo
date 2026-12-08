package proxy

import (
	"context"
	"net/http"
	"testing"

	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/pipeline"
)

func incomingHeaders() http.Header {
	h := http.Header{}
	h.Set("Authorization", "Bearer secret")
	h.Set("Cookie", "session=secret")
	h.Set("X-Xolo-Project", "xolo-gateway/xolo")
	h.Add("X-Tag", "a")
	h.Add("X-Tag", "b")
	return h
}

func TestPluginHeaderAllowlist_Filter(t *testing.T) {
	for name, tc := range map[string]struct {
		allowlist []string
		want      map[string]string
	}{
		"empty allowlist exposes nothing": {nil, nil},
		"blank names expose nothing":      {[]string{"", "  "}, nil},
		"only allowed and present headers": {
			[]string{"X-Xolo-Project", "X-Absent"},
			map[string]string{"X-Xolo-Project": "xolo-gateway/xolo"},
		},
		"names are canonicalized": {
			[]string{" x-xolo-PROJECT ", "X-XOLO-project"},
			map[string]string{"X-Xolo-Project": "xolo-gateway/xolo"},
		},
		"repeated header joined": {
			[]string{"x-tag"},
			map[string]string{"X-Tag": "a, b"},
		},
		"credentials when explicitly allowed": {
			[]string{"authorization"},
			map[string]string{"Authorization": "Bearer secret"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := NewPluginHeaderAllowlist(tc.allowlist...).Filter(incomingHeaders())
			require.Equal(t, tc.want, got)
		})
	}
}

func TestPluginHeaderAllowlist_JSON(t *testing.T) {
	require.Equal(t, "", PluginHeaderAllowlist{}.JSON(incomingHeaders()))
	require.Equal(t, "", NewPluginHeaderAllowlist("X-Absent").JSON(incomingHeaders()))
	require.Equal(t, "", NewPluginHeaderAllowlist("X-Xolo-Project").JSON(nil))
	require.JSONEq(t, `{"X-Xolo-Project":"xolo-gateway/xolo","X-Tag":"a, b"}`,
		NewPluginHeaderAllowlist("X-Xolo-Project", "X-Tag").JSON(incomingHeaders()))
}

// Both entry points of a pipeline, a virtual model and a middleware chain,
// hand its plugins the allowed headers and those only.
func TestBuildEC_CarriesTheAllowedHeaders(t *testing.T) {
	req := &genaiProxy.ProxyRequest{
		Body:    []byte(`{"model":"m","messages":[]}`),
		Type:    genaiProxy.RequestTypeChatCompletion,
		Model:   "m",
		Headers: incomingHeaders(),
	}

	t.Run("allowlisted", func(t *testing.T) {
		adapter := newAdapterForBuildEC().WithPluginHeaderAllowlist(NewPluginHeaderAllowlist("x-xolo-project"))
		ec, err := adapter.buildEC(context.Background(), req, nil, &stubVM{id: "vm-1"})
		require.NoError(t, err)
		mw := adapter.buildMiddlewareEC(context.Background(), req, stubOrg())
		for name, got := range map[string]pipeline.ExecutionContext{"virtual model": ec, "middleware": mw} {
			require.JSONEq(t, `{"X-Xolo-Project":"xolo-gateway/xolo"}`, got.HeadersJSON, name)
		}
	})

	t.Run("no allowlist", func(t *testing.T) {
		adapter := newAdapterForBuildEC()
		ec, err := adapter.buildEC(context.Background(), req, nil, &stubVM{id: "vm-1"})
		require.NoError(t, err)
		require.Empty(t, ec.HeadersJSON)
		require.Empty(t, adapter.buildMiddlewareEC(context.Background(), req, stubOrg()).HeadersJSON)
	})
}
