package proxy

import (
	"net/http/httptest"
	"testing"

	"github.com/bornholm/genai/llm"
	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
)

// These tests pin the wiring of clientForProvider: the reasoning filter
// follows the model's capability and sits above the extra fields client, so
// that the operator's ExtraBody reaches the provider whatever the filter
// removed.

func TestOrgModelRouterFiltersReasoningByModelCapability(t *testing.T) {
	upstream := &pathRecorder{}
	srv := httptest.NewServer(upstream)
	defer srv.Close()

	w := newTeamsWorld(t)
	useProviderAt(t, w, srv.URL+"/v1")

	plain := model.NewLLMModel(w.provider.ID(), w.org.ID(), "plain", "plain-real", "", 1000, 1000)
	plain.SetExtraBody(map[string]any{
		"thinking":        map[string]any{"type": "disabled"},
		"reasoning_split": true,
	})
	w.models["plain"] = plain

	thinker := model.NewLLMModel(w.provider.ID(), w.org.ID(), "thinker", "thinker-real", "", 1000, 1000)
	thinker.SetCapabilities(model.ModelCapabilities{Reasoning: true})
	w.models["thinker"] = thinker

	router := NewOrgModelRouter(teamsProviderStore{w: w}, teamsOrgStore{w: w}, teamsTestSecretKey)
	ctx := w.ctx([]string{string(rbac.PermModelUseOrg)}, nil, nil)

	for _, name := range []string{"plain", "thinker"} {
		client, _, err := router.ResolveModel(ctx, w.request("acme/"+name))
		require.NoError(t, err)
		_, _ = client.ChatCompletion(ctx, chatOptions(t, reasoningChatBody)...)
	}

	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	require.Len(t, upstream.bodies, 2)

	plainBody, thinkerBody := upstream.bodies[0], upstream.bodies[1]
	for _, field := range []string{"reasoning_effort", "reasoning", "enable_thinking"} {
		require.NotContains(t, plainBody, field, "the client's %s must not reach a model without the capability", field)
	}
	require.Equal(t, map[string]any{"type": "disabled"}, plainBody["thinking"], "the operator's thinking wins over the filter")
	require.Equal(t, true, plainBody["reasoning_split"], "the operator's ExtraBody is kept")
	require.EqualValues(t, 0.5, plainBody["top_p"], "the other parameters are kept")

	require.Equal(t, "high", thinkerBody["reasoning_effort"], "a model with the capability receives the request unchanged")
	require.Equal(t, true, thinkerBody["enable_thinking"])
}

func TestOrgModelRouterFiltersReasoningOnTheMessagesRelay(t *testing.T) {
	upstream := &pathRecorder{}
	srv := httptest.NewServer(upstream)
	defer srv.Close()

	w := newTeamsWorld(t)
	useProviderAt(t, w, srv.URL+"/v1")

	plain := model.NewLLMModel(w.provider.ID(), w.org.ID(), "plain", "plain-real", "", 1000, 1000)
	plain.SetAPIType("anthropic")
	plain.SetExtraBody(map[string]any{"thinking": map[string]any{"type": "disabled"}})
	w.models["plain"] = plain

	router := NewOrgModelRouter(teamsProviderStore{w: w}, teamsOrgStore{w: w}, teamsTestSecretKey)
	ctx := w.ctx([]string{string(rbac.PermModelUseOrg)}, nil, nil)
	client, _, err := router.ResolveModel(ctx, w.request("acme/plain"))
	require.NoError(t, err)
	require.True(t, llm.SupportsMessagesRelay(client), "an anthropic model relays Messages requests")

	body := `{"model":"plain","max_tokens":1024,"stream":true,` +
		`"thinking":{"type":"enabled","budget_tokens":512},"enable_thinking":true,` +
		`"messages":[{"role":"user","content":"hi"}]}`
	_, _ = llm.RelayMessages(ctx, client, []byte(body), nil)

	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	require.Len(t, upstream.bodies, 1)
	relayed := upstream.bodies[0]
	require.NotContains(t, relayed, "enable_thinking", "the client's instruction must not reach a model without the capability")
	require.Equal(t, map[string]any{"type": "disabled"}, relayed["thinking"], "the operator's thinking wins over the filter")
	require.EqualValues(t, 1024, relayed["max_tokens"], "the other fields are kept")
}
