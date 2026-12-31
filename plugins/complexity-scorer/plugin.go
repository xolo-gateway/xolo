package main

import (
	"context"
	"encoding/json"
	"math"

	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
	"github.com/xolo-gateway/xolo/plugins/internal/complexity"
	"github.com/xolo-gateway/xolo/plugins/internal/requesttext"
)

const PluginName = "complexity-scorer"
const PluginVersion = "0.2.0"

// Plugin scores how demanding a request is from its text alone.
//
// Two things are measured separately because they call for different
// decisions. The complexity of what the user is asking now, read on the last
// user turn: constraints, structure, code, vocabulary. And the size of the
// conversation the model has to read, exposed as context_tokens. A long,
// banal chat is not a hard request, and a one-line question about a pasted
// stack trace is.
type Plugin struct {
	proto.UnimplementedXoloPluginServer
}

func (p *Plugin) Describe(_ context.Context, _ *proto.DescribeRequest) (*proto.PluginDescriptor, error) {
	return &proto.PluginDescriptor{
		Name:         PluginName,
		Version:      PluginVersion,
		Description:  "Évalue la difficulté de la demande courante, d'après le dernier message utilisateur seul : contraintes, raisonnement demandé, structure, code, vocabulaire. Sans appel à un LLM. Sert à réserver un modèle puissant aux demandes difficiles, avec compare et select. Mesure à part la taille du contexte. Ne dit rien du sujet de la demande : voir text-classifier ou llm-classifier. Aucun réglage.",
		Capabilities: []proto.PluginDescriptor_Capability{proto.PluginDescriptor_PRE_REQUEST},
		InputPorts: []*proto.PortDescriptor{
			{Name: "request", PortType: "request", Required: true, Description: "La requête à analyser. À relier au generator, ou au nœud qui l'a réécrite."},
		},
		OutputPorts: []*proto.PortDescriptor{
			{Name: "complexity", PortType: "number", Description: "La difficulté, entre 0 et 1. Une salutation vaut moins de 0,05, une analyse comparative détaillée environ 0,8. Un seuil de 0,6 convient pour un modèle puissant."},
			{Name: "level", PortType: "string", Description: "La difficulté en toutes lettres : trivial (score sous 0,2), simple, moderate (à partir de 0,4), complex (à partir de 0,6) ou very_complex (à partir de 0,8)."},
			{Name: "has_code", PortType: "boolean", Description: "Vrai si le dernier message contient du code."},
			{Name: "constraint_count", PortType: "number", Description: "Nombre de contraintes explicites relevées : format, longueur, ton, sources…"},
			{Name: "word_count", PortType: "number", Description: "Nombre de mots du dernier message, coupé aux espaces et à la ponctuation : « l'accès » compte pour deux. Ce ne sont pas des tokens de modèle."},
			{Name: "context_tokens", PortType: "number", Description: "Taille estimée de toute la conversation, en tokens. Pour écarter un modèle à petit contexte."},
			{Name: "estimated_output_tokens", PortType: "number", Description: "Longueur estimée de la réponse, en tokens, entre 64 et 4096. À relier à output_tokens d'energy-estimator."},
		},
	}, nil
}

func (p *Plugin) PreRequest(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
	messagesJSON := pluginsdk.PreRequestMessages(in)
	turn := complexity.AnalyzeDefault(requesttext.LastUserTurn(messagesJSON))
	contextTokens := requesttext.EstimateTokens(requesttext.Context(messagesJSON))

	outputs := map[string]interface{}{
		"complexity":              turn.Composite,
		"level":                   turn.Level,
		"has_code":                turn.Stats.HasCode,
		"constraint_count":        turn.Stats.ConstraintCount,
		"word_count":              turn.Stats.TokenCount,
		"context_tokens":          contextTokens,
		"estimated_output_tokens": estimateOutputTokens(turn.Stats.TokenCount, turn.Composite),
	}
	b, _ := json.Marshal(outputs)

	return &proto.PreRequestOutput{Allowed: true, OutputsJson: string(b)}, nil
}

// estimateOutputTokens assumes that a more complex request calls for a longer
// answer. The estimate grows with the request's own length and with its
// complexity: a trivial question gets a short answer whatever its size, a
// demanding one gets up to about 1.5 times its length, floored at 64 tokens
// and capped at 4096.
func estimateOutputTokens(words int, composite float64) int {
	base := 64 + composite*1024
	scaled := float64(words) * (0.2 + composite*1.3)
	out := int(math.Min(math.Max(base, scaled), 4096))
	if out < 64 {
		return 64
	}
	return out
}
