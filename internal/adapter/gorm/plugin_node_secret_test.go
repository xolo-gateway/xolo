package gorm_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	"github.com/xolo-gateway/xolo/internal/crypto"
	gormpkg "gorm.io/gorm"
)

// bothFamilies are the pipeline families of a member who may write virtual
// models and middlewares.
var bothFamilies = []string{model.FamilyVirtualModel, model.FamilyMiddleware}

// TestPluginNodeSecrets follows the secrets an administrator sets from the UI
// of a plugin (#315): they are writes to the pipeline that places the node,
// audited and bound to the write authority of its family, while the secrets
// a plugin writes at runtime stay outside both.
func TestPluginNodeSecrets(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := newSeededStore(t, db)
		svc := businessService(store)
		fixture := newOwnershipFixture(t, store)
		org, scopeID := fixture.org, string(fixture.org)
		key := uuid.NewString()
		scope := model.CommonScope{Family: model.FamilyVirtualModel, TenantID: string(testTenantID), OrganizationID: scopeID}
		created, err := svc.PutVirtualModel(ctx, testTenantID, org, key, noCondition, virtualModelSettings("router", 0.5))
		require.NoError(t, err)
		stored := func(node, name string) (string, bool) {
			t.Helper()
			encrypted, found, err := store.GetSecret(ctx, scopeID, "guard", node, name)
			require.NoError(t, err)
			if !found {
				return "", false
			}
			plain, err := crypto.Decrypt(businessSecretKey, encrypted)
			require.NoError(t, err)
			return plain, true
		}
		ownedBy := func(policy model.OwnershipPolicy) *service.ProvisioningService {
			return service.NewProvisioningService(store, store, store, store,
				service.WithProvisioningTransaction(store), service.WithProvisioningReader(store),
				service.WithMultiTenant(true), service.WithSecretKey(businessSecretKey), service.WithOwnershipPolicy(policy))
		}

		// A family written locally: the secret is written, and audited on
		// the pipeline with the member as actor. It moves no ETag and
		// publishes nothing.
		audits, published := auditCount(t, db), eventCount(t, db)
		require.NoError(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "token", ptrTo("s3cr3t-value")))
		value, found := stored("guard", "token")
		require.True(t, found)
		require.Equal(t, "s3cr3t-value", value)
		require.Equal(t, audits+1, auditCount(t, db))
		require.Equal(t, published, eventCount(t, db))
		var audit xologorm.MutationAudit
		require.NoError(t, db.Order("created_at DESC").First(&audit).Error)
		require.Equal(t, "virtual_model", audit.Resource)
		require.Equal(t, key, audit.ResourceID)
		require.Contains(t, audit.Actor, string(fixture.user))
		require.Contains(t, audit.After, "secrets_fingerprint")
		require.NotContains(t, audit.Before+audit.After, "s3cr3t-value")
		item, err := svc.GetCommon(ctx, scope, key)
		require.NoError(t, err)
		require.Equal(t, created.ETag, item.ETag)

		// The same value writes nothing; a deletion is audited, once.
		audits = auditCount(t, db)
		require.NoError(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "token", ptrTo("s3cr3t-value")))
		require.Equal(t, audits, auditCount(t, db))
		require.NoError(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "token", nil))
		_, found = stored("guard", "token")
		require.False(t, found)
		require.Equal(t, audits+1, auditCount(t, db))
		require.NoError(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "token", nil))
		require.Equal(t, audits+1, auditCount(t, db))

		// The member is held to the family of the pipeline that places the
		// node: one who writes middlewares only does not write the secret
		// of a node of a virtual model, whatever its value, but writes one
		// of a node no pipeline places yet. One who writes neither is
		// refused there too.
		onlyMiddlewares := []string{model.FamilyMiddleware}
		require.NoError(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "token", ptrTo("held")))
		audits = auditCount(t, db)
		for _, attempt := range []*string{ptrTo("other"), ptrTo("held"), nil} {
			err := svc.SetPluginNodeSecret(ctx, org, fixture.user, onlyMiddlewares, "guard", "guard", "token", attempt)
			require.ErrorIs(t, err, port.ErrNotAllowed)
			require.NotErrorIs(t, err, port.ErrOwnershipDenied)
		}
		value, _ = stored("guard", "token")
		require.Equal(t, "held", value)
		require.Equal(t, audits, auditCount(t, db))
		require.NoError(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, onlyMiddlewares, "guard", "unplaced", "token", ptrTo("x")))
		require.NoError(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, onlyMiddlewares, "guard", "unplaced", "token", nil))
		require.ErrorIs(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, nil, "guard", "unplaced", "token", ptrTo("x")), port.ErrNotAllowed)
		require.NoError(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "token", nil))
		audits = auditCount(t, db)

		// The bounds of a node of the Provisionning API hold here too.
		require.ErrorIs(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", strings.Repeat("k", 201), ptrTo("x")), port.ErrInvalid)
		require.ErrorIs(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", " token", ptrTo("x")), port.ErrInvalid)
		require.ErrorIs(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "token", ptrTo(strings.Repeat("v", service.MaxProviderKeyLength+1))), port.ErrInvalid)
		_, found = stored("guard", "token")
		require.False(t, found)
		require.Equal(t, audits, auditCount(t, db))

		// A node holds a bounded number of secrets: past it, a stored key
		// is still rotated and deleted, a new one is refused.
		for i := range 50 {
			require.NoError(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "key-"+strconv.Itoa(i), ptrTo("x")))
		}
		require.ErrorIs(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "one-too-many", ptrTo("x")), port.ErrInvalid)
		require.NoError(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "key-0", ptrTo("rotated")))
		for i := range 50 {
			require.NoError(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "key-"+strconv.Itoa(i), nil))
		}

		// A family owned by the control plane: an administrator neither
		// sets, rotates nor deletes the secrets of its pipelines.
		require.NoError(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "token", ptrTo("kept")))
		policy := model.OwnershipPolicy{model.FamilyVirtualModel: model.OwnerControlPlane}
		owned := ownedBy(policy)
		audits = auditCount(t, db)
		require.ErrorIs(t, owned.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "token", ptrTo("rotated")), port.ErrOwnershipDenied)
		require.ErrorIs(t, owned.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "other", ptrTo("added")), port.ErrOwnershipDenied)
		require.ErrorIs(t, owned.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "token", nil), port.ErrOwnershipDenied)
		value, _ = stored("guard", "token")
		require.Equal(t, "kept", value)
		_, found = stored("guard", "other")
		require.False(t, found)
		require.Equal(t, audits, auditCount(t, db))
		// The stored value is refused like any other: the answer does not
		// tell a guess of the secret from a miss.
		require.ErrorIs(t, owned.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "token", ptrTo("kept")), port.ErrOwnershipDenied)
		require.ErrorIs(t, owned.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "guard", "missing", nil), port.ErrOwnershipDenied)

		// What the plugin writes while it serves a pipeline call is runtime
		// state: the store takes it whatever the policy, and audits nothing.
		runtime := ownedStore(t, db, policy)
		require.NoError(t, runtime.SetSecret(ctx, scopeID, "guard", "guard", "index", "drawn-at-runtime"))
		require.NoError(t, runtime.DeleteSecret(ctx, scopeID, "guard", "guard", "index"))
		require.Equal(t, audits, auditCount(t, db))

		// A node no pipeline places yet, as in the editor before the graph
		// is saved: accepted while a pipeline family is written locally.
		// No pipeline carries that write to the audit: it has a row of its
		// own, with the member as actor and a fingerprint, never the value.
		audits = auditCount(t, db)
		require.NoError(t, owned.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "mw-guard", "token", ptrTo("planted")))
		require.Equal(t, audits+1, auditCount(t, db))
		var unplaced xologorm.MutationAudit
		require.NoError(t, db.Where("resource = ?", "plugin_node_secret").Order("created_at DESC").First(&unplaced).Error)
		require.Equal(t, "guard/mw-guard/token", unplaced.ResourceID)
		require.Equal(t, scopeID, unplaced.OrgID)
		require.Equal(t, string(testTenantID), unplaced.TenantID)
		require.Contains(t, unplaced.Actor, string(fixture.user))
		require.Equal(t, "null", unplaced.Before)
		require.Contains(t, unplaced.After, "secret_fingerprint")
		require.NotContains(t, unplaced.After, "planted")
		// The same value audits nothing more.
		require.NoError(t, owned.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "mw-guard", "token", ptrTo("planted")))
		require.Equal(t, audits+1, auditCount(t, db))
		policy[model.FamilyMiddleware] = model.OwnerControlPlane
		require.ErrorIs(t, ownedBy(policy).SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "draft", "token", ptrTo("x")), port.ErrOwnershipDenied)
		_, found = stored("draft", "token")
		require.False(t, found)

		// A plugin node the Provisionning API adds starts without secrets:
		// what was written for it beforehand is dropped.
		middleware := middlewareSettings("")
		middleware.Targets, middleware.AppliesToAll = nil, true
		mwKey := uuid.NewString()
		_, err = svc.PutMiddleware(controlPlane(ctx), testTenantID, org, mwKey, noCondition, middleware)
		require.NoError(t, err)
		_, found = stored("mw-guard", "token")
		require.False(t, found)
		// A replay adds no node, and keeps the secrets set since.
		mwScope := model.CommonScope{Family: model.FamilyMiddleware, TenantID: string(testTenantID), OrganizationID: scopeID}
		_, _, err = svc.PutPipelineNode(controlPlane(ctx), mwScope, mwKey, "mw-guard", noCondition, model.PipelineNodeUpdate{Data: middleware.Graph.Nodes[1].Data, Secrets: map[string]*string{"token": ptrTo("provisioned")}})
		require.NoError(t, err)
		middleware.Description = "edited"
		_, err = svc.PutMiddleware(controlPlane(ctx), testTenantID, org, mwKey, noCondition, middleware)
		require.NoError(t, err)
		value, _ = stored("mw-guard", "token")
		require.Equal(t, "provisioned", value)
		// A virtual model starts its added node the same way, and so does
		// a node whose plugin changes: it is another placement.
		require.NoError(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", "vm-guard", "token", ptrTo("planted")))
		require.NoError(t, svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "filter", "vm-guard", "token", ptrTo("planted")))
		second := virtualModelSettings("second", 0.5)
		second.Graph.Nodes[1].ID = "vm-guard"
		second.Graph.Edges[0].Target, second.Graph.Edges[1].Source = "vm-guard", "vm-guard"
		secondKey := uuid.NewString()
		_, err = svc.PutVirtualModel(controlPlane(ctx), testTenantID, org, secondKey, noCondition, second)
		require.NoError(t, err)
		_, found = stored("vm-guard", "token")
		require.False(t, found)
		_, found, err = store.GetSecret(ctx, scopeID, "filter", "vm-guard", "token")
		require.NoError(t, err)
		require.True(t, found, "the secrets of another plugin on that node ID are another placement")
		second.Graph.Nodes[1].Data = []byte(`{"pluginName":"filter","config":{"threshold":0.5}}`)
		_, err = svc.PutVirtualModel(controlPlane(ctx), testTenantID, org, secondKey, noCondition, second)
		require.NoError(t, err)
		_, found, err = store.GetSecret(ctx, scopeID, "filter", "vm-guard", "token")
		require.NoError(t, err)
		require.False(t, found)
		// The secrets of the other pipeline were never reached.
		value, _ = stored("guard", "token")
		require.Equal(t, "kept", value)
	})
}

// TestPluginNodeSecretAgainstAddedNode runs a secret written from the UI of
// a plugin, for a node no pipeline places yet, against the PUT of the control
// plane that adds that node, in both orders: the pipeline never starts with
// the secret. Whichever commits second is replayed, and then finds the node
// placed by a family the control plane owns, or the secret to drop.
func TestPluginNodeSecretAgainstAddedNode(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		store := newSeededStore(t, db)
		fixture := newOwnershipFixture(t, store)
		org := fixture.org
		svc := service.NewProvisioningService(store, store, store, store,
			service.WithProvisioningTransaction(store), service.WithProvisioningReader(store),
			service.WithMultiTenant(true), service.WithSecretKey(businessSecretKey),
			service.WithOwnershipPolicy(model.OwnershipPolicy{model.FamilyMiddleware: model.OwnerControlPlane}))
		prepare := func(node string) (write, put func(context.Context) error) {
			middleware := middlewareSettings("")
			middleware.Name = "Guard " + node
			middleware.Targets, middleware.AppliesToAll = nil, true
			middleware.Graph.Nodes[1].ID = node
			middleware.Graph.Edges[0].Target, middleware.Graph.Edges[1].Source = node, node
			write = func(ctx context.Context) error {
				return svc.SetPluginNodeSecret(ctx, org, fixture.user, bothFamilies, "guard", node, "token", ptrTo("planted"))
			}
			put = func(ctx context.Context) error {
				_, err := svc.PutMiddleware(controlPlane(ctx), testTenantID, org, uuid.NewString(), noCondition, middleware)
				return err
			}
			return write, put
		}
		check := func(t *testing.T, node string, writeErr, putErr error) {
			t.Helper()
			require.NoError(t, putErr)
			if writeErr != nil {
				require.ErrorIs(t, writeErr, port.ErrOwnershipDenied)
			}
			_, found, err := store.GetSecret(t.Context(), string(org), "guard", node, "token")
			require.NoError(t, err)
			require.False(t, found, "the added node starts without the secret")
		}

		t.Run("write first", func(t *testing.T) {
			write, put := prepare("first-guard")
			writeErr, putErr := race(t, db, "create", "plugin_node_secrets", write, put)
			check(t, "first-guard", writeErr, putErr)
		})
		t.Run("put first", func(t *testing.T) {
			write, put := prepare("second-guard")
			putErr, writeErr := race(t, db, "delete", "plugin_node_secrets", put, write)
			check(t, "second-guard", writeErr, putErr)
		})
	})
}
