package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/d5/tengo/v2"
	"github.com/d5/tengo/v2/stdlib"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

const PluginName = "script-processor"
const PluginVersion = "0.1.0"

// runnerScript imports the user's module, calls it with ctx, and stores the result.
// Uses := at top-level so the global pre-declaration is updated.
const runnerScript = `proc := import("process"); result = proc(ctx)`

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
		Description: "Exécute un script Tengo sur la requête LLM. Entrées et sorties configurables. Peut modifier les messages.",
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
	// A configuration saved before the bound existed, or seeded past the form,
	// is refused here rather than compiled unbounded.
	if err := validateScript(cfg.Script); err != nil {
		return nil, err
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

	ctxMap := map[string]interface{}{
		"request": requestMap,
		"inputs":  inputsMap,
		"headers": headersMap,
	}

	// The script's own deadline bounds the run, including time.sleep. Record
	// the moment it ends so a failure can tell it from the caller's deadline
	// or cancellation: only a budget that has actually run out is the limit.
	budgetEnd := time.Now().Add(cfg.scriptTimeout())
	runCtx, cancel := context.WithDeadline(ctx, budgetEnd)
	defer cancel()

	// Register user script as a source module named "process".
	mods := stdlib.GetModuleMap("json", "math", "text", "rand", "times")
	mods.AddBuiltinModule("times", sleepableTimes(runCtx))
	mods.AddSourceModule("process", []byte(cfg.Script))

	s := tengo.NewScript([]byte(runnerScript))
	s.SetImports(mods)
	s.SetMaxAllocs(1 << 20)

	if err := s.Add("ctx", ctxMap); err != nil {
		return nil, fmt.Errorf("script-processor: inject ctx: %w", err)
	}
	if err := s.Add("result", map[string]interface{}{}); err != nil {
		return nil, fmt.Errorf("script-processor: init result: %w", err)
	}

	compiled, err := s.Compile()
	if err != nil {
		return nil, fmt.Errorf("script-processor: compile: %w", err)
	}
	expiredBeforeRun := runCtx.Err() != nil
	if err := compiled.RunContext(runCtx); err != nil {
		return nil, classifyRunError(ctx, runCtx, expiredBeforeRun && !time.Now().Before(budgetEnd), err)
	}
	if expiredBeforeRun && runCtx.Err() != nil {
		// Compiling consumed the whole limit: RunContext may have finished
		// before the VM noticed its context was over.
		return nil, classifyCompileOverrun(ctx, runCtx, budgetEnd)
	}

	resultVal, ok := compiled.Get("result").Value().(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("script-processor: script must return a map {outputs: {...}, messages: [...]}")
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
	// Zero (the default) means defaultScriptTimeout.
	TimeoutMs int `json:"timeout_ms,omitempty"`
}

const (
	// defaultScriptTimeout is the time a script may run before the node fails.
	defaultScriptTimeout = 500 * time.Millisecond
	// maxScriptTimeout caps what an administrator may configure: a script is a
	// small transformation on the request path, not a computation.
	maxScriptTimeout = 10 * time.Second
	// maxScriptLength bounds the script a node may hold, in characters. Compiling
	// cannot be interrupted, so the only way to bound it is to bound its
	// input. The schema's maxLength and the textarea's maxlength are counted
	// in UTF-16 units, at most one per character: the editor is at least as
	// strict as this count, so it never accepts a script the save refuses.
	maxScriptLength = 64 << 10
)

// validateScript reports a script too large to be compiled within the bound.
// It counts characters (code points); the editor's UTF-16 count is never
// smaller for the same text, so an accepted script passes here too.
func validateScript(script string) error {
	if n := utf8.RuneCountInString(script); n > maxScriptLength {
		return fmt.Errorf("script-processor: script is %d characters, at most %d are allowed", n, maxScriptLength)
	}
	return nil
}

// scriptTimeout is the configured limit, the default when unset, capped at
// maxScriptTimeout.
func (c Config) scriptTimeout() time.Duration {
	if c.TimeoutMs <= 0 {
		return defaultScriptTimeout
	}
	// Compare before multiplying: a huge TimeoutMs would overflow the
	// Duration and come out negative.
	if time.Duration(c.TimeoutMs) > maxScriptTimeout/time.Millisecond {
		return maxScriptTimeout
	}
	return time.Duration(c.TimeoutMs) * time.Millisecond
}

// scriptLimitExceeded words a failure of the script's own limit, keeping the
// wrapped error for the caller.
func scriptLimitExceeded(err error) error {
	return fmt.Errorf("script-processor: script exceeded its time limit: %w", err)
}

// classifyCompileOverrun words a failure of a run that started with its
// context already expired. The script's own limit is named only when that
// budget has ended, the expiry is a deadline, and the caller is still live:
// a cancellation, a caller deadline that fired first, or an expiry before the
// budget's end was the caller's and keeps the generic wording.
func classifyCompileOverrun(ctx, runCtx context.Context, budgetEnd time.Time) error {
	if !time.Now().Before(budgetEnd) && errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		return scriptLimitExceeded(runCtx.Err())
	}
	return fmt.Errorf("script-processor: run: %w", runCtx.Err())
}

// classifyRunError words an error returned by RunContext. A run that started
// with the script's own budget already spent by the compile is a time-limit
// failure, provided the caller is still live: the limit ran out before the
// script ran, whoever else has given up. When the caller's own deadline or
// cancellation is the one that expired, the error keeps the generic wording.
//
// Repeated in classifyCompileOverrun, which words the same failure when
// RunContext returned no error: both paths must attribute alike.
func classifyRunError(ctx, runCtx context.Context, budgetSpent bool, err error) error {
	if budgetSpent && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return scriptLimitExceeded(err)
	}
	return scriptRunError(ctx, runCtx, err)
}

// scriptRunError tells the script's own time limit from a failure of the run
// or the end of the caller's deadline. A genuine script error that happens to
// coincide with the expiry keeps its own message: only an error that is the
// context's own is attributed to the limit.
func scriptRunError(ctx, runCtx context.Context, err error) error {
	// The script's own limit only: when the caller's deadline has expired,
	// the cutoff is not the script's fault.
	if errors.Is(err, context.DeadlineExceeded) && errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		return scriptLimitExceeded(err)
	}
	return fmt.Errorf("script-processor: run: %w", err)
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
      "items": {
        "type": "object",
        "properties": {
          "name":     { "type": "string" },
          "portType": { "type": "string", "enum": ["number","string","boolean","request","response"] }
        }
      }
    },
    "outputs": {
      "type": "array",
      "title": "Sorties",
      "items": {
        "type": "object",
        "properties": {
          "name":     { "type": "string" },
          "portType": { "type": "string", "enum": ["number","string","boolean","request"] }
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
