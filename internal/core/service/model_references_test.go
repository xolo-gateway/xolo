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
	others      []model.Organization
	members     []model.Membership
	teams       []model.Team
	vms         map[model.OrgID][]model.VirtualModel
	middlewares map[model.OrgID][]model.Middleware
	personal    map[model.UserID][]model.PersonalVirtualModel
}

func (s *memoryReferenceStores) GetOrgByID(context.Context, model.OrgID) (model.Organization, error) {
	return s.org, nil
}
func (s *memoryReferenceStores) ListOrgs(_ context.Context, opts port.ListOrgsOptions) ([]model.Organization, int64, error) {
	if opts.TenantID == nil || *opts.TenantID != s.org.TenantID() {
		return nil, 0, nil
	}
	orgs := append(append([]model.Organization(nil), s.others...), s.org)
	return orgs, int64(len(orgs)), nil
}
func (s *memoryReferenceStores) ListOrgMembers(context.Context, model.OrgID, port.ListOrgMembersOptions) ([]model.Membership, int64, error) {
	return s.members, int64(len(s.members)), nil
}
func (s *memoryReferenceStores) ListOrgTeams(context.Context, model.OrgID) ([]model.Team, error) {
	return s.teams, nil
}
func (s *memoryReferenceStores) ListVirtualModels(_ context.Context, orgID model.OrgID) ([]model.VirtualModel, error) {
	return s.vms[orgID], nil
}
func (s *memoryReferenceStores) ListMiddlewares(_ context.Context, orgID model.OrgID) ([]model.Middleware, error) {
	return s.middlewares[orgID], nil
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
	viaTeam := model.NewVirtualModel(org.ID(), "via-team", "")
	viaTeam.SetGraph(graphNaming(t, "acme/red/large", ""))
	mw := model.NewMiddleware(org.ID(), "guard", "")
	mw.SetGraph(graphNaming(t, "large", ""))
	// A middleware wraps the models it targets, out of its pipeline.
	wrapping := model.NewMiddleware(org.ID(), "wrap", "")
	wrapping.SetTargets([]model.ModelRef{{Kind: model.ModelRefKindLLM, ID: string(m.ID())}})
	notWrapping := model.NewMiddleware(org.ID(), "wrap-other", "")
	notWrapping.SetTargets([]model.ModelRef{{Kind: model.ModelRefKindVirtual, ID: string(m.ID())}})
	// Another organization of the tenant calls it qualified only.
	other := model.NewOrganization("tenant", "globex", "Globex", "")
	crossOrg := model.NewVirtualModel(other.ID(), "borrowed", "")
	crossOrg.SetGraph(graphNaming(t, "acme/large", ""))
	itsOwn := model.NewVirtualModel(other.ID(), "its-own", "")
	itsOwn.SetGraph(graphNaming(t, "large", ""))
	granting := model.NewTeam(org.ID(), "red", "Red", "")
	granting.SetModelGrants([]model.ModelGrant{{ModelID: string(m.ID()), Kind: rbac.ModelKindLLM}})
	sameIDVirtual := model.NewTeam(org.ID(), "blue", "Blue", "")
	sameIDVirtual.SetModelGrants([]model.ModelGrant{{ModelID: string(m.ID()), Kind: rbac.ModelKindVirtual}})
	member := model.NewMembership("ada", org.ID())
	personal := model.NewPersonalVirtualModel("ada", "mine", "")
	personal.SetGraph(graphNaming(t, "acme/large", ""))
	// A bare name in a personal pipeline resolves in the organization of
	// the calling token: maybe ours.
	bare := model.NewPersonalVirtualModel("ada", "bare", "")
	bare.SetGraph(graphNaming(t, "large", ""))
	otherOrg := model.NewPersonalVirtualModel("ada", "elsewhere", "")
	otherOrg.SetGraph(graphNaming(t, "globex/large", ""))

	stores := &memoryReferenceStores{
		org: org, members: []model.Membership{member},
		others:      []model.Organization{other},
		teams:       []model.Team{granting, sameIDVirtual},
		vms:         map[model.OrgID][]model.VirtualModel{org.ID(): {byName, qualified, unrelated, viaTeam}, other.ID(): {crossOrg, itsOwn}},
		middlewares: map[model.OrgID][]model.Middleware{org.ID(): {mw, wrapping, notWrapping}},
		personal:    map[model.UserID][]model.PersonalVirtualModel{"ada": {personal, bare, otherOrg}},
	}
	refs, err := NewModelReferences(stores).LLMModelReferences(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range refs {
		got = append(got, r.String())
	}
	want := []string{
		"virtual_model:assistant", "virtual_model:qualified", "virtual_model:via-team", "middleware:guard", "middleware:wrap",
		"virtual_model:globex/borrowed", "team:Red", "personal_virtual_model:mine", "personal_virtual_model:bare",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("references %v, want %v", got, want)
	}
}

// A proxy name can hold slashes, a Hugging Face ID for instance.
func TestModelReferences_FindsABareReferenceToAProxyNameWithASlash(t *testing.T) {
	org := model.NewOrganization("tenant", "acme", "Acme", "")
	p := model.NewProvider(org.ID(), "Example", "openai", "https://api.example.com/v1", "key", "USD")
	m := model.NewLLMModelFromBundle(model.NewLLMModelID(), p.ID(), org.ID(), p.CreatedAt(), model.ProviderBundleModel{RealModel: "meta-llama/Llama", ProxyName: "meta-llama/Llama"})
	bare := model.NewVirtualModel(org.ID(), "bare", "")
	bare.SetGraph(graphNaming(t, "meta-llama/Llama", ""))
	qualified := model.NewVirtualModel(org.ID(), "qualified", "")
	qualified.SetGraph(graphNaming(t, "other", "acme/meta-llama/Llama"))
	stores := &memoryReferenceStores{org: org, vms: map[model.OrgID][]model.VirtualModel{org.ID(): {bare, qualified}}}
	refs, err := NewModelReferences(stores).LLMModelReferences(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 {
		t.Fatalf("references %v, want both virtual models", refs)
	}
}
