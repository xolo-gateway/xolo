package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bornholm/genai/llm"
	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/crypto"
)

func TestKeyFailoverClientTellsWhyTheOtherKeysAreClosed(t *testing.T) {
	forbidden := &llm.HTTPError{StatusCode: http.StatusForbidden, Body: "Your renewal hasn't been paid yet"}
	unauthorized := &llm.HTTPError{StatusCode: http.StatusUnauthorized, Body: "Your renewal hasn't been paid yet"}
	serverError := &llm.HTTPError{StatusCode: http.StatusBadGateway}
	const share = "your share of the plan is used up"

	for name, tc := range map[string]struct {
		errs    []error
		closed  string
		err     error
		told    bool
		refused []model.ProviderKeyID
	}{
		"a 401 is about the key":         {errs: []error{unauthorized}, closed: share, err: unauthorized, told: true, refused: []model.ProviderKeyID{"k1"}},
		"a 403 may be about the request": {errs: []error{forbidden}, closed: share, err: forbidden, told: true},
		"the only open key serves":       {errs: []error{nil}, closed: share},
		"the only open key fails":        {errs: []error{serverError}, closed: share, err: serverError},
		"the only open key is exhausted": {errs: []error{planExhausted429}, closed: share, err: planExhausted429},
		"several open keys, all refused": {errs: []error{forbidden, forbidden}, err: forbidden},
		"a provider with a single key":   {errs: []error{forbidden}, err: forbidden},
	} {
		t.Run(name, func(t *testing.T) {
			var refused []model.ProviderKeyID
			var clients []keyedClient
			for i, err := range tc.errs {
				clients = append(clients, keyedClient{[]model.ProviderKeyID{"k1", "k2"}[i], &stubCompletionClient{err: err}})
			}
			client := newKeyFailoverClient(clients, map[string]any{}, keyFailoverOptions{
				closed: tc.closed,
				refused: func(_ context.Context, _ map[string]any, key model.ProviderKeyID, _ int) {
					refused = append(refused, key)
				},
			})

			_, err := client.ChatCompletion(context.Background())

			require.Equal(t, tc.refused, refused)
			if tc.err == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.err, "the provider's error stays readable to whoever records the failure")
			res, hookErr := (&ClosedKeysHook{}).OnError(context.Background(), &genaiProxy.ProxyRequest{}, err)
			require.NoError(t, hookErr)
			if !tc.told {
				require.Nil(t, res)
				return
			}
			require.Equal(t, http.StatusTooManyRequests, res.Response.StatusCode)
			body, _ := json.Marshal(res.Response.Body)
			require.Contains(t, string(body), share)
			require.NotContains(t, string(body), "renewal", "the provider's billing is not the user's business")
		})
	}
}

// recordingHook keeps the errors it is told of, like the usage tracker and the
// event emitter, at the priority of the last of them.
type recordingHook struct{ errs []error }

func (h *recordingHook) Name() string  { return "recording" }
func (h *recordingHook) Priority() int { return (&XoloEventEmitterHook{}).Priority() }
func (h *recordingHook) OnError(_ context.Context, _ *genaiProxy.ProxyRequest, err error) (*genaiProxy.HookResult, error) {
	h.errs = append(h.errs, err)
	return nil, nil
}

func TestClosedKeysHookAnswersAfterTheFailureIsRecorded(t *testing.T) {
	recorder := &recordingHook{}
	chain := genaiProxy.NewHookChain(&ClosedKeysHook{}, recorder)
	upstream := &llm.HTTPError{StatusCode: http.StatusForbidden}

	res, err := chain.RunOnError(context.Background(), &genaiProxy.ProxyRequest{}, &closedKeysError{message: "used up", err: upstream})

	require.NoError(t, err)
	require.NotNil(t, res)
	require.Len(t, recorder.errs, 1)
	status, _ := classifyUpstreamError(recorder.errs[0])
	require.Equal(t, http.StatusForbidden, status, "the administrator sees the provider's refusal")
}

// alice used her share of the provider's own key, and k2 is unpaid: she is told
// of her share, on the request k2 refuses as on the next ones.
func TestSharedKeyUsedUpAndTheLastOneRefused(t *testing.T) {
	f := newPoolFixture(t, 2)
	f.provider.SetExtraAPIKeys([]model.ProviderKey{{ID: "k2", Label: "member 2", APIKey: "key2"}})
	f.consume("bob", model.PrimaryProviderKey, 3_000_000)
	f.consume("alice", model.PrimaryProviderKey, 5_000_000)

	req, msg := f.check(t, "alice")
	require.Empty(t, msg)
	require.Equal(t, model.ProviderKeyID("k2"), chosenKey(t, req))
	closed, _ := req.Metadata[metaProviderKeyClosed].(string)
	require.Contains(t, closed, "fair-share")

	f.enforcer.MarkKeyRefused(context.Background(), req.Metadata, "k2", http.StatusPaymentRequired)
	_, msg = f.check(t, "alice")
	require.Equal(t, closed, msg, "the refused key is left aside, the reason stays the same")

	_, msg = f.check(t, "bob")
	require.Empty(t, msg, "bob has room left on the key that works")
}

func TestPickKeyTellsWhyTheOtherKeysAreClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		full, refused []model.ProviderKeyID
		want          string
	}{
		"every key open":                   {},
		"two keys open, one full":          {full: []model.ProviderKeyID{"k2"}},
		"two keys open, one refused":       {refused: []model.ProviderKeyID{"k2"}},
		"one key open, the others full":    {full: []model.ProviderKeyID{"k2", "k3"}, want: "quota exceeded"},
		"one key open, the others refused": {refused: []model.ProviderKeyID{"k2", "k3"}, want: "refuses its requests"},
		"a used up plan comes first":       {full: []model.ProviderKeyID{"k2"}, refused: []model.ProviderKeyID{"k3"}, want: "quota exceeded"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPoolFixture(t, 0)
			for _, key := range tc.full {
				f.consume("bob", key, 10_000_000)
			}
			for _, key := range tc.refused {
				f.state.MarkKeyRefused("org-1", f.provider.ID(), key, f.kimi.RealModel(), time.Now().Add(time.Minute))
			}

			req, msg := f.check(t, "alice")

			require.Empty(t, msg)
			closed, _ := req.Metadata[metaProviderKeyClosed].(string)
			if tc.want == "" {
				require.Empty(t, closed)
				return
			}
			require.Contains(t, closed, tc.want)
		})
	}
}

func TestOrgModelRouterTellsWhyTheOtherKeysAreClosed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"message":"Your renewal hasn't been paid yet"}}`))
	}))
	defer srv.Close()

	w := newTeamsWorld(t)
	useProviderAt(t, w, srv.URL+"/v1")
	member2, err := crypto.Encrypt(teamsTestSecretKey, "sk-member-2")
	require.NoError(t, err)
	w.provider.(*model.BaseProvider).SetExtraAPIKeys([]model.ProviderKey{{ID: "k2", Label: "member 2", APIKey: member2}})
	claude := model.NewLLMModel(w.provider.ID(), w.org.ID(), "claude", "claude-real", "", 1000, 1000)
	claude.SetAPIType("anthropic")
	w.models["claude"] = claude
	jev := model.NewLLMModel(w.provider.ID(), w.org.ID(), "jev", "jev-latest", "", 1000, 1000)
	jev.SetAPIType("typesafe")
	jev.SetKind(model.ModelKindDecision)
	w.models["jev"] = jev
	messages := llm.WithMessages(llm.NewMessage(llm.RoleUser, "hi"))

	for name, tc := range map[string]struct {
		model string
		typ   genaiProxy.RequestType
		call  func(context.Context, llm.Client) error
	}{
		"completion": {model: "acme/gpt", call: func(ctx context.Context, client llm.Client) error {
			_, err := client.ChatCompletion(ctx, messages)
			return err
		}},
		"stream": {model: "acme/gpt", call: func(ctx context.Context, client llm.Client) error {
			_, err := client.ChatCompletionStream(ctx, messages)
			return err
		}},
		"messages relay": {model: "acme/claude", call: func(ctx context.Context, client llm.Client) error {
			require.True(t, llm.SupportsMessagesRelay(client), "the request is relayed, not translated")
			_, err := llm.RelayMessages(ctx, client, []byte(`{"model":"claude","max_tokens":1,"stream":true,"messages":[{"role":"user","content":"hi"}]}`), nil)
			return err
		}},
		"decision": {model: "acme/jev", typ: genaiProxy.RequestTypeDecision, call: func(ctx context.Context, client llm.Client) error {
			require.True(t, llm.SupportsDecision(client))
			_, err := llm.Decide(ctx, client, "hi", llm.Questions{"q": llm.NoulQuestion{Instructions: "Is it a greeting?"}})
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			refused := map[model.ProviderKeyID]int{}
			router := NewOrgModelRouter(teamsProviderStore{w: w}, teamsOrgStore{w: w}, teamsTestSecretKey,
				WithKeyRefusalHandler(func(_ context.Context, _ map[string]any, key model.ProviderKeyID, status int) {
					refused[key] = status
				}))
			ctx := w.ctx([]string{string(rbac.PermModelUseOrg)}, nil, nil)
			req := w.request(tc.model)
			if tc.typ != "" {
				req.Type = tc.typ
			}
			req.Metadata[MetaProviderKey] = model.ProviderKeyID("k2")
			req.Metadata[metaProviderKeyClosed] = "your share of the plan is used up"
			client, _, err := router.ResolveModel(ctx, req)
			require.NoError(t, err)

			err = tc.call(ctx, client)

			require.Error(t, err)
			require.Empty(t, refused, "a 403 may be about the request")
			res, _ := (&ClosedKeysHook{}).OnError(ctx, req, err)
			require.NotNil(t, res)
			body, _ := json.Marshal(res.Response.Body)
			require.True(t, strings.Contains(string(body), "your share of the plan is used up"), string(body))
		})
	}
}
