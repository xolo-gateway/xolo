package gorm_test

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/core/service"
	"github.com/xolo-gateway/xolo/internal/crypto"
	gormpkg "gorm.io/gorm"
)

// TestPipelineNodes reads and edits the nodes of a virtual model: an edit
// conflicts with a stale ETag, publishes an update of the virtual model and
// leaves the rest of the graph untouched.
func TestPipelineNodes(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := newSeededStore(t, db)
		svc := businessService(store)
		fixture := newOwnershipFixture(t, store)
		key := uuid.NewString()
		scope := model.CommonScope{Family: model.FamilyVirtualModel, TenantID: string(testTenantID), OrganizationID: string(fixture.org)}

		created, err := svc.PutVirtualModel(ctx, testTenantID, fixture.org, key, noCondition, virtualModelSettings("router", 0.5))
		require.NoError(t, err)
		require.NotContains(t, string(created.Representation), "fingerprint")

		nodes, etag, err := svc.ReadPipelineNodes(ctx, scope, key)
		require.NoError(t, err)
		require.Equal(t, created.ETag, etag)
		ids := []string{}
		for _, node := range nodes {
			ids = append(ids, node.ID)
			require.Equal(t, []string{}, node.SecretKeys)
		}
		require.Equal(t, []string{"gen", "guard", "model", "sink"}, ids)

		cursor, err := store.CaptureEventCursor(ctx)
		require.NoError(t, err)
		update := model.PipelineNodeUpdate{Data: json.RawMessage(`{"pluginName":"guard","config":{"threshold":0.9}}`)}
		node, next, err := svc.PutPipelineNode(ctx, scope, key, "guard", ifMatch(t, etag), update)
		require.NoError(t, err)
		require.NotEqual(t, etag, next)
		require.JSONEq(t, `{"pluginName":"guard","config":{"threshold":0.9}}`, string(node.Data))
		events, _ := feedSince(t, store, cursor)
		require.Equal(t, []string{"virtual_model.updated.v1"}, eventTypes(events))
		require.Equal(t, next, events[0].Data.ETag)

		vm, err := store.GetVirtualModelByID(ctx, model.VirtualModelID(key))
		require.NoError(t, err)
		want := virtualModelSettings("router", 0.9).Graph.Normalize()
		require.Equal(t, want, model.PipelineGraphSettingsOf(vm.Graph()), "only the configuration of the node changed")

		// The ETag of the pipeline guards its nodes.
		_, _, err = svc.PutPipelineNode(ctx, scope, key, "guard", ifMatch(t, etag), update)
		require.ErrorIs(t, err, port.ErrPreconditionFailed)
		_, err = svc.PutVirtualModel(ctx, testTenantID, fixture.org, key, ifMatch(t, etag), virtualModelSettings("router", 0.1))
		require.ErrorIs(t, err, port.ErrPreconditionFailed, "a node edit conflicts with a graph rewrite")

		// A replay changes nothing.
		published := eventCount(t, db)
		_, replayed, err := svc.PutPipelineNode(ctx, scope, key, "guard", ifMatch(t, next), model.PipelineNodeUpdate{Data: json.RawMessage(`{"config":{"threshold":0.9},"pluginName":"guard"}`)})
		require.NoError(t, err)
		require.Equal(t, next, replayed)
		require.Equal(t, published, eventCount(t, db))

		for name, tc := range map[string]struct {
			node   string
			update string
			err    error
		}{
			"missing node":      {"nope", `{}`, port.ErrNotFound},
			"plugin change":     {"guard", `{"pluginName":"other"}`, port.ErrNotAllowed},
			"no object":         {"model", `[1]`, port.ErrInvalid},
			"secret on builtin": {"model", `{"passthrough":true}`, port.ErrInvalid},
		} {
			update := model.PipelineNodeUpdate{Data: json.RawMessage(tc.update)}
			if name == "secret on builtin" {
				update.Secrets = map[string]*string{"token": ptrTo("x")}
			}
			_, _, err := svc.PutPipelineNode(ctx, scope, key, tc.node, noCondition, update)
			require.ErrorIs(t, err, tc.err, name)
		}

		_, _, err = svc.ReadPipelineNodes(ctx, model.CommonScope{Family: model.FamilyMiddleware, TenantID: scope.TenantID, OrganizationID: scope.OrganizationID}, key)
		require.ErrorIs(t, err, port.ErrNotFound, "a virtual model is no middleware")
	})
}

// TestPipelineNodeSecrets keeps the secrets of a plugin node write-only: a
// change of secret changes no ETag and publishes nothing, but is audited by
// a fingerprint; removing the node or the pipeline removes its secrets.
func TestPipelineNodeSecrets(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := newSeededStore(t, db)
		svc := businessService(store)
		fixture := newOwnershipFixture(t, store)
		key := uuid.NewString()
		scope := model.CommonScope{Family: model.FamilyVirtualModel, TenantID: string(testTenantID), OrganizationID: string(fixture.org)}
		created, err := svc.PutVirtualModel(ctx, testTenantID, fixture.org, key, noCondition, virtualModelSettings("router", 0.5))
		require.NoError(t, err)

		data := json.RawMessage(`{"pluginName":"guard","config":{"threshold":0.5}}`)
		audits, published := auditCount(t, db), eventCount(t, db)
		node, etag, err := svc.PutPipelineNode(ctx, scope, key, "guard", noCondition, model.PipelineNodeUpdate{Data: data, Secrets: map[string]*string{"token": ptrTo("s3cr3t-value"), "other": nil}})
		require.NoError(t, err)
		require.Equal(t, created.ETag, etag)
		require.Equal(t, []string{"token"}, node.SecretKeys)
		require.Equal(t, published, eventCount(t, db))
		require.Equal(t, audits+1, auditCount(t, db))
		var audit xologorm.MutationAudit
		require.NoError(t, db.Order("created_at DESC").First(&audit).Error)
		require.Equal(t, "virtual_model", audit.Resource)
		require.NotContains(t, audit.Before+audit.After, "s3cr3t-value")
		require.Contains(t, audit.After, "secrets_fingerprint")

		stored, found, err := store.GetSecret(ctx, string(fixture.org), "guard", "guard", "token")
		require.NoError(t, err)
		require.True(t, found)
		plain, err := crypto.Decrypt(businessSecretKey, stored)
		require.NoError(t, err)
		require.Equal(t, "s3cr3t-value", plain)

		nodes, _, err := svc.ReadPipelineNodes(ctx, scope, key)
		require.NoError(t, err)
		for _, n := range nodes {
			require.NotContains(t, string(n.Data), "s3cr3t")
		}

		// The same value is not encrypted again: a replay audits nothing.
		audits = auditCount(t, db)
		_, _, err = svc.PutPipelineNode(ctx, scope, key, "guard", noCondition, model.PipelineNodeUpdate{Data: data, Secrets: map[string]*string{"token": ptrTo("s3cr3t-value")}})
		require.NoError(t, err)
		require.Equal(t, audits, auditCount(t, db))

		// Nor does a configuration in another formatting: a change of
		// secret alone moves no ETag and publishes nothing.
		reordered := json.RawMessage(`{ "config": {"threshold": 0.5}, "pluginName": "guard" }`)
		published = eventCount(t, db)
		_, rotated, err := svc.PutPipelineNode(ctx, scope, key, "guard", noCondition, model.PipelineNodeUpdate{Data: reordered, Secrets: map[string]*string{"token": ptrTo("s3cr3t-value"), "extra": ptrTo("x")}})
		require.NoError(t, err)
		require.Equal(t, created.ETag, rotated)
		require.Equal(t, published, eventCount(t, db))
		_, _, err = svc.PutPipelineNode(ctx, scope, key, "guard", noCondition, model.PipelineNodeUpdate{Data: data, Secrets: map[string]*string{"extra": nil}})
		require.NoError(t, err)

		// And a replay of the pipeline in another formatting is a no-op.
		replay := virtualModelSettings("router", 0.5)
		for i := range replay.Graph.Nodes {
			if replay.Graph.Nodes[i].ID == "guard" {
				replay.Graph.Nodes[i].Data = reordered
			}
		}
		again, err := svc.PutVirtualModel(ctx, testTenantID, fixture.org, key, noCondition, replay)
		require.NoError(t, err)
		require.Equal(t, created.ETag, again.ETag)
		require.Equal(t, published, eventCount(t, db))

		// Another pipeline can not hold the same plugin node: they would
		// share its secrets.
		_, err = svc.PutVirtualModel(ctx, testTenantID, fixture.org, uuid.NewString(), noCondition, virtualModelSettings("copy", 0.5))
		require.ErrorIs(t, err, port.ErrAlreadyExists)
		// Even a middleware under the same key as the virtual model.
		_, err = svc.PutMiddleware(ctx, testTenantID, fixture.org, key, noCondition, model.MiddlewareSettings{Name: "same key", AppliesToAll: true, Graph: pipelineGraph(0.5)})
		require.ErrorIs(t, err, port.ErrAlreadyExists)

		// A change of secret alone obeys the write authority of the family,
		// though it changes no projection.
		owned := service.NewProvisioningService(store, store, store, store,
			service.WithProvisioningTransaction(store), service.WithProvisioningReader(store),
			service.WithMultiTenant(true), service.WithSecretKey(businessSecretKey),
			service.WithOwnershipPolicy(model.OwnershipPolicy{model.FamilyVirtualModel: model.OwnerControlPlane}))
		_, _, err = owned.PutPipelineNode(ctx, scope, key, "guard", noCondition, model.PipelineNodeUpdate{Data: data, Secrets: map[string]*string{"token": ptrTo("rotated")}})
		require.ErrorIs(t, err, port.ErrOwnershipDenied)
		_, _, err = owned.PutPipelineNode(ctx, scope, key, "guard", noCondition, model.PipelineNodeUpdate{Data: data, Secrets: map[string]*string{"token": ptrTo("s3cr3t-value")}})
		require.NoError(t, err, "a replay writes nothing")

		// Removing the node removes its secrets.
		without := virtualModelSettings("router", 0.5)
		without.Graph.Nodes = slicesDeleteNode(without.Graph.Nodes, "guard")
		without.Graph.Edges = []model.PipelineEdgeSettings{{ID: "gen-model", Source: "gen", SourcePort: "request", Target: "model", TargetPort: "request"},
			{ID: "model-sink", Source: "model", SourcePort: "response", Target: "sink", TargetPort: "response"}}
		_, err = svc.PutVirtualModel(ctx, testTenantID, fixture.org, key, noCondition, without)
		require.NoError(t, err)
		_, found, err = store.GetSecret(ctx, string(fixture.org), "guard", "guard", "token")
		require.NoError(t, err)
		require.False(t, found)

		// And so does deleting the pipeline.
		_, err = svc.PutVirtualModel(ctx, testTenantID, fixture.org, key, noCondition, virtualModelSettings("router", 0.5))
		require.NoError(t, err)
		_, _, err = svc.PutPipelineNode(ctx, scope, key, "guard", noCondition, model.PipelineNodeUpdate{Data: data, Secrets: map[string]*string{"token": ptrTo("again")}})
		require.NoError(t, err)
		require.NoError(t, svc.DeleteBusiness(ctx, scope, key, noCondition))
		_, found, err = store.GetSecret(ctx, string(fixture.org), "guard", "guard", "token")
		require.NoError(t, err)
		require.False(t, found)
		_, err = svc.GetCommon(ctx, scope, key)
		require.ErrorIs(t, err, port.ErrNotFound)
	})
}

// TestPipelineValidation refuses what the web UI refuses, and what only a
// client choosing its node IDs or targets could write.
func TestPipelineValidation(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := newSeededStore(t, db)
		svc := businessService(store)
		fixture := newOwnershipFixture(t, store)
		other := newOwnershipFixture(t, store)
		f := newBusinessFixture(t, store, svc, other)

		for name, mutate := range map[string]func(*model.VirtualModelSettings){
			"duplicate node":   func(v *model.VirtualModelSettings) { v.Graph.Nodes[1].ID = "gen" },
			"unknown type":     func(v *model.VirtualModelSettings) { v.Graph.Nodes[0].Type = "teleport" },
			"dangling edge":    func(v *model.VirtualModelSettings) { v.Graph.Edges[0].Target = "nowhere" },
			"plugin unnamed":   func(v *model.VirtualModelSettings) { v.Graph.Nodes[1].Data = json.RawMessage(`{}`) },
			"data no object":   func(v *model.VirtualModelSettings) { v.Graph.Nodes[2].Data = json.RawMessage(`"x"`) },
			"empty name":       func(v *model.VirtualModelSettings) { v.Name = "" },
			"padded node id":   func(v *model.VirtualModelSettings) { v.Graph.Nodes[0].ID = " gen" },
			"overlong node id": func(v *model.VirtualModelSettings) { v.Graph.Nodes[0].ID = strings.Repeat("n", 201) },
		} {
			v := virtualModelSettings("invalid", 0.5)
			mutate(&v)
			_, err := svc.PutVirtualModel(ctx, testTenantID, fixture.org, uuid.NewString(), noCondition, v)
			require.ErrorIs(t, err, port.ErrInvalid, name)
		}

		// A middleware wraps models of its own organization only.
		_, err := svc.PutMiddleware(ctx, testTenantID, fixture.org, uuid.NewString(), noCondition, middlewareSettings(f.llm))
		require.ErrorIs(t, err, port.ErrParentNotFound)
		bad := middlewareSettings(f.llm)
		bad.Targets[0].Kind = "plugin"
		_, err = svc.PutMiddleware(ctx, testTenantID, other.org, uuid.NewString(), noCondition, bad)
		require.ErrorIs(t, err, port.ErrInvalid)

		// A virtual model of another organization is not found here.
		_, err = svc.PutVirtualModel(ctx, testTenantID, fixture.org, f.virtualModel, noCondition, virtualModelSettings("router", 0.5))
		require.ErrorIs(t, err, port.ErrNotFound)
		_, _, err = svc.ReadPipelineNodes(ctx, model.CommonScope{Family: model.FamilyVirtualModel, TenantID: string(testTenantID), OrganizationID: string(fixture.org)}, f.virtualModel)
		require.ErrorIs(t, err, port.ErrNotFound)

		// Names are unique per organization.
		_, err = svc.PutVirtualModel(ctx, testTenantID, other.org, uuid.NewString(), noCondition, model.VirtualModelSettings{Name: "router"})
		require.ErrorIs(t, err, port.ErrAlreadyExists)
	})
}

// TestPipelineLocalWrites publishes the writes of the web UI to virtual
// models and middlewares.
func TestPipelineLocalWrites(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := newSeededStore(t, db)
		fixture := newOwnershipFixture(t, store)
		cursor, err := store.CaptureEventCursor(ctx)
		require.NoError(t, err)

		vm := model.NewVirtualModel(fixture.org, "local", "")
		require.NoError(t, store.CreateVirtualModel(ctx, vm))
		vm.SetDescription("edited")
		require.NoError(t, store.SaveVirtualModel(ctx, vm))
		mw := model.NewMiddleware(fixture.org, "local", "")
		require.NoError(t, store.CreateMiddleware(ctx, mw))
		require.NoError(t, store.DeleteMiddleware(ctx, mw.ID()))
		require.NoError(t, store.DeleteVirtualModel(ctx, vm.ID()))

		events, _ := feedSince(t, store, cursor)
		require.Equal(t, []string{
			"virtual_model.created.v1", "virtual_model.updated.v1", "middleware.created.v1", "middleware.deleted.v1", "virtual_model.deleted.v1",
		}, eventTypes(events))
		require.Equal(t, string(vm.ID()), events[0].Data.Key.ResourceID, "a resource created locally keeps its identifier")

		owned := ownedStore(t, db, model.OwnershipPolicy{model.FamilyVirtualModel: model.OwnerControlPlane})
		require.ErrorIs(t, owned.CreateVirtualModel(ctx, model.NewVirtualModel(fixture.org, "refused", "")), port.ErrOwnershipDenied)
	})
}

func slicesDeleteNode(nodes []model.PipelineNodeSettings, id string) []model.PipelineNodeSettings {
	out := []model.PipelineNodeSettings{}
	for _, n := range nodes {
		if n.ID != id {
			out = append(out, n)
		}
	}
	return out
}

// TestPipelineDeletionReferences removes, with a virtual model or a
// middleware, the team grants, team attachments and middleware targets that
// designate it, and publishes the settings and middlewares it changes. A
// referrer owned by another write authority refuses the deletion (#164).
func TestPipelineDeletionReferences(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := newSeededStore(t, db)
		fixture := newOwnershipFixture(t, store)

		vm := model.NewVirtualModel(fixture.org, "router", "")
		require.NoError(t, store.CreateVirtualModel(ctx, vm))
		kept := model.NewVirtualModel(fixture.org, "kept", "")
		require.NoError(t, store.CreateVirtualModel(ctx, kept))
		mw := model.NewMiddleware(fixture.org, "guard", "")
		mw.SetTargets([]model.ModelRef{{Kind: model.ModelRefKindVirtual, ID: string(vm.ID())}, {Kind: model.ModelRefKindVirtual, ID: string(kept.ID())}})
		require.NoError(t, store.CreateMiddleware(ctx, mw))
		team := model.NewTeam(fixture.org, "support", "Support", "")
		team.SetModelGrants([]model.ModelGrant{{ModelID: string(vm.ID()), Kind: rbac.ModelKindVirtual}, {ModelID: string(kept.ID()), Kind: rbac.ModelKindVirtual}})
		team.SetMiddlewareIDs([]model.MiddlewareID{mw.ID()})
		require.NoError(t, store.CreateTeam(ctx, team))

		// The middleware targets are owned by the control plane: the local
		// deletion of the virtual model would rewrite them.
		owned := ownedStore(t, db, model.OwnershipPolicy{model.FamilyMiddleware: model.OwnerControlPlane})
		require.ErrorIs(t, owned.DeleteVirtualModel(ctx, vm.ID()), port.ErrOwnershipDenied)
		_, err := store.GetVirtualModelByID(ctx, vm.ID())
		require.NoError(t, err, "a refused deletion keeps the virtual model")
		owned = ownedStore(t, db, model.OwnershipPolicy{model.FamilyTeamSettings: model.OwnerControlPlane})
		require.ErrorIs(t, owned.DeleteMiddleware(ctx, mw.ID()), port.ErrOwnershipDenied)

		cursor, err := store.CaptureEventCursor(ctx)
		require.NoError(t, err)
		require.NoError(t, store.DeleteVirtualModel(ctx, vm.ID()))
		got, err := store.GetMiddlewareByID(ctx, mw.ID())
		require.NoError(t, err)
		require.Equal(t, []model.ModelRef{{Kind: model.ModelRefKindVirtual, ID: string(kept.ID())}}, got.Targets())
		saved, err := store.GetTeamByID(ctx, team.ID())
		require.NoError(t, err)
		require.Equal(t, []model.ModelGrant{{ModelID: string(kept.ID()), Kind: rbac.ModelKindVirtual}}, saved.ModelGrants())

		require.NoError(t, store.DeleteMiddleware(ctx, mw.ID()))
		saved, err = store.GetTeamByID(ctx, team.ID())
		require.NoError(t, err)
		require.Empty(t, saved.MiddlewareIDs())

		events, _ := feedSince(t, store, cursor)
		require.ElementsMatch(t, []string{
			"middleware.updated.v1", "team_settings.updated.v1", "virtual_model.deleted.v1",
			"middleware.deleted.v1", "team_settings.updated.v1",
		}, eventTypes(events))
	})
}

// TestPipelineReferencesMigration removes the references deleted virtual
// models and middlewares left behind, and publishes what it changes.
func TestPipelineReferencesMigration(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := newSeededStore(t, db)
		fixture := newOwnershipFixture(t, store)

		vm := model.NewVirtualModel(fixture.org, "router", "")
		require.NoError(t, store.CreateVirtualModel(ctx, vm))
		mw := model.NewMiddleware(fixture.org, "guard", "")
		gone := model.NewVirtualModel(fixture.org, "gone", "")
		require.NoError(t, store.CreateVirtualModel(ctx, gone))
		mw.SetTargets([]model.ModelRef{{Kind: model.ModelRefKindVirtual, ID: string(gone.ID())}, {Kind: model.ModelRefKindVirtual, ID: string(vm.ID())}})
		require.NoError(t, store.CreateMiddleware(ctx, mw))
		// Deleted before #164, which left the target behind.
		require.NoError(t, db.Table("virtual_models").Where("id = ?", string(gone.ID())).Delete(nil).Error)
		team := model.NewTeam(fixture.org, "support", "Support", "")
		team.SetModelGrants([]model.ModelGrant{{ModelID: string(vm.ID()), Kind: rbac.ModelKindVirtual}})
		team.SetMiddlewareIDs([]model.MiddlewareID{mw.ID()})
		require.NoError(t, store.CreateTeam(ctx, team))
		// Left by deletions made before #164.
		require.NoError(t, db.Create(&xologorm.TeamModelGrantRow{TeamID: string(team.ID()), ModelID: "gone-vm", ModelKind: rbac.ModelKindVirtual}).Error)
		require.NoError(t, db.Create(&xologorm.TeamModelGrantRow{TeamID: string(team.ID()), ModelID: "gone-llm", ModelKind: rbac.ModelKindLLM}).Error)
		require.NoError(t, db.Create(&xologorm.TeamMiddlewareRow{TeamID: string(team.ID()), MiddlewareID: "gone-mw"}).Error)

		cursor, err := store.CaptureEventCursor(ctx)
		require.NoError(t, err)
		require.NoError(t, db.Transaction(func(tx *gormpkg.DB) error { return xologorm.MigratePipelineReferences(tx) }))

		saved, err := store.GetTeamByID(ctx, team.ID())
		require.NoError(t, err)
		require.ElementsMatch(t, []model.ModelGrant{{ModelID: string(vm.ID()), Kind: rbac.ModelKindVirtual}, {ModelID: "gone-llm", Kind: rbac.ModelKindLLM}}, saved.ModelGrants(),
			"only the grants on virtual models go")
		require.Equal(t, []model.MiddlewareID{mw.ID()}, saved.MiddlewareIDs())
		got, err := store.GetMiddlewareByID(ctx, mw.ID())
		require.NoError(t, err)
		require.Equal(t, []model.ModelRef{{Kind: model.ModelRefKindVirtual, ID: string(vm.ID())}}, got.Targets())
		events, _ := feedSince(t, store, cursor)
		require.ElementsMatch(t, []string{"middleware.updated.v1", "team_settings.updated.v1"}, eventTypes(events))

		// A second run finds nothing left.
		require.NoError(t, db.Transaction(func(tx *gormpkg.DB) error { return xologorm.MigratePipelineReferences(tx) }))
		events, _ = feedSince(t, store, cursor)
		require.Len(t, events, 2)
	})
}

// TestPipelineConcurrentDeletionTargets deletes two virtual models a
// middleware targets at once: neither rewrite of its targets restores the
// other's.
func TestPipelineConcurrentDeletionTargets(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := newSeededStore(t, db)
		fixture := newOwnershipFixture(t, store)
		for i := range 10 {
			first := model.NewVirtualModel(fixture.org, "first-"+strconv.Itoa(i), "")
			second := model.NewVirtualModel(fixture.org, "second-"+strconv.Itoa(i), "")
			require.NoError(t, store.CreateVirtualModel(ctx, first))
			require.NoError(t, store.CreateVirtualModel(ctx, second))
			mw := model.NewMiddleware(fixture.org, "guard-"+strconv.Itoa(i), "")
			mw.SetTargets([]model.ModelRef{{Kind: model.ModelRefKindVirtual, ID: string(first.ID())}, {Kind: model.ModelRefKindVirtual, ID: string(second.ID())}})
			require.NoError(t, store.CreateMiddleware(ctx, mw))

			var wg sync.WaitGroup
			for _, vm := range []model.VirtualModel{first, second} {
				wg.Go(func() { require.NoError(t, store.DeleteVirtualModel(context.Background(), vm.ID())) })
			}
			wg.Wait()
			got, err := store.GetMiddlewareByID(ctx, mw.ID())
			require.NoError(t, err)
			require.Empty(t, got.Targets())
		}
	})
}

// TestPipelineReferencesMigrationFrozen leaves the references of an
// organization whose deletion is recorded to its purge: the freeze triggers
// would refuse their removal, and stop the startup.
func TestPipelineReferencesMigrationFrozen(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := lifecycleStore(t, db)
		fixture := newOwnershipFixture(t, store)
		mw := model.NewMiddleware(fixture.org, "guard", "")
		require.NoError(t, store.CreateMiddleware(ctx, mw))
		require.NoError(t, db.Table("middlewares").Where("id = ?", string(mw.ID())).
			Update("targets_json", `[{"kind":"virtual","id":"gone-vm"}]`).Error)
		team := model.NewTeam(fixture.org, "support", "Support", "")
		require.NoError(t, store.CreateTeam(ctx, team))
		require.NoError(t, db.Create(&xologorm.TeamModelGrantRow{TeamID: string(team.ID()), ModelID: "gone-vm", ModelKind: rbac.ModelKindVirtual}).Error)
		require.NoError(t, db.Create(&xologorm.TeamMiddlewareRow{TeamID: string(team.ID()), MiddlewareID: "gone-mw"}).Error)
		_, err := store.FreezeResource(ctx, orgScope(testTenantID), string(fixture.org), model.MatchCondition{})
		require.NoError(t, err)

		require.NoError(t, db.Transaction(func(tx *gormpkg.DB) error { return xologorm.MigratePipelineReferences(tx) }))
		got, err := store.GetMiddlewareByID(ctx, mw.ID())
		require.NoError(t, err)
		require.Len(t, got.Targets(), 1, "a frozen scope is left to its purge")
	})
}

// pauseFirst holds the first statement of kind ("create" or "delete") on
// table until release is called, and reports when it is held.
func pauseFirst(t *testing.T, db *gormpkg.DB, kind, table string) (held <-chan struct{}, release func()) {
	t.Helper()
	holding := make(chan struct{})
	released := make(chan struct{})
	var once sync.Once
	pause := func(tx *gormpkg.DB) {
		if tx.Statement.Table != table {
			return
		}
		once.Do(func() {
			close(holding)
			<-released
		})
	}
	name := "test:pause-" + kind + "-" + table
	switch kind {
	case "create":
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register(name, pause))
		t.Cleanup(func() { _ = db.Callback().Create().Remove(name) })
	case "delete":
		require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register(name, pause))
		t.Cleanup(func() { _ = db.Callback().Delete().Remove(name) })
	default:
		t.Fatalf("unknown statement kind %q", kind)
	}
	var releaseOnce sync.Once
	return holding, func() { releaseOnce.Do(func() { close(released) }) }
}

// race runs first until the statement pauseFirst holds, then second, and
// releases first once second had the time to reach the row first locked.
func race(t *testing.T, db *gormpkg.DB, kind, table string, first, second func(context.Context) error) (firstErr, secondErr error) {
	t.Helper()
	held, release := pauseFirst(t, db, kind, table)
	defer release()
	var wg sync.WaitGroup
	wg.Go(func() { firstErr = first(context.Background()) })
	select {
	case <-held:
	case <-time.After(10 * time.Second):
		t.Fatal("the first transaction never reached the held statement")
	}
	wg.Go(func() { secondErr = second(context.Background()) })
	time.Sleep(300 * time.Millisecond)
	release()
	wg.Wait()
	return firstErr, secondErr
}

// TestPipelineReferenceWritersRace runs each writer adding a reference to a
// pipeline against the deletion of that pipeline (#305), in both orders: the
// reference never outlives the pipeline. A writer running first holds the
// pipeline until it commits, and the deletion then removes the reference;
// a deletion running first makes the writer find the pipeline gone.
func TestPipelineReferenceWritersRace(t *testing.T) {
	type setup struct {
		store *xologorm.Store
		team  model.Team
		vm    model.VirtualModel
		mw    *model.BaseMiddleware
	}
	grant := func(s setup) func(context.Context) error {
		return func(ctx context.Context) error {
			team := model.CopyTeam(s.team)
			team.SetModelGrants([]model.ModelGrant{{ModelID: string(s.vm.ID()), Kind: rbac.ModelKindVirtual}})
			return s.store.SaveTeam(ctx, team)
		}
	}
	attach := func(s setup) func(context.Context) error {
		return func(ctx context.Context) error {
			team := model.CopyTeam(s.team)
			team.SetMiddlewareIDs([]model.MiddlewareID{s.mw.ID()})
			return s.store.SaveTeam(ctx, team)
		}
	}
	target := func(s setup) func(context.Context) error {
		return func(ctx context.Context) error {
			mw := *s.mw
			mw.SetTargets([]model.ModelRef{{Kind: model.ModelRefKindVirtual, ID: string(s.vm.ID())}})
			return s.store.SaveMiddleware(ctx, &mw)
		}
	}
	deleteVM := func(s setup) func(context.Context) error {
		return func(ctx context.Context) error { return s.store.DeleteVirtualModel(ctx, s.vm.ID()) }
	}
	deleteMW := func(s setup) func(context.Context) error {
		return func(ctx context.Context) error { return s.store.DeleteMiddleware(ctx, s.mw.ID()) }
	}
	referenced := func(t *testing.T, s setup) {
		t.Helper()
		team, err := s.store.GetTeamByID(t.Context(), s.team.ID())
		require.NoError(t, err)
		require.Empty(t, team.ModelGrants(), "no grant outlives its virtual model")
		require.Empty(t, team.MiddlewareIDs(), "no attachment outlives its middleware")
		if mw, err := s.store.GetMiddlewareByID(t.Context(), s.mw.ID()); err == nil {
			require.Empty(t, mw.Targets(), "no target outlives its virtual model")
		}
	}
	cases := []struct {
		name          string
		writer        func(setup) func(context.Context) error
		deletion      func(setup) func(context.Context) error
		writerTable   string // the statement the writer is held at, after its locks
		deletionTable string // the statement the deletion is held at, after its lock
	}{
		{"team grant", grant, deleteVM, "team_model_grants", "team_model_grants"},
		{"team middleware", attach, deleteMW, "team_middlewares", "team_middlewares"},
		{"middleware target", target, deleteVM, "middlewares", "team_model_grants"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
				store := newSeededStore(t, db)
				fixture := newOwnershipFixture(t, store)
				prepare := func(t *testing.T) setup {
					ctx := t.Context()
					s := setup{store: store}
					s.vm = model.NewVirtualModel(fixture.org, "router-"+uuid.NewString()[:8], "")
					require.NoError(t, store.CreateVirtualModel(ctx, s.vm))
					s.mw = model.NewMiddleware(fixture.org, "guard-"+uuid.NewString()[:8], "")
					require.NoError(t, store.CreateMiddleware(ctx, s.mw))
					s.team = model.NewTeam(fixture.org, "support-"+uuid.NewString()[:8], "Support", "")
					require.NoError(t, store.CreateTeam(ctx, s.team))
					return s
				}

				t.Run("writer first", func(t *testing.T) {
					s := prepare(t)
					writeErr, deleteErr := race(t, db, "create", c.writerTable, c.writer(s), c.deletion(s))
					require.NoError(t, deleteErr)
					if db.Name() == "postgres" {
						require.NoError(t, writeErr, "the deletion waits for the writer")
					} else if writeErr != nil {
						// SQLite takes the write lock at the first write: a
						// writer held before it loses the race, replays, and
						// finds the pipeline gone.
						require.ErrorIs(t, writeErr, port.ErrParentNotFound)
					}
					referenced(t, s)
				})
				t.Run("deletion first", func(t *testing.T) {
					s := prepare(t)
					deleteErr, writeErr := race(t, db, "delete", c.deletionTable, c.deletion(s), c.writer(s))
					require.NoError(t, deleteErr)
					if db.Name() == "postgres" || writeErr != nil {
						// On SQLite, a deletion held before its first
						// write may lose the race as well: it replays,
						// and removes the reference the writer committed.
						require.ErrorIs(t, writeErr, port.ErrParentNotFound, "the writer waits for the deletion")
					}
					referenced(t, s)
				})
			})
		})
	}
}

// TestPipelineReferenceWritersRefuseMissing refuses a reference added to a
// pipeline that does not exist or is of another organization, and keeps one
// the referrer already holds.
func TestPipelineReferenceWritersRefuseMissing(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := newSeededStore(t, db)
		fixture := newOwnershipFixture(t, store)
		other := model.NewOrganization(testTenantID, "elsewhere", "Elsewhere", "")
		require.NoError(t, store.CreateOrg(ctx, other))
		foreignVM := model.NewVirtualModel(other.ID(), "foreign", "")
		require.NoError(t, store.CreateVirtualModel(ctx, foreignVM))
		foreignMW := model.NewMiddleware(other.ID(), "foreign", "")
		require.NoError(t, store.CreateMiddleware(ctx, foreignMW))

		for _, id := range []string{"no-such-vm", string(foreignVM.ID())} {
			team := model.NewTeam(fixture.org, "support", "Support", "")
			team.SetModelGrants([]model.ModelGrant{{ModelID: id, Kind: rbac.ModelKindVirtual}})
			require.ErrorIs(t, store.CreateTeam(ctx, team), port.ErrParentNotFound, id)
			mw := model.NewMiddleware(fixture.org, "guard", "")
			mw.SetTargets([]model.ModelRef{{Kind: model.ModelRefKindVirtual, ID: id}})
			require.ErrorIs(t, store.CreateMiddleware(ctx, mw), port.ErrParentNotFound, id)
		}
		for _, id := range []model.MiddlewareID{"no-such-mw", foreignMW.ID()} {
			team := model.NewTeam(fixture.org, "support", "Support", "")
			team.SetMiddlewareIDs([]model.MiddlewareID{id})
			require.ErrorIs(t, store.CreateTeam(ctx, team), port.ErrParentNotFound, string(id))
		}

		// A reference left behind before #164 does not make its referrer
		// unwritable.
		team := model.NewTeam(fixture.org, "support", "Support", "")
		require.NoError(t, store.CreateTeam(ctx, team))
		require.NoError(t, db.Create(&xologorm.TeamModelGrantRow{TeamID: string(team.ID()), ModelID: "gone-vm", ModelKind: rbac.ModelKindVirtual}).Error)
		saved, err := store.GetTeamByID(ctx, team.ID())
		require.NoError(t, err)
		renamed := model.CopyTeam(saved)
		renamed.SetName("Renamed")
		require.NoError(t, store.SaveTeam(ctx, renamed))
		mw := model.NewMiddleware(fixture.org, "guard", "")
		require.NoError(t, store.CreateMiddleware(ctx, mw))
		require.NoError(t, db.Table("middlewares").Where("id = ?", string(mw.ID())).
			Update("targets_json", `[{"kind":"virtual","id":"gone-vm"}]`).Error)
		got, err := store.GetMiddlewareByID(ctx, mw.ID())
		require.NoError(t, err)
		require.NoError(t, store.SaveMiddleware(ctx, got))
	})
}

// TestSaveMiddlewareAfterDeletion refuses the update of a middleware deleted
// meanwhile instead of inserting it again, whether the deletion committed
// before the update started or while it waited for it.
func TestSaveMiddlewareAfterDeletion(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := newSeededStore(t, db)
		fixture := newOwnershipFixture(t, store)

		mw := model.NewMiddleware(fixture.org, "guard", "")
		require.NoError(t, store.CreateMiddleware(ctx, mw))
		require.NoError(t, store.DeleteMiddleware(ctx, mw.ID()))
		mw.SetEnabled(true)
		require.ErrorIs(t, store.SaveMiddleware(ctx, mw), port.ErrNotFound)
		_, err := store.GetMiddlewareByID(ctx, mw.ID())
		require.ErrorIs(t, err, port.ErrNotFound, "the update did not bring it back")

		raced := model.NewMiddleware(fixture.org, "raced", "")
		require.NoError(t, store.CreateMiddleware(ctx, raced))
		deleteErr, saveErr := race(t, db, "delete", "team_middlewares",
			func(ctx context.Context) error { return store.DeleteMiddleware(ctx, raced.ID()) },
			func(ctx context.Context) error {
				updated := *raced
				updated.SetEnabled(true)
				return store.SaveMiddleware(ctx, &updated)
			})
		require.NoError(t, deleteErr)
		if db.Name() == "postgres" || saveErr != nil {
			require.ErrorIs(t, saveErr, port.ErrNotFound, "the update waits for the deletion")
		}
		_, err = store.GetMiddlewareByID(ctx, raced.ID())
		require.ErrorIs(t, err, port.ErrNotFound, "the update did not bring it back")
	})
}

// TestSaveVirtualModelAfterDeletion refuses the update of a virtual model
// deleted meanwhile instead of inserting it again.
func TestSaveVirtualModelAfterDeletion(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := newSeededStore(t, db)
		fixture := newOwnershipFixture(t, store)

		vm := model.NewVirtualModel(fixture.org, "router", "")
		require.NoError(t, store.CreateVirtualModel(ctx, vm))
		require.NoError(t, store.DeleteVirtualModel(ctx, vm.ID()))
		vm.SetDescription("edited")
		require.ErrorIs(t, store.SaveVirtualModel(ctx, vm), port.ErrNotFound)
		_, err := store.GetVirtualModelByID(ctx, vm.ID())
		require.ErrorIs(t, err, port.ErrNotFound, "the update did not bring it back")

		raced := model.NewVirtualModel(fixture.org, "raced", "")
		require.NoError(t, store.CreateVirtualModel(ctx, raced))
		deleteErr, saveErr := race(t, db, "delete", "team_model_grants",
			func(ctx context.Context) error { return store.DeleteVirtualModel(ctx, raced.ID()) },
			func(ctx context.Context) error {
				updated := *raced
				updated.SetDescription("edited")
				return store.SaveVirtualModel(ctx, &updated)
			})
		require.NoError(t, deleteErr)
		if db.Name() == "postgres" || saveErr != nil {
			require.ErrorIs(t, saveErr, port.ErrNotFound, "the update waits for the deletion")
		}
		_, err = store.GetVirtualModelByID(ctx, raced.ID())
		require.ErrorIs(t, err, port.ErrNotFound, "the update did not bring it back")
	})
}
