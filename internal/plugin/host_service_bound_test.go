package plugin

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type recordingEmitter struct {
	events []model.Event
}

func (e *recordingEmitter) Emit(_ context.Context, event model.Event) {
	e.events = append(e.events, event)
}

// TestBoundHostServiceRefusesAnotherPluginOnEveryRPC calls every RPC of the
// host service whose request names a plugin, through the generated service
// descriptor, with the name of another plugin. A new RPC carrying a plugin
// name that the bound service does not check fails here.
func TestBoundHostServiceRefusesAnotherPluginOnEveryRPC(t *testing.T) {
	store := &secretTestStore{values: map[[4]string]string{}}
	emitter := &recordingEmitter{}
	host := NewXoloHostService(nil, nil, store, emitter, strings.Repeat("ab", 32))
	bound := host.boundTo("pseudonymizer")

	checked := 0
	for _, method := range proto.XoloHostService_ServiceDesc.Methods {
		named := false
		dec := func(m any) error {
			msg := m.(interface{ ProtoReflect() protoreflect.Message }).ProtoReflect()
			fields := msg.Descriptor().Fields()
			field := fields.ByName("plugin_name")
			if field == nil {
				return nil
			}
			named = true
			for _, name := range []protoreflect.Name{"scope_id", "org_id", "node_id", "key"} {
				if fd := fields.ByName(name); fd != nil {
					msg.Set(fd, protoreflect.ValueOfString("x"))
				}
			}
			msg.Set(field, protoreflect.ValueOfString("mcp-bridge"))
			return nil
		}

		_, err := method.Handler(bound, t.Context(), dec, nil)
		if !named {
			continue
		}
		checked++
		if method.MethodName == "EmitEvent" {
			// Events are attributed to the caller rather than refused.
			require.NoError(t, err, method.MethodName)
			continue
		}
		require.Equal(t, codes.PermissionDenied, status.Code(err), method.MethodName)
	}

	require.Equal(t, 6, checked, "every RPC naming a plugin must be covered")
	require.Zero(t, store.calls, "a refused call must never reach the secret store")
	require.Len(t, emitter.events, 1)
	require.Equal(t, "pseudonymizer", emitter.events[0].Source())
}

func TestBoundHostServiceServesTheCallerOwnData(t *testing.T) {
	store := &secretTestStore{values: map[[4]string]string{}}
	host := NewXoloHostService(nil, nil, store, nil, strings.Repeat("ab", 32))
	bound := host.boundTo("mcp-bridge")
	other := host.boundTo("pseudonymizer")
	ctx := t.Context()

	_, err := bound.SetSecret(ctx, &proto.SetSecretRequest{ScopeId: "org", PluginName: "mcp-bridge", NodeId: "n", Key: "token", Value: "s3cret"})
	require.NoError(t, err)

	got, err := bound.GetSecret(ctx, &proto.GetSecretRequest{ScopeId: "org", PluginName: "mcp-bridge", NodeId: "n", Key: "token"})
	require.NoError(t, err)
	require.True(t, got.Found)
	require.Equal(t, "s3cret", got.Value)

	// Another plugin asking for it by name is refused.
	_, err = other.GetSecret(ctx, &proto.GetSecretRequest{ScopeId: "org", PluginName: "mcp-bridge", NodeId: "n", Key: "token"})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = other.DeleteSecret(ctx, &proto.DeleteSecretRequest{ScopeId: "org", PluginName: "mcp-bridge", NodeId: "n", Key: "token"})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	_, err = bound.SaveConfig(ctx, &proto.SaveConfigRequest{OrgId: "org", PluginName: "mcp-bridge", ConfigJson: `{"a":1}`})
	require.NoError(t, err)
	cfg, err := bound.GetConfig(ctx, &proto.GetConfigRequest{OrgId: "org", PluginName: "mcp-bridge"})
	require.NoError(t, err)
	require.Equal(t, `{"a":1}`, cfg.ConfigJson)
	_, err = other.GetConfig(ctx, &proto.GetConfigRequest{OrgId: "org", PluginName: "mcp-bridge"})
	require.Equal(t, codes.PermissionDenied, status.Code(err))

	_, err = bound.DeleteSecret(ctx, &proto.DeleteSecretRequest{ScopeId: "org", PluginName: "mcp-bridge", NodeId: "n", Key: "token"})
	require.NoError(t, err)
	require.Empty(t, store.values)
}

func TestBoundHostServiceAttributesEventsToTheCaller(t *testing.T) {
	emitter := &recordingEmitter{}
	bound := NewXoloHostService(nil, nil, nil, emitter, "").boundTo("prompt-guard")

	for _, declared := range []string{"prompt-guard", "", "pseudonymizer"} {
		req := &proto.EmitEventRequest{PluginName: declared, OrgId: "org", Type: "blocked", Message: "m"}
		_, err := bound.EmitEvent(t.Context(), req)
		require.NoError(t, err)
		require.Equal(t, declared, req.PluginName, "the caller's request must not be modified")
	}
	_, err := bound.EmitEvent(t.Context(), nil)
	require.NoError(t, err)

	require.Len(t, emitter.events, 4)
	for _, event := range emitter.events {
		require.Equal(t, "prompt-guard", event.Source())
		require.True(t, strings.HasPrefix(event.Type(), "plugin.prompt-guard."), event.Type())
	}
}
