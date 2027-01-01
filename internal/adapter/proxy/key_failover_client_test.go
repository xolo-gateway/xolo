package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/bornholm/genai/llm"
	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/crypto"
)

// stubCompletionClient answers every completion with a fixed error, or a
// response when it has none.
type stubCompletionClient struct {
	llm.Client
	err   error
	calls int
}

func (c *stubCompletionClient) ChatCompletion(context.Context, ...llm.ChatCompletionOptionFunc) (llm.ChatCompletionResponse, error) {
	c.calls++
	return nil, c.err
}

var planExhausted429 = &llm.HTTPError{StatusCode: http.StatusTooManyRequests, Body: `{"error":{"type":"rate_limit_error","message":"weekly limit reached"}}`}

func TestKeyFailoverClientMovesOffAnExhaustedKey(t *testing.T) {
	first := &stubCompletionClient{err: planExhausted429}
	second := &stubCompletionClient{}
	third := &stubCompletionClient{}
	metadata := map[string]any{}
	var exhausted []model.ProviderKeyID
	client := newKeyFailoverClient([]keyedClient{{"k1", first}, {"k2", second}, {"k3", third}}, metadata, keyFailoverOptions{exhausted: func(_ context.Context, _ map[string]any, key model.ProviderKeyID, _ http.Header) {
		exhausted = append(exhausted, key)
	}})

	_, err := client.ChatCompletion(context.Background())

	require.NoError(t, err)
	require.Equal(t, []int{1, 1, 0}, []int{first.calls, second.calls, third.calls})
	require.Equal(t, []model.ProviderKeyID{"k1"}, exhausted, "the key left behind goes in cooldown")
	require.Equal(t, model.ProviderKeyID("k2"), metadata[MetaProviderKeyUsed], "the usage is recorded on the key that answered")
}

func TestKeyFailoverClientKeepsTheKeyOnAnotherError(t *testing.T) {
	capacity := &llm.HTTPError{StatusCode: http.StatusTooManyRequests, Body: `{"error":{"type":"server_error","message":"the cell is at capacity"}}`}
	for name, upstreamErr := range map[string]error{
		"capacity 429": capacity,
		"server error": &llm.HTTPError{StatusCode: http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			first := &stubCompletionClient{err: upstreamErr}
			second := &stubCompletionClient{}
			metadata := map[string]any{}
			client := newKeyFailoverClient([]keyedClient{{"k1", first}, {"k2", second}}, metadata, keyFailoverOptions{})

			_, err := client.ChatCompletion(context.Background())

			require.ErrorIs(t, err, upstreamErr)
			require.Zero(t, second.calls, "an error that is not the plan's says nothing of the other keys")
			require.Equal(t, model.ProviderKeyID("k1"), metadata[MetaProviderKeyUsed])
		})
	}
}

func TestKeyFailoverClientReturnsTheLastExhaustion(t *testing.T) {
	first := &stubCompletionClient{err: planExhausted429}
	last := &stubCompletionClient{err: planExhausted429}
	metadata := map[string]any{}
	var exhausted []model.ProviderKeyID
	client := newKeyFailoverClient([]keyedClient{{"k1", first}, {"k2", last}}, metadata, keyFailoverOptions{exhausted: func(_ context.Context, _ map[string]any, key model.ProviderKeyID, _ http.Header) {
		exhausted = append(exhausted, key)
	}})

	_, err := client.ChatCompletion(context.Background())

	require.ErrorIs(t, err, planExhausted429)
	require.Equal(t, []model.ProviderKeyID{"k1"}, exhausted,
		"the last key's 429 reaches the error hooks, which put it in cooldown themselves")
	require.Equal(t, model.ProviderKeyID("k2"), metadata[MetaProviderKeyUsed])
}

func TestKeyFailoverClientMovesOffARefusedKey(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			first := &stubCompletionClient{err: &llm.HTTPError{StatusCode: status}}
			second := &stubCompletionClient{err: planExhausted429}
			third := &stubCompletionClient{}
			metadata := map[string]any{}
			exhausted, refused := []model.ProviderKeyID{}, map[model.ProviderKeyID]int{}
			client := newKeyFailoverClient([]keyedClient{{"k1", first}, {"k2", second}, {"k3", third}}, metadata, keyFailoverOptions{
				exhausted: func(_ context.Context, _ map[string]any, key model.ProviderKeyID, _ http.Header) {
					exhausted = append(exhausted, key)
				},
				refused: func(_ context.Context, _ map[string]any, key model.ProviderKeyID, status int) {
					refused[key] = status
				},
			})

			_, err := client.ChatCompletion(context.Background())

			require.NoError(t, err)
			require.Equal(t, map[model.ProviderKeyID]int{"k1": status}, refused)
			require.Equal(t, []model.ProviderKeyID{"k2"}, exhausted)
			require.Equal(t, model.ProviderKeyID("k3"), metadata[MetaProviderKeyUsed])
		})
	}
}

func TestKeyFailoverClientHoldsARefusalOfEveryKeyAgainstNone(t *testing.T) {
	refusal := &llm.HTTPError{StatusCode: http.StatusForbidden}
	first, second := &stubCompletionClient{err: refusal}, &stubCompletionClient{err: refusal}
	client := newKeyFailoverClient([]keyedClient{{"k1", first}, {"k2", second}}, map[string]any{}, keyFailoverOptions{
		refused: func(_ context.Context, _ map[string]any, key model.ProviderKeyID, _ int) {
			t.Errorf("%s held refused, want none: the request may be what the provider refuses", key)
		},
	})

	_, err := client.ChatCompletion(context.Background())

	require.ErrorIs(t, err, refusal)
	require.Equal(t, []int{1, 1}, []int{first.calls, second.calls})
}

// authRecorder answers a completion for one bearer token and a plan
// exhaustion for the others, and keeps the tokens it was called with.
type authRecorder struct {
	mu     sync.Mutex
	tokens []string
	serves string
}

func (r *authRecorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	r.mu.Lock()
	r.tokens = append(r.tokens, token)
	r.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if token != r.serves {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","message":"not this key"}}`))
		return
	}
	_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","model":"gpt-real","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
}

func TestOrgModelRouterGoesThroughTheChosenKey(t *testing.T) {
	upstream := &authRecorder{serves: "sk-member-2"}
	srv := httptest.NewServer(upstream)
	defer srv.Close()

	w := newTeamsWorld(t)
	useProviderAt(t, w, srv.URL+"/v1")
	member2, err := crypto.Encrypt(teamsTestSecretKey, "sk-member-2")
	require.NoError(t, err)
	w.provider.(*model.BaseProvider).SetExtraAPIKeys([]model.ProviderKey{{ID: "k2", Label: "member 2", APIKey: member2}})
	router := NewOrgModelRouter(teamsProviderStore{w: w}, teamsOrgStore{w: w}, teamsTestSecretKey)

	ctx := w.ctx([]string{string(rbac.PermModelUseOrg)}, nil, nil)
	req := w.request("acme/gpt")
	req.Metadata[MetaProviderKey] = model.ProviderKeyID("k2")
	client, _, err := router.ResolveModel(ctx, req)
	require.NoError(t, err)
	_, err = client.ChatCompletion(ctx, llm.WithMessages(llm.NewMessage(llm.RoleUser, "hi")))

	require.NoError(t, err)
	require.Equal(t, []string{"sk-member-2"}, upstream.tokens, "the request goes through the key the enforcer chose")
	require.Equal(t, model.ProviderKeyID("k2"), req.Metadata[MetaProviderKeyUsed])
}

func TestKeyFailoverClientStreams(t *testing.T) {
	delta := llm.NewStreamChunk(llm.NewStreamDelta(llm.RoleAssistant, "hi"))
	refusal := &llm.HTTPError{StatusCode: http.StatusForbidden}
	serverError := &llm.HTTPError{StatusCode: http.StatusBadGateway}
	answers := []llm.StreamChunk{delta, llm.NewCompleteStreamChunk(nil)}

	for name, tc := range map[string]struct {
		first     []llm.StreamChunk
		second    []llm.StreamChunk
		err       error
		used      model.ProviderKeyID
		exhausted []model.ProviderKeyID
		refused   []model.ProviderKeyID
	}{
		"an exhaustion in the first chunk moves the stream": {
			first: []llm.StreamChunk{llm.NewErrorStreamChunk(planExhausted429)}, second: answers,
			used: "k2", exhausted: []model.ProviderKeyID{"k1"},
		},
		"a refusal in the first chunk moves the stream": {
			first: []llm.StreamChunk{llm.NewErrorStreamChunk(refusal)}, second: answers,
			used: "k2", refused: []model.ProviderKeyID{"k1"},
		},
		"a key that fails after a refused one does not clear the request": {
			first: []llm.StreamChunk{llm.NewErrorStreamChunk(refusal)}, second: []llm.StreamChunk{llm.NewErrorStreamChunk(serverError)},
			err: serverError, used: "k2",
		},
		"another error keeps the key": {
			first: []llm.StreamChunk{llm.NewErrorStreamChunk(serverError)}, second: answers,
			err: serverError, used: "k1",
		},
		"an error past the first chunk stays in the stream": {
			first: []llm.StreamChunk{delta, llm.NewErrorStreamChunk(planExhausted429)}, second: answers,
			used: "k1",
		},
	} {
		t.Run(name, func(t *testing.T) {
			var exhausted, refused []model.ProviderKeyID
			metadata := map[string]any{}
			client := newKeyFailoverClient([]keyedClient{{"k1", &streamingStub{chunks: tc.first}}, {"k2", &streamingStub{chunks: tc.second}}}, metadata, keyFailoverOptions{
				exhausted: func(_ context.Context, _ map[string]any, key model.ProviderKeyID, _ http.Header) {
					exhausted = append(exhausted, key)
				},
				refused: func(_ context.Context, _ map[string]any, key model.ProviderKeyID, _ int) {
					refused = append(refused, key)
				},
			})

			chunks, err := client.ChatCompletionStream(context.Background())

			require.Equal(t, tc.used, metadata[MetaProviderKeyUsed])
			require.Equal(t, tc.exhausted, exhausted)
			require.Equal(t, tc.refused, refused)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			var got []llm.StreamChunk
			for chunk := range chunks {
				got = append(got, chunk)
			}
			want := tc.first
			if tc.used == "k2" {
				want = tc.second
			}
			require.Equal(t, want, got, "every chunk of the stream reaches the client, in order")
		})
	}
}

func TestOrgModelRouterMovesOffAKeyTheProviderRefuses(t *testing.T) {
	var tokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
		tokens = append(tokens, token)
		if token != "sk-member-2" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"message":"Your renewal hasn't been paid yet"}}`))
			return
		}
		body, _ := io.ReadAll(req.Body)
		if strings.Contains(string(body), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-real\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","model":"gpt-real","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer srv.Close()

	w := newTeamsWorld(t)
	useProviderAt(t, w, srv.URL+"/v1")
	member2, err := crypto.Encrypt(teamsTestSecretKey, "sk-member-2")
	require.NoError(t, err)
	w.provider.(*model.BaseProvider).SetExtraAPIKeys([]model.ProviderKey{{ID: "k2", Label: "member 2", APIKey: member2}})

	for name, call := range map[string]func(context.Context, llm.Client) error{
		"completion": func(ctx context.Context, client llm.Client) error {
			_, err := client.ChatCompletion(ctx, llm.WithMessages(llm.NewMessage(llm.RoleUser, "hi")))
			return err
		},
		"stream": func(ctx context.Context, client llm.Client) error {
			chunks, err := client.ChatCompletionStream(ctx, llm.WithMessages(llm.NewMessage(llm.RoleUser, "hi")))
			if err != nil {
				return err
			}
			for chunk := range chunks {
				if err := chunk.Error(); err != nil {
					return err
				}
			}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			tokens = nil
			refused := map[model.ProviderKeyID]int{}
			router := NewOrgModelRouter(teamsProviderStore{w: w}, teamsOrgStore{w: w}, teamsTestSecretKey,
				WithKeyRefusalHandler(func(_ context.Context, _ map[string]any, key model.ProviderKeyID, status int) {
					refused[key] = status
				}))
			ctx := w.ctx([]string{string(rbac.PermModelUseOrg)}, nil, nil)
			req := w.request("acme/gpt")
			req.Metadata[MetaProviderKey] = model.PrimaryProviderKey
			req.Metadata[metaProviderKeyFallbacks] = []model.ProviderKeyID{"k2"}
			client, _, err := router.ResolveModel(ctx, req)
			require.NoError(t, err)

			require.NoError(t, call(ctx, client))

			require.Len(t, tokens, 2, "one attempt on each key")
			require.Equal(t, "sk-member-2", tokens[1])
			require.Equal(t, map[model.ProviderKeyID]int{model.PrimaryProviderKey: http.StatusForbidden}, refused)
			require.Equal(t, model.ProviderKeyID("k2"), req.Metadata[MetaProviderKeyUsed])
		})
	}
}
