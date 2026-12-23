package service

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
)

// memoryReferenceStores holds what ModelReferences reads, for one
// organization.
type memoryReferenceStores struct {
	org         model.Organization
	members     []model.Membership
	teams       []model.Team
	vms         []model.VirtualModel
	middlewares []model.Middleware
	personal    map[model.UserID][]model.PersonalVirtualModel
}

func (s *memoryReferenceStores) GetOrgByID(context.Context, model.OrgID) (model.Organization, error) {
	return s.org, nil
}
func (s *memoryReferenceStores) ListOrgMembers(context.Context, model.OrgID, port.ListOrgMembersOptions) ([]model.Membership, int64, error) {
	return s.members, int64(len(s.members)), nil
}
func (s *memoryReferenceStores) ListOrgTeams(context.Context, model.OrgID) ([]model.Team, error) {
	return s.teams, nil
}
func (s *memoryReferenceStores) ListVirtualModels(context.Context, model.OrgID) ([]model.VirtualModel, error) {
	return s.vms, nil
}
func (s *memoryReferenceStores) ListMiddlewares(context.Context, model.OrgID) ([]model.Middleware, error) {
	return s.middlewares, nil
}
func (s *memoryReferenceStores) ListPersonalVirtualModels(_ context.Context, userID model.UserID) ([]model.PersonalVirtualModel, error) {
	return s.personal[userID], nil
}

// graphNaming is a pipeline whose model node names ref, and whose fallback
// node names fallback.
func graphNaming(t *testing.T, ref, fallback string) *model.PipelineGraph {
	t.Helper()
	modelData, err := json.Marshal(model.ModelNodeData{ProxyName: ref})
	if err != nil {
		t.Fatal(err)
	}
	fallbackData, err := json.Marshal(model.ModelFallbackNodeData{Models: []string{fallback}})
	if err != nil {
		t.Fatal(err)
	}
	return &model.PipelineGraph{Nodes: []model.PipelineNode{
		{ID: "m", Type: model.NodeTypeModel, Data: modelData},
		{ID: "f", Type: model.NodeTypeModelFallback, Data: fallbackData},
	}}
}

func TestModelReferences_FindsWhatReferencesTheModel(t *testing.T) {
	org := model.NewOrganization("tenant", "acme", "Acme", "")
	p := model.NewProvider(org.ID(), "Example", "openai", "https://api.example.com/v1", "key", "USD")
	m := model.NewLLMModelFromBundle(model.NewLLMModelID(), p.ID(), org.ID(), p.CreatedAt(), model.ProviderBundleModel{RealModel: "large", ProxyName: "large"})

	byName := model.NewVirtualModel(org.ID(), "assistant", "")
	byName.SetGraph(graphNaming(t, "large", ""))
	qualified := model.NewVirtualModel(org.ID(), "qualified", "")
	qualified.SetGraph(graphNaming(t, "other", "acme/large"))
	unrelated := model.NewVirtualModel(org.ID(), "unrelated", "")
	unrelated.SetGraph(graphNaming(t, "other", "large-2"))
	mw := model.NewMiddleware(org.ID(), "guard", "")
	mw.SetGraph(graphNaming(t, "large", ""))
	granting := model.NewTeam(org.ID(), "red", "Red", "")
	granting.SetModelGrants([]model.ModelGrant{{ModelID: string(m.ID()), Kind: rbac.ModelKindLLM}})
	sameIDVirtual := model.NewTeam(org.ID(), "blue", "Blue", "")
	sameIDVirtual.SetModelGrants([]model.ModelGrant{{ModelID: string(m.ID()), Kind: rbac.ModelKindVirtual}})
	member := model.NewMembership("ada", org.ID())
	personal := model.NewPersonalVirtualModel("ada", "mine", "")
	personal.SetGraph(graphNaming(t, "acme/large", ""))
	// A personal pipeline names models qualified: a bare name is not ours.
	bare := model.NewPersonalVirtualModel("ada", "bare", "")
	bare.SetGraph(graphNaming(t, "large", ""))

	stores := &memoryReferenceStores{
		org: org, members: []model.Membership{member},
		teams:       []model.Team{granting, sameIDVirtual},
		vms:         []model.VirtualModel{byName, qualified, unrelated},
		middlewares: []model.Middleware{mw},
		personal:    map[model.UserID][]model.PersonalVirtualModel{"ada": {personal, bare}},
	}
	refs, err := NewModelReferences(stores).LLMModelReferences(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range refs {
		got = append(got, r.String())
	}
	want := []string{"virtual_model:assistant", "virtual_model:qualified", "middleware:guard", "team:Red", "personal_virtual_model:mine"}
	if !slices.Equal(got, want) {
		t.Fatalf("references %v, want %v", got, want)
	}
}
