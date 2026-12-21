package plugin

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/pipeline"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type recordingEmitter struct {
	events []model.Event
}

func (e *recordingEmitter) Emit(_ context.Context, event model.Event) {
	e.events = append(e.events, event)
}

type recordingCompleter struct {
	requests []ModelCompletionRequest
}

func (c *recordingCompleter) Complete(_ context.Context, req ModelCompletionRequest) (*ModelCompletionResult, error) {
	c.requests = append(c.requests, req)
	return &ModelCompletionResult{Content: "ok"}, nil
}

// withCapability is the context of a call to the host carrying token, as the
// SDK sends it.
func withCapability(ctx context.Context, token string) context.Context {
	return metadata.NewIncomingContext(ctx, metadata.Pairs(pluginsdk.CapabilityMetadataKey, token))
}

// boundFixture serves the host to the plugin "mcp-bridge" while it handles a
// request of org-a by user-1 on a graph of org-a.
type boundFixture struct {
	store     *secretTestStore
	emitter   *recordingEmitter
	completer *recordingCompleter
	host      *XoloHostService
	caps      *capabilities
	bound     *pluginBoundHostService
	// ctx is the context of a call of the plugin while it serves the
	// pipeline request; fullCtx adds the UI config of org-a, so that every
	// RPC has something to answer.
	ctx     context.Context
	fullCtx context.Context
}

func newBoundFixture(t *testing.T) *boundFixture {
	t.Helper()
	f := &boundFixture{
		store:     &secretTestStore{values: map[[4]string]string{}},
		emitter:   &recordingEmitter{},
		completer: &recordingCompleter{},
		caps:      newCapabilities(),
	}
	f.host = NewXoloHostService(nil, nil, f.store, f.emitter, strings.Repeat("ab", 32))
	f.host.SetModelCompleter(f.completer)
	f.bound = f.host.boundTo("mcp-bridge", f.caps)
	grant := requestGrant(&proto.RequestContext{OrgId: "org-a", UserId: "user-1", SecretScopeId: "org-a"})
	token, release := f.caps.issue(grant)
	t.Cleanup(release)
	f.ctx = withCapability(t.Context(), token)
	grant.ConfigScopes = []string{"org-a"}
	token, release = f.caps.issue(grant)
	t.Cleanup(release)
	f.fullCtx = withCapability(t.Context(), token)
	return f
}

// callEveryRPC calls every RPC of the host service through the generated
// service descriptor, filling the request with fill, and returns the error
// of each.
func callEveryRPC(ctx context.Context, srv proto.XoloHostServiceServer, fill func(protoreflect.Message)) map[string]error {
	errs := map[string]error{}
	for _, method := range proto.XoloHostService_ServiceDesc.Methods {
		dec := func(m any) error {
			fill(m.(interface{ ProtoReflect() protoreflect.Message }).ProtoReflect())
			return nil
		}
		_, err := method.Handler(srv, ctx, dec, nil)
		errs[method.MethodName] = err
	}
	return errs
}

// setString sets the string field name of msg, when it has one.
func setString(msg protoreflect.Message, name, value string) bool {
	fd := msg.Descriptor().Fields().ByName(protoreflect.Name(name))
	if fd == nil {
		return false
	}
	msg.Set(fd, protoreflect.ValueOfString(value))
	return true
}

// inScope fills a request with the plugin's own name and the call's scopes.
func inScope(msg protoreflect.Message) {
	setString(msg, "plugin_name", "mcp-bridge")
	setString(msg, "scope_id", "org-a")
	setString(msg, "org_id", "org-a")
	setString(msg, "user_id", "user-1")
	setString(msg, "node_id", "n")
	setString(msg, "key", "k")
	setString(msg, "model", "m")
	if fd := msg.Descriptor().Fields().ByName("messages"); fd != nil {
		list := msg.Mutable(fd).List()
		list.Append(protoreflect.ValueOfMessage((&proto.ChatMessage{Role: "user", Content: "hi"}).ProtoReflect()))
	}
}

func TestBoundHostServiceRefusesEveryRPCWithoutAValidCapability(t *testing.T) {
	f := newBoundFixture(t)

	for name, ctx := range map[string]context.Context{
		"no capability":      t.Context(),
		"unknown capability": withCapability(t.Context(), "forged"),
	} {
		t.Run(name, func(t *testing.T) {
			errs := callEveryRPC(ctx, f.bound, inScope)
			require.Len(t, errs, len(proto.XoloHostService_ServiceDesc.Methods))
			for method, err := range errs {
				require.Equal(t, codes.PermissionDenied, status.Code(err), method)
			}
		})
	}
	require.Zero(t, f.store.calls, "a refused call must never reach the secret store")
	require.Empty(t, f.emitter.events)
	require.Empty(t, f.completer.requests)
}

func TestBoundHostServiceAnswersEveryRPCWithinTheCall(t *testing.T) {
	f := newBoundFixture(t)

	for method, err := range callEveryRPC(f.fullCtx, f.bound, inScope) {
		require.NoError(t, err, method)
	}
	require.Len(t, f.emitter.events, 1)
	require.Equal(t, "mcp-bridge", f.emitter.events[0].Source())
	require.Len(t, f.completer.requests, 1)
}

// TestBoundHostServiceRefusesAnotherPluginOnEveryRPC calls every RPC whose
// request names a plugin with the name of another plugin, within a valid
// call. A new RPC carrying a plugin name that the bound service does not check
// fails here.
func TestBoundHostServiceRefusesAnotherPluginOnEveryRPC(t *testing.T) {
	f := newBoundFixture(t)

	checked := 0
	for method, err := range callEveryRPC(f.fullCtx, f.bound, func(msg protoreflect.Message) {
		inScope(msg)
		setString(msg, "plugin_name", "pseudonymizer")
	}) {
		if method == "ListModels" || method == "ChatCompletion" {
			continue // no plugin name
		}
		checked++
		if method == "EmitEvent" {
			// Events are attributed to the caller rather than refused.
			require.NoError(t, err, method)
			continue
		}
		require.Equal(t, codes.PermissionDenied, status.Code(err), method)
	}

	require.Equal(t, 6, checked, "every RPC naming a plugin must be covered")
	require.Zero(t, f.store.calls)
	require.Len(t, f.emitter.events, 1)
	require.Equal(t, "mcp-bridge", f.emitter.events[0].Source())
}

// TestBoundHostServiceRefusesAnotherScopeOnEveryRPC names another
// organization in every field that designates one: no RPC answers it.
func TestBoundHostServiceRefusesAnotherScopeOnEveryRPC(t *testing.T) {
	f := newBoundFixture(t)

	for method, err := range callEveryRPC(f.fullCtx, f.bound, func(msg protoreflect.Message) {
		inScope(msg)
		setString(msg, "scope_id", "org-b")
		setString(msg, "org_id", "org-b")
	}) {
		require.Equal(t, codes.PermissionDenied, status.Code(err), method)
	}
	require.Zero(t, f.store.calls)
	require.Empty(t, f.emitter.events)
	require.Empty(t, f.completer.requests)
}

func TestBoundHostServiceSecretScopes(t *testing.T) {
	f := newBoundFixture(t)

	for scope, allowed := range map[string]bool{
		"org-a":    true,  // the graph owner
		"~:user-1": true,  // the user's personal scope (MCP OAuth tokens)
		"org-b":    false, // another organization
		"~:user-2": false, // another user
	} {
		_, err := f.bound.SetSecret(f.ctx, &proto.SetSecretRequest{ScopeId: scope, PluginName: "mcp-bridge", NodeId: "n", Key: "k", Value: "v"})
		if allowed {
			require.NoError(t, err, scope)
		} else {
			require.Equal(t, codes.PermissionDenied, status.Code(err), scope)
		}
	}
	require.Len(t, f.store.values, 2)

	// A pipeline call has no UI config: it travels with the call.
	_, err := f.bound.GetConfig(f.ctx, &proto.GetConfigRequest{OrgId: "org-a", PluginName: "mcp-bridge"})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestBoundHostServiceUserAndOrganization(t *testing.T) {
	f := newBoundFixture(t)
	chat := func(org, user string) error {
		_, err := f.bound.ChatCompletion(f.ctx, &proto.HostChatCompletionRequest{
			OrgId: org, UserId: user, Model: "m",
			Messages: []*proto.ChatMessage{{Role: "user", Content: "hi"}},
		})
		return err
	}
	require.NoError(t, chat("org-a", "user-1"))
	require.NoError(t, chat("org-a", ""))
	require.Equal(t, codes.PermissionDenied, status.Code(chat("org-a", "user-2")))
	require.Equal(t, codes.PermissionDenied, status.Code(chat("org-b", "user-1")))
	require.Len(t, f.completer.requests, 2)
	// A completion naming no user is attributed to the call's.
	for _, req := range f.completer.requests {
		require.Equal(t, model.UserID("user-1"), req.UserID)
	}

	emit := func(org, user string) error {
		_, err := f.bound.EmitEvent(f.ctx, &proto.EmitEventRequest{OrgId: org, UserId: user, Type: "t"})
		return err
	}
	require.NoError(t, emit("org-a", "user-1"))
	require.NoError(t, emit("", ""))
	require.Equal(t, codes.PermissionDenied, status.Code(emit("org-b", "")))
	require.Equal(t, codes.PermissionDenied, status.Code(emit("org-a", "user-2")))
	require.Len(t, f.emitter.events, 2)
	// An event naming no organization or user lands in the call's: it is
	// never lost from the feed of the organization being served.
	for _, event := range f.emitter.events {
		require.Equal(t, model.OrgID("org-a"), event.OrgID())
		require.Equal(t, model.UserID("user-1"), event.UserID())
	}
}

func TestBoundHostServiceUIGrant(t *testing.T) {
	f := newBoundFixture(t)
	// A request to the personal UI of user-1: no organization.
	token, release := f.caps.issue(ScopeGrant{UserID: "user-1", SecretScopes: []string{"~:user-1"}, ConfigScopes: []string{"~:user-1"}})
	defer release()
	ctx := withCapability(t.Context(), token)

	_, err := f.bound.SaveConfig(ctx, &proto.SaveConfigRequest{OrgId: "~:user-1", PluginName: "mcp-bridge", ConfigJson: `{"a":1}`})
	require.NoError(t, err)
	cfg, err := f.bound.GetConfig(ctx, &proto.GetConfigRequest{OrgId: "~:user-1", PluginName: "mcp-bridge"})
	require.NoError(t, err)
	require.Equal(t, `{"a":1}`, cfg.ConfigJson)

	_, err = f.bound.GetConfig(ctx, &proto.GetConfigRequest{OrgId: "org-a", PluginName: "mcp-bridge"})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = f.bound.ListModels(ctx, &proto.ListModelsForOrgRequest{OrgId: "org-a"})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	// Outside any organization, an event is platform-wide.
	_, err = f.bound.EmitEvent(ctx, &proto.EmitEventRequest{Type: "t"})
	require.NoError(t, err)
	require.Equal(t, model.OrgID(""), f.emitter.events[len(f.emitter.events)-1].OrgID())
	_, err = f.bound.EmitEvent(ctx, &proto.EmitEventRequest{OrgId: "org-a", Type: "t"})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestBoundHostServiceCapabilityOfAnotherPlugin(t *testing.T) {
	f := newBoundFixture(t)
	// Another plugin, with its own capabilities, handed mcp-bridge's one.
	other := f.host.boundTo("pseudonymizer", newCapabilities())

	_, err := other.GetSecret(f.ctx, &proto.GetSecretRequest{ScopeId: "org-a", PluginName: "pseudonymizer", NodeId: "n", Key: "k"})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestCapabilitiesLifetime(t *testing.T) {
	now := time.Unix(0, 0)
	caps := newCapabilities()
	caps.now = func() time.Time { return now }

	token, release := caps.issue(ScopeGrant{OrgID: "org-a"})
	require.NotEmpty(t, token)

	// Valid for as long as the call runs, however long.
	now = now.Add(time.Hour)
	grant, ok := caps.lookup(token)
	require.True(t, ok)
	require.Equal(t, "org-a", grant.OrgID)

	// Then for capabilityGrace.
	release()
	release() // idempotent
	now = now.Add(capabilityGrace - time.Second)
	_, ok = caps.lookup(token)
	require.True(t, ok)
	now = now.Add(time.Second)
	_, ok = caps.lookup(token)
	require.False(t, ok)

	// Expired capabilities are dropped on a later issue.
	_, release2 := caps.issue(ScopeGrant{})
	defer release2()
	require.Len(t, caps.entries, 1)

	_, ok = caps.lookup("")
	require.False(t, ok)
}

func TestRequestGrant(t *testing.T) {
	require.Equal(t, ScopeGrant{
		OrgID:        "org-a",
		UserID:       "user-1",
		SecretScopes: []string{"~:user-1"},
	}, requestGrant(&proto.RequestContext{OrgId: "org-a", UserId: "user-1", SecretScopeId: "~:user-1"}))
	require.Equal(t, ScopeGrant{
		OrgID:        "org-a",
		SecretScopes: []string{"org-a"},
	}, requestGrant(&proto.RequestContext{OrgId: "org-a", SecretScopeId: "org-a"}))
}

func TestCapabilityInterceptor(t *testing.T) {
	caps := newCapabilities()
	var seen []string
	invoker := func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		md, _ := metadata.FromOutgoingContext(ctx)
		seen = md.Get(pluginsdk.CapabilityMetadataKey)
		return nil
	}

	// A call carrying a request context gets a capability scoped to it,
	// replacing any the context already held.
	ctx := metadata.AppendToOutgoingContext(t.Context(), pluginsdk.CapabilityMetadataKey, "stale")
	in := &proto.PreRequestInput{Ctx: &proto.RequestContext{OrgId: "org-a", UserId: "user-1", SecretScopeId: "org-a"}}
	require.NoError(t, caps.interceptor(ctx, "/PreRequest", in, nil, nil, invoker))
	require.Len(t, seen, 1)
	grant, ok := caps.lookup(seen[0])
	require.True(t, ok, "valid during the grace period")
	require.Equal(t, "org-a", grant.OrgID)
	require.Zero(t, caps.entries[seen[0]].inFlight, "released once the call returned")

	// A call without one gets none.
	require.NoError(t, caps.interceptor(t.Context(), "/Describe", &proto.DescribeRequest{}, nil, nil, invoker))
	require.Empty(t, seen)
}

// denyAccess lets a request use the models it names, and no other.
type denyAccess map[string]bool

func (a denyAccess) CanUse(_ context.Context, name string) (bool, error) {
	return a[name], nil
}

// The capability of a call carries the model access of the request the call
// serves, which the bound host then holds the plugin's model calls to.
func TestCapabilityInterceptorCarriesTheModelAccess(t *testing.T) {
	caps := newCapabilities()
	var token string
	invoker := func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		md, _ := metadata.FromOutgoingContext(ctx)
		token = md.Get(pluginsdk.CapabilityMetadataKey)[0]
		return nil
	}
	access := denyAccess{"small": true}
	ctx := pipeline.WithPluginModelAccess(t.Context(), access)
	in := &proto.PreRequestInput{Ctx: &proto.RequestContext{OrgId: "org-a", UserId: "user-1"}}
	require.NoError(t, caps.interceptor(ctx, "/PreRequest", in, nil, nil, invoker))
	grant, ok := caps.lookup(token)
	require.True(t, ok)
	require.Equal(t, pipeline.ModelAccess(access), grant.Models)

	require.NoError(t, caps.interceptor(t.Context(), "/PreRequest", in, nil, nil, invoker))
	grant, _ = caps.lookup(token)
	require.Nil(t, grant.Models, "a call holding its plugin to no access")
}

func TestBoundHostServiceHoldsTheModelCallsToTheCallsAccess(t *testing.T) {
	f := newBoundFixture(t)
	access := denyAccess{"small": true}
	token, release := f.caps.issue(ScopeGrant{OrgID: "org-a", UserID: "user-1", Models: access})
	t.Cleanup(release)
	ctx := withCapability(t.Context(), token)

	_, err := f.bound.ChatCompletion(ctx, &proto.HostChatCompletionRequest{
		OrgId: "org-a", Model: "small", Messages: []*proto.ChatMessage{{Role: "user", Content: "hi"}},
	})
	require.NoError(t, err)
	require.Len(t, f.completer.requests, 1)
	require.Equal(t, pipeline.ModelAccess(access), f.completer.requests[0].Access)
}

// refusingCompleter answers as the model executor does for a model the
// request may not use.
type refusingCompleter struct{}

func (refusingCompleter) Complete(_ context.Context, req ModelCompletionRequest) (*ModelCompletionResult, error) {
	return nil, errors.Wrapf(&pipeline.ModelAccessError{Name: req.ProxyName}, "resolve model %q", req.ProxyName)
}

// A model withheld from the plugin answers as one that does not exist.
func TestChatCompletionAnswersAWithheldModelAsNotFound(t *testing.T) {
	host := NewXoloHostService(nil, nil, nil, nil, "")
	host.SetModelCompleter(refusingCompleter{})
	_, err := host.chatCompletion(t.Context(), &proto.HostChatCompletionRequest{
		OrgId: "org-a", Model: "big", Messages: []*proto.ChatMessage{{Role: "user", Content: "hi"}},
	}, denyAccess{})
	require.Equal(t, codes.NotFound, status.Code(err))
}

type listingProviderStore struct {
	port.ProviderStore
	models []model.LLMModel
}

func (s listingProviderStore) ListEnabledLLMModels(context.Context, model.OrgID) ([]model.LLMModel, error) {
	return s.models, nil
}

// A plugin is offered only the models it may call.
func TestBoundHostServiceListsTheModelsTheCallMayReach(t *testing.T) {
	f := newBoundFixture(t)
	f.host.providerStore = listingProviderStore{models: []model.LLMModel{
		model.NewLLMModel("prov", "org-a", "small", "small-1", "", 0, 0),
		model.NewLLMModel("prov", "org-a", "big", "big-1", "", 0, 0),
	}}
	token, release := f.caps.issue(ScopeGrant{OrgID: "org-a", UserID: "user-1", Models: denyAccess{"small": true}})
	t.Cleanup(release)

	resp, err := f.bound.ListModels(withCapability(t.Context(), token), &proto.ListModelsForOrgRequest{OrgId: "org-a"})
	require.NoError(t, err)
	require.Len(t, resp.Models, 1)
	require.Equal(t, "small", resp.Models[0].ProxyName)

	resp, err = f.bound.ListModels(f.ctx, &proto.ListModelsForOrgRequest{OrgId: "org-a"})
	require.NoError(t, err)
	require.Len(t, resp.Models, 2, "a call holding its plugin to no access lists every model")
}
