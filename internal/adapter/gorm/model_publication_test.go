package gorm_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	gormpkg "gorm.io/gorm"
)

// TestModelPublication stores whether an LLM model and a virtual model are
// on the API, publishes it in their projections, and lets a provisioning
// client written before it keep its virtual models published (#329).
func TestModelPublication(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := t.Context()
		store := newSeededStore(t, db)
		svc := businessService(store)
		fixture := newOwnershipFixture(t, store)
		f := newBusinessFixture(t, store, svc, fixture)

		// An LLM model is published unless taken off the API.
		llm, err := store.GetLLMModelByID(ctx, f.llm)
		require.NoError(t, err)
		require.True(t, llm.Published())
		hidden := model.NewLLMModel(model.ProviderID(f.provider), fixture.org, "raw-"+uuid.NewString()[:8], "gpt-4o", "", 0, 0)
		hidden.SetPublished(false)
		require.NoError(t, store.CreateLLMModel(ctx, hidden))
		stored, err := store.GetLLMModelByID(ctx, hidden.ID())
		require.NoError(t, err)
		require.False(t, stored.Published())
		scope := model.CommonScope{Family: model.FamilyLLMModel, TenantID: string(testTenantID), OrganizationID: string(fixture.org)}
		item, err := svc.GetCommon(ctx, scope, string(hidden.ID()))
		require.NoError(t, err)
		require.Contains(t, string(item.Representation), `"published":false`)

		hidden.SetPublished(true)
		require.NoError(t, store.SaveLLMModel(ctx, hidden))
		stored, err = store.GetLLMModelByID(ctx, hidden.ID())
		require.NoError(t, err)
		require.True(t, stored.Published())

		// A virtual model put without the field is published.
		vmScope := model.CommonScope{Family: model.FamilyVirtualModel, TenantID: string(testTenantID), OrganizationID: string(fixture.org)}
		item, err = svc.GetCommon(ctx, vmScope, f.virtualModel)
		require.NoError(t, err)
		require.Contains(t, string(item.Representation), `"published":true`)
		again, err := svc.PutVirtualModel(ctx, testTenantID, fixture.org, f.virtualModel, noCondition, virtualModelSettings("router", 0.5))
		require.NoError(t, err)
		require.Equal(t, item.ETag, again.ETag, "absent reads as published: nothing changed")

		// Taken off the API, then back.
		off := virtualModelSettings("router", 0.5)
		published := false
		off.Published = &published
		item, err = svc.PutVirtualModel(ctx, testTenantID, fixture.org, f.virtualModel, noCondition, off)
		require.NoError(t, err)
		require.Contains(t, string(item.Representation), `"published":false`)
		vm, err := store.GetVirtualModelByID(ctx, model.VirtualModelID(f.virtualModel))
		require.NoError(t, err)
		require.False(t, vm.Published())

		_, err = svc.PutVirtualModel(ctx, testTenantID, fixture.org, f.virtualModel, noCondition, virtualModelSettings("router", 0.5))
		require.NoError(t, err)
		vm, err = store.GetVirtualModelByID(ctx, model.VirtualModelID(f.virtualModel))
		require.NoError(t, err)
		require.True(t, vm.Published(), "a full representation without the field publishes it")
	})
}
