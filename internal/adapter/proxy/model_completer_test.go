package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/pipeline/pipelinetest"
	"github.com/xolo-gateway/xolo/internal/plugin"
)

// A plugin calls a model outside the proxy, which gives a request its
// session: the completer must give one itself, or a gateway requiring a
// session header (OpenCode Go) refuses the call.
func TestCompleterSendsASessionHeader(t *testing.T) {
	w := newTeamsWorld(t)
	sessions := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		sessions <- r.Header.Get("X-Opencode-Session")
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write([]byte(`{"id":"c","object":"chat.completion","model":"gpt-real","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(upstream.Close)

	provider := model.NewProvider(w.org.ID(), "opencode-go", "openai", upstream.URL, w.provider.APIKey(), "USD")
	provider.SetID(w.provider.ID())
	provider.SetRequestHeaders(&model.ProviderRequestHeaders{SessionHeader: "x-opencode-session"})
	w.provider = provider

	res, err := w.adapter().Complete(w.ctx([]string{string(rbac.PermModelUseOrg)}, nil, nil), plugin.ModelCompletionRequest{
		OrgID:     w.org.ID(),
		UserID:    w.user.ID(),
		ProxyName: "gpt",
		Messages:  []plugin.ChatMessage{{Role: "user", Content: "Classify this."}},
	})
	require.NoError(t, err)
	require.Equal(t, "ok", res.Content)
	require.NotEmpty(t, <-sessions)
}

// A plugin asking the host for a completion on a virtual model whose terminal
// node is a model_fallback must be told the real model that answered, not the
// eagerly resolved primary (#361).
func TestCompleterReportsTheFallbackCandidateThatAnswered(t *testing.T) {
	w := newTeamsWorld(t)
	asked := make(chan string, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "mistral-real") {
			asked <- "mistral-real"
		} else {
			asked <- "gpt-real"
			http.Error(rw, `{"error":"primary down"}`, http.StatusInternalServerError)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write([]byte(`{"id":"c","object":"chat.completion","model":"mistral-real","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(upstream.Close)

	provider := model.NewProvider(w.org.ID(), "openai", "openai", upstream.URL, w.provider.APIKey(), "USD")
	provider.SetID(w.provider.ID())
	w.provider = provider

	vm := model.NewVirtualModel(w.org.ID(), "fallback", "")
	vm.SetGraph(pipelinetest.NewGraph().Generator("in").ModelFallback("fb", "acme/gpt", "acme/mistral").Sink("out").
		Edge("in", "request", "fb", "request").Edge("fb", "response", "out", "response").Build())
	w.vms.Add(vm)

	res, err := w.adapter().Complete(w.ctx([]string{string(rbac.PermModelUseOrg)}, nil, nil), plugin.ModelCompletionRequest{
		OrgID:     w.org.ID(),
		UserID:    w.user.ID(),
		ProxyName: "acme/fallback",
		Messages:  []plugin.ChatMessage{{Role: "user", Content: "Classify this."}},
	})
	require.NoError(t, err)
	require.Equal(t, "ok", res.Content)
	require.Equal(t, "mistral-real", res.ResolvedModel)
	require.Len(t, asked, 2, "the primary must be tried, then the fallback candidate")
	require.Equal(t, "gpt-real", <-asked)
	require.Equal(t, "mistral-real", <-asked)
}
