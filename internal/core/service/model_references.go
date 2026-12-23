package service

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
)

// LLMModelReferenceFinder finds what still references a real model.
type LLMModelReferenceFinder interface {
	// LLMModelReferences lists what references m, each as a ModelReference;
	// none when nothing does.
	LLMModelReferences(ctx context.Context, m model.LLMModel) ([]ModelReference, error)
}

// ModelReference is something that references a real model: a virtual model,
// a middleware or a personal virtual model whose pipeline names it, or a team
// that grants it.
type ModelReference struct {
	// Kind is one of the ModelReference* kinds, Name the name of what
	// references the model.
	Kind string
	Name string
}

const (
	ModelReferenceVirtualModel         = "virtual_model"
	ModelReferenceMiddleware           = "middleware"
	ModelReferencePersonalVirtualModel = "personal_virtual_model"
	ModelReferenceTeam                 = "team"
)

func (r ModelReference) String() string { return r.Kind + ":" + r.Name }

// ModelReferenceStores are the stores ModelReferences reads.
type ModelReferenceStores interface {
	GetOrgByID(ctx context.Context, id model.OrgID) (model.Organization, error)
	ListOrgMembers(ctx context.Context, orgID model.OrgID, opts port.ListOrgMembersOptions) ([]model.Membership, int64, error)
	ListOrgTeams(ctx context.Context, orgID model.OrgID) ([]model.Team, error)
	ListVirtualModels(ctx context.Context, orgID model.OrgID) ([]model.VirtualModel, error)
	ListMiddlewares(ctx context.Context, orgID model.OrgID) ([]model.Middleware, error)
	ListPersonalVirtualModels(ctx context.Context, userID model.UserID) ([]model.PersonalVirtualModel, error)
}

// ModelReferences finds the references of a real model in its organization:
// the static model references of the pipelines of its virtual models, its
// middlewares and its members' personal virtual models, and the model grants
// of its teams.
type ModelReferences struct {
	stores ModelReferenceStores
}

// NewModelReferences reads the references from stores.
func NewModelReferences(stores ModelReferenceStores) *ModelReferences {
	return &ModelReferences{stores: stores}
}

// LLMModelReferences implements LLMModelReferenceFinder. An organization
// pipeline names the model by its proxy name, or qualified with the
// organization slug; a personal one always qualified.
func (r *ModelReferences) LLMModelReferences(ctx context.Context, m model.LLMModel) ([]ModelReference, error) {
	org, err := r.stores.GetOrgByID(ctx, m.OrgID())
	if err != nil {
		return nil, errors.WithStack(err)
	}
	qualified := org.Slug() + "/" + m.ProxyName()
	names := func(graph *model.PipelineGraph, local bool) bool {
		return slices.ContainsFunc(model.StaticModelRefs(graph), func(ref string) bool {
			return ref == qualified || (local && ref == m.ProxyName())
		})
	}

	var refs []ModelReference
	vms, err := r.stores.ListVirtualModels(ctx, org.ID())
	if err != nil {
		return nil, errors.WithStack(err)
	}
	for _, vm := range vms {
		if names(vm.Graph(), true) {
			refs = append(refs, ModelReference{ModelReferenceVirtualModel, vm.Name()})
		}
	}
	middlewares, err := r.stores.ListMiddlewares(ctx, org.ID())
	if err != nil {
		return nil, errors.WithStack(err)
	}
	for _, mw := range middlewares {
		if names(mw.Graph(), true) {
			refs = append(refs, ModelReference{ModelReferenceMiddleware, mw.Name()})
		}
	}
	teams, err := r.stores.ListOrgTeams(ctx, org.ID())
	if err != nil {
		return nil, errors.WithStack(err)
	}
	for _, team := range teams {
		if slices.ContainsFunc(team.ModelGrants(), func(g model.ModelGrant) bool {
			return g.Kind == rbac.ModelKindLLM && g.ModelID == string(m.ID())
		}) {
			refs = append(refs, ModelReference{ModelReferenceTeam, team.Name()})
		}
	}
	members, _, err := r.stores.ListOrgMembers(ctx, org.ID(), port.ListOrgMembersOptions{})
	if err != nil {
		return nil, errors.WithStack(err)
	}
	for _, member := range members {
		personal, err := r.stores.ListPersonalVirtualModels(ctx, member.UserID())
		if err != nil {
			return nil, errors.WithStack(err)
		}
		for _, vm := range personal {
			if names(vm.Graph(), false) {
				refs = append(refs, ModelReference{ModelReferencePersonalVirtualModel, vm.Name()})
			}
		}
	}
	return refs, nil
}

var _ LLMModelReferenceFinder = &ModelReferences{}
