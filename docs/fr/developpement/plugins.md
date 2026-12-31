# Développement de plugins (Go)

> Ce guide s'adresse aux développeurs Go qui souhaitent écrire un [plugin](../decouvrir/fournisseurs-modeles-pipeline.md) Xolo. Il reste en anglais : c'est une référence technique pour du code, et son public est principalement anglophone. Pour le concept général de pipeline de plugins, voir [Fournisseurs, modèles et pipelines](../decouvrir/fournisseurs-modeles-pipeline.md).

---

# Building Xolo Plugins in Go

## Overview

Xolo plugins are **external gRPC plugins** that extend the gateway's functionality. They run as separate processes and communicate with Xolo via [hashicorp/go-plugin](https://github.com/hashicorp/go-plugin), enabling:

- **Pre-request processing** — filter, transform, or analyse requests before they reach the LLM proxy
- **Post-response processing** — modify or log responses after the LLM call
- **Model resolution** — intercept and redirect requests to different models
- **Dynamic model listing** — add or filter models in the organization's pool

Plugins are configured per-organization through the admin UI and persist their configuration in Xolo's database.

## Architecture

```mermaid
flowchart TB
    subgraph Xolo["Xolo"]
        PM["Plugin Manager<br/>(loads binaries)"] <--> HS["Host Service<br/>(GetConfig, SaveConfig, ListModels)"]
        PM --> GC["gRPC Client<br/>(per plugin)"]
    end
    
    GC <-.->|go-plugin / gRPC| PB["Plugin Binary"]
    
    PB --> PS["XoloPlugin Server<br/>(implements proto.XoloPluginServer)"]
    
    style Xolo fill:#e1f5fe,stroke:#01579b
    style PB fill:#fff3e0,stroke:#e65100
```

### Key Components

| Component            | Location                          | Description                                                  |
| -------------------- | --------------------------------- | ------------------------------------------------------------ |
| `PluginDescriptor`   | `proto.PluginDescriptor`          | Plugin metadata (name, version, capabilities, ports, schemas) |
| `XoloPlugin` service | `proto.XoloPluginServer`          | gRPC service implemented by plugins                          |
| `XoloHostService`    | `internal/plugin/host_service.go` | Host-side service for plugins to call back                   |
| Plugin Manager       | `internal/plugin/manager.go`      | Scans, loads, and manages plugin lifecycles                  |
| Plugin SDK           | `pkg/pluginsdk/`                  | Helper libraries for plugin authors                          |

## Plugin Descriptor

Every plugin must implement `Describe`, which declares its identity, capabilities, and pipeline ports:

```go
func (p *Plugin) Describe(_ context.Context, _ *proto.DescribeRequest) (*proto.PluginDescriptor, error) {
    return &proto.PluginDescriptor{
        Name:        "my-plugin",
        Version:     "0.1.0",
        Description: "Scores how urgent a request is, from its last message. Use it to send urgent requests to a fast model.",
        Capabilities: []proto.PluginDescriptor_Capability{
            proto.PluginDescriptor_PRE_REQUEST,
        },
        InputPorts: []*proto.PortDescriptor{
            {Name: "request", PortType: "request", Required: true, Description: "The request to score."},
        },
        OutputPorts: []*proto.PortDescriptor{
            {Name: "score", PortType: "number", Description: "Urgency, from 0 (can wait) to 1 (urgent)."},
        },
        ConfigSchema:     configSchemaJSON,     // org-level config (JSON Schema)
        UserConfigSchema: userConfigSchemaJSON, // per-user config (optional)
        DefaultRequired:  false,                // if true, org must configure before activation
    }, nil
}
```

### PluginDescriptor fields

| Field              | Type                   | Description                                              |
| ------------------ | ---------------------- | -------------------------------------------------------- |
| `Name`             | `string`               | Unique plugin identifier (kebab-case)                    |
| `Version`          | `string`               | Semver string                                            |
| `Description`      | `string`               | What the plugin does, when to use it and what it does not do (see below) |
| `Capabilities`     | `[]Capability`         | Which lifecycle hooks the plugin implements              |
| `InputPorts`       | `[]*PortDescriptor`    | Typed data inputs from upstream pipeline nodes           |
| `OutputPorts`      | `[]*PortDescriptor`    | Typed data outputs to downstream pipeline nodes          |
| `ConfigSchema`     | `string`               | JSON Schema for org-level configuration                  |
| `UserConfigSchema` | `string`               | JSON Schema for per-user configuration (optional)        |
| `DefaultRequired`  | `bool`                 | If true, plugin requires explicit org config to activate |
| `DocumentationUrl` | `string`               | Page documenting the plugin, linked from the pipeline editor (optional, absolute `http` or `https` URL) |

### Describing a plugin

The pipeline editor shows these texts, and its [design assistant](../organisation/modeles-virtuels.md#concevoir-un-pipeline-avec-lassistant) knows nothing else of your plugin. A capability they leave out is one the assistant will not use.

- `Description` of the plugin: the need it answers, whether it sits on the path of the request, its cost (a call to a model, a delay), and what it is easily taken for but does not do, with the node to use instead.
- `Description` of each port: what a score measures and its range, every value a string takes, when a boolean is true and the setting that decides it.
- `description` of each setting in the JSON Schema: its effect, its unit, and what happens without it.

`Description` of a port is optional: a plugin built with an earlier SDK keeps working, and the protocol version does not change.

### Port types

Ports have a `port_type` field that controls both the handle shape in the UI and the Go type of the transmitted value:

| Port type  | Go type            | Description                          |
| ---------- | ------------------ | ------------------------------------ |
| `request`  | `string` (JSON)    | Full LLM request body (passthrough)  |
| `response` | `string`           | LLM response content (passthrough)   |
| `number`   | `float64`          | Numeric value                        |
| `string`   | `string`           | Text value                           |
| `boolean`  | `bool`             | Boolean flag                         |

Ports with an empty `OutputPorts` / `InputPorts` list are **dynamic**: the actual ports come from the node's `config_json` at runtime (see `script-processor` for an example).

## Pipeline Integration

Plugins integrate into the **pipeline engine** via their ports. Each plugin node in a pipeline graph:

1. Receives upstream port values through `pluginsdk.PreRequestInputs(in)` (map `{portName: value}`)
2. Produces downstream port values in `PreRequestOutput.OutputsJson` (JSON object `{portName: value}`)

The pipeline engine topologically sorts nodes and passes outputs from upstream nodes as inputs to downstream nodes. This enables composing plugins into dataflow graphs without code changes — only wiring in the UI.

### node_state: correlating Pre and Post passes

If a plugin needs to correlate its `PreRequest` call with its `PostResponse` call (e.g. storing an anonymisation map), it can return an opaque blob in `PreRequestOutput.NodeState`. The pipeline engine stores this blob and passes it back in `PostResponseInput.NodeState` for the matching execution.

## Plugin Capabilities

### 1. PRE_REQUEST

Invoked **before** the request reaches the LLM proxy. Typical uses: analysis, filtering, routing, message transformation.

**Signature:**

```go
func (p *Plugin) PreRequest(ctx context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error)
```

**Input (`PreRequestInput`):**

| Field          | Type              | Description                                                                  |
| -------------- | ----------------- | ---------------------------------------------------------------------------- |
| `Ctx`          | `*RequestContext` | Organisation, user, token, config                                            |
| `Model`        | `string`          | Full JSON body of the LLM request entering the node: the `request` input when an upstream node feeds one, the incoming request body otherwise |
| `MessagesJson` | `string`          | Messages rewritten by an upstream node, empty when they are those of `Model` |
| `InputsJson`   | `string`          | JSON object `{portName: value}` for connected input ports, minus the ports below |
| `RequestInputPorts`  | `[]string`  | Input ports whose value is the request body held in `Model`                |
| `MessagesInputPorts` | `[]string`  | Input ports whose value is the messages entering the node                  |

> **Note:** `Model` does **not** contain just the model name — it contains the entire raw request body as JSON. Parse it to access fields such as `model`, `temperature`, `max_tokens`, etc. Downstream of a node that rewrites the body, such as the pseudonymizer, it holds the rewritten body, never the original one.

> **The `request` port carries the request.** A node reads the request its `request` edge brings, whatever the order in which the edges were drawn. The host feeds the `request` output: the request that entered the node, with `ModifiedMessagesJson` in place of its messages when the plugin returned it. A plugin has nothing to emit on that port; one that emits a rewritten body there has its messages reach the model the same way. Only the messages do, along with a top-level `system` prompt the plugin added or changed: the other fields of the body are for the next nodes. The port must be named `request`: a body emitted on an output of that type with another name is ignored. When the plugin also returns `ModifiedMessagesJson`, those messages replace the ones of the body. Returning the messages as received is not a rewrite. A node that rewrites the messages without being on the request path of the model gets the request refused, with an error naming the node.

> **Read the messages and inputs through the SDK.** The host sends the request body once per call: `MessagesJson` is left empty while the messages are those of the body, and an input port that only repeats the body or the messages is left out of `InputsJson`. Call `pluginsdk.PreRequestMessages(in)` for the messages and `pluginsdk.PreRequestInputs(in)` for the inputs; they restore what was left out. Reading the raw fields would see no messages and miss ports. Since protocol version 3.

**Output (`PreRequestOutput`):**

| Field                  | Type     | Description                                                         |
| ---------------------- | -------- | ------------------------------------------------------------------- |
| `Allowed`              | `bool`   | Whether to proceed (`true`) or reject the request (`false`)         |
| `RejectionReason`      | `string` | Reason shown to the user if denied                                  |
| `ResponseJson`         | `string` | Optional early response body (short-circuits without calling LLM)   |
| `ModifiedMessagesJson` | `string` | If non-empty, replaces the messages of the request the node emits on its `request` output |
| `OutputsJson`          | `string` | JSON object `{portName: value}` of produced output port values      |
| `NodeState`            | `[]byte` | Opaque blob passed back to `PostResponse` for the same execution    |

> **Note:** on the Anthropic Messages route, the host folds the top-level `system` field into `MessagesJson`, as a leading message of role `system` whose `content` is the field as the client sent it (a string, or an array of blocks with their `cache_control`). A node reads, rewrites or drops it like any system message, as on the chat completions route. Once the pipeline has run, the system messages the conversation starts with are the whole system prompt: they replace the client's `system` field, which is never added back. A node that drops them leaves the request without a system prompt. The request body a node receives (`Model`) is left as the client sent it, `system` field included.
>
> `MessagesJson` is therefore in the host's route-neutral format (OpenAI-like roles, `system` included), whatever the route of the request: it is not a valid Anthropic `messages` array. A node must never forward it as is to a provider API; to call a model, it goes through the host (`HostClient.ChatCompletion`, see below).

**Example — access control (time-restriction):**

```go
func (p *Plugin) PreRequest(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
    cfg, err := parseConfig(in.GetCtx().GetConfigJson())
    if err != nil {
        return &proto.PreRequestOutput{Allowed: false, RejectionReason: "config error"}, nil
    }
    allowed, _ := isAllowed(time.Now(), cfg)
    if !allowed {
        return &proto.PreRequestOutput{
            Allowed:         false,
            RejectionReason: "Accès refusé : hors des plages horaires autorisées.",
        }, nil
    }
    return &proto.PreRequestOutput{Allowed: true}, nil
}
```

**Example — producing output port values (request-inspector):**

```go
func (p *Plugin) PreRequest(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
    outputs := map[string]interface{}{
        "has_vision":   requesttext.HasImage(pluginsdk.PreRequestMessages(in)),
        "input_tokens": requesttext.EstimateTokens(requesttext.Context(pluginsdk.PreRequestMessages(in))),
    }
    b, _ := json.Marshal(outputs)
    return &proto.PreRequestOutput{
        Allowed:     true,
        OutputsJson: string(b),
    }, nil
}
```

**Calling a model from a plugin (llm-classifier):** the host exposes
`HostClient.ChatCompletion`, which resolves the model like a proxied request
(real or virtual model of the org) and runs one non-streaming completion. The
call is made outside of the request's hook chain: it is neither quota-checked
nor recorded as usage, so point it at cheap models. A plugin gets the host
client by implementing `pluginsdk.HostClientSetter`, with or without a UI.
No HTTP request reaches the gateway on this path: the plugins of a virtual
model it resolves get an empty `HeadersJson`, whatever headers the original
request carried.

The model is held to the access of the request the plugin serves, as a model
node picking a name at run time is. In a personal virtual model, a plugin
reaches only the models the member may use: their rights, the models published
on the API, and, when the platform exposes only virtual models, no LLM model.
A model withheld from it answers `NotFound`, as one that does not exist, and
`ListModels` leaves it out. In an organization virtual model or a middleware,
whose author configured the node, the plugin reaches every model of the
organization, those taken off the API included.

```go
resp, err := host.ChatCompletion(ctx, &proto.HostChatCompletionRequest{
    OrgId:        in.GetCtx().GetOrgId(),
    UserId:       in.GetCtx().GetUserId(),
    Model:        "org/small-model",
    Messages:     []*proto.ChatMessage{{Role: "user", Content: "Classify: ..."}},
    JsonResponse: true,
})
```

**Configuration without a UI:** a plugin that declares `ConfigSchema` in its
descriptor but serves no UI gets a form generated from the schema in the
pipeline editor (strings, numbers, booleans, enums, arrays of flat objects).

**Retraining the text-classifier model:** the corpus lives in
`plugins/internal/complexity/data/corpus.jsonl`; run
`go run ./plugins/internal/cmd/train-classifier` to cross-validate and
regenerate `model.json`.

**Prompt-guard rules and corpus:** the default rules are
`plugins/internal/promptguard/rules.yaml` (patterns run on a lower-cased,
NFKC-normalised text; every rule needs `triggers`, literal substrings that
gate its regexps). The labelled corpus is generated, not hand-written:
`plugins/internal/promptguard/synth/data/templates/<lang>/*.tmpl` are
skeletons with `{{slots}}` filled from `synth/data/lexicons/<lang>.yaml`, and
the label of a sample is a property of its template. `go run
./plugins/internal/cmd/prompt-guard-corpus render` writes
`plugins/internal/promptguard/data/corpus.jsonl`; `... eval` scores it with
the rules and lists false positives and negatives per family; `... inspect
-name <template>` prints a few renderings; `... author -lang fr -count 6` asks
the model configured by `GENAI_CHAT_COMPLETION_*` in `.env` to write new
skeletons, which are parsed, checked against the lexicon and the existing
templates, repaired once or twice through the model, and only then saved. A
rule tuned on this corpus is tuned on templates you can read: the number that
matters is measured on templates the rules have never seen, hence the split
by family and the `author` command. `synth/data/templates-sealed/` holds
twenty templates reserved for that measurement; `SEALED.md` there states the
rules and logs every opening. `corpus.jsonl` is git-ignored like every JSONL
file: `render` regenerates it deterministically from the templates and
lexicons, which are the source. `... train -fit train` fits the logistic
regression on the training families and reports precision and recall on the
families it has not seen; `... train -fit all` fits the shipped model on
everything and writes `plugins/internal/promptguard/data/model.json`, which
the plugin embeds. `... eval -no-model` and `eval -model <file>` compare the
rules alone with rules plus a given model.

**Example — reading the requester's quota (budget-pressure):** `in.Quota` is set by
the host when the user has at least one budget; it carries the total and the
remaining amount for the day, month and year (see `QuotaInfo`). It is `nil`
otherwise, so always go through the `GetXxx()` accessors.

```go
q := in.GetQuota()
pressure := 0.0
if q.GetMonthlyTotal() > 0 {
    pressure = 1 - q.GetMonthlyRemaining()/q.GetMonthlyTotal()
}
```

**Example — modifying messages (prepending a system prompt):**

```go
func (p *Plugin) PreRequest(ctx context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
    var messages []map[string]any
    if err := json.Unmarshal([]byte(pluginsdk.PreRequestMessages(in)), &messages); err != nil {
        return &proto.PreRequestOutput{Allowed: true}, nil
    }
    newMessages := append([]map[string]any{
        {"role": "system", "content": "Réponds toujours en français."},
    }, messages...)
    modified, _ := json.Marshal(newMessages)
    return &proto.PreRequestOutput{
        Allowed:              true,
        ModifiedMessagesJson: string(modified),
    }, nil
}
```

**Example — passthrough port forwarding (forward all inputs to outputs):**

```go
func (p *Plugin) PreRequest(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
    inputs, err := pluginsdk.PreRequestInputs(in) // InputsJson alone misses the ports left out
    if err != nil {
        return nil, err
    }
    b, _ := json.Marshal(inputs)
    return &proto.PreRequestOutput{
        Allowed:     true,
        OutputsJson: string(b), // forward all inputs as outputs
    }, nil
}
```

### 2. POST_RESPONSE

Invoked **after** the LLM proxy responds (or errors). Typical uses: logging, quota tracking, response transformation (e.g. de-pseudonymisation).

**Signature:**

```go
func (p *Plugin) PostResponse(ctx context.Context, in *proto.PostResponseInput) (*proto.PostResponseOutput, error)
```

**Input (`PostResponseInput`):**

| Field               | Type              | Description                                                        |
| ------------------- | ----------------- | ------------------------------------------------------------------ |
| `Ctx`               | `*RequestContext` | Organisation, user, token, config                                  |
| `Model`             | `string`          | Modèle qui a effectivement répondu. Sur une chaîne `ModelFallback`, c'est le candidat retenu (pas forcément le primaire résolu en amont). Si aucun candidat n'a répondu, retombe sur le modèle résolu par le forward pass. |
| `PromptTokens`      | `int64`           | Tokens in the prompt                                               |
| `CompletionTokens`  | `int64`           | Tokens generated                                                   |
| `HadError`          | `bool`            | Whether the answer is not whole: the provider reported an error, the stream ended without its completion, or the caller left before the end. It does not mean that nothing was delivered: a plugin inspecting or rewriting the answer must do so whatever this flag says. Nor does it mean that the content was delivered: an answer held back for a caller who left reaches nobody, and the plugin is not told. A caller leaving once the answer is whole leaves it `false`. |
| `ResponseContent`   | `string`          | LLM response text: the full text, or what was produced of it when `HadError` is set |
| `ResponseToolCallsJson` | `string`      | Tool calls emitted by the model, as a JSON array of `{"id","name","arguments"}`; empty when the response carries none |
| `NodeState`         | `[]byte`          | Opaque blob returned by `PreRequest` for the same pipeline execution |

**Output (`PostResponseOutput`):**

| Field                     | Type     | Description                                                                     |
| ------------------------- | -------- | ------------------------------------------------------------------------------- |
| `ModifiedResponseContent` | `string` | If non-empty, replaces the response sent to the client (e.g. de-anonymisation)  |
| `ModifiedToolCallsJson`   | `string` | If non-empty, replaces the response tool calls. Same shape as the input; only `arguments` is read back, the id and the name of a call always come from the provider |

A plugin that rewrites the request must undo its rewriting on the tool calls too: a placeholder the model copied into a call reaches the client verbatim, which then runs the call against a value that does not exist.

Return the array in the order it was received. The host restarts from the provider's calls and only takes the `arguments` back, matching them by position, so a plugin can never add a call, remove one, or change the order in which they run. Omitting an entry is legal and leaves that call as the provider sent it. Matching is positional rather than by id because an id is not always on the wire: two parallel calls to the same tool can both arrive without one, and keying on that would give them both the same arguments.

The `arguments` of a call are themselves a JSON document. Restore the values inside the decoded document and re-encode it, rather than substituting text into the encoded form: a value carrying a backslash or a newline, a Windows path or a two-line postal address, would otherwise produce arguments the client can no longer parse.

**Example — response transformation using node_state:**

```go
func (p *Plugin) PreRequest(_ context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
    mapping := buildPseudonymMap(pluginsdk.PreRequestMessages(in))
    state, _ := json.Marshal(mapping)
    return &proto.PreRequestOutput{
        Allowed:   true,
        NodeState: state,
    }, nil
}

func (p *Plugin) PostResponse(_ context.Context, in *proto.PostResponseInput) (*proto.PostResponseOutput, error) {
    var mapping map[string]string
    if err := json.Unmarshal(in.NodeState, &mapping); err != nil {
        return &proto.PostResponseOutput{}, nil
    }
    restored := applyReverseMapping(in.ResponseContent, mapping)
    return &proto.PostResponseOutput{ModifiedResponseContent: restored}, nil
}
```

### 3. RESOLVE_MODEL

Invoked to **resolve a virtual model name** to a real proxy name. Typical uses: mock/fallback responses, A/B testing.

> **Note:** Model routing is now best implemented with a `script-processor` node in a pipeline graph rather than `RESOLVE_MODEL`. `RESOLVE_MODEL` is kept for legacy compatibility and edge cases such as fully synthetic responses.

**Signature:**

```go
func (p *Plugin) ResolveModel(ctx context.Context, in *proto.ResolveModelInput) (*proto.ResolveModelOutput, error)
```

**Input (`ResolveModelInput`):**

| Field             | Type                  | Description                                |
| ----------------- | --------------------- | ------------------------------------------ |
| `Ctx`             | `*RequestContext`     | Organisation, user, token, config          |
| `RequestedModel`  | `string`              | Virtual model name (e.g. `"my-org/auto"`)  |
| `AvailableModels` | `[]*ModelInfo`        | All real models in the org's pool          |
| `MessagesJson`    | `string`              | Rewritten messages, empty when they are those of `BodyJson`: read them with `pluginsdk.ResolveModelMessages(in)` |
| `VirtualModels`   | `[]*VirtualModelInfo` | Configured virtual models                  |
| `Quota`           | `*QuotaInfo`          | User's quota status                        |
| `BodyJson`        | `string`              | Raw JSON body of the request entering the node, as `PreRequestInput.Model` |

**Output (`ResolveModelOutput`):**

| Field               | Type     | Description                                                                  |
| ------------------- | -------- | ---------------------------------------------------------------------------- |
| `ResolvedProxyName` | `string` | Real proxy name to call                                                      |
| `ResponseContent`   | `string` | If non-empty, short-circuit the request and return this text (no LLM call)   |

**Example — dummy model returning a synthetic response:**

```go
func (p *Plugin) ResolveModel(ctx context.Context, in *proto.ResolveModelInput) (*proto.ResolveModelOutput, error) {
    cfg, err := ParseConfig(in.GetCtx().GetConfigJson())
    if err != nil {
        return &proto.ResolveModelOutput{}, nil
    }
    localModel := localModelName(in.GetRequestedModel())
    if !cfg.isTriggerModel(localModel) {
        return &proto.ResolveModelOutput{}, nil // pass through
    }
    content := fmt.Sprintf("**[dummy-model]**\n\n- Modèle invoqué : %s\n", in.GetRequestedModel())
    return &proto.ResolveModelOutput{ResponseContent: content}, nil
}
```

### 4. LIST_MODELS

Invoked to **modify the list of available models** for an organization.

**Signature:**

```go
func (p *Plugin) ListModels(ctx context.Context, in *proto.ListModelsInput) (*proto.ListModelsOutput, error)
```

**Input (`ListModelsInput`):**

| Field             | Type              | Description                       |
| ----------------- | ----------------- | --------------------------------- |
| `Ctx`             | `*RequestContext` | Organisation, user, token, config |
| `AvailableModels` | `[]*ModelInfo`    | All configured models             |

**Output (`ListModelsOutput`):**

| Field                  | Type       | Description                  |
| ---------------------- | ---------- | ---------------------------- |
| `AdditionalProxyNames` | `[]string` | Additional proxies to expose |

## RequestContext

The `RequestContext` struct is passed to every capability method:

| Field            | Type     | Description                              |
| ---------------- | -------- | ---------------------------------------- |
| `OrgId`          | `string` | Organisation used for model resolution, quotas and events |
| `SecretScopeId`  | `string` | Graph owner: organisation ID or `~:<userID>` for a personal graph |
| `NodeId`         | `string` | Plugin node placement ID |
| `UserId`         | `string` | User ID                                  |
| `TokenId`        | `string` | API token ID used for the request        |
| `DisplayName`    | `string` | User display name                        |
| `ConfigJson`     | `string` | Org-level plugin configuration (JSON)    |
| `UserConfigJson` | `string` | Per-user plugin configuration (optional) |
| `HeadersJson`    | `string` | Allowed request headers, a JSON object keyed by canonical name (see below) |

`HeadersJson` lists the incoming request headers the instance lets plugins read
(`XOLO_PLUGINS_HEADER_ALLOWLIST`), and those only: `Authorization`, `Cookie` and
every header left out of the list never reach a plugin. It is empty when the list
is, when the request carries none of the listed headers, and in the pipelines a
plugin runs through `HostClient.ChatCompletion`, which no HTTP request reaches. The values of a
repeated header are joined with `, `. Read it with `pluginsdk.RequestHeaders(ctx)`
(a map keyed by canonical name) or `pluginsdk.RequestHeader(ctx, "x-xolo-project")`,
which canonicalizes the name it is given.
The values are what the client sent, unverified: use them to adapt the
behaviour of a plugin (pick the memory of a project, say), never to grant access.

## ModelInfo

Available models are described by `ModelInfo`:

| Field                       | Type     | Description                     |
| --------------------------- | -------- | ------------------------------- |
| `ProxyName`                 | `string` | Name used in API requests       |
| `RealModel`                 | `string` | Underlying provider model name  |
| `ProviderId`                | `string` | Provider identifier             |
| `ContextLength`             | `int64`  | Maximum context window (tokens) |
| `SupportsVision`            | `bool`   | Accepts image inputs            |
| `SupportsReasoning`         | `bool`   | Extended reasoning capability   |
| `SupportsEmbeddings`        | `bool`   | Always false: only completion models are listed, embeddings and decision models answer no chat completion |
| `ActiveParamsBillions`      | `float32`| Active parameters in billions   |

## Configuration Schemas

Each plugin can declare two JSON Schema (draft-07) schemas:

- **`ConfigSchema`** — org-level config, persisted per organisation. Passed in `ctx.config_json`.
- **`UserConfigSchema`** — per-user config (optional). Passed in `ctx.user_config_json`.

Both schemas drive form generation in the admin UI.

**Example:**

```go
const configSchemaJSON = `{
  "type": "object",
  "required": ["timezone"],
  "properties": {
    "timezone": {
      "type": "string",
      "title": "Fuseau horaire",
      "description": "Identifiant IANA, ex: Europe/Paris, UTC"
    }
  }
}`
```

## The Plugin SDK

### Serving Your Plugin

```go
// Without HTTP UI
func main() {
    pluginsdk.Serve(&Plugin{})
}

// With HTTP UI (config editor, analytics…)
func main() {
    pluginsdk.ServeWithUI(&Plugin{}, "my-plugin", newUIHandler())
}
```

### Accessing Host Services

Implement `Initialize` to receive the host service broker:

```go
func (p *Plugin) Initialize(ctx context.Context, req *proto.InitializeRequest) (*proto.InitializeResponse, error) {
    conn, err := p.broker.Dial(req.HostServiceBrokerId)
    if err != nil {
        return nil, err
    }
    p.host = proto.NewXoloHostServiceClient(conn)
    return &proto.InitializeResponse{}, nil
}
```

Available host methods:

| Method         | Description                                          |
| -------------- | ---------------------------------------------------- |
| `GetConfig`    | Retrieve the org's saved config for this plugin      |
| `SaveConfig`   | Persist configuration changes                        |
| `ListModels`   | Query available models in the organisation           |
| `GetSecret`    | Read a per-node encrypted secret                     |
| `SetSecret`    | Store a per-node encrypted secret                    |
| `DeleteSecret` | Remove a per-node encrypted secret                   |
| `EmitEvent`    | Record an event in Xolo's event system (see below)   |

## Isolation des secrets et mise à niveau

Les RPC `GetSecret`, `SetSecret` et `DeleteSecret` prennent `scope_id`,
`plugin_name`, `node_id` et `key`. Leur clé d'isolation est le quadruplet complet ;
aucune lecture ne cherche dans un autre périmètre. Les identifiants vides ou
composés uniquement d'espaces sont refusés (`InvalidArgument`), sans normalisation.
Une valeur secrète vide reste autorisée.

Un plugin n'atteint que ses propres secrets, et seulement ceux des périmètres de
l'appel qu'il sert : voir
[Protocole version 4](#protocole-version-4-appels-au-service-hote-lies-a-lappel-en-cours).

Pour la configuration d'un nœud, utiliser `RequestContext.SecretScopeId`, qui suit
le propriétaire du graphe lors des appels imbriqués, et `RequestContext.NodeId`.
`OrgId` reste le contexte de résolution des modèles, des quotas et des événements.
Les interfaces de plugins reçoivent le périmètre dans l'en-tête
`X-Xolo-Secret-Scope-Id`, injecté par le serveur. Les jetons OAuth de `mcp-bridge`
appartiennent toujours au profil `~:<userID>`, sous la clé `oauth:<userID>`, même
lorsque le modèle exécuté appartient à une organisation. Supprimer un graphe
d'organisation ne révoque donc pas les autorisations OAuth personnelles.

Avant cette mise à niveau :

1. Arrêter toutes les instances qui écrivent dans la base, puis sauvegarder la
   base et conserver la clé de chiffrement existante.
2. Reconstruire et livrer ensemble le serveur, le SDK et tous les plugins. Cette
   évolution a fait passer le protocole de plugin à la version 2 ; les binaires
   construits pour un protocole antérieur à celui du serveur sont refusés au
   démarrage.
3. Démarrer une seule instance pour appliquer la migration `202609300003`, avant
   de réouvrir les écritures. La migration vérifie les identifiants invalides et
   les doublons, crée l'unicité `(org_id, plugin_name, node_id, key)`, puis supprime
   l'ancien index `(node_id, key)` dans une transaction. La colonne SQL `org_id`
   conserve son nom et contient aussi les périmètres personnels.
4. Si les contrôles échouent, examiner les lignes identifiées dans le diagnostic
   et résoudre manuellement l'incohérence avant de redémarrer. La migration ne
   fusionne ni ne réattribue les lignes ; elle conserve leurs identifiants,
   propriétaires, dates et contenus chiffrés. Son rollback automatique est refusé,
   car l'ancienne unicité peut ne plus être rétablie sans perte de données.

Les secrets historiquement écrasés ne sont pas récupérables par cette migration.
Les autorisations OAuth qui avaient été enregistrées sous un périmètre
d'organisation doivent être renouvelées depuis le profil : aucun repli de lecture
ne les récupère.

## Protocole version 4 : appels au service hôte liés à l'appel en cours

Le service hôte ne répond à un plugin que pour l'appel qu'il sert, et dans les
périmètres de cet appel. Un appel hors de ces limites est refusé
(`PermissionDenied`) et journalisé côté serveur.

**Le plugin appelant.** Chaque plugin joint le service hôte par sa propre
connexion, liée au nom qu'il a déclaré dans `Describe`. Un appel à `GetSecret`,
`SetSecret`, `DeleteSecret`, `GetConfig` ou `SaveConfig` dont le `plugin_name`
n'est pas ce nom est refusé. `EmitEvent` n'est pas refusé pour autant : la source
de l'événement et le préfixe de son type sont forcés au nom du plugin appelant.
Passer à ces méthodes le nom déclaré dans `Describe`, le même que celui donné à
`pluginsdk.ServeWithUI`.

**L'appel servi.** Chaque appel du serveur au plugin (`PreRequest`,
`PostResponse`, `ResolveModel`, `ListModels`, `ListTools`, `CallTool`,
`InspectToolResult`) et chaque requête relayée vers son interface transporte une
capacité, que le SDK renvoie au serveur à chaque appel au service hôte. Elle
désigne les périmètres que le plugin peut atteindre :

| Appel servi | Secrets (`scope_id`) | Configuration (`GetConfig`, `SaveConfig`) | Organisation (`ListModels`, `ChatCompletion`, `EmitEvent`) | Utilisateur (`ChatCompletion`, `EmitEvent`) |
| --- | --- | --- | --- | --- |
| Appel de pipeline | `SecretScopeId` et `~:<UserId>` | aucune | `OrgId` | `UserId` |
| Interface d'organisation | l'organisation et `~:<userID>` | l'organisation | l'organisation | l'utilisateur connecté |
| Interface personnelle | `~:<userID>` | `~:<userID>` | aucune | l'utilisateur connecté |

Un secret écrit depuis l'interface d'organisation, dans le périmètre de
l'organisation, est l'écriture d'un administrateur sur le pipeline qui place le
nœud. Lorsque la famille de ce pipeline appartient au plan de contrôle
(`XOLO_OWNERSHIP`), ou que le membre n'a pas le droit de modifier cette famille,
`SetSecret` et `DeleteSecret` répondent `PermissionDenied` : l'interface doit
afficher ce refus plutôt qu'une erreur interne. Ils répondent `InvalidArgument`
pour une clé de plus de 200 caractères ou entourée d'espaces, une valeur de plus
de 16384 octets, ou une nouvelle clé sur un nœud qui en détient déjà 50. Une
valeur égale à celle enregistrée n'écrit rien. Les secrets écrits pendant un
appel de pipeline et les secrets personnels (`~:<userID>`) ne sont pas
concernés.

Un `user_id` vide passé à `ChatCompletion` ou `EmitEvent` prend l'utilisateur de
l'appel, et un `org_id` vide passé à `EmitEvent` prend son organisation : un plugin
ne peut pas effacer l'attribution de ce qu'il dépense ou signale. Un événement
n'est global à la plateforme que si l'appel servi n'a pas d'organisation
(interface personnelle).
Un appel au service hôte sans capacité valide est refusé : un plugin ne peut plus
interroger le serveur hors de tout appel, au démarrage par exemple.

**Garder le contexte de l'appel.** Le SDK renvoie la capacité tant que le plugin
appelle le service hôte avec le contexte qu'il a reçu, ou un contexte qui en
dérive. Un travail qui survit à l'appel, comme un événement émis dans une
goroutine, doit conserver les valeurs de ce contexte avec
`context.WithoutCancel(ctx)`, jamais `context.Background()`. La capacité reste
valide 30 secondes après la fin de l'appel, le temps que ce travail se termine.

Les plugins restent des composants de confiance : ces contrôles empêchent un
plugin d'atteindre les données d'un autre plugin ou d'un autre périmètre, pas de
mal se comporter dans ceux qui lui sont confiés.

Reconstruire et livrer ensemble le serveur et tous les plugins, y compris les
plugins tiers : les binaires du protocole 3 sont refusés au démarrage. Un plugin
qui appelle le service hôte avec `context.Background()` doit être corrigé avant
d'être reconstruit, faute de quoi ses appels sont refusés.

## Protocole version 3 : corps de requête transmis une seule fois

Jusqu'au protocole 2, un appel `PreRequest` transportait la conversation jusqu'à
trois fois : dans le corps de la requête (`Model`), dans `MessagesJson` et dans
le port d'entrée `request` de `InputsJson`. Une longue conversation d'agent de
code dépassait alors la taille maximale d'un message gRPC.

Depuis le protocole 3, chaque donnée n'est transmise qu'une fois, et un plugin
lit les messages et ses entrées avec `pluginsdk.PreRequestMessages`,
`pluginsdk.ResolveModelMessages` et `pluginsdk.PreRequestInputs`. `Model` (et
`BodyJson` pour `ResolveModel`) contient désormais le corps qui entre dans le
nœud : en aval d'un nœud qui réécrit le corps, comme le pseudonymizer, c'est le
corps réécrit, et un plugin n'y voit plus les valeurs d'origine. La taille
maximale d'un message se règle avec `XOLO_PLUGINS_MAX_MESSAGE_SIZE` (64 Mio par
défaut). Reconstruire et livrer ensemble le serveur et tous les plugins : les
binaires du protocole 2 sont refusés au démarrage.

## Emitting Events

Plugins can push events into Xolo's [event system](../reference/eventql.md) so their
activity shows up in the events explorer and can trigger alerts — for example a
_sensitive-data detected_ event from `pseudonymizer`, or a _request blocked_
event from `time-restriction`.

### Getting a HostClient

The SDK exposes a friendly `pluginsdk.HostClient` interface (rather than the raw
gRPC client). To receive one inside your plugin's gRPC methods (e.g.
`PreRequest`), implement `pluginsdk.HostClientSetter`; the runtime calls
`SetHostClient` once, during `Initialize`, after the broker connection to the
host service is established:

```go
type Plugin struct {
    proto.UnimplementedXoloPluginServer

    hostMu     sync.Mutex
    hostClient pluginsdk.HostClient
}

// SetHostClient implements pluginsdk.HostClientSetter.
func (p *Plugin) SetHostClient(c pluginsdk.HostClient) {
    p.hostMu.Lock()
    defer p.hostMu.Unlock()
    p.hostClient = c
}

func (p *Plugin) getHostClient() pluginsdk.HostClient {
    p.hostMu.Lock()
    defer p.hostMu.Unlock()
    return p.hostClient
}
```

> This works out of the box with `ServeWithUI`. The same `HostClient` is also
> injected into the HTTP UI request context, retrievable with
> `pluginsdk.HostClientFromContext(ctx)`.

### Emitting an event

```go
func (p *Plugin) emitEvent(ctx context.Context, evt pluginsdk.Event) {
    hc := p.getHostClient()
    if hc == nil {
        return // host not connected (e.g. running standalone in tests)
    }
    // Emit off the request path: a synchronous gRPC round-trip must never slow
    // down request processing. Keep the call's values: the host only answers
    // with the capability of the call being served (see protocol version 4).
    go func() {
        ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
        defer cancel()
        if err := hc.EmitEvent(ctx, evt); err != nil {
            slog.Warn("could not emit event", slog.Any("error", err))
        }
    }()
}

func (p *Plugin) PreRequest(ctx context.Context, in *proto.PreRequestInput) (*proto.PreRequestOutput, error) {
    // …when something noteworthy happens:
    p.emitEvent(ctx, pluginsdk.Event{
        PluginName: "my-plugin",
        OrgID:      in.GetCtx().GetOrgId(),  // the call's organization (empty takes it too)
        UserID:     in.GetCtx().GetUserId(), // the call's user (empty takes it too)
        Type:       "something.happened",
        Severity:   "warning",              // "info" (default) | "warning" | "error"
        Message:    "Human-readable summary",
        Attributes: map[string]string{
            "count": "3",
            "kind":  "example",
        },
    })
    return &proto.PreRequestOutput{Allowed: true}, nil
}
```

### `pluginsdk.Event` fields

| Field        | Description                                                                    |
| ------------ | ------------------------------------------------------------------------------ |
| `PluginName` | Your plugin's name. Used to derive the event source and type namespace.        |
| `OrgID`      | Organisation the event belongs to; empty = the call's, platform-global outside any organisation. |
| `UserID`     | User the event concerns; empty = the call's user, if any.                      |
| `Type`       | Short dotted type, e.g. `sensitive-data.detected`.                             |
| `Severity`   | `info` (default), `warning`, or `error`.                                       |
| `Message`    | Human-readable message (queryable with line filters `\|=`, `\|~`).             |
| `Attributes` | Free key/value pairs, queryable with attribute filters (`\| key="value"`).     |

### Source and type namespacing

The host is authoritative and rewrites two fields so a plugin can never
impersonate a platform event:

- The event **source** is forced to your plugin name (`PluginName`).
- The **type** is namespaced under `plugin.<PluginName>.`. Emitting
  `sensitive-data.detected` from `pseudonymizer` is stored as
  `plugin.pseudonymizer.sensitive-data.detected`.

Query them from the events explorer with [eventql](../reference/eventql.md):

```
{source="pseudonymizer"}
{type="plugin.time-restriction.request.blocked"}
{type=~"plugin\\..*"}          # every plugin-emitted event
```

Or alert on them, e.g. `count(1h) > 0` over
`{type="plugin.pseudonymizer.sensitive-data.detected"}`.

> **Testing.** `getHostClient` returns `nil` when no host is connected, so
> `emitEvent` becomes a no-op — plugins remain runnable in unit tests without a
> host. Fakes can implement `HostClient` (including a no-op `EmitEvent`).

## Built-in Plugins

| Plugin              | Capabilities              | Description                                                       |
| ------------------- | ------------------------- | ----------------------------------------------------------------- |
| `time-restriction`  | PRE_REQUEST               | Denies requests outside configured time windows                   |
| `request-inspector` | PRE_REQUEST               | Structural facts about a request (vision, reasoning, tools, context size) |
| `complexity-scorer` | PRE_REQUEST               | Lexical and structural complexity score of a request               |
| `text-classifier`   | PRE_REQUEST               | Thematic category of a request (lexical rules + Naive Bayes, no LLM call) |
| `prompt-guard`      | PRE_REQUEST, POST_RESPONSE, TOOL_RESULT_INSPECTOR | Prompt injection risk without an LLM call (rules, structural signals, embedded model), pressure accumulated over the turns of a conversation, inspection of tool results and of the answer with planted canaries, optional block and redaction |
| `llm-classifier`    | PRE_REQUEST               | Category chosen by an org model called through the gateway (`HostService.ChatCompletion`) |
| `energy-estimator`  | PRE_REQUEST               | Energy estimate from token counts and target model size            |
| `budget-pressure`   | PRE_REQUEST               | Share of the requesting user's budget already spent                |
| `fuzzy-evaluator`   | PRE_REQUEST               | Fuzzy logic inference on numeric port values                      |
| `script-processor`  | PRE_REQUEST               | Executes a Tengo script with arbitrary input/output ports          |
| `dummy-model`       | RESOLVE_MODEL             | Returns synthetic responses for designated virtual models         |

### script-processor

The `script-processor` plugin executes a [Tengo](https://github.com/d5/tengo) script. Its input and output ports are fully configurable — no code changes required, only config.

**Script contract:** the script must export a function `func(ctx)` that returns a map:

```tengo
export func(ctx) {
    // ctx.request — full LLM request body (parsed JSON map); its messages start
    //               with the system prompt on the Anthropic Messages route
    // ctx.inputs  — connected input port values by name

    model := ctx.inputs["model_leger"]
    if ctx.inputs["power_level"] > 0.75 {
        model = ctx.inputs["model_puissant"]
    }

    return {
        outputs: { model_name: model },   // values for output ports
        messages: ctx.request["messages"] // optional: replace messages, needs a "request" output on the model's path
    }
}
```

**Config JSON:**

```json
{
  "script": "export func(ctx) { ... }",
  "inputs": [
    {"name": "power_level", "portType": "number"},
    {"name": "model_leger",  "portType": "string"}
  ],
  "outputs": [
    {"name": "model_name", "portType": "string"}
  ]
}
```

`messages` in the return map is **reserved** — it replaces the LLM messages. It cannot be used as an output port name.

Available Tengo stdlib modules: `json`, `math`, `text`, `rand`, `times`. Max allocations: 1 MiB. A script that runs past its time limit (`timeout_ms`, default 500 ms, maximum 10000 ms) fails the node and is stopped: an infinite loop that allocates nothing cannot keep a CPU busy, and `times.sleep` stops at the limit. Compiling the script cannot be interrupted: a compile that alone outruns the limit still fails the node. The script itself is bounded to 64 K characters, so the compile stays in a few milliseconds.

## Plugin Lifecycle

1. **Discovery** — Xolo scans the plugin directory (`--plugins-dir`) for executables.
2. **Loading** — each binary is spawned via `go-plugin`; `Describe()` and `Initialize()` are called.
3. **Execution** — at request time, the pipeline engine calls the appropriate capability method.
4. **Shutdown** — `Manager.Shutdown()` terminates all plugin subprocesses.

## Plugin File Structure

```
my-plugin/
├── main.go          # pluginsdk.Serve(&Plugin{}) or ServeWithUI
├── plugin.go        # Describe + capability methods
├── config.go        # Config struct, JSON schema, parser
└── ui_handler.go    # HTTP UI handlers (if using ServeWithUI)
```

## Best Practices

**Return early when not relevant:**

```go
func (p *Plugin) ResolveModel(ctx context.Context, in *proto.ResolveModelInput) (*proto.ResolveModelOutput, error) {
    if !shouldHandle(in.RequestedModel) {
        return &proto.ResolveModelOutput{}, nil
    }
    // ...
}
```

**Parse config defensively:**

```go
cfg, err := ParseConfig(in.GetCtx().GetConfigJson())
if err != nil {
    slog.WarnContext(ctx, "my-plugin: bad config, skipping")
    return &proto.PreRequestOutput{Allowed: true}, nil // fail open
}
```

**Use structured logging:**

```go
slog.InfoContext(ctx, "my-plugin: selected model",
    slog.String("model", selected),
    slog.Float64("power_level", powerLevel),
)
```

**Never block the request on non-critical errors** — always return `Allowed: true` and log the problem rather than denying access due to a monitoring failure.

### TOOL_RESULT_INSPECTOR

A plugin that declares `TOOL_RESULT_INSPECTOR` implements `InspectToolResult`.
When the gateway runs a tool loop itself (a `TOOL_PROVIDER` node such as
`mcp-bridge`), it fetches tool results inside the model loop, after the
`PRE_REQUEST` pass has already run: those results never reach `PreRequest`,
which is the indirect-injection surface OWASP LLM01 flags for MCP output. Each
inspector node registers itself for the execution, and `ToolLoopClient` calls
every registered inspector on each fetched tool result before feeding it back
to the model. An inspector may block, which aborts the request with its reason;
an inspector that errors fails open, so a broken inspector never takes the
gateway down. The result text is passed to the plugin but must not be logged
by it. `prompt-guard` implements this, scoring the result as a tool segment
and reusing the same node config (`block_above`, `event_above`, `extra_rules`)
as its `PreRequest` path, so one node governs both entry points and emits a
second `security.prompt_injection` event carrying the tool name.

## Capability Summary

| Capability      | When Called  | Primary Use Cases                         |
| --------------- | ------------ | ----------------------------------------- |
| `PRE_REQUEST`   | Before proxy | Filtering, analysis, routing, message mod |
| `POST_RESPONSE` | After proxy  | Logging, quotas, response transformation  |
| `RESOLVE_MODEL` | Model lookup | Synthetic responses, legacy routing       |
| `LIST_MODELS`   | Model list   | Dynamic model activation                  |
| `TOOL_PROVIDER` | Tool loop    | Exposing MCP or built-in tools to the model |
| `TOOL_RESULT_INSPECTOR` | Each gateway-fetched tool result | Scanning tool/MCP output for indirect injection, before it reaches the model |

Plugins are **stateless** (configuration comes via `ConfigJson`), **isolated** (each runs in its own process), **composable** (multiple plugins stack in the pipeline graph), and **optional** (Xolo works without any).
