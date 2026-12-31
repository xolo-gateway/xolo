package main

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/xolo-gateway/xolo/internal/scriptrunner"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

const PluginName = "script-processor"
const PluginVersion = "0.1.0"

// Plugin implements the script-processor gRPC plugin.
// The user provides a Tengo module that exports func(ctx) returning a map:
//
//	{ outputs: {portName: value, ...}, messages: [...] }
//
// ctx.request contains the full LLM request body, its messages being those
// entering the node: they include the system prompt of the Messages route.
// ctx.inputs contains the connected input port values.
// ctx.headers contains the incoming request headers the instance allows
// plugins to read (XOLO_PLUGINS_HEADER_ALLOWLIST), keyed by their canonical
// name: ctx.headers["X-Xolo-Project"].
type Plugin struct {
	proto.UnimplementedXoloPluginServer
}

func (p *Plugin) Describe(_ context.Context, _ *proto.DescribeRequest) (*proto.PluginDescriptor, error) {
	return &proto.PluginDescriptor{
		Name:        PluginName,
		Version:     PluginVersion,
		Description: "Exécute un script Tengo sur la requête, avec des entrées et des sorties déclarées dans les réglages. Peut calculer une valeur ou réécrire les messages. Dernier recours, quand aucun autre nœud ne convient : un compare et un select se relisent mieux.",
		Capabilities: []proto.PluginDescriptor_Capability{
			proto.PluginDescriptor_PRE_REQUEST,
		},
		InputPorts:   []*proto.PortDescriptor{},
		OutputPorts:  []*proto.PortDescriptor{},
		ConfigSchema: configSchemaJSON,
	}, nil
}

func (p *Plugin) PreRequest(ctx context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
	cfg, err := parseConfig(in.GetCtx().GetConfigJson())
	if err != nil || cfg.Script == "" {
		return &proto.PreRequestOutput{Allowed: true}, nil
	}

	// Build ctx.inputs from connected input port values.
	inputsMap, err := pluginsdk.PreRequestInputs(in)
	if err != nil {
		return nil, fmt.Errorf("script-processor: parse inputs_json: %w", err)
	}

	// Build ctx.request from the full LLM request body entering the node (in.Model).
	requestMap := make(map[string]interface{})
	if in.GetModel() != "" {
		if err := json.Unmarshal([]byte(in.GetModel()), &requestMap); err != nil {
			// If the request body can't be parsed, provide an empty map.
			requestMap = make(map[string]interface{})
		}
	}
	// The messages entering the node may differ from those of the body: on the
	// Messages route the host folds the top-level system prompt into them. A
	// script returning the body's own would drop that prompt.
	if in.GetMessagesJson() != "" {
		var messages []interface{}
		if err := json.Unmarshal([]byte(in.GetMessagesJson()), &messages); err == nil {
			requestMap["messages"] = messages
		}
	}

	// Build ctx.headers from the allowed request headers. A Tengo map holds
	// interface values only.
	headersMap := make(map[string]interface{})
	for name, value := range pluginsdk.RequestHeaders(in.GetCtx()) {
		headersMap[name] = value
	}

	resultVal, err := scriptrunner.Run(ctx, cfg.Script, scriptrunner.Input{
		Request: requestMap,
		Inputs:  inputsMap,
		Headers: headersMap,
	}, scriptrunner.Timeout(cfg.TimeoutMs))
	if err != nil {
		return nil, err
	}

	out := &proto.PreRequestOutput{Allowed: true}

	// Extract output port values from result.outputs.
	if outputsRaw, ok := resultVal["outputs"].(map[string]interface{}); ok && len(outputsRaw) > 0 {
		filtered := make(map[string]interface{}, len(cfg.Outputs))
		for _, def := range cfg.Outputs {
			// The host feeds a request output: the request entering the node,
			// with the messages the script returned.
			if def.PortType == "request" {
				continue
			}
			if v, exists := outputsRaw[def.Name]; exists {
				filtered[def.Name] = v
			}
		}
		if len(filtered) > 0 {
			b, _ := json.Marshal(filtered)
			out.OutputsJson = string(b)
		}
	}

	// Extract modified messages from result.messages.
	if msgsRaw, ok := resultVal["messages"]; ok && msgsRaw != nil {
		b, err := json.Marshal(msgsRaw)
		if err == nil {
			out.ModifiedMessagesJson = string(b)
		}
	}

	return out, nil
}

// ─── Config ───────────────────────────────────────────────────────────────────

type PortDef struct {
	Name     string `json:"name"`
	PortType string `json:"portType"`
}

type Config struct {
	Script  string    `json:"script"`
	Inputs  []PortDef `json:"inputs,omitempty"`
	Outputs []PortDef `json:"outputs,omitempty"`
	// TimeoutMs bounds the run of the script, whatever the caller's deadline.
	// Zero (the default) means scriptrunner.DefaultTimeout.
	TimeoutMs int `json:"timeout_ms,omitempty"`
}

func parseConfig(raw string) (Config, error) {
	if raw == "" || raw == "{}" {
		return Config{}, nil
	}
	var cfg Config
	return cfg, json.Unmarshal([]byte(raw), &cfg)
}

const configSchemaJSON = `{
  "type": "object",
  "required": ["script"],
  "properties": {
    "script": {
      "type": "string",
      "title": "Script Tengo",
      "maxLength": 65536,
      "description": "Script Tengo, module exportant func(ctx). 65536 caractères au plus."
    },
    "inputs": {
      "type": "array",
      "title": "Entrées",
      "description": "Les ports d'entrée, lus dans ctx.inputs. Une entrée de type request reçoit la requête.",
      "items": {
        "type": "object",
        "properties": {
          "name":     { "type": "string", "title": "Nom", "description": "Nom du port, et de la clé de ctx.inputs." },
          "portType": { "type": "string", "enum": ["number","string","boolean","request","response"], "title": "Type", "description": "Type de la valeur reçue." }
        }
      }
    },
    "outputs": {
      "type": "array",
      "title": "Sorties",
      "description": "Les ports de sortie, renvoyés dans outputs. Pour réécrire les messages, déclarer une sortie de type request et la relier au nœud suivant.",
      "items": {
        "type": "object",
        "properties": {
          "name":     { "type": "string", "title": "Nom", "description": "Nom du port, et de la clé à renvoyer dans outputs." },
          "portType": { "type": "string", "enum": ["number","string","boolean","request"], "title": "Type", "description": "Type de la valeur renvoyée." }
        }
      }
    },
    "timeout_ms": {
      "type": "integer",
      "title": "Délai maximal d'exécution (millisecondes)",
      "description": "Au-delà, le nœud échoue et le script est arrêté. Défaut : 500, maximum : 10000.",
      "default": 500,
      "minimum": 1,
      "maximum": 10000
    }
  }
}`
