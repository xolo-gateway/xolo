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
	ListOrgs(ctx context.Context, opts port.ListOrgsOptions) ([]model.Organization, int64, error)
	ListOrgMembers(ctx context.Context, orgID model.OrgID, opts port.ListOrgMembersOptions) ([]model.Membership, int64, error)
	ListOrgTeams(ctx context.Context, orgID model.OrgID) ([]model.Team, error)
	ListVirtualModels(ctx context.Context, orgID model.OrgID) ([]model.VirtualModel, error)
	ListMiddlewares(ctx context.Context, orgID model.OrgID) ([]model.Middleware, error)
	ListPersonalVirtualModels(ctx context.Context, userID model.UserID) ([]model.PersonalVirtualModel, error)
}

// ModelReferences finds the references of a real model: the static model
// references of the pipelines of the virtual models and middlewares of its
// tenant's organizations and of its organization members' personal virtual
// models, the explicit targets of its organization's middlewares, and the
// model grants of its organization's teams.
type ModelReferences struct {
	stores ModelReferenceStores
}

// NewModelReferences reads the references from stores.
func NewModelReferences(stores ModelReferenceStores) *ModelReferences {
	return &ModelReferences{stores: stores}
}

// LLMModelReferences implements LLMModelReferenceFinder. A pipeline of the
// model's organization names it by its proxy name, or qualified with the
// organization slug, and possibly one of its teams; a pipeline of another
// organization of the tenant only qualified. A personal pipeline names it
// either way, a bare name resolving in the organization of the calling token,
// and only a member of the model's organization can call it from there. Only
// its organization's middlewares and teams target it by ID.
func (r *ModelReferences) LLMModelReferences(ctx context.Context, m model.LLMModel) ([]ModelReference, error) {
	org, err := r.stores.GetOrgByID(ctx, m.OrgID())
	if err != nil {
		return nil, errors.WithStack(err)
	}
	teams, err := r.stores.ListOrgTeams(ctx, org.ID())
	if err != nil {
		return nil, errors.WithStack(err)
	}
	teamSlugs := make(map[string]bool, len(teams))
	for _, team := range teams {
		teamSlugs[team.Slug()] = true
	}
	names := func(graph *model.PipelineGraph, local bool) bool {
		return slices.ContainsFunc(model.StaticModelRefs(graph), func(ref string) bool {
			if local && ref == m.ProxyName() {
				// A proxy name can contain slashes: the router falls back
				// on it when its first segment names no organization.
				return true
			}
			name, ok := model.ParseModelName(ref, func(orgSlug, segment string) bool {
				return orgSlug == org.Slug() && teamSlugs[segment]
			})
			if !ok || name.Local != m.ProxyName() {
				return false
			}
			return name.Org == org.Slug()
		})
	}

	var refs []ModelReference
	tenantID := org.TenantID()
	orgs, _, err := r.stores.ListOrgs(ctx, port.ListOrgsOptions{TenantID: &tenantID})
	if err != nil {
		return nil, errors.WithStack(err)
	}
	// Its own organization first.
	slices.SortStableFunc(orgs, func(a, b model.Organization) int {
		switch {
		case a.ID() == org.ID():
			return -1
		case b.ID() == org.ID():
			return 1
		}
		return 0
	})
	for _, o := range orgs {
		own := o.ID() == org.ID()
		prefix := ""
		if !own {
			prefix = o.Slug() + "/"
		}
		vms, err := r.stores.ListVirtualModels(ctx, o.ID())
		if err != nil {
			return nil, errors.WithStack(err)
		}
		for _, vm := range vms {
			if names(vm.Graph(), own) {
				refs = append(refs, ModelReference{ModelReferenceVirtualModel, prefix + vm.Name()})
			}
		}
		middlewares, err := r.stores.ListMiddlewares(ctx, o.ID())
		if err != nil {
			return nil, errors.WithStack(err)
		}
		for _, mw := range middlewares {
			targets := own && slices.ContainsFunc(mw.Targets(), func(t model.ModelRef) bool {
				return t.Kind == model.ModelRefKindLLM && t.ID == string(m.ID())
			})
			if targets || names(mw.Graph(), own) {
				refs = append(refs, ModelReference{ModelReferenceMiddleware, prefix + mw.Name()})
			}
		}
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
			// A bare name resolves in the organization of the calling
			// token: maybe this one.
			if names(vm.Graph(), true) {
				refs = append(refs, ModelReference{ModelReferencePersonalVirtualModel, vm.Name()})
			}
		}
	}
	return refs, nil
}

var _ LLMModelReferenceFinder = &ModelReferences{}
