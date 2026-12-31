package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	"github.com/xolo-gateway/xolo/internal/core/secretcleanup"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// ─── Request / response shapes ───────────────────────────────────────────────

// The graph GET/PUT logic and JSON response shape are shared with middlewares
// via pipeline_entity.go (pipelineResource, toEntityResponse).

type virtualModelRequest struct {
	Name        string               `json:"name"`
	Description string               `json:"description"`
	Graph       *model.PipelineGraph `json:"graph,omitempty"`
}

// vmResource adapts the virtual model store to the generic pipeline graph handlers.
func (h *Handler) vmResource() pipelineResource {
	return pipelineResource{
		get: func(ctx context.Context, id string) (model.PipelineEntity, error) {
			vm, err := h.virtualModelStore.GetVirtualModelByID(ctx, model.VirtualModelID(id))
			if err != nil {
				return nil, err
			}
			return vm.(model.PipelineEntity), nil
		},
		save: func(ctx context.Context, e model.PipelineEntity) error {
			return h.virtualModelStore.SaveVirtualModel(ctx, e.(model.VirtualModel))
		},
		others: func(ctx context.Context, e model.PipelineEntity) ([]model.NamedGraph, error) {
			return h.orgPipelineGraphs(ctx, e.OrgID(), model.FamilyVirtualModel, e.EntityID())
		},
		readPerm:  rbac.PermVirtualModelsRead,
		writePerm: rbac.PermVirtualModelsWrite,
		notFound:  "virtual model not found",
	}
}

type nodeTypeDescriptor struct {
	Type       model.PipelineNodeType `json:"type"`
	PluginName string                 `json:"pluginName,omitempty"`
	// Version is the plugin's own version, shown in the editor palette. It is
	// empty for built-in node types, which are versioned with the server.
	Version      string                  `json:"version,omitempty"`
	Label        string                  `json:"label"`
	Description  string                  `json:"description"`
	InputPorts   []*proto.PortDescriptor `json:"inputPorts"`
	OutputPorts  []*proto.PortDescriptor `json:"outputPorts"`
	ConfigSchema string                  `json:"configSchema,omitempty"`
	HasUI        bool                    `json:"hasUI"`
	// DocumentationURL is the page of the node type, empty when it has none.
	// DocumentationLanguage is its language, empty when unknown.
	DocumentationURL      string `json:"documentationUrl,omitempty"`
	DocumentationLanguage string `json:"documentationLanguage,omitempty"`
}

// ─── List ─────────────────────────────────────────────────────────────────────

func (h *Handler) handleListVirtualModels(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")

	org, err := h.orgStore.GetOrgBySlug(ctx, httpCtx.TenantID(ctx), orgSlug)
	if err != nil {
		if errors.Is(err, port.ErrNotFound) {
			http.Error(w, "org not found", http.StatusNotFound)
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	if allowed, err := h.hasPermission(r, org.ID(), rbac.PermVirtualModelsRead); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	} else if !allowed {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	vms, err := h.virtualModelStore.ListVirtualModels(ctx, org.ID())
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	out := make([]pipelineEntityResponse, 0, len(vms))
	for _, vm := range vms {
		out = append(out, toVMResponse(vm))
	}
	writeJSON(w, http.StatusOK, out)
}

// ─── Create ───────────────────────────────────────────────────────────────────

func (h *Handler) handleCreateVirtualModel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")

	org, err := h.orgStore.GetOrgBySlug(ctx, httpCtx.TenantID(ctx), orgSlug)
	if err != nil {
		if errors.Is(err, port.ErrNotFound) {
			http.Error(w, "org not found", http.StatusNotFound)
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	if allowed, err := h.hasPermission(r, org.ID(), rbac.PermVirtualModelsWrite); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	} else if !allowed {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	var req virtualModelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.Name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	if h.rejectModelName(w, r, org.ID(), req.Name) || h.rejectGraph(w, r, req.Graph) {
		return
	}
	if rejectPluginNodeConflict(w, req.Graph, nil, func() ([]model.NamedGraph, error) {
		return h.orgPipelineGraphs(ctx, org.ID(), "", "")
	}) {
		return
	}

	vm := model.NewVirtualModel(org.ID(), req.Name, req.Description)
	if req.Graph != nil {
		vm.SetGraph(req.Graph)
	}

	if err := h.virtualModelStore.CreateVirtualModel(ctx, vm); err != nil {
		if rejectLocked(w, err) {
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusCreated, toVMResponse(vm))
}

// ─── Get ──────────────────────────────────────────────────────────────────────

func (h *Handler) handleGetVirtualModel(w http.ResponseWriter, r *http.Request) {
	h.serveGetEntity(w, r, h.vmResource(), r.PathValue("vmID"))
}

// ─── Update ───────────────────────────────────────────────────────────────────

func (h *Handler) handleUpdateVirtualModel(w http.ResponseWriter, r *http.Request) {
	h.serveUpdateEntity(w, r, h.vmResource(), r.PathValue("vmID"))
}

// ─── Delete ───────────────────────────────────────────────────────────────────

func (h *Handler) handleDeleteVirtualModel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vmID := model.VirtualModelID(r.PathValue("vmID"))

	vm, err := h.virtualModelStore.GetVirtualModelByID(ctx, vmID)
	if err != nil {
		if errors.Is(err, port.ErrNotFound) {
			http.Error(w, "virtual model not found", http.StatusNotFound)
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	if allowed, err := h.hasPermission(r, vm.OrgID(), rbac.PermVirtualModelsWrite); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	} else if !allowed {
		http.Error(w, "virtual model not found", http.StatusNotFound)
		return
	}

	if err := h.virtualModelStore.DeleteVirtualModel(ctx, vmID); err != nil {
		if rejectLocked(w, err) {
			return
		}
		if errors.Is(err, port.ErrNotFound) {
			http.Error(w, "virtual model not found", http.StatusNotFound)
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	if err := secretcleanup.PruneRemovedNodes(ctx, h.secretStore, string(vm.OrgID()), vm.Graph(), nil); err != nil {
		slog.ErrorContext(ctx, "could not prune secrets for deleted virtual model", slog.Any("error", err))
	}

	w.WriteHeader(http.StatusNoContent)
}

// ─── Pipeline node types ──────────────────────────────────────────────────────

func (h *Handler) handlePipelineNodeTypes(w http.ResponseWriter, r *http.Request) {
	var out []nodeTypeDescriptor

	// Built-in node types.
	out = append(out,
		nodeTypeDescriptor{
			Type:        model.NodeTypeGenerator,
			Label:       "Requête",
			Description: "Point d'entrée du pipeline — matérialise la requête LLM entrante.",
			InputPorts:  []*proto.PortDescriptor{},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "request", PortType: string(model.PortTypeRequest), Required: true},
			},
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeSink,
			Label:       "Réponse",
			Description: "Point de sortie du pipeline — collecte la réponse LLM finale.",
			InputPorts: []*proto.PortDescriptor{
				{Name: "response", PortType: string(model.PortTypeResponse), Required: true},
			},
			OutputPorts: []*proto.PortDescriptor{},
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeValue,
			Label:       "Valeur",
			Description: "Émet une valeur statique (string, number ou boolean) sur son port de sortie.",
			InputPorts:  []*proto.PortDescriptor{},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "value", PortType: string(model.PortTypeString)},
			},
			ConfigSchema: `{"type":"object","properties":{"portType":{"type":"string","enum":["string","number","boolean"]},"value":{"type":"string"}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeModelRef,
			Label:       "Référence de modèle",
			Description: "Émet le nom d'un modèle (classique ou virtuel) choisi dans le catalogue, à brancher sur tout port model_name.",
			InputPorts:  []*proto.PortDescriptor{},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "model_name", PortType: string(model.PortTypeString)},
			},
			ConfigSchema: `{"type":"object","properties":{"proxyName":{"type":"string","title":"Modèle"}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeModelFallback,
			Label:       "Modèle avec repli",
			Description: "Appelle le premier modèle de la liste et passe au suivant en cas d'échec (erreur, délai, 429). Modèles réels uniquement.",
			InputPorts: []*proto.PortDescriptor{
				{Name: "request", PortType: string(model.PortTypeRequest), Required: true},
				{Name: "model_name", PortType: string(model.PortTypeString)},
			},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "response", PortType: string(model.PortTypeResponse), Required: true},
			},
			ConfigSchema: `{"type":"object","properties":{"models":{"type":"array","title":"Modèles, par ordre de préférence","items":{"type":"string"}}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeCompare,
			Label:       "Comparaison",
			Description: "Compare un nombre à un seuil, ou une chaîne (port text) à une valeur attendue, et émet un booléen.",
			InputPorts: []*proto.PortDescriptor{
				{Name: "value", PortType: string(model.PortTypeNumber)},
				{Name: "threshold", PortType: string(model.PortTypeNumber)},
				{Name: "text", PortType: string(model.PortTypeString)},
			},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "result", PortType: string(model.PortTypeBoolean)},
			},
			ConfigSchema: `{"type":"object","properties":{"op":{"type":"string","title":"Opérateur","description":"Sur text, seuls eq et ne s'appliquent ; gt, gte, lt et lte sont une erreur.","enum":["gt","gte","lt","lte","eq","ne"],"default":"gt"},"threshold":{"type":"number","title":"Seuil (si le port threshold n'est pas connecté)","default":0.5},"expected":{"type":"string","title":"Chaîne attendue (port text)","description":"Obligatoire quand le port text est connecté. Comparée sans tenir compte de la casse ni des espaces autour."}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeSelect,
			Label:       "Sélection",
			Description: "Émet l'une de deux chaînes selon un booléen.",
			InputPorts: []*proto.PortDescriptor{
				{Name: "condition", PortType: string(model.PortTypeBoolean), Required: true},
				{Name: "when_true", PortType: string(model.PortTypeString), Required: true},
				{Name: "when_false", PortType: string(model.PortTypeString), Required: true},
			},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "value", PortType: string(model.PortTypeString)},
			},
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeBlock,
			Label:       "Blocage",
			Description: "Refuse la requête (403) quand le booléen reçu est vrai et enregistre un événement request.blocked. Permet de composer une politique de refus à partir de plusieurs signaux.",
			InputPorts: []*proto.PortDescriptor{
				{Name: "condition", PortType: string(model.PortTypeBoolean), Required: true},
			},
			OutputPorts:  []*proto.PortDescriptor{},
			ConfigSchema: `{"type":"object","properties":{"message":{"type":"string","title":"Message renvoyé à l'appelant","format":"multiline"}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeMath,
			Label:       "Calcul",
			Description: "Combine jusqu'à quatre nombres : somme, moyenne, min, max, produit ou moyenne pondérée.",
			InputPorts: []*proto.PortDescriptor{
				{Name: "a", PortType: string(model.PortTypeNumber)},
				{Name: "b", PortType: string(model.PortTypeNumber)},
				{Name: "c", PortType: string(model.PortTypeNumber)},
				{Name: "d", PortType: string(model.PortTypeNumber)},
			},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "result", PortType: string(model.PortTypeNumber)},
			},
			ConfigSchema: `{"type":"object","properties":{"op":{"type":"string","title":"Opération","enum":["sum","avg","min","max","product","weighted"],"default":"sum"},"weights":{"type":"array","title":"Poids de a, b, c, d (moyenne pondérée)","items":{"type":"number"}}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeSample,
			Label:       "Échantillonnage",
			Description: "Sélectionne un pourcentage du trafic, de façon stable par utilisateur ou par jeton, pour un déploiement progressif.",
			InputPorts:  []*proto.PortDescriptor{},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "selected", PortType: string(model.PortTypeBoolean)},
				{Name: "bucket", PortType: string(model.PortTypeNumber)},
			},
			ConfigSchema: `{"type":"object","properties":{"percent":{"type":"number","title":"Pourcentage sélectionné","minimum":0,"maximum":100,"default":10},"key":{"type":"string","title":"Stabilité","description":"user : même côté pour un même utilisateur ; token : par jeton ; random : tirage à chaque requête.","enum":["user","token","random"],"default":"user"},"salt":{"type":"string","title":"Sel","description":"Change la répartition sans changer le pourcentage."}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeContext,
			Label:       "Contexte",
			Description: "Expose ce que la passerelle sait de la requête : utilisateur, organisation, équipe, jeton, modèle demandé, heure et jour.",
			InputPorts:  []*proto.PortDescriptor{},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "user_id", PortType: string(model.PortTypeString)},
				{Name: "org_id", PortType: string(model.PortTypeString)},
				{Name: "token_id", PortType: string(model.PortTypeString)},
				{Name: "display_name", PortType: string(model.PortTypeString)},
				{Name: "team_id", PortType: string(model.PortTypeString)},
				{Name: "team_slug", PortType: string(model.PortTypeString)},
				{Name: "requested_model", PortType: string(model.PortTypeString)},
				{Name: "hour", PortType: string(model.PortTypeNumber)},
				{Name: "weekday", PortType: string(model.PortTypeString)},
				{Name: "is_weekend", PortType: string(model.PortTypeBoolean)},
			},
			ConfigSchema: `{"type":"object","properties":{"timezone":{"type":"string","title":"Fuseau horaire (IANA)","description":"Ex. Europe/Paris. UTC par défaut."}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeDateRange,
			Label:       "Période",
			Description: "Émet vrai pendant les périodes indiquées, en jours entiers, bornes comprises. À brancher sur select ou block.",
			InputPorts:  []*proto.PortDescriptor{},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "active", PortType: string(model.PortTypeBoolean)},
			},
			ConfigSchema: `{"type":"object","properties":{"ranges":{"type":"array","title":"Périodes","description":"Du premier au dernier jour, compris. Une borne vide laisse la période ouverte de ce côté. Annuel répète la période chaque année, sans tenir compte de l'année des dates.","items":{"type":"object","properties":{"start":{"type":"string","format":"date","title":"Début"},"end":{"type":"string","format":"date","title":"Fin"},"yearly":{"type":"boolean","title":"Annuel"}}}},"timezone":{"type":"string","title":"Fuseau horaire (IANA)","description":"Ex. Europe/Paris. UTC par défaut."}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeTrace,
			Label:       "Trace",
			Description: "Enregistre les valeurs connectées dans un événement Xolo (type pipeline.trace) pour observer le pipeline en production. Les ports d'entrée se déclarent dans la configuration. Le port condition, s'il est connecté, n'enregistre l'événement que lorsqu'il est vrai.",
			InputPorts: []*proto.PortDescriptor{
				{Name: model.TraceConditionPort, PortType: string(model.PortTypeBoolean)},
			},
			OutputPorts:  []*proto.PortDescriptor{},
			ConfigSchema: `{"type":"object","properties":{"severity":{"type":"string","title":"Sévérité","enum":["info","warning","error"],"default":"info"},"inputs":{"type":"array","title":"Ports d'entrée","items":{"type":"object","properties":{"name":{"type":"string","title":"Nom"},"portType":{"type":"string","title":"Type","enum":["string","number","boolean","request","response"]}},"required":["name"]}}}}`,
		},
		nodeTypeDescriptor{
			Type:         model.NodeTypeNote,
			Label:        "Note",
			Description:  "Texte libre sur le canevas, sans effet à l'exécution.",
			InputPorts:   []*proto.PortDescriptor{},
			OutputPorts:  []*proto.PortDescriptor{},
			ConfigSchema: `{"type":"object","properties":{"text":{"type":"string","title":"Texte","format":"multiline"}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeModel,
			Label:       "Modèle LLM",
			Description: "Appelle un modèle LLM réel. model_name peut venir d'un port connecté ou d'une config statique.",
			InputPorts: []*proto.PortDescriptor{
				{Name: "request", PortType: string(model.PortTypeRequest), Required: true},
				{Name: "model_name", PortType: string(model.PortTypeString), Required: false},
			},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "response", PortType: string(model.PortTypeResponse), Required: true},
			},
			ConfigSchema: `{"type":"object","properties":{"proxyName":{"type":"string","title":"Nom proxy (statique)"}}}`,
		},
	)

	for i := range out {
		h.setDocumentation(&out[i], nil)
	}

	// Plugin node types from loaded plugins.
	if h.pluginManager != nil {
		for _, desc := range h.pluginManager.List() {
			nd := nodeTypeDescriptor{
				Type:         model.NodeTypePlugin,
				PluginName:   desc.Name,
				Version:      desc.Version,
				Label:        desc.Name,
				Description:  desc.Description,
				InputPorts:   desc.InputPorts,
				OutputPorts:  desc.OutputPorts,
				ConfigSchema: desc.ConfigSchema,
				HasUI:        h.pluginManager.HTTPPort(desc.Name) > 0,
			}
			// Default ports if plugin didn't declare any.
			if nd.InputPorts == nil {
				nd.InputPorts = []*proto.PortDescriptor{}
			}
			if nd.OutputPorts == nil {
				nd.OutputPorts = []*proto.PortDescriptor{}
			}
			h.setDocumentation(&nd, desc)
			out = append(out, nd)
		}
	}

	writeJSON(w, http.StatusOK, out)
}

// ─── Export ───────────────────────────────────────────────────────────────────

func (h *Handler) handleExportVirtualModel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	vmID := model.VirtualModelID(r.PathValue("vmID"))

	vm, err := h.virtualModelStore.GetVirtualModelByID(ctx, vmID)
	if err != nil {
		if errors.Is(err, port.ErrNotFound) {
			http.Error(w, "virtual model not found", http.StatusNotFound)
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	if allowed, err := h.hasPermission(r, vm.OrgID(), rbac.PermVirtualModelsRead); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	} else if !allowed {
		http.Error(w, "virtual model not found", http.StatusNotFound)
		return
	}

	bundle := model.PipelineBundle{
		Version:     "1",
		ExportedAt:  time.Now().UTC(),
		Name:        vm.Name(),
		Description: vm.Description(),
		Graph:       vm.Graph(),
	}
	published := vm.Published()
	bundle.Published = &published

	filename := fmt.Sprintf("pipeline-%s.json", sanitizeFilename(vm.Name()))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(bundle)
}

// ─── Import ───────────────────────────────────────────────────────────────────

func (h *Handler) handleImportVirtualModel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")

	org, err := h.orgStore.GetOrgBySlug(ctx, httpCtx.TenantID(ctx), orgSlug)
	if err != nil {
		if errors.Is(err, port.ErrNotFound) {
			http.Error(w, "org not found", http.StatusNotFound)
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	if allowed, err := h.hasPermission(r, org.ID(), rbac.PermVirtualModelsWrite); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	} else if !allowed {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	var bundle model.PipelineBundle
	if err := json.NewDecoder(r.Body).Decode(&bundle); err != nil {
		http.Error(w, "invalid bundle JSON", http.StatusBadRequest)
		return
	}
	if bundle.Name == "" {
		http.Error(w, "bundle must contain a non-empty name", http.StatusBadRequest)
		return
	}
	if h.rejectModelName(w, r, org.ID(), bundle.Name) || h.rejectGraph(w, r, bundle.Graph) {
		return
	}
	// A bundle exported from this organization, or imported twice, names
	// plugin nodes another pipeline already places: they get IDs of their own.
	bundle.Graph, err = ownPluginNodes(bundle.Graph, func() ([]model.NamedGraph, error) {
		return h.orgPipelineGraphs(ctx, org.ID(), "", "")
	})
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	var vm *model.BaseVirtualModel
	baseName := bundle.Name
	for attempt := 0; attempt <= 10; attempt++ {
		name := baseName
		if attempt > 0 {
			name = fmt.Sprintf("%s (%d)", baseName, attempt)
		}
		vm = model.NewVirtualModel(org.ID(), name, bundle.Description)
		if bundle.Graph != nil {
			vm.SetGraph(bundle.Graph)
		}
		if bundle.Published != nil {
			vm.SetPublished(*bundle.Published)
		}
		err := h.virtualModelStore.CreateVirtualModel(ctx, vm)
		if err == nil {
			break
		}
		if rejectLocked(w, err) {
			return
		}
		if errors.Is(err, port.ErrAlreadyExists) {
			if attempt == 10 {
				http.Error(w, "un modèle virtuel avec ce nom existe déjà (10 tentatives épuisées)", http.StatusConflict)
				return
			}
			continue
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusCreated, toVMResponse(vm))
}

// ─── Helpers ─────────────────────────────────────────────────────────────────

func sanitizeFilename(name string) string {
	replacer := strings.NewReplacer(
		"/", "-", "\\", "-", ":", "-", "*", "-",
		"?", "-", "\"", "-", "<", "-", ">", "-", "|", "-",
	)
	return replacer.Replace(name)
}

func toVMResponse(vm model.VirtualModel) pipelineEntityResponse {
	return toEntityResponse(vm.(model.PipelineEntity))
}
