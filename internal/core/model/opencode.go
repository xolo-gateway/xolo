package model

// The types below follow the configuration format of OpenCode 2
// (https://opencode.ai/config.json): `providers`, `package`, `settings` and a
// `capabilities` object per model. OpenCode 2 drops the legacy `attachment`
// and `reasoning` booleans of OpenCode 1 with a warning.

// OpenCodeConfig is an OpenCode configuration file that declares Xolo as a
// provider.
type OpenCodeConfig struct {
	Schema    string                           `json:"$schema"`
	Providers map[string]OpenCodeProviderEntry `json:"providers"`
}

// OpenCodeProviderEntry declares an OpenAI-compatible provider. OpenCode does
// not discover the models of such a provider: it lists only the declared ones.
type OpenCodeProviderEntry struct {
	Name     string                        `json:"name"`
	Package  string                        `json:"package"`
	Settings OpenCodeProviderSettings      `json:"settings"`
	Models   map[string]OpenCodeModelEntry `json:"models"`
}

type OpenCodeProviderSettings struct {
	BaseURL string `json:"baseURL"`
	APIKey  string `json:"apiKey"`
}

type OpenCodeLimit struct {
	Context int64 `json:"context,omitempty"`
	Output  int64 `json:"output,omitempty"`
}

type OpenCodeReasoning struct {
	Supported bool `json:"supported"`
}

// OpenCodeCapabilities leaves out a boolean capability (tools, reasoning)
// that ModelCapabilities holds as false, rather than declaring it
// unsupported: false there may mean undetermined. Input and output always
// declare text, plus image or audio when the capability is set, even for a
// model whose capabilities are undetermined.
type OpenCodeCapabilities struct {
	Tools     bool               `json:"tools,omitempty"`
	Input     []string           `json:"input"`
	Output    []string           `json:"output"`
	Reasoning *OpenCodeReasoning `json:"reasoning,omitempty"`
}

type OpenCodeModelEntry struct {
	Name         string               `json:"name"`
	Limit        *OpenCodeLimit       `json:"limit,omitempty"`
	Capabilities OpenCodeCapabilities `json:"capabilities"`
}

// OpenCodeProviderID is the key under which Xolo is declared in `providers`.
const OpenCodeProviderID = "xolo"

// OpenCodeAPIKeyEnv is the environment variable OpenCode reads the API key
// from.
const OpenCodeAPIKeyEnv = "XOLO_API_KEY"

// NewOpenCodeConfig declares Xolo, reached at baseURL, with the given models.
func NewOpenCodeConfig(baseURL string, models map[string]OpenCodeModelEntry) OpenCodeConfig {
	if models == nil {
		models = map[string]OpenCodeModelEntry{}
	}
	return OpenCodeConfig{
		Schema: "https://opencode.ai/config.json",
		Providers: map[string]OpenCodeProviderEntry{
			OpenCodeProviderID: {
				Name:    "Xolo",
				Package: "@ai-sdk/openai-compatible",
				Settings: OpenCodeProviderSettings{
					BaseURL: baseURL,
					APIKey:  "{env:" + OpenCodeAPIKeyEnv + "}",
				},
				Models: models,
			},
		},
	}
}

// OpenCodeEntry describes a model of the given capabilities and windows. The
// caller sets its name.
func OpenCodeEntry(caps ModelCapabilities, ctxWindow, outWindow int64) OpenCodeModelEntry {
	input := []string{"text"}
	output := []string{"text"}

	if caps.Vision {
		input = append(input, "image")
	}
	if caps.Audio {
		input = append(input, "audio")
		output = append(output, "audio")
	}

	entry := OpenCodeModelEntry{
		Capabilities: OpenCodeCapabilities{
			Tools:  caps.Tools,
			Input:  input,
			Output: output,
		},
	}
	if caps.Reasoning {
		entry.Capabilities.Reasoning = &OpenCodeReasoning{Supported: true}
	}

	if ctxWindow > 0 || outWindow > 0 {
		entry.Limit = &OpenCodeLimit{Context: max(ctxWindow, 0), Output: max(outWindow, 0)}
	}

	return entry
}
