package api

import (
	"log/slog"
	"net/http"
	"sort"

	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

// pipelineModelOption is one entry of the model picker in the pipeline editor.
type pipelineModelOption struct {
	// ProxyName is the value a model_name port expects.
	ProxyName string `json:"proxyName"`
	// ID is the ID of the model, by which a middleware designates its targets.
	ID string `json:"id"`
	// Kind is "model", "virtual" or "personal".
	Kind string `json:"kind"`
	// Description helps the user tell models apart; may be empty.
	Description string `json:"description,omitempty"`
	// Group is the provider name of a model and the organization name of a
	// virtual model, empty for a personal one. It is data, not copy: the
	// picker labels each group by kind in the page language, which the API
	// does not resolve.
	Group string `json:"group,omitempty"`
}

// handlePipelineModels lists what a model_name port of the org's pipelines can
// name: the org's enabled models and its virtual models. Both pipeline editors
// embed the picker, so either one's read permission opens it.
func (h *Handler) handlePipelineModels(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	org, err := h.orgStore.GetOrgBySlug(ctx, httpCtx.TenantID(ctx), r.PathValue("orgSlug"))
	if err != nil {
		if errors.Is(err, port.ErrNotFound) {
			writeError(w, http.StatusNotFound, "org not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if allowed, err := h.hasAnyPermission(r, org.ID(), rbac.PipelineModelPermissions()...); err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	} else if !allowed {
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}

	options, err := h.orgModelOptions(r, org, "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, options)
}

// handlePersonalPipelineModels lists what a personal pipeline can name: the
// user's own virtual models (~/name) and, qualified by org slug, the models of
// every organisation the user belongs to that it can use. A personal pipeline
// delegates nothing: it only reaches what its owner can use. With ?vm= naming
// a virtual model that charges a team, only the organization of that team
// offers models, those of the team plus the organization-wide access: the
// proxy refuses the requests to any other organization, and every request
// while the owner is no longer in the team (see proxy.TeamScopeHook). A token
// only offers the models of its organization, and a token bound to a team
// those of that team, whatever the virtual model charges.
func (h *Handler) handlePersonalPipelineModels(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := httpCtx.User(ctx)
	if user == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var charged model.TeamID
	if id := r.URL.Query().Get("vm"); id != "" && h.personalVMStore != nil {
		pvm, err := h.personalVMStore.GetPersonalVirtualModelByID(ctx, model.PersonalVirtualModelID(id))
		switch {
		case err == nil && pvm.UserID() == user.ID():
			charged = pvm.TeamID()
		case err != nil && !errors.Is(err, port.ErrNotFound):
			// Read as no virtual model, the error would offer the models of
			// every organization instead of the charged team's.
			slog.ErrorContext(ctx, "could not get personal virtual model", slogx.Error(err))
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}

	options := []pipelineModelOption{}

	if h.personalVMStore != nil {
		pvms, err := h.personalVMStore.ListPersonalVirtualModels(ctx, user.ID())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		for _, vm := range pvms {
			options = append(options, pipelineModelOption{
				ProxyName:   "~/" + vm.Name(),
				ID:          string(vm.ID()),
				Kind:        "personal",
				Description: vm.Description(),
			})
		}
	}

	// The organizations offered are resolved as GET /api/v1/models does (see
	// callerScope), suspended ones left out: the proxy refuses them.
	scope, err := h.resolveCallerScope(ctx)
	if err != nil {
		writeScopeError(ctx, w, err)
		return
	}
	if scope.team != "" {
		// A token bound to a team charges it in place of the team the
		// virtual model picked (see proxy.TeamScopeHook).
		charged = scope.team
	}
	orgs, err := h.activeOrgs(ctx, scope.orgIDs())
	if err != nil {
		slog.ErrorContext(ctx, "could not get the caller's organizations", slogx.Error(err))
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}

	for _, org := range orgs {
		perms, err := httpCtx.ResolvePermissions(ctx, org.ID())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		usable := func(id, kind string) bool {
			if charged != "" {
				// perms only knows the teams of this organization.
				return perms.InTeam(string(charged)) && perms.CanUseModel(string(charged), id, kind)
			}
			return perms.HasOrgWideModelAccess(kind) || len(perms.TeamsGranting(id, kind)) > 0
		}
		// A personal pipeline reaches what its owner can call: the models
		// off the API are left out, as the proxy refuses them.
		orgOptions, err := h.orgModelOptionsWhere(r, org, org.Slug()+"/", usable, true)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		options = append(options, orgOptions...)
	}

	writeJSON(w, http.StatusOK, options)
}

// orgModelOptions returns the org's models and virtual models, proxy names
// prefixed as given (empty inside the org, "slug/" from a personal pipeline).
func (h *Handler) orgModelOptions(r *http.Request, org model.Organization, prefix string) ([]pipelineModelOption, error) {
	return h.orgModelOptionsWhere(r, org, prefix, nil, false)
}

// orgModelOptionsWhere is orgModelOptions keeping the models usable reports
// true for; a nil usable keeps them all. publishedOnly leaves out the models
// off the API, which only the organization's own pipelines reach.
func (h *Handler) orgModelOptionsWhere(r *http.Request, org model.Organization, prefix string, usable func(id, kind string) bool, publishedOnly bool) ([]pipelineModelOption, error) {
	ctx := r.Context()
	options := []pipelineModelOption{}

	models, err := h.providerStore.ListEnabledLLMModels(ctx, org.ID())
	if err != nil {
		return nil, err
	}
	settings, err := httpCtx.TenantSettings(ctx)
	if err != nil {
		return nil, err
	}
	providerNames := map[model.ProviderID]string{}
	for _, m := range models {
		if publishedOnly && !settings.LLMModelPublished(m) {
			continue
		}
		if usable != nil && !usable(string(m.ID()), rbac.ModelKindLLM) {
			continue
		}
		// A pipeline holds a conversation: it can only call a completion
		// model.
		if m.Kind() != model.ModelKindCompletion {
			continue
		}
		group, ok := providerNames[m.ProviderID()]
		if !ok {
			group = org.Name()
			if p, err := h.providerStore.GetProviderByID(ctx, m.ProviderID()); err == nil {
				group = p.Name()
			}
			providerNames[m.ProviderID()] = group
		}
		options = append(options, pipelineModelOption{
			ProxyName:   prefix + m.ProxyName(),
			ID:          string(m.ID()),
			Kind:        "model",
			Description: m.RealModel(),
			Group:       group,
		})
	}

	vms, err := h.virtualModelStore.ListVirtualModels(ctx, org.ID())
	if err != nil {
		return nil, err
	}
	for _, vm := range vms {
		if publishedOnly && !vm.Published() {
			continue
		}
		if usable != nil && !usable(string(vm.ID()), rbac.ModelKindVirtual) {
			continue
		}
		options = append(options, pipelineModelOption{
			ProxyName:   prefix + vm.Name(),
			ID:          string(vm.ID()),
			Kind:        "virtual",
			Description: vm.Description(),
			Group:       org.Name(),
		})
	}

	sort.SliceStable(options, func(i, j int) bool {
		if options[i].Group != options[j].Group {
			return options[i].Group < options[j].Group
		}
		return options[i].ProxyName < options[j].ProxyName
	})
	return options, nil
}
