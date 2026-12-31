package main

import (
	"context"
	"encoding/json"

	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
	"github.com/xolo-gateway/xolo/plugins/internal/requesttext"
)

const PluginName = "request-inspector"
const PluginVersion = "0.1.0"

// Plugin exposes the structural facts of a request: what modalities and
// features it uses and how large it is. It performs no scoring; every output
// can be read straight from the request body.
type Plugin struct {
	proto.UnimplementedXoloPluginServer
}

func (p *Plugin) Describe(_ context.Context, _ *proto.DescribeRequest) (*proto.PluginDescriptor, error) {
	return &proto.PluginDescriptor{
		Name:         PluginName,
		Version:      PluginVersion,
		Description:  "Relève les faits structurels de la requête, sans juger son contenu : images, raisonnement, outils, streaming, taille. Sert à envoyer une requête vers un modèle capable de la traiter, un modèle de vision par exemple. N'a pas de sortie request : se branche en dérivation. Aucun réglage.",
		Capabilities: []proto.PluginDescriptor_Capability{proto.PluginDescriptor_PRE_REQUEST},
		InputPorts: []*proto.PortDescriptor{
			{Name: "request", PortType: "request", Required: true, Description: "La requête à analyser. À relier au generator, ou au nœud qui l'a réécrite."},
		},
		OutputPorts: []*proto.PortDescriptor{
			{Name: "has_vision", PortType: "boolean", Description: "Vrai si un message contient une image. Le modèle choisi doit alors savoir les lire."},
			{Name: "has_reasoning", PortType: "boolean", Description: "Vrai si l'appelant demande un raisonnement (reasoning_effort, thinking, enable_thinking)."},
			{Name: "has_tools", PortType: "boolean", Description: "Vrai si l'appelant fournit des outils. Le modèle choisi doit alors savoir les appeler."},
			{Name: "is_streaming", PortType: "boolean", Description: "Vrai si l'appelant demande une réponse en flux."},
			{Name: "message_count", PortType: "number", Description: "Nombre de messages de la conversation."},
			{Name: "input_tokens", PortType: "number", Description: "Taille estimée de toute la conversation, en tokens. Pour écarter un modèle à petit contexte."},
			{Name: "max_tokens", PortType: "number", Description: "Longueur maximale de réponse demandée, en tokens ; 0 si l'appelant n'en fixe pas."},
		},
	}, nil
}

func (p *Plugin) PreRequest(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
	body := parseBody(in.GetModel())
	messagesJSON := pluginsdk.PreRequestMessages(in)

	outputs := map[string]interface{}{
		"has_vision":    requesttext.HasImage(messagesJSON),
		"has_reasoning": body.hasReasoning(),
		"has_tools":     len(body.Tools) > 0 || len(body.Functions) > 0,
		"is_streaming":  body.Stream,
		"message_count": countMessages(messagesJSON),
		"input_tokens":  requesttext.EstimateTokens(requesttext.Context(messagesJSON)),
		"max_tokens":    body.maxTokens(),
	}
	b, _ := json.Marshal(outputs)

	return &proto.PreRequestOutput{Allowed: true, OutputsJson: string(b)}, nil
}

// requestBody holds the top-level fields of a chat completion request that
// are relevant to routing. Reasoning flags cover the OpenAI, Anthropic and
// Qwen/vLLM conventions.
type requestBody struct {
	Stream              bool              `json:"stream"`
	Tools               []json.RawMessage `json:"tools"`
	Functions           []json.RawMessage `json:"functions"`
	MaxTokens           *int              `json:"max_tokens"`
	MaxCompletionTokens *int              `json:"max_completion_tokens"`
	ReasoningEffort     string            `json:"reasoning_effort"`
	EnableThinking      *bool             `json:"enable_thinking"`
	Thinking            *struct {
		Type string `json:"type"`
	} `json:"thinking"`
}

func parseBody(bodyJSON string) requestBody {
	var body requestBody
	if bodyJSON != "" {
		_ = json.Unmarshal([]byte(bodyJSON), &body)
	}
	return body
}

func (b requestBody) hasReasoning() bool {
	if b.Thinking != nil && b.Thinking.Type == "enabled" {
		return true
	}
	if b.EnableThinking != nil && *b.EnableThinking {
		return true
	}
	return b.ReasoningEffort != "" && b.ReasoningEffort != "none"
}

// maxTokens returns the requested completion limit, or 0 when unspecified.
func (b requestBody) maxTokens() int {
	if b.MaxCompletionTokens != nil {
		return *b.MaxCompletionTokens
	}
	if b.MaxTokens != nil {
		return *b.MaxTokens
	}
	return 0
}

func countMessages(messagesJSON string) int {
	if messagesJSON == "" {
		return 0
	}
	var messages []json.RawMessage
	if err := json.Unmarshal([]byte(messagesJSON), &messages); err != nil {
		return 0
	}
	return len(messages)
}
