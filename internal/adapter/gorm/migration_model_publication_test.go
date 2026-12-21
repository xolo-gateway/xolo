package gorm

import (
	"testing"

	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	gormpkg "gorm.io/gorm"
)

// TestModelPublicationMigration leaves every model stored before it
// published, and publishes again their projections, which gain the field.
func TestModelPublicationMigration(t *testing.T) {
	db, err := gormpkg.Open(gormlite.Open(":memory:"), &gormpkg.Config{})
	require.NoError(t, err)
	require.NoError(t, MigrateDatabase(t.Context(), db, nil))
	store := NewStore(db)

	var tenant Tenant
	require.NoError(t, db.First(&tenant, "slug = ?", model.DefaultTenantSlug).Error)
	org := model.NewOrganization(model.TenantID(tenant.ID), "acme", "Acme", "")
	require.NoError(t, store.CreateOrg(t.Context(), org))
	provider := model.NewProvider(org.ID(), "OpenAI", "openai", "", "x", "USD")
	require.NoError(t, store.CreateProvider(t.Context(), provider))
	llm := model.NewLLMModel(provider.ID(), org.ID(), "gpt-4o", "gpt-4o", "", 0, 0)
	require.NoError(t, store.CreateLLMModel(t.Context(), llm))
	vm := model.NewVirtualModel(org.ID(), "router", "")
	require.NoError(t, store.CreateVirtualModel(t.Context(), vm))

	// As an older server left them: projections without the field.
	require.NoError(t, db.Model(&ProvisioningProjection{}).Where("family = ?", model.FamilyLLMModel).
		Update("representation", `{"provider_id":"`+string(provider.ID())+`","proxy_name":"gpt-4o","kind":"completion","enabled":true}`).Error)
	require.NoError(t, db.Model(&ProvisioningProjection{}).Where("family = ?", model.FamilyVirtualModel).
		Update("representation", `{"name":"router","description":"","catalog_overrides":null,"graph":{"nodes":[],"edges":[]}}`).Error)
	var events int64
	require.NoError(t, db.Model(&ProvisioningEvent{}).Count(&events).Error)

	require.NoError(t, db.Transaction(func(tx *gormpkg.DB) error { return migrateModelPublication(tx) }))

	stored, err := store.GetLLMModelByID(t.Context(), llm.ID())
	require.NoError(t, err)
	require.True(t, stored.Published())
	storedVM, err := store.GetVirtualModelByID(t.Context(), vm.ID())
	require.NoError(t, err)
	require.True(t, storedVM.Published())

	var projections []ProvisioningProjection
	require.NoError(t, db.Where("family IN ?", []string{model.FamilyLLMModel, model.FamilyVirtualModel}).Order("family").Find(&projections).Error)
	require.Len(t, projections, 2)
	require.JSONEq(t, `{"provider_id":"`+string(provider.ID())+`","proxy_name":"gpt-4o","kind":"completion","enabled":true,"published":true}`, projections[0].Representation)
	require.JSONEq(t, `{"name":"router","description":"","catalog_overrides":null,"graph":{"nodes":[],"edges":[]},"published":true}`, projections[1].Representation)
	var after int64
	require.NoError(t, db.Model(&ProvisioningEvent{}).Count(&after).Error)
	require.Equal(t, events+2, after, "each changed projection is published")
}
