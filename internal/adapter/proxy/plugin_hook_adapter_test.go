package proxy

import (
	"context"
	"testing"
	"time"

	"github.com/bornholm/genai/llm"
	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/pipeline"
)

func TestApplyModifiedMessages_OpenAI(t *testing.T) {
	ec := pipeline.ExecutionContext{
		MessagesJSON: `[{"role":"user","content":"hi"}]`,
	}
	forwardExec := &pipeline.ForwardExecution{
		FinalMessagesJSON: `[{"role":"system","content":"injected"},{"role":"user","content":"hi"}]`,
	}
	req := &genaiProxy.ProxyRequest{Type: genaiProxy.RequestTypeChatCompletion}

	require.NoError(t, applyModifiedMessages(context.Background(), req, ec, forwardExec))

	if len(req.ChatOptions) != 1 {
		t.Fatalf("expected ChatOptions to be appended, got %d", len(req.ChatOptions))
	}

	opts := llm.NewChatCompletionOptions(req.ChatOptions...)
	if len(opts.Messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(opts.Messages))
	}
	if opts.Messages[0].Role() != llm.RoleSystem {
		t.Errorf("first message role = %q, want system", opts.Messages[0].Role())
	}
	if opts.Messages[0].Content() != "injected" {
		t.Errorf("first message content = %q, want injected", opts.Messages[0].Content())
	}
}

func TestApplyModifiedMessages_Anthropic(t *testing.T) {
	ec := pipeline.ExecutionContext{
		MessagesJSON: `[{"role":"user","content":"hi"}]`,
	}
	forwardExec := &pipeline.ForwardExecution{
		FinalMessagesJSON: `[{"role":"system","content":"injected"},{"role":"user","content":"hi"}]`,
	}
	req := &genaiProxy.ProxyRequest{
		Type: genaiProxy.RequestTypeMessage,
		Body: []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`),
	}

	require.NoError(t, applyModifiedMessages(context.Background(), req, ec, forwardExec))

	opts := llm.NewChatCompletionOptions(req.ChatOptions...)
	if len(opts.Messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(opts.Messages))
	}
	if opts.Messages[0].Role() != llm.RoleSystem {
		t.Errorf("first message role = %q, want system", opts.Messages[0].Role())
	}
}

func TestApplyModifiedMessages_NoChange(t *testing.T) {
	ec := pipeline.ExecutionContext{
		MessagesJSON: `[{"role":"user","content":"hi"}]`,
	}
	forwardExec := &pipeline.ForwardExecution{
		FinalMessagesJSON: ec.MessagesJSON,
	}
	req := &genaiProxy.ProxyRequest{Type: genaiProxy.RequestTypeChatCompletion}

	require.NoError(t, applyModifiedMessages(context.Background(), req, ec, forwardExec))

	if len(req.ChatOptions) != 0 {
		t.Errorf("expected no ChatOptions appended, got %d", len(req.ChatOptions))
	}
}

// Messages a node produced that the proxy cannot convert must fail the
// request, leaving it as the client sent it: carried over silently, it would
// go upstream without the pipeline's rewrite (#285).
func TestApplyModifiedMessages_ConversionError(t *testing.T) {
	for name, tc := range map[string]struct {
		reqType genaiProxy.RequestType
		final   string
	}{
		"chat completion, not json":     {genaiProxy.RequestTypeChatCompletion, `not json`},
		"chat completion, not an array": {genaiProxy.RequestTypeChatCompletion, `"PERSON_1"`},
		"chat completion, bad item":     {genaiProxy.RequestTypeChatCompletion, `[42]`},
		"messages, not json":            {genaiProxy.RequestTypeMessage, `not json`},
		"messages, not an array":        {genaiProxy.RequestTypeMessage, `"PERSON_1"`},
		"messages, bad item":            {genaiProxy.RequestTypeMessage, `[{"role":"user","content":"PERSON_1"},42]`},
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"model":"m","messages":[{"role":"user","content":"Jean"}]}`
			ec := pipeline.ExecutionContext{MessagesJSON: `[{"role":"user","content":"Jean"}]`}
			forwardExec := &pipeline.ForwardExecution{FinalMessagesJSON: tc.final}
			req := &genaiProxy.ProxyRequest{Type: tc.reqType, Body: []byte(body)}

			require.Error(t, applyModifiedMessages(context.Background(), req, ec, forwardExec))
			require.Empty(t, req.ChatOptions)
			require.Equal(t, body, string(req.Body))
		})
	}
}

// On the Messages route the client's system prompt reaches the pipeline as the
// leading system message (see TestBuildEC_FoldsTheMessagesSystemPrompt): the
// leading system messages the pipeline returns are the whole system prompt,
// the body's own field is not added back (#33, #114).
func TestApplyModifiedMessages_AnthropicSystemComesFromThePipeline(t *testing.T) {
	ec := pipeline.ExecutionContext{
		MessagesJSON: `[{"role":"system","content":"client policy"},{"role":"user","content":"hi"}]`,
	}
	forwardExec := &pipeline.ForwardExecution{
		FinalMessagesJSON: `[{"role":"system","content":"configured"},{"role":"user","content":"hi"}]`,
	}
	req := &genaiProxy.ProxyRequest{
		Type: genaiProxy.RequestTypeMessage,
		Body: []byte(`{"model":"m","system":"client policy","messages":[{"role":"user","content":"hi"}]}`),
	}

	require.NoError(t, applyModifiedMessages(context.Background(), req, ec, forwardExec))

	opts := llm.NewChatCompletionOptions(req.ChatOptions...)
	require.Len(t, opts.Messages, 2)
	require.Equal(t, llm.RoleSystem, opts.Messages[0].Role())
	require.Equal(t, "configured", opts.Messages[0].Content())
	require.Equal(t, llm.RoleUser, opts.Messages[1].Role())

	body := decodeBody(t, req.Body)
	require.JSONEq(t, `"configured"`, string(body["system"]))
	require.JSONEq(t, `[{"role":"user","content":"hi"}]`, string(body["messages"]))
}

func TestApplyModifiedMessages_AnthropicSystemBlocks(t *testing.T) {
	system := `[{"type":"text","text":"first"},{"type":"text","text":"second","cache_control":{"type":"ephemeral","ttl":"1h"}}]`
	ec := pipeline.ExecutionContext{
		MessagesJSON: `[{"role":"system","content":` + system + `},{"role":"user","content":"hi"}]`,
	}
	forwardExec := &pipeline.ForwardExecution{
		FinalMessagesJSON: `[{"role":"system","content":` + system + `},{"role":"user","content":"bonjour"}]`,
	}
	req := &genaiProxy.ProxyRequest{
		Type: genaiProxy.RequestTypeMessage,
		Body: []byte(`{"model":"m","system":` + system + `,"messages":[{"role":"user","content":"hi"}]}`),
	}

	require.NoError(t, applyModifiedMessages(context.Background(), req, ec, forwardExec))

	opts := llm.NewChatCompletionOptions(req.ChatOptions...)
	if len(opts.Messages) != 3 {
		t.Fatalf("messages = %d, want 3", len(opts.Messages))
	}
	if opts.Messages[0].Content() != "first" || opts.Messages[1].Content() != "second" {
		t.Fatalf("system blocks = (%q, %q), want (first, second)", opts.Messages[0].Content(), opts.Messages[1].Content())
	}
	if opts.Messages[0].Role() != llm.RoleSystem || opts.Messages[1].Role() != llm.RoleSystem {
		t.Errorf("system block roles = (%q, %q), want system", opts.Messages[0].Role(), opts.Messages[1].Role())
	}

	// A client that set a cache breakpoint on its system prompt keeps it.
	cached, ok := opts.Messages[1].(llm.CacheControlMessage)
	if !ok {
		t.Fatal("a system block should implement CacheControlMessage")
	}
	cc := cached.CacheControl()
	if cc == nil || cc.Type != "ephemeral" {
		t.Fatalf("cache control = %+v, want ephemeral", cc)
	}
	if cc.TTL == nil || *cc.TTL != "1h" {
		t.Errorf("cache control ttl = %v, want 1h", cc.TTL)
	}

	// And a block without one does not get invented a breakpoint.
	if first, ok := opts.Messages[0].(llm.CacheControlMessage); ok && first.CacheControl() != nil {
		t.Errorf("first block carries no cache_control, got %+v", first.CacheControl())
	}

	// The relayed body keeps the blocks as sent.
	require.JSONEq(t, system, string(decodeBody(t, req.Body)["system"]))
}

// A node that drops every system message leaves the request without one, on
// both paths.
func TestApplyModifiedMessages_AnthropicSystemDropped(t *testing.T) {
	ec := pipeline.ExecutionContext{
		MessagesJSON: `[{"role":"system","content":"client policy"},{"role":"user","content":"hi"}]`,
	}
	forwardExec := &pipeline.ForwardExecution{FinalMessagesJSON: `[{"role":"user","content":"hi"}]`}
	req := &genaiProxy.ProxyRequest{
		Type: genaiProxy.RequestTypeMessage,
		Body: []byte(`{"model":"m","system":"client policy","messages":[{"role":"user","content":"hi"}]}`),
	}

	require.NoError(t, applyModifiedMessages(context.Background(), req, ec, forwardExec))

	opts := llm.NewChatCompletionOptions(req.ChatOptions...)
	require.Len(t, opts.Messages, 1)
	require.Equal(t, llm.RoleUser, opts.Messages[0].Role())
	_, hasSystem := decodeBody(t, req.Body)["system"]
	require.False(t, hasSystem, "the relayed body must not carry the dropped prompt")
}

func TestPipelineMessages(t *testing.T) {
	for name, tc := range map[string]struct {
		reqType genaiProxy.RequestType
		body    string
		want    string
	}{
		"messages, string system": {
			genaiProxy.RequestTypeMessage,
			`{"system":"be <brief>","messages":[{"role":"user","content":"hi"}]}`,
			`[{"role":"system","content":"be <brief>"},{"role":"user","content":"hi"}]`,
		},
		"messages, system blocks": {
			genaiProxy.RequestTypeMessage,
			`{"system":[{"type":"text","text":"a","cache_control":{"type":"ephemeral"}}],"messages":[]}`,
			`[{"role":"system","content":[{"type":"text","text":"a","cache_control":{"type":"ephemeral"}}]}]`,
		},
		"messages, no system":    {genaiProxy.RequestTypeMessage, `{"messages":[{"role":"user","content":"hi"}]}`, `[{"role":"user","content":"hi"}]`},
		"messages, null system":  {genaiProxy.RequestTypeMessage, `{"system":null,"messages":[]}`, `[]`},
		"messages, empty system": {genaiProxy.RequestTypeMessage, `{"system":"","messages":[]}`, `[]`},
		"messages, no blocks":    {genaiProxy.RequestTypeMessage, `{"system":[],"messages":[]}`, `[]`},
		// Not reachable through the Messages handler, which refuses such a
		// body first: the pipeline then works on the messages alone.
		"messages, unsupported system": {genaiProxy.RequestTypeMessage, `{"system":42,"messages":[]}`, `[]`},
		// The chat completions route has no such field.
		"chat completion": {genaiProxy.RequestTypeChatCompletion, `{"system":"ignored","messages":[]}`, `[]`},
	} {
		t.Run(name, func(t *testing.T) {
			req := &genaiProxy.ProxyRequest{Type: tc.reqType, Body: []byte(tc.body)}
			messages, bodyMessages := pipelineMessages(context.Background(), req)
			require.Equal(t, tc.want, messages)
			require.Equal(t, extractMessagesJSON(req.Body), bodyMessages)
		})
	}
}

// --- Regression tests for issue #34 -----------------------------------------
//
// ExecutionContext used to declare both RequestJSON and BodyJSON carrying the
// same semantic ("the raw LLM request body"), but only BodyJSON was populated
// by buildEC / buildMiddlewareEC. The downstream consumers (generator node's
// "request" output, PreRequest plugins' Model field, script-processor's
// ctx.request) therefore read "" at runtime, while tests passed because they
// seeded RequestJSON by hand through the harness. Going through buildEC — not
// the harness — is what makes the tests below catch a future regression.

// stubVM satisfies model.VirtualModel with just an ID, which is all buildEC
// reads off it (it stores vm.ID() in VisitedVMs).
type stubVM struct {
	id model.VirtualModelID
}

func (s *stubVM) ID() model.VirtualModelID    { return s.id }
func (s *stubVM) EntityID() string            { return string(s.id) }
func (s *stubVM) OrgID() model.OrgID          { return "" }
func (s *stubVM) Name() string                { return "" }
func (s *stubVM) Description() string         { return "" }
func (s *stubVM) Graph() *model.PipelineGraph { return nil }
func (s *stubVM) CatalogOverrides() *model.CatalogOverrides { return nil }
func (s *stubVM) Published() bool             { return true }
func (s *stubVM) CreatedAt() time.Time        { return time.Time{} }
func (s *stubVM) UpdatedAt() time.Time        { return time.Time{} }

// newAdapterForBuildEC builds a PipelineHookAdapter with just enough fields
// wired for buildEC to run without touching stores (no org, no OrgID in ctx
// → no store lookups).
func newAdapterForBuildEC() *PipelineHookAdapter {
	return &PipelineHookAdapter{}
}

// stubOrg satisfies model.Organization with just an ID, which is all
// buildMiddlewareEC reads off it.
func stubOrg() model.Organization {
	return model.NewOrganization("", "stub", "Stub", "")
}

func TestBuildEC_PopulatesBodyJSON(t *testing.T) {
	adapter := newAdapterForBuildEC()

	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"temperature":0.7}`)

	ec, err := adapter.buildEC(context.Background(), &genaiProxy.ProxyRequest{
		Body:  body,
		Type:  genaiProxy.RequestTypeChatCompletion,
		Model: "m",
	}, nil, &stubVM{id: "vm-1"})
	require.NoError(t, err)

	if ec.BodyJSON != string(body) {
		t.Fatalf("BodyJSON = %q, want %q", ec.BodyJSON, string(body))
	}
}

// TestBuildEC_PopulatesBodyJSON_PersonalVMPath covers the personal-VM branch of
// buildEC: org == nil but OrgIDFromContext(ctx) != "". In production this
// happens when a personal virtual model is resolved through XoloAuthExtractor;
// buildEC then derives orgID from the token's org and tries to populate
// protoModels/protoVMs. With nil stores those stay nil, but the BodyJSON seed
// must still happen — and the branch itself must not panic.
func TestBuildEC_PopulatesBodyJSON_PersonalVMPath(t *testing.T) {
	adapter := newAdapterForBuildEC()

	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)

	ctx := context.WithValue(context.Background(), contextKeyOrgID, "org-from-token")

	ec, err := adapter.buildEC(ctx, &genaiProxy.ProxyRequest{
		Body:  body,
		Type:  genaiProxy.RequestTypeChatCompletion,
		Model: "m",
	}, nil, &stubVM{id: "vm-personal"})
	require.NoError(t, err)

	if ec.OrgID != "org-from-token" {
		t.Errorf("OrgID = %q, want %q (derived from ctx)", ec.OrgID, "org-from-token")
	}
	if ec.BodyJSON != string(body) {
		t.Fatalf("BodyJSON = %q, want %q", ec.BodyJSON, string(body))
	}
}

// Both entry points of a pipeline hand it the Messages system prompt as the
// leading message, and keep the body as the client sent it (#33).
func TestBuildEC_FoldsTheMessagesSystemPrompt(t *testing.T) {
	adapter := newAdapterForBuildEC()
	body := []byte(`{"model":"m","system":"client policy","messages":[{"role":"user","content":"hi"}]}`)
	req := &genaiProxy.ProxyRequest{Body: body, Type: genaiProxy.RequestTypeMessage, Model: "m"}

	ec, err := adapter.buildEC(context.Background(), req, nil, &stubVM{id: "vm-1"})
	require.NoError(t, err)
	mw := adapter.buildMiddlewareEC(context.Background(), req, stubOrg())

	for name, got := range map[string]pipeline.ExecutionContext{"virtual model": ec, "middleware": mw} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, `[{"role":"system","content":"client policy"},{"role":"user","content":"hi"}]`, got.MessagesJSON)
			require.Equal(t, `[{"role":"user","content":"hi"}]`, got.BodyMessagesJSON)
			require.Equal(t, string(body), got.BodyJSON)
		})
	}
}

func TestBuildMiddlewareEC_PopulatesBodyJSON(t *testing.T) {
	adapter := newAdapterForBuildEC()

	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)

	ec := adapter.buildMiddlewareEC(context.Background(), &genaiProxy.ProxyRequest{
		Body:  body,
		Type:  genaiProxy.RequestTypeChatCompletion,
		Model: "m",
	}, stubOrg())

	if ec.BodyJSON != string(body) {
		t.Fatalf("BodyJSON = %q, want %q", ec.BodyJSON, string(body))
	}
}

// Sanity check: GeneratorExecutor.Forward exposes ec.BodyJSON as the
// "request" output port — that is the value the engine seeds into the
// generator node's ValueContext and what downstream nodes receive.
func TestGeneratorExecutor_RequestPortCarriesBodyJSON(t *testing.T) {
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hello"}]}`)
	ec := pipeline.ExecutionContext{BodyJSON: string(body)}

	out, err := pipeline.NewGeneratorExecutor().Forward(
		context.Background(),
		model.PipelineNode{ID: "g", Type: model.NodeTypeGenerator},
		nil, ec,
	)
	if err != nil {
		t.Fatalf("generator.Forward: %v", err)
	}
	got, _ := out.OutputValues["request"].(string)
	if got != string(body) {
		t.Fatalf("generator request output = %q, want %q", got, string(body))
	}
}

func TestBuildEC_SecretScopeFollowsGraphOwner(t *testing.T) {
	adapter := newAdapterForBuildEC()
	personal := model.NewPersonalVirtualModel("owner", "personal", "")
	org := model.NewOrganization("tenant", "org", "Org", "")
	vm := model.NewVirtualModel(org.ID(), "virtual", "")
	req := &genaiProxy.ProxyRequest{}
	for _, orgID := range []string{"org-a", "org-b"} {
		ctx := context.WithValue(t.Context(), contextKeyOrgID, orgID)
		ec, err := adapter.buildEC(ctx, req, nil, &personalVMAdapter{pvm: personal})
		require.NoError(t, err)
		require.Equal(t, "~:owner", ec.SecretScopeID)
		require.Equal(t, orgID, ec.OrgID)
		ec, err = adapter.buildEC(ctx, req, org, vm)
		require.NoError(t, err)
		require.Equal(t, string(org.ID()), ec.SecretScopeID)
		ec = adapter.buildMiddlewareEC(ctx, req, org)
		require.Equal(t, string(org.ID()), ec.SecretScopeID)
	}
}

// PostResponse is the usage tracker's input: for a nested fallback it must
// name the candidate that actually answered, not the eagerly resolved primary.
func TestPostResponseAttributesUsageToTheNestedFallbackCandidate(t *testing.T) {
	used := stubUsedModel{realModel: "mistral-real", modelID: "id-mistral"}
	req := &genaiProxy.ProxyRequest{Metadata: map[string]any{
		MetaModelID:  "id-gpt",
		metaPipelineExecution: &pipeline.ForwardExecution{
			ResolvedModel: "gpt-real",
			ModelOutcome:  used,
		},
	}}

	adapter := &PipelineHookAdapter{}
	_, err := adapter.PostResponse(context.Background(), req, nil)
	require.NoError(t, err)
	require.Equal(t, "id-mistral", req.Metadata[MetaModelID])
	require.Equal(t, "mistral-real", req.Metadata[MetaResolvedModel])
}

type stubUsedModel struct {
	realModel string
	modelID   model.LLMModelID
}

func (s stubUsedModel) UsedModel() (string, model.LLMModelID, bool) {
	return s.realModel, s.modelID, true
}
