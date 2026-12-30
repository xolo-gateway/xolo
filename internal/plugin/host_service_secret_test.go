package plugin

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	pkgerrors "github.com/pkg/errors"
	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type secretTestStore struct {
	port.SecretStore
	values map[[4]string]string
	err    error
	calls  int
}

func (s *secretTestStore) GetSecret(_ context.Context, scope, plugin, node, key string) (string, bool, error) {
	s.calls++
	value, found := s.values[[4]string{scope, plugin, node, key}]
	return value, found, s.err
}
func (s *secretTestStore) SetSecret(_ context.Context, scope, plugin, node, key, value string) error {
	s.calls++
	s.values[[4]string{scope, plugin, node, key}] = value
	return s.err
}
func (s *secretTestStore) DeleteSecret(_ context.Context, scope, plugin, node, key string) error {
	s.calls++
	delete(s.values, [4]string{scope, plugin, node, key})
	return s.err
}

func TestSecretRPCValidation(t *testing.T) {
	store := &secretTestStore{}
	// Invalid encryption key too: validation must run before encryption or storage.
	host := NewXoloHostService(nil, nil, store, nil, "invalid")
	for i := range 4 {
		key := [4]string{"scope", "plugin", "node", "key"}
		key[i] = " \t\u2003"
		_, err := host.GetSecret(t.Context(), &proto.GetSecretRequest{ScopeId: key[0], PluginName: key[1], NodeId: key[2], Key: key[3]})
		require.Equal(t, codes.InvalidArgument, status.Code(err))
		_, err = host.SetSecret(t.Context(), &proto.SetSecretRequest{ScopeId: key[0], PluginName: key[1], NodeId: key[2], Key: key[3]})
		require.Equal(t, codes.InvalidArgument, status.Code(err))
		_, err = host.DeleteSecret(t.Context(), &proto.DeleteSecretRequest{ScopeId: key[0], PluginName: key[1], NodeId: key[2], Key: key[3]})
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	}
	_, err := host.GetSecret(t.Context(), nil)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	_, err = host.SetSecret(t.Context(), nil)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	_, err = host.DeleteSecret(t.Context(), nil)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	require.Zero(t, store.calls)
}

func TestSecretRPCEncryptionIsolationAndErrors(t *testing.T) {
	store := &secretTestStore{values: map[[4]string]string{}}
	host := NewXoloHostService(nil, nil, store, nil, strings.Repeat("ab", 32))
	ctx := t.Context()
	for _, scope := range []string{"org", "~:user"} {
		_, err := host.SetSecret(ctx, &proto.SetSecretRequest{ScopeId: scope, PluginName: "p", NodeId: "n", Key: "k", Value: "clear-" + scope})
		require.NoError(t, err)
		require.NotContains(t, store.values[[4]string{scope, "p", "n", "k"}], "clear-")
		got, err := host.GetSecret(ctx, &proto.GetSecretRequest{ScopeId: scope, PluginName: "p", NodeId: "n", Key: "k"})
		require.NoError(t, err)
		require.True(t, got.Found)
		require.Equal(t, "clear-"+scope, got.Value)
	}
	got, err := host.GetSecret(ctx, &proto.GetSecretRequest{ScopeId: "other", PluginName: "p", NodeId: "n", Key: "k"})
	require.NoError(t, err)
	require.False(t, got.Found)
	_, err = host.SetSecret(ctx, &proto.SetSecretRequest{ScopeId: "org", PluginName: "p", NodeId: "n", Key: "empty", Value: ""})
	require.NoError(t, err)
	got, err = host.GetSecret(ctx, &proto.GetSecretRequest{ScopeId: "org", PluginName: "p", NodeId: "n", Key: "empty"})
	require.NoError(t, err)
	require.True(t, got.Found)
	require.Empty(t, got.Value)
	store.err = errors.New("technical failure including sensitive payload")
	_, err = host.GetSecret(ctx, &proto.GetSecretRequest{ScopeId: "org", PluginName: "p", NodeId: "n", Key: "k"})
	require.Equal(t, codes.Internal, status.Code(err))
	require.NotContains(t, err.Error(), "sensitive")
	_, err = host.SetSecret(ctx, &proto.SetSecretRequest{ScopeId: "org", PluginName: "p", NodeId: "n", Key: "k"})
	require.Equal(t, codes.Internal, status.Code(err))
	require.NotContains(t, err.Error(), "sensitive")
	_, err = host.DeleteSecret(ctx, &proto.DeleteSecretRequest{ScopeId: "org", PluginName: "p", NodeId: "n", Key: "k"})
	require.Equal(t, codes.Internal, status.Code(err))
	require.NotContains(t, err.Error(), "sensitive")
	store.err = nil
	store.values[[4]string{"org", "p", "n", "k"}] = "corrupted-sensitive-ciphertext"
	_, err = host.GetSecret(ctx, &proto.GetSecretRequest{ScopeId: "org", PluginName: "p", NodeId: "n", Key: "k"})
	require.Equal(t, codes.Internal, status.Code(err))
	require.NotContains(t, err.Error(), "sensitive")
}

// The plugin only ever sees a generic message, so the cause has to reach the
// operator through the host log, identified by owner and key but never by value.
func TestSecretRPCFailuresAreLogged(t *testing.T) {
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	const (
		clear      = "clear-secret-value"
		ciphertext = "corrupted-ciphertext"
	)
	validKey := strings.Repeat("ab", 32)
	storeFailure := errors.New("store unavailable")
	ctx := t.Context()
	id := [4]string{"org-1", "plugin-1", "node-1", "key-1"}

	for _, tc := range []struct {
		operation, secretKey, cause string
		storeErr                    error
		stored                      string
		call                        func(*XoloHostService) error
	}{
		{operation: "get", secretKey: validKey, cause: storeFailure.Error(), storeErr: storeFailure, call: func(h *XoloHostService) error {
			_, err := h.GetSecret(ctx, &proto.GetSecretRequest{ScopeId: id[0], PluginName: id[1], NodeId: id[2], Key: id[3]})
			return err
		}},
		{operation: "decrypt", secretKey: validKey, cause: "invalid ciphertext hex", stored: ciphertext, call: func(h *XoloHostService) error {
			_, err := h.GetSecret(ctx, &proto.GetSecretRequest{ScopeId: id[0], PluginName: id[1], NodeId: id[2], Key: id[3]})
			return err
		}},
		{operation: "encrypt", secretKey: "invalid", cause: "invalid key hex", call: func(h *XoloHostService) error {
			_, err := h.SetSecret(ctx, &proto.SetSecretRequest{ScopeId: id[0], PluginName: id[1], NodeId: id[2], Key: id[3], Value: clear})
			return err
		}},
		{operation: "set", secretKey: validKey, cause: storeFailure.Error(), storeErr: storeFailure, call: func(h *XoloHostService) error {
			_, err := h.SetSecret(ctx, &proto.SetSecretRequest{ScopeId: id[0], PluginName: id[1], NodeId: id[2], Key: id[3], Value: clear})
			return err
		}},
		{operation: "delete", secretKey: validKey, cause: storeFailure.Error(), storeErr: storeFailure, call: func(h *XoloHostService) error {
			_, err := h.DeleteSecret(ctx, &proto.DeleteSecretRequest{ScopeId: id[0], PluginName: id[1], NodeId: id[2], Key: id[3]})
			return err
		}},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			logs.Reset()
			store := &secretTestStore{values: map[[4]string]string{}, err: tc.storeErr}
			if tc.stored != "" {
				store.values[id] = tc.stored
			}
			err := tc.call(NewXoloHostService(nil, nil, store, nil, tc.secretKey))
			require.Equal(t, codes.Internal, status.Code(err))
			require.NotContains(t, err.Error(), tc.cause)

			logged := logs.String()
			require.Equal(t, 1, strings.Count(logged, "level=ERROR"), logged)
			for _, want := range []string{
				"operation=" + tc.operation, "scope=" + id[0], "plugin=" + id[1], "node=" + id[2], "key=" + id[3], tc.cause,
			} {
				require.Contains(t, logged, want)
			}
			require.NotContains(t, logged, clear)
			require.NotContains(t, logged, ciphertext)
		})
	}
}

// administratorSecretsRecorder stands in for the provisioning service.
type administratorSecretsRecorder struct {
	writes []string
	reads  []string
	err    error
}

func (r *administratorSecretsRecorder) AuthorizePluginNodeSecretRead(_ context.Context, orgID model.OrgID, families []string, pluginName, nodeID string) error {
	r.reads = append(r.reads, strings.Join([]string{string(orgID), strings.Join(families, "+"), pluginName, nodeID}, "/"))
	return r.err
}

func (r *administratorSecretsRecorder) SetPluginNodeSecret(_ context.Context, orgID model.OrgID, userID model.UserID, families []string, pluginName, nodeID, key string, value *string) error {
	write := strings.Join([]string{string(orgID), string(userID), strings.Join(families, "+"), pluginName, nodeID, key}, "/")
	if value == nil {
		write += " deleted"
	} else {
		write += "=" + *value
	}
	r.writes = append(r.writes, write)
	return r.err
}

// TestSecretWritesOfAnAdministrator routes the secrets written from a plugin
// UI, in the scope of the organization, to the audited writer that checks
// the write authority of the pipeline (#315), and nothing else.
func TestSecretWritesOfAnAdministrator(t *testing.T) {
	f := newBoundFixture(t)
	admin := &administratorSecretsRecorder{}
	f.host.UseAdministratorSecrets(admin)
	grant := ScopeGrant{OrgID: "org-a", UserID: "user-1", SecretScopes: []string{"org-a", "~:user-1"}, UI: true, PipelineFamilies: []string{model.FamilyMiddleware}}
	token, release := f.caps.issue(grant)
	defer release()
	ui := withCapability(t.Context(), token)
	set := func(ctx context.Context, scope string) error {
		_, err := f.bound.SetSecret(ctx, &proto.SetSecretRequest{ScopeId: scope, PluginName: "mcp-bridge", NodeId: "n", Key: "k", Value: "v"})
		return err
	}
	del := func(ctx context.Context, scope string) error {
		_, err := f.bound.DeleteSecret(ctx, &proto.DeleteSecretRequest{ScopeId: scope, PluginName: "mcp-bridge", NodeId: "n", Key: "k"})
		return err
	}

	// From the UI, in the scope of the organization: the member's write.
	require.NoError(t, set(ui, "org-a"))
	require.NoError(t, del(ui, "org-a"))
	require.Equal(t, []string{"org-a/user-1/middleware/mcp-bridge/n/k=v", "org-a/user-1/middleware/mcp-bridge/n/k deleted"}, admin.writes)
	require.Empty(t, f.store.values, "the secret store is not written past the writer")

	// Refused by the write authority: the plugin is told, nothing is written.
	admin.err = pkgerrors.Wrap(port.ErrOwnershipDenied, "virtual_model")
	require.Equal(t, codes.PermissionDenied, status.Code(set(ui, "org-a")))
	require.Equal(t, codes.PermissionDenied, status.Code(del(ui, "org-a")))
	// Refused by the member's permissions: told apart from the authority.
	admin.err = pkgerrors.Wrap(port.ErrPermissionDenied, "virtual_model")
	err := set(ui, "org-a")
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	require.Contains(t, err.Error(), "may not edit")
	require.Equal(t, codes.PermissionDenied, status.Code(del(ui, "org-a")))
	admin.err = pkgerrors.Wrap(port.ErrInvalid, "secret is too long")
	require.Equal(t, codes.InvalidArgument, status.Code(set(ui, "org-a")))
	// The freeze may be that of the tenant.
	admin.err = port.ErrResourceDeleted
	err = set(ui, "org-a")
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	require.Contains(t, err.Error(), "the organization or its tenant is being deleted")
	admin.err = pkgerrors.Wrap(port.ErrNotFound, "organization org-a")
	require.Equal(t, codes.FailedPrecondition, status.Code(set(ui, "org-a")))
	admin.err = errors.New("driver: connection refused")
	err = set(ui, "org-a")
	require.Equal(t, codes.Internal, status.Code(err))
	require.NotContains(t, err.Error(), "connection refused")
	require.Empty(t, f.store.values)
	admin.err = nil

	// The personal secrets of the member, and what the plugin writes while
	// it serves a pipeline call, are its runtime state: written as is.
	written := len(admin.writes)
	require.NoError(t, set(ui, "~:user-1"))
	require.NoError(t, set(f.ctx, "org-a"))
	require.Len(t, admin.writes, written)
	require.Contains(t, f.store.values, [4]string{"~:user-1", "mcp-bridge", "n", "k"})
	require.Contains(t, f.store.values, [4]string{"org-a", "mcp-bridge", "n", "k"})
	require.NoError(t, del(f.ctx, "org-a"))
	require.NotContains(t, f.store.values, [4]string{"org-a", "mcp-bridge", "n", "k"})

	// Without a writer the write is refused, never made past the authority.
	f.host.UseAdministratorSecrets(nil)
	require.Equal(t, codes.Unavailable, status.Code(set(ui, "org-a")))
	require.Equal(t, codes.Unavailable, status.Code(del(ui, "org-a")))
	require.NotContains(t, f.store.values, [4]string{"org-a", "mcp-bridge", "n", "k"})
}

// TestSecretReadsOfAnAdministrator holds the secrets a plugin UI reads in the
// scope of the organization to the pipelines the member may edit (#399), and
// nothing else.
func TestSecretReadsOfAnAdministrator(t *testing.T) {
	f := newBoundFixture(t)
	admin := &administratorSecretsRecorder{}
	f.host.UseAdministratorSecrets(admin)
	token, release := f.caps.issue(ScopeGrant{OrgID: "org-a", UserID: "user-1", SecretScopes: []string{"org-a", "~:user-1"}, UI: true, PipelineFamilies: []string{model.FamilyMiddleware}})
	defer release()
	ui := withCapability(t.Context(), token)
	for _, scope := range []string{"org-a", "~:user-1"} {
		_, err := f.host.SetSecret(t.Context(), &proto.SetSecretRequest{ScopeId: scope, PluginName: "mcp-bridge", NodeId: "n", Key: "k", Value: "clear"})
		require.NoError(t, err)
	}
	get := func(ctx context.Context, scope, key string) (*proto.GetSecretResponse, error) {
		return f.bound.GetSecret(ctx, &proto.GetSecretRequest{ScopeId: scope, PluginName: "mcp-bridge", NodeId: "n", Key: key})
	}

	got, err := get(ui, "org-a", "k")
	require.NoError(t, err)
	require.Equal(t, "clear", got.GetValue())
	require.Equal(t, []string{"org-a/middleware/mcp-bridge/n"}, admin.reads)

	// Refused, whether the secret exists or not.
	admin.err = pkgerrors.Wrap(port.ErrPermissionDenied, "virtual_model")
	for _, key := range []string{"k", "missing"} {
		got, err = get(ui, "org-a", key)
		require.Equal(t, codes.PermissionDenied, status.Code(err))
		require.Contains(t, err.Error(), "may not edit")
		require.Nil(t, got)
	}
	admin.err = errors.New("driver: connection refused")
	_, err = get(ui, "org-a", "k")
	require.Equal(t, codes.Internal, status.Code(err))
	require.NotContains(t, err.Error(), "connection refused")
	_, err = get(ui, "org-a", " ")
	require.Equal(t, codes.InvalidArgument, status.Code(err))

	// The personal secrets of the member, and what the plugin reads while it
	// serves a pipeline call, are not held to the families.
	reads := len(admin.reads)
	for _, read := range []struct {
		ctx   context.Context
		scope string
	}{{ui, "~:user-1"}, {f.ctx, "org-a"}} {
		got, err = get(read.ctx, read.scope, "k")
		require.NoError(t, err)
		require.Equal(t, "clear", got.GetValue())
	}
	require.Len(t, admin.reads, reads)

	// Without an authorizer the read is refused.
	f.host.UseAdministratorSecrets(nil)
	_, err = get(ui, "org-a", "k")
	require.Equal(t, codes.Unavailable, status.Code(err))
}

// TestOnlyAUIGrantAdministers: the manager marks the grants of the requests
// it relays to a plugin UI, and a pipeline call never carries the mark.
func TestOnlyAUIGrantAdministers(t *testing.T) {
	caps := newCapabilities()
	m := &Manager{plugins: []*PluginEntry{{Descriptor: &proto.PluginDescriptor{Name: "mcp-bridge"}, HTTPPort: 4242, capabilities: caps}}}
	_, token, release := m.GrantUI("mcp-bridge", ScopeGrant{OrgID: "org-a", UserID: "user-1", SecretScopes: []string{"org-a", "~:user-1"}})
	defer release()
	grant, ok := caps.lookup(token)
	require.True(t, ok)
	require.True(t, grant.administers("org-a"))
	require.False(t, grant.administers("~:user-1"), "personal secrets belong to the member")

	_, token, release = m.GrantUI("mcp-bridge", ScopeGrant{UserID: "user-1", SecretScopes: []string{"~:user-1"}})
	defer release()
	grant, _ = caps.lookup(token)
	require.False(t, grant.administers("~:user-1"), "a personal UI has no organization")
	require.False(t, grant.administers(""))

	require.False(t, requestGrant(&proto.RequestContext{OrgId: "org-a", UserId: "user-1", SecretScopeId: "org-a"}).administers("org-a"))
}
