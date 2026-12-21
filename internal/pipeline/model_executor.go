package pipeline

import (
	"context"
	"encoding/json"

	"github.com/bornholm/genai/llm"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// ModelResolver resolves a qualified proxy name (e.g. "org/gpt-4o") to an
// llm.Client. This interface is implemented by OrgModelRouter.
type ModelResolver interface {
	ResolveRealModel(ctx context.Context, orgID model.OrgID, proxyName string) (llm.Client, string, model.LLMModelID, error)
}

// ModelExecutor handles NodeTypeModel.
// It reads the model proxy name either from the "model_name" input port
// (connected at runtime) or from the static ProxyName in its config, then
// resolves it via the ModelResolver.
//
// If the resolved name corresponds to a VirtualModel or personal virtual model,
// it recurses into that model's pipeline (with cycle detection).
type ModelExecutor struct {
	resolver          ModelResolver
	virtualModelStore port.VirtualModelStore
	engine            *Engine // for recursive VM resolution
}

// NewModelExecutor creates a ModelExecutor.
func NewModelExecutor(resolver ModelResolver, virtualModelStore port.VirtualModelStore, engine *Engine) *ModelExecutor {
	return &ModelExecutor{
		resolver:          resolver,
		virtualModelStore: virtualModelStore,
		engine:            engine,
	}
}

func (e *ModelExecutor) Forward(ctx context.Context, node model.PipelineNode, inputs map[string]interface{}, ec ExecutionContext) (*ForwardResult, error) {
	// Passthrough model node (used by Middleware pipelines): instead of a fixed
	// model, it wraps the next pending middleware in the chain, or — when the
	// chain is exhausted — resolves the model the caller actually requested.
	// In a middleware chain (ForcePassthrough), every model node is passthrough
	// regardless of its stored flag.
	if isPassthroughNode(node) || ec.ForcePassthrough {
		if len(ec.PendingMiddlewares) > 0 {
			next := ec.PendingMiddlewares[0]
			if next.Graph() == nil {
				return nil, errors.Errorf("middleware %q has no pipeline configured", next.Name())
			}
			// A middleware delegates its static references, like an
			// organization virtual model.
			childEC := ec.delegating(next.Graph())
			childEC.SecretScopeID = string(next.OrgID())
			childEC.PendingMiddlewares = ec.PendingMiddlewares[1:]
			childEC.Graph = model.PipelineGraphRef{Kind: model.PipelineGraphMiddleware, ID: string(next.ID())}
			sub, err := e.engine.RunForward(ctx, next.Graph(), childEC)
			if err != nil {
				return nil, errors.Wrapf(err, "middleware %q pipeline failed", next.Name())
			}
			return nestedForwardResult(sub), nil
		}
		if ec.TargetModelName == "" {
			return nil, errors.New("passthrough model node: no target model in execution context")
		}
		return e.resolveByName(ctx, ec.TargetModelName, ec)
	}

	proxyName, err := resolveModelName(node, inputs)
	if err != nil {
		return nil, errors.Wrap(err, "model node: could not determine model name")
	}

	return e.resolveByName(ctx, proxyName, ec)
}

// ResolveClient resolves a proxy model name to the llm.Client that would serve
// it for the given execution context, recursing into virtual models exactly
// like a model node does. It is the entry point for host-side callers that
// need a model outside of a proxied request, such as plugins asking the host
// for a completion. It also returns the real model name resolved eagerly, and
// the ModelOutcome reporting which candidate answered once the client is
// called (nil when the terminal node cannot switch models).
func (e *ModelExecutor) ResolveClient(ctx context.Context, proxyName string, ec ExecutionContext) (llm.Client, string, UsedModelReporter, error) {
	res, err := e.resolveByName(ctx, proxyName, ec)
	if err != nil {
		return nil, "", nil, err
	}
	if res.ResolvedClient == nil {
		return nil, "", nil, errors.Errorf("model %q did not resolve to a client", proxyName)
	}
	return res.ResolvedClient, res.ResolvedModel, res.ModelOutcome, nil
}

// resolveByName resolves a proxy model name to an llm.Client, recursing into
// personal or org virtual models when the name matches one (with cycle detection).
//
// Every name is checked against the access of the request first, unless it is
// a static reference of a graph delegating its references.
func (e *ModelExecutor) resolveByName(ctx context.Context, proxyName string, ec ExecutionContext) (*ForwardResult, error) {
	orgID := model.OrgID(ec.OrgID)

	if err := ec.checkModelAccess(ctx, proxyName); err != nil {
		return nil, err
	}

	name, ok := ec.parseModelName(proxyName)
	if !ok {
		return nil, errors.Errorf("model executor: invalid model name %q", proxyName)
	}

	// Personal virtual model (~/name) → recurse using the user's personal store.
	if name.Personal() && ec.PersonalVMStore != nil && ec.UserID != "" {
		localName := name.Local
		pvm, pvmErr := ec.PersonalVMStore.GetPersonalVirtualModelByName(ctx, model.UserID(ec.UserID), localName)
		if pvmErr == nil && pvm != nil {
			// Use a namespaced key to avoid collision with org VM IDs.
			pvmKey := model.VirtualModelID("~:" + string(pvm.ID()))
			if _, alreadyVisited := ec.VisitedVMs[pvmKey]; alreadyVisited {
				return nil, errors.Errorf("personal virtual model cycle detected: %s", proxyName)
			}
			if pvm.Graph() == nil {
				return nil, errors.Errorf("personal virtual model %q has no pipeline configured", proxyName)
			}
			// A personal virtual model delegates nothing: every model it
			// reaches is checked against the request's access.
			childEC := ec.checking()
			childEC.VisitedVMs = copyVisitedVMs(ec.VisitedVMs)
			childEC.VisitedVMs[pvmKey] = struct{}{}
			childEC.SecretScopeID = "~:" + string(pvm.UserID())
			// Leaving the middleware chain: the VM resolves its own models.
			childEC.ForcePassthrough = false
			childEC.Graph = model.PipelineGraphRef{Kind: model.PipelineGraphPersonalVM, ID: string(pvm.ID())}

			sub, err := e.engine.RunForward(ctx, pvm.Graph(), childEC)
			if err != nil {
				return nil, errors.Wrapf(err, "personal virtual model %q pipeline failed", proxyName)
			}
			return nestedForwardResult(sub), nil
		}
	}

	// Org virtual model → recurse. Only the request's organization holds the
	// virtual models a node can name.
	if e.virtualModelStore != nil && !name.Personal() && (name.Org == "" || name.Org == ec.OrgSlug || ec.OrgSlug == "") {
		vm, vmErr := e.virtualModelStore.GetVirtualModelByName(ctx, orgID, name.Local)
		if vmErr == nil && vm != nil {
			vmID := vm.ID()
			if _, alreadyVisited := ec.VisitedVMs[vmID]; alreadyVisited {
				return nil, errors.Errorf("virtual model cycle detected: %s", proxyName)
			}
			if vm.Graph() == nil {
				return nil, errors.Errorf("virtual model %q has no pipeline configured", proxyName)
			}
			// Clone visited set to avoid mutations affecting sibling branches.
			// An organization virtual model delegates its static references.
			childEC := ec.delegating(vm.Graph())
			childEC.VisitedVMs = copyVisitedVMs(ec.VisitedVMs)
			childEC.VisitedVMs[vmID] = struct{}{}
			childEC.SecretScopeID = string(vm.OrgID())
			// Leaving the middleware chain: the VM resolves its own models.
			childEC.ForcePassthrough = false
			childEC.Graph = model.PipelineGraphRef{Kind: model.PipelineGraphVirtualModel, ID: string(vm.ID())}

			sub, err := e.engine.RunForward(ctx, vm.Graph(), childEC)
			if err != nil {
				return nil, errors.Wrapf(err, "virtual model %q pipeline failed", proxyName)
			}
			return nestedForwardResult(sub), nil
		}
	}

	// Real model: delegate to the ModelResolver, without the team segment.
	client, realModel, modelID, err := e.resolver.ResolveRealModel(ctx, orgID, name.OrgLevel().String())
	if err != nil {
		return nil, errors.Wrapf(err, "model executor: could not resolve %q", proxyName)
	}

	return &ForwardResult{
		ResolvedClient:  client,
		ResolvedModel:   realModel,
		ResolvedModelID: modelID,
		OutputValues:    map[string]interface{}{"response": ""},
	}, nil
}

// ModifiesResponse is always false: a model node never rewrites the response.
func (e *ModelExecutor) ModifiesResponse(context.Context, model.PipelineNode) bool { return false }

func (e *ModelExecutor) Backward(ctx context.Context, in BackwardInput) (*BackwardResult, error) {
	return noopBackward(ctx, in)
}

// nestedForwardResult builds the ForwardResult a model node returns when it
// resolved its client by recursing into a nested pipeline (virtual model or
// middleware chain). Beyond the resolved client, it propagates the nested run's
// message modifications (via the "messages_json" output, so the parent engine
// hands them to the model) and its executed nodes (so their
// backward/post-response pass runs as part of the parent execution), and the
// names of the tools it exposes (so the parent refuses a name both expose).
// Without the messages, message-modifying plugins (e.g. pseudonymization)
// buried in a wrapped virtual model would be silently dropped.
func nestedForwardResult(sub *ForwardExecution) *ForwardResult {
	out := map[string]interface{}{"response": ""}
	if sub.FinalMessagesJSON != "" {
		out["messages_json"] = sub.FinalMessagesJSON
	}
	// The call to the model opens under the node of the nested pipeline that
	// resolved it, whose client answers: a fallback's candidates then sit
	// under the fallback node that chose them.
	modelSpan := sub.ModelSpan
	return &ForwardResult{
		ResolvedClient:      sub.ResolvedClient,
		ResolvedModel:       sub.ResolvedModel,
		ResolvedModelID:     sub.ResolvedModelID,
		OutputValues:        out,
		NestedExecutedNodes: sub.ExecutedNodes,
		NestedModelSpan:     &modelSpan,
		// The nested run may resolve its client through a ModelFallback: its
		// outcome names the candidate that actually answered, which the
		// parent engine would otherwise lose (#92).
		ModelOutcome: sub.ModelOutcome,
		// The tools of the nested pipeline are already offered by its own
		// loops, inside ResolvedClient: they are reported here only for the
		// parent graph to refuse a name both expose (#300).
		Tools: sub.Tools,
	}
}

// isPassthroughNode reports whether a model node resolves the caller's
// requested model (ExecutionContext.TargetModelName) rather than a fixed one.
func isPassthroughNode(node model.PipelineNode) bool {
	if node.Data == nil {
		return false
	}
	var d model.ModelNodeData
	if err := json.Unmarshal(node.Data, &d); err != nil {
		return false
	}
	return d.Passthrough
}

// resolveModelName returns the proxy model name from the "model_name" input
// port (when connected) or the static ProxyName in the node config.
func resolveModelName(node model.PipelineNode, inputs map[string]interface{}) (string, error) {
	if v, ok := inputs["model_name"]; ok {
		if s, ok := v.(string); ok && s != "" {
			return s, nil
		}
	}
	if node.Data != nil {
		var d model.ModelNodeData
		if err := json.Unmarshal(node.Data, &d); err == nil && d.ProxyName != "" {
			return d.ProxyName, nil
		}
	}
	return "", errors.New("no model_name input connected and no static proxyName configured")
}

func copyVisitedVMs(m map[model.VirtualModelID]struct{}) map[model.VirtualModelID]struct{} {
	out := make(map[model.VirtualModelID]struct{}, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
