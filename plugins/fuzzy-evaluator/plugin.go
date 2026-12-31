package main

import (
	"context"
	"encoding/json"
	"math"

	fuzzy "github.com/bornholm/go-fuzzy"
	"github.com/bornholm/go-fuzzy/dsl"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

const PluginName = "fuzzy-evaluator"
const PluginVersion = "0.1.0"

type Plugin struct {
	proto.UnimplementedXoloPluginServer
}

func (p *Plugin) Describe(_ context.Context, _ *proto.DescribeRequest) (*proto.PluginDescriptor, error) {
	return &proto.PluginDescriptor{
		Name:         PluginName,
		Version:      PluginVersion,
		Description:  "Combine plusieurs nombres en un ou plusieurs scores entre 0 et 1, par des règles de logique floue (« si la complexité est haute et le budget peu entamé, alors la puissance est haute »). Donne des transitions douces là où des seuils créent des sauts. Les règles par défaut calculent power_level, la puissance de modèle à choisir. Les ports suivent les réglages inputs et outputs. Pour deux ou trois signaux simples, math puis compare suffisent.",
		Capabilities: []proto.PluginDescriptor_Capability{proto.PluginDescriptor_PRE_REQUEST},
		// Default ports shown before configuration.
		InputPorts: []*proto.PortDescriptor{
			{Name: "complexity", PortType: "number", Description: "Difficulté de la demande, entre 0 et 1 : complexity de complexity-scorer."},
			{Name: "budget_pressure", PortType: "number", Description: "Part du budget consommée, entre 0 et 1 : budget_pressure de budget-pressure."},
			{Name: "energy_cost", PortType: "number", Description: "Coût énergétique, entre 0 et 1 : energy_cost d'energy-estimator."},
		},
		OutputPorts: []*proto.PortDescriptor{
			{Name: "power_level", PortType: "number", Description: "Puissance de modèle conseillée, entre 0 (le plus léger) et 1 (le plus puissant). À comparer à des seuils pour choisir le modèle."},
		},
		ConfigSchema: configSchemaJSON,
	}, nil
}

func (p *Plugin) PreRequest(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
	cfg := parseConfig(in.GetCtx().GetConfigJson())

	var inputs map[string]interface{}
	if in.InputsJson != "" && in.InputsJson != "{}" {
		json.Unmarshal([]byte(in.InputsJson), &inputs) //nolint:errcheck
	}
	if inputs == nil {
		inputs = make(map[string]interface{})
	}

	outputValues, err := runFuzzyInference(cfg, inputs)
	if err != nil {
		// Fallback: emit 0.5 for every declared output.
		outputValues = make(map[string]float64)
		for _, out := range cfg.Outputs {
			outputValues[out.Name] = 0.5
		}
	}

	out := make(map[string]interface{}, len(outputValues))
	for k, v := range outputValues {
		out[k] = v
	}
	b, _ := json.Marshal(out)

	return &proto.PreRequestOutput{
		Allowed:     true,
		OutputsJson: string(b),
	}, nil
}

// ─── Config ───────────────────────────────────────────────────────────────────

// PortDef names a single input or output port (always type "number" for fuzzy).
type PortDef struct {
	Name string `json:"name"`
}

type Config struct {
	RulesDSL string    `json:"rules_dsl"`
	Inputs   []PortDef `json:"inputs"`
	Outputs  []PortDef `json:"outputs"`
}

// configSchemaJSON describes Config. The plugin has a page of its own for its
// settings; the schema is for those who write a graph without it. output_name
// is the former name of a single output, still read.
const configSchemaJSON = `{
  "type": "object",
  "properties": {
    "rules_dsl": {
      "type": "string",
      "title": "Règles",
      "description": "Variables et règles, dans le langage de go-fuzzy. Chaque port d'entrée et de sortie est une variable du même nom. Exemple : DEFINE load ( TERM low LINEAR(0.5, 0.0), TERM high LINEAR(0.5, 1.0) ); DEFINE power ( TERM small LINEAR(0.5, 0.0), TERM large LINEAR(0.5, 1.0) ); IF load IS high THEN power IS large; Vide, les règles par défaut, qui combinent complexity, budget_pressure et energy_cost en power_level."
    },
    "inputs": {
      "type": "array",
      "title": "Ports d'entrée, des nombres",
      "description": "Un port par variable d'entrée des règles, du même nom. Par défaut complexity, budget_pressure et energy_cost.",
      "items": { "type": "object", "properties": { "name": { "type": "string", "title": "Nom", "description": "Nom du port, et de la variable d'entrée dans les règles." } } }
    },
    "outputs": {
      "type": "array",
      "title": "Ports de sortie, des nombres",
      "description": "Un port par variable de sortie des règles, du même nom. Valeurs entre 0 et 1. Par défaut power_level.",
      "items": { "type": "object", "properties": { "name": { "type": "string", "title": "Nom", "description": "Nom du port, et de la variable de sortie dans les règles." } } }
    },
    "output_name": { "type": "string", "title": "Port de sortie unique (ancien réglage)", "description": "Conservé pour les anciens graphes. Utiliser outputs." }
  }
}`

func defaultConfig() Config {
	return Config{
		RulesDSL: DefaultRulesDSL,
		Inputs: []PortDef{
			{Name: "complexity"},
			{Name: "budget_pressure"},
			{Name: "energy_cost"},
		},
		Outputs: []PortDef{
			{Name: "power_level"},
		},
	}
}

func parseConfig(raw string) Config {
	cfg := defaultConfig()
	if raw != "" && raw != "{}" {
		json.Unmarshal([]byte(raw), &cfg) //nolint:errcheck
		if cfg.RulesDSL == "" {
			cfg.RulesDSL = DefaultRulesDSL
		}
		// Backward-compat: old configs had "output_name" string.
		var legacy struct {
			OutputName string `json:"output_name"`
		}
		if json.Unmarshal([]byte(raw), &legacy) == nil && legacy.OutputName != "" && len(cfg.Outputs) == 0 {
			cfg.Outputs = []PortDef{{Name: legacy.OutputName}}
		}
	}
	return cfg
}

// ─── Fuzzy inference ─────────────────────────────────────────────────────────

func runFuzzyInference(cfg Config, inputs map[string]interface{}) (map[string]float64, error) {
	result, err := dsl.ParseRulesAndVariables(cfg.RulesDSL)
	if err != nil {
		return nil, err
	}

	engine := fuzzy.NewEngine(fuzzy.Centroid(200))
	engine.Variables(result.Variables...)
	engine.Rules(result.Rules...)

	values := fuzzy.Values{}
	for _, inp := range cfg.Inputs {
		if v, ok := inputs[inp.Name]; ok {
			values[inp.Name] = toFloat64(v)
		}
	}

	results, err := engine.Infer(values)
	if err != nil {
		return nil, err
	}

	outputs := make(map[string]float64, len(cfg.Outputs))
	for _, out := range cfg.Outputs {
		val, err := engine.Defuzzify(out.Name, results)
		if err == nil {
			outputs[out.Name] = math.Max(0, math.Min(1, val))
		}
	}
	return outputs, nil
}

func toFloat64(v interface{}) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return 0
}
