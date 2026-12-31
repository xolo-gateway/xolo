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
			Description: "Point d'entrée du pipeline : la requête de l'appelant, telle que reçue. L'éditeur le place dans chaque graphe : ne pas en ajouter un second.",
			InputPorts:  []*proto.PortDescriptor{},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "request", PortType: string(model.PortTypeRequest), Required: true, Description: "La requête reçue : messages, outils et réglages. Peut alimenter plusieurs nœuds : ceux qui l'analysent en parallèle, et celui qui la réécrit ou le modèle."},
			},
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeSink,
			Label:       "Réponse",
			Description: "Point de sortie du pipeline : la réponse renvoyée à l'appelant. L'éditeur le place dans chaque graphe : ne pas en ajouter un second.",
			InputPorts: []*proto.PortDescriptor{
				{Name: "response", PortType: string(model.PortTypeResponse), Required: true, Description: "La réponse d'un nœud model ou model_fallback, ou d'un plugin qui répond à la place du modèle."},
			},
			OutputPorts: []*proto.PortDescriptor{},
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeValue,
			Label:       "Valeur",
			Description: "Émet une valeur fixe (string, number ou boolean), pour alimenter un port qu'on ne calcule pas : un seuil, une sensibilité. Pour un nom de modèle, préférer model_ref.",
			InputPorts:  []*proto.PortDescriptor{},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "value", PortType: string(model.PortTypeString), Description: "La valeur configurée, du type choisi dans portType."},
			},
			ConfigSchema: `{"type":"object","properties":{"portType":{"type":"string","title":"Type","description":"Type du port de sortie.","enum":["string","number","boolean"]},"value":{"type":"string","title":"Valeur","description":"La valeur, écrite en texte quel que soit son type : 0.6, true, bonjour."}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeModelRef,
			Label:       "Référence de modèle",
			Description: "Émet le nom d'un modèle (classique ou virtuel) choisi dans le catalogue, à brancher sur un port model_name ou sur les branches when_true et when_false d'un select. Sert à choisir le modèle à l'exécution.",
			InputPorts:  []*proto.PortDescriptor{},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "model_name", PortType: string(model.PortTypeString), Description: "Le nom du modèle choisi."},
			},
			ConfigSchema: `{"type":"object","properties":{"proxyName":{"type":"string","title":"Modèle","description":"Nom du modèle, tel qu'il figure au catalogue."}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeModelFallback,
			Label:       "Modèle avec repli",
			Description: "Appelle le premier modèle de la liste et passe au suivant en cas d'échec (erreur du fournisseur, délai dépassé, 429, budget ou plan épuisé), tant que la réponse n'a pas commencé. À préférer à model quand la disponibilité compte. Modèles réels uniquement, pas de modèle virtuel.",
			InputPorts: []*proto.PortDescriptor{
				{Name: "request", PortType: string(model.PortTypeRequest), Required: true, Description: "La requête à envoyer, après les nœuds qui la réécrivent."},
				{Name: "model_name", PortType: string(model.PortTypeString), Description: "Facultatif : un modèle à essayer avant ceux de la liste."},
			},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "response", PortType: string(model.PortTypeResponse), Required: true, Description: "La réponse du premier modèle qui a répondu, à relier au sink."},
			},
			ConfigSchema: `{"type":"object","properties":{"models":{"type":"array","title":"Modèles, par ordre de préférence","description":"Noms de modèles réels, essayés dans cet ordre.","items":{"type":"string"}}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeCompare,
			Label:       "Comparaison",
			Description: "Compare un nombre à un seuil, ou un texte à une valeur attendue, et émet un booléen. Transforme un score ou une catégorie en condition pour select, block ou trace. Connecter value ou text, jamais les deux.",
			InputPorts: []*proto.PortDescriptor{
				{Name: "value", PortType: string(model.PortTypeNumber), Description: "Le nombre à comparer, à gauche de l'opérateur : value gte threshold."},
				{Name: "threshold", PortType: string(model.PortTypeNumber), Description: "Facultatif : le seuil, quand il est calculé par un autre nœud. Sinon, celui des réglages."},
				{Name: "text", PortType: string(model.PortTypeString), Description: "Le texte à comparer à expected, une catégorie par exemple. Seuls eq et ne s'appliquent."},
			},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "result", PortType: string(model.PortTypeBoolean), Description: "Vrai quand la comparaison est vérifiée. Avec eq, quand le texte est la valeur attendue ; avec ne, quand il en diffère, quel qu'il soit."},
			},
			ConfigSchema: `{"type":"object","properties":{"op":{"type":"string","title":"Opérateur","description":"gt : supérieur ; gte : supérieur ou égal ; lt : inférieur ; lte : inférieur ou égal ; eq : égal ; ne : différent. Sur text, seuls eq et ne s'appliquent ; gt, gte, lt et lte sont une erreur.","enum":["gt","gte","lt","lte","eq","ne"],"default":"gt"},"threshold":{"type":"number","title":"Seuil (si le port threshold n'est pas connecté)","description":"Le nombre auquel value est comparé.","default":0.5},"expected":{"type":"string","title":"Chaîne attendue (port text)","description":"Obligatoire quand le port text est connecté. Comparée sans tenir compte de la casse ni des espaces autour."}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeSelect,
			Label:       "Sélection",
			Description: "Émet l'un de deux textes selon un booléen : si condition, when_true, sinon when_false. Avec deux model_ref en entrée et model_name en sortie, choisit le modèle qui répond. Enchaîner plusieurs select pour plus de deux choix.",
			InputPorts: []*proto.PortDescriptor{
				{Name: "condition", PortType: string(model.PortTypeBoolean), Required: true, Description: "Le booléen qui décide. Un nombre compte comme vrai s'il n'est pas nul."},
				{Name: "when_true", PortType: string(model.PortTypeString), Required: true, Description: "Le texte émis quand condition est vraie."},
				{Name: "when_false", PortType: string(model.PortTypeString), Required: true, Description: "Le texte émis quand condition est fausse."},
			},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "value", PortType: string(model.PortTypeString), Description: "Le texte retenu."},
			},
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeBlock,
			Label:       "Blocage",
			Description: "Refuse la requête (403) quand la condition est vraie, avant tout appel à un modèle, et enregistre un événement request.blocked. Ne se place pas sur le chemin de la requête : seule sa condition est reliée. Pour refuser sur plusieurs signaux, les réunir par un math en max.",
			InputPorts: []*proto.PortDescriptor{
				{Name: "condition", PortType: string(model.PortTypeBoolean), Required: true, Description: "Refuse quand elle est vraie, ou non nulle si c'est un nombre. Doit venir de nœuds situés avant le modèle."},
			},
			OutputPorts:  []*proto.PortDescriptor{},
			ConfigSchema: `{"type":"object","properties":{"message":{"type":"string","title":"Message renvoyé à l'appelant","description":"Le texte du refus. Vide, un message générique.","format":"multiline"}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeMath,
			Label:       "Calcul",
			Description: "Combine jusqu'à quatre nombres : somme, moyenne, min, max, produit ou moyenne pondérée. Accepte aussi des booléens, comptés 1 ou 0 : max vaut alors « ou », product vaut « et ». Les ports non connectés sont ignorés.",
			InputPorts: []*proto.PortDescriptor{
				{Name: "a", PortType: string(model.PortTypeNumber), Description: "Premier nombre ou booléen."},
				{Name: "b", PortType: string(model.PortTypeNumber), Description: "Deuxième nombre ou booléen."},
				{Name: "c", PortType: string(model.PortTypeNumber), Description: "Troisième nombre ou booléen."},
				{Name: "d", PortType: string(model.PortTypeNumber), Description: "Quatrième nombre ou booléen."},
			},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "result", PortType: string(model.PortTypeNumber), Description: "Le résultat de l'opération. Sert de nombre, ou de condition : vraie s'il n'est pas nul."},
			},
			ConfigSchema: `{"type":"object","properties":{"op":{"type":"string","title":"Opération","description":"sum : somme ; avg : moyenne ; min ; max, « ou » entre des booléens ; product : produit, « et » entre des booléens ; weighted : moyenne pondérée par weights.","enum":["sum","avg","min","max","product","weighted"],"default":"sum"},"weights":{"type":"array","title":"Poids de a, b, c, d (moyenne pondérée)","description":"Un poids par port, dans l'ordre a, b, c, d. Lu par weighted seulement, 1 par défaut.","items":{"type":"number"}}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeSample,
			Label:       "Échantillonnage",
			Description: "Sélectionne un pourcentage du trafic, de façon stable par utilisateur ou par jeton. Sert au déploiement progressif d'un modèle ou à un test A/B, avec un select.",
			InputPorts:  []*proto.PortDescriptor{},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "selected", PortType: string(model.PortTypeBoolean), Description: "Vrai pour la part du trafic sélectionnée."},
				{Name: "bucket", PortType: string(model.PortTypeNumber), Description: "Le tirage de l'appelant, entre 0 et 100 : sélectionné s'il est sous le pourcentage. Permet de découper le trafic en plus de deux parts."},
			},
			ConfigSchema: `{"type":"object","properties":{"percent":{"type":"number","title":"Pourcentage sélectionné","description":"Part du trafic pour laquelle selected est vrai, de 0 à 100.","minimum":0,"maximum":100,"default":10},"key":{"type":"string","title":"Stabilité","description":"user : même côté pour un même utilisateur ; token : par jeton ; random : tirage à chaque requête.","enum":["user","token","random"],"default":"user"},"salt":{"type":"string","title":"Sel","description":"Change la répartition sans changer le pourcentage."}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeContext,
			Label:       "Contexte",
			Description: "Expose ce que la passerelle sait de l'appel, hors contenu de la requête : utilisateur, organisation, équipe, jeton, modèle demandé, heure et jour. Pour une date ou une période du calendrier, préférer date_range.",
			InputPorts:  []*proto.PortDescriptor{},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "user_id", PortType: string(model.PortTypeString), Description: "L'identifiant Xolo de l'utilisateur."},
				{Name: "org_id", PortType: string(model.PortTypeString), Description: "L'identifiant de l'organisation."},
				{Name: "token_id", PortType: string(model.PortTypeString), Description: "L'identifiant du jeton d'API utilisé, propre à une application ou à un poste."},
				{Name: "display_name", PortType: string(model.PortTypeString), Description: "Le nom affiché de l'utilisateur."},
				{Name: "team_id", PortType: string(model.PortTypeString), Description: "L'identifiant de l'équipe débitée, vide si seule l'organisation l'est."},
				{Name: "team_slug", PortType: string(model.PortTypeString), Description: "Le nom court de l'équipe débitée, vide si seule l'organisation l'est. Avec un compare sur text, choisit une branche par équipe."},
				{Name: "requested_model", PortType: string(model.PortTypeString), Description: "Le modèle demandé par l'appelant. Renseigné dans un middleware seulement, vide dans un modèle virtuel."},
				{Name: "hour", PortType: string(model.PortTypeNumber), Description: "L'heure décimale dans le fuseau du nœud, de 0 à 24 : 14,5 pour 14 h 30."},
				{Name: "weekday", PortType: string(model.PortTypeString), Description: "Le jour de la semaine, en anglais et en minuscules : monday, tuesday… sunday."},
				{Name: "is_weekend", PortType: string(model.PortTypeBoolean), Description: "Vrai le samedi et le dimanche."},
			},
			ConfigSchema: `{"type":"object","properties":{"timezone":{"type":"string","title":"Fuseau horaire (IANA)","description":"Ex. Europe/Paris. UTC par défaut."}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeDateRange,
			Label:       "Période",
			Description: "Émet vrai pendant les périodes indiquées, en jours entiers, bornes comprises : fin de contrat, retrait d'un modèle, fermeture annuelle, jours fériés. À brancher sur select ou block. Pour une heure ou un jour de la semaine, voir context.",
			InputPorts:  []*proto.PortDescriptor{},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "active", PortType: string(model.PortTypeBoolean), Description: "Vrai si le jour courant tombe dans l'une des périodes."},
			},
			ConfigSchema: `{"type":"object","properties":{"ranges":{"type":"array","title":"Périodes","description":"Du premier au dernier jour, compris. Une borne vide laisse la période ouverte de ce côté. Annuel répète la période chaque année, sans tenir compte de l'année des dates.","items":{"type":"object","properties":{"start":{"type":"string","format":"date","title":"Début","description":"Premier jour, compris, au format AAAA-MM-JJ. Vide : pas de début."},"end":{"type":"string","format":"date","title":"Fin","description":"Dernier jour, compris, au format AAAA-MM-JJ. Vide : pas de fin."},"yearly":{"type":"boolean","title":"Annuel","description":"Répète la période chaque année. Il faut alors un début et une fin, à moins d'un an l'un de l'autre."}}}},"timezone":{"type":"string","title":"Fuseau horaire (IANA)","description":"Ex. Europe/Paris. UTC par défaut."}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeTrace,
			Label:       "Trace",
			Description: "Enregistre les valeurs connectées dans un événement Xolo (type pipeline.trace), pour observer le pipeline en production ou déclencher une alerte. Ne change rien à la requête. Les ports à enregistrer se déclarent dans inputs, avec un nom et un type.",
			InputPorts: []*proto.PortDescriptor{
				{Name: model.TraceConditionPort, PortType: string(model.PortTypeBoolean), Description: "Facultatif : n'enregistre l'événement que lorsqu'elle est vraie. Sans liaison, l'événement s'enregistre à chaque requête."},
			},
			OutputPorts:  []*proto.PortDescriptor{},
			ConfigSchema: `{"type":"object","properties":{"severity":{"type":"string","title":"Sévérité","description":"Gravité de l'événement enregistré.","enum":["info","warning","error"],"default":"info"},"inputs":{"type":"array","title":"Ports d'entrée","description":"Les valeurs à enregistrer, un port chacune. condition est un nom réservé.","items":{"type":"object","properties":{"name":{"type":"string","title":"Nom","description":"Nom du port, et de la valeur dans l'événement."},"portType":{"type":"string","title":"Type","description":"Type de la sortie à relier.","enum":["string","number","boolean","request","response"]}},"required":["name"]}}}}`,
		},
		nodeTypeDescriptor{
			Type:         model.NodeTypeNote,
			Label:        "Note",
			Description:  "Texte libre sur le canevas, sans port ni effet à l'exécution. Sert à expliquer un choix, un seuil par exemple.",
			InputPorts:   []*proto.PortDescriptor{},
			OutputPorts:  []*proto.PortDescriptor{},
			ConfigSchema: `{"type":"object","properties":{"text":{"type":"string","title":"Texte","description":"Le texte affiché sur le canevas.","format":"multiline"}}}`,
		},
		nodeTypeDescriptor{
			Type:        model.NodeTypeModel,
			Label:       "Modèle LLM",
			Description: "Appelle un modèle et émet sa réponse. Le modèle est fixe (proxyName) ou choisi à l'exécution (port model_name). Peut appeler un modèle virtuel, dont le pipeline s'exécute alors à l'intérieur. Pour un repli en cas de panne, voir model_fallback.",
			InputPorts: []*proto.PortDescriptor{
				{Name: "request", PortType: string(model.PortTypeRequest), Required: true, Description: "La requête à envoyer, après les nœuds qui la réécrivent."},
				{Name: "model_name", PortType: string(model.PortTypeString), Required: false, Description: "Facultatif : le modèle à appeler, prioritaire sur proxyName. À alimenter par un model_ref ou un select."},
			},
			OutputPorts: []*proto.PortDescriptor{
				{Name: "response", PortType: string(model.PortTypeResponse), Required: true, Description: "La réponse du modèle, à relier au sink."},
			},
			ConfigSchema: `{"type":"object","properties":{"proxyName":{"type":"string","title":"Nom proxy (statique)","description":"Nom du modèle appelé quand le port model_name n'est pas connecté."}}}`,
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
