package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/bornholm/genai/llm"
	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// Engine executes pipeline graphs.
type Engine struct {
	registry *Registry
}

// NewEngine creates an Engine backed by the given registry.
func NewEngine(registry *Registry) *Engine {
	return &Engine{registry: registry}
}

// ForwardExecution is the result of running the forward pass of a pipeline.
type ForwardExecution struct {
	// ResolvedClient is the llm.Client returned by the terminal model node.
	ResolvedClient llm.Client
	// ResolvedModel is the real model name to forward to the provider.
	ResolvedModel string
	// ResolvedModelID is the internal database ID of the resolved LLM model.
	ResolvedModelID model.LLMModelID
	// ExecutedNodes is the ordered list of nodes that ran (for backward pass).
	ExecutedNodes []ExecutedNode
	// FinalMessagesJSON is the messages array the model receives: the one
	// entering the terminal node through its request port, as rewritten by the
	// nested pipeline when that node ran one. It is ec.MessagesJSON when no
	// node modified the messages.
	FinalMessagesJSON string
	// Tools is the aggregated list of llm.Tool contributed by executed nodes
	// (e.g. TOOL_PROVIDER plugins). Informational: ResolvedClient is already
	// wrapped with whatever decorator needs these tools.
	Tools []llm.Tool
	// ModelOutcome reports, after the call, which model actually answered when
	// the terminal node may switch models (fallback). Nil otherwise.
	ModelOutcome UsedModelReporter
	// ModelSpan is the index of the span of the node that resolved the
	// client in the request's trace, which the call to the model opens under;
	// -1 when the request is not traced.
	ModelSpan int
}

// ExecutedNode pairs a node with the opaque state returned by its Forward call.
type ExecutedNode struct {
	PluginContext *proto.RequestContext
	// PluginModels is the access the plugin's calls to the host are held to
	// during the backward pass; nil for none.
	PluginModels ModelAccess
	Node         model.PipelineNode
	NodeState    []byte
	// NoResponseRewrite records that this node declared, during its forward
	// pass, that it will not rewrite the response for this execution.
	NoResponseRewrite bool
	// Graph designates the graph the node belongs to.
	Graph model.PipelineGraphRef
}

// RunForward executes the graph in topological order (forward pass).
// It returns after the first terminal (model) node resolves an LLM client.
func (e *Engine) RunForward(ctx context.Context, graph *model.PipelineGraph, ec ExecutionContext) (*ForwardExecution, error) {
	if err := validateGraph(graph); err != nil {
		return nil, errors.Wrap(err, "invalid pipeline graph")
	}

	order, err := topoSort(graph)
	if err != nil {
		return nil, errors.Wrap(err, "pipeline graph has a cycle")
	}

	vc := newValueContext()
	var executed []ExecutedNode
	var tools []llm.Tool
	toolNodes := map[string]string{}
	var decorators []func(llm.Client) llm.Client
	flow := newRequestFlow(graph, ec)
	if err := flow.checkSharedPorts(); err != nil {
		return nil, err
	}
	flow.warnRawClassifiers(ctx, ec.Graph)

	// Seed the generator node's output.
	for _, node := range graph.Nodes {
		if node.Type == model.NodeTypeGenerator {
			vc.Set(node.ID, "request", ec.BodyJSON)
		}
	}

	for i, nodeID := range order {
		node := nodeByID(graph, nodeID)
		if node == nil {
			continue
		}

		exec, ok := e.registry.Get(node.Type)
		if !ok {
			return nil, fmt.Errorf("no executor registered for node type %q (node %s)", node.Type, node.ID)
		}

		inputs := vc.ResolveInputs(graph, node.ID)
		// The node works on the request its edge brings, which also seeds the
		// nested pipeline a model node may run.
		request := flow.enter(*node, inputs)
		nodeEC := ec
		nodeEC.BodyJSON, nodeEC.MessagesJSON, nodeEC.BodyMessagesJSON = request.body, request.messages, request.bodyMessages
		// The node's span encloses whatever it runs, a nested pipeline
		// included: its nodes open under it.
		nodeCtx, span := StartSpan(ctx, model.TraceSpanPipelineNode, nodeSpanName(*node), nodeSpanAttributes(*node, "forward", ec.Graph))
		result, err := exec.Forward(nodeCtx, *node, inputs, nodeEC)
		if err != nil {
			span.End(err)
			return nil, errors.Wrapf(err, "node %s (%s) forward failed", node.ID, node.Type)
		}

		span.Annotate(result.SpanAttributes)
		if result.Rejected {
			span.EndWith(model.TraceSpanRejected, "rejected")
			return nil, &RejectionError{Reason: result.RejectionReason}
		}
		span.End(nil)

		// Splice the executed nodes of any nested pipeline before this node's own
		// entry, so the backward pass covers them (in reverse) too.
		executed = append(executed, result.NestedExecutedNodes...)
		executed = append(executed, ExecutedNode{PluginContext: result.PluginContext, PluginModels: result.PluginModels, Node: *node, NodeState: result.NodeState, NoResponseRewrite: result.NoResponseRewrite, Graph: ec.Graph})

		// Store output values in the value context.
		for port, val := range result.OutputValues {
			vc.Set(node.ID, port, val)
		}

		flow.leave(node.ID, request, result.OutputValues)

		for _, tool := range result.Tools {
			if err := addTool(toolNodes, tool.Name(), node.ID); err != nil {
				return nil, err
			}
		}
		if len(result.Tools) > 0 {
			tools = append(tools, result.Tools...)
		}
		if result.ClientDecorator != nil {
			decorators = append(decorators, result.ClientDecorator)
		}

		// Terminal: model node resolved the LLM client.
		if result.ResolvedClient != nil {
			// A block node still waiting on the model's output would be
			// skipped: its policy would silently never apply. Refuse the
			// graph instead, so the mistake shows on the first request
			// rather than when an attacker finds the open gate.
			if id := pendingBlockNode(graph, order[i+1:]); id != "" {
				return nil, errors.Errorf("block node %s depends on the model output and would never run; feed its condition from nodes upstream of the model", id)
			}
			if err := flow.checkModelInput(node.ID, request); err != nil {
				return nil, err
			}
			flow.warnPseudonymizersOffPath(ctx, node.ID, ec.Graph)
			resolvedClient := result.ResolvedClient
			for _, decorate := range decorators {
				resolvedClient = decorate(resolvedClient)
			}
			return &ForwardExecution{
				ResolvedClient:    resolvedClient,
				ResolvedModel:     result.ResolvedModel,
				ResolvedModelID:   result.ResolvedModelID,
				ExecutedNodes:     executed,
				FinalMessagesJSON: flow.emitted[node.ID].messages,
				Tools:             tools,
				ModelOutcome:      result.ModelOutcome,
				ModelSpan:         modelSpanOf(result, span),
			}, nil
		}
	}

	return nil, errors.New("pipeline graph has no terminal model node")
}

// addTool records that node exposes the tool name, and refuses a name a
// node of the graph already exposes (#300): the model would receive the
// definition twice, which some providers refuse, and its calls would run
// whichever tool the loop finds first. The error names the nodes, so that
// the operator sees on the first request which tool providers to rename, the
// toolPrefix of an MCP Bridge node for instance. A model node resolving a
// nested pipeline, a virtual model or a middleware chain, exposes the tools
// of that pipeline: a name both expose would otherwise go to the nested loop,
// the innermost, and the parent's tool would never run.
func addTool(toolNodes map[string]string, name, node string) error {
	other, taken := toolNodes[name]
	if !taken {
		toolNodes[name] = node
		return nil
	}
	if other == node {
		return errors.Errorf("node %s exposes the tool %q twice; tool names must be unique in a pipeline", node, name)
	}
	return errors.Errorf("nodes %s and %s both expose the tool %q; tool names must be unique in a pipeline, give the tools of one of them other names (the toolPrefix of an MCP Bridge node)", other, node, name)
}

// pendingBlockNode returns the ID of the first block node among the nodes
// the forward pass will not reach, or "" when there is none.
func pendingBlockNode(graph *model.PipelineGraph, remaining []string) string {
	for _, id := range remaining {
		if n := nodeByID(graph, id); n != nil && n.Type == model.NodeTypeBlock {
			return id
		}
	}
	return ""
}

// RunBackward executes nodes in reverse order (post-response pass).
// It returns the (potentially modified) response content.
func (e *Engine) RunBackward(
	ctx context.Context,
	exec *ForwardExecution,
	responseContent string,
	tokens *TokensUsed,
	hadError bool,
) (string, error) {
	result, err := e.RunBackwardWithToolCalls(ctx, exec, responseContent, "", tokens, hadError)
	return result.ResponseContent, err
}

// BackwardOutcome is what a backward pass leaves for the caller to send back to
// the client.
type BackwardOutcome struct {
	ResponseContent string
	// ToolCallsJSON is the tool calls as the pass left them, empty when the
	// response carried none or when no node rewrote them.
	ToolCallsJSON string
}

// RunBackwardWithToolCalls executes nodes in reverse order (post-response pass),
// carrying the response tool calls alongside its text.
//
// The two travel together because a node that rewrote the request has to undo
// its rewriting on both: a placeholder the model copied into a tool call
// reaches the client verbatim, which then runs the call against a value that
// does not exist.
func (e *Engine) RunBackwardWithToolCalls(
	ctx context.Context,
	exec *ForwardExecution,
	responseContent string,
	toolCallsJSON string,
	tokens *TokensUsed,
	hadError bool,
) (BackwardOutcome, error) {
	current := responseContent
	currentToolCalls := toolCallsJSON
	rewrittenToolCalls := ""
	// Prefer the model that actually answered over the model the forward pass
	// resolved first. A ModelFallbackExecutor may switch candidates at call
	// time; without this, plugins that bill or attribute per model would
	// under-report every fallback that answered on a secondary candidate.
	modelForBackward := exec.ResolvedModel
	if exec.ModelOutcome != nil {
		if realModel, _, used := exec.ModelOutcome.UsedModel(); used && realModel != "" {
			modelForBackward = realModel
		}
	}
	// Iterate in reverse order.
	for i := len(exec.ExecutedNodes) - 1; i >= 0; i-- {
		en := exec.ExecutedNodes[i]
		// Once the pass is out of time no node can complete on its context:
		// the remaining ones are skipped, and said so once, instead of each
		// failing and being logged as the node the deadline cut.
		if err := ctx.Err(); err != nil {
			slog.WarnContext(ctx, "pipeline: backward pass out of time, skipping the remaining nodes",
				slog.Int("skipped", i+1),
				slog.Any("error", err),
			)
			// The trace keeps the nodes that did not run, so that the
			// missing rewrite shows where it would have been made, and why:
			// the pass's deadline, or its cancellation.
			_, class := ClassifyError(err)
			for j := i; j >= 0; j-- {
				_, skipped := StartSpan(ctx, model.TraceSpanPipelineNode, nodeSpanName(exec.ExecutedNodes[j].Node), nodeSpanAttributes(exec.ExecutedNodes[j].Node, "backward", exec.ExecutedNodes[j].Graph))
				skipped.EndWith(model.TraceSpanSkipped, class)
			}
			break
		}
		ex, ok := e.registry.Get(en.Node.Type)
		if !ok {
			continue
		}
		nodeCtx, span := StartSpan(ctx, model.TraceSpanPipelineNode, nodeSpanName(en.Node), nodeSpanAttributes(en.Node, "backward", en.Graph))
		result, err := ex.Backward(nodeCtx, BackwardInput{
			Node:            en.Node,
			NodeState:       en.NodeState,
			PluginContext:   en.PluginContext,
			PluginModels:    en.PluginModels,
			Model:           modelForBackward,
			ResponseContent: current,
			ToolCallsJSON:   currentToolCalls,
			Tokens:          tokens,
			HadError:        hadError,
		})
		if err != nil {
			// Non-fatal: the response is still worth sending, just without
			// whatever this node was going to change.
			msg := "pipeline: backward pass failed for a node, keeping the response as it stands"
			// A pass cut by its deadline is told apart: the node's rewrite,
			// the pseudonymizer's restored values for instance, is then
			// missing from the response, and only this line says why. The
			// node's own error does not tell, a plugin reports the deadline as
			// a gRPC status, so the context is checked instead.
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				msg = "pipeline: backward pass timed out for a node, keeping the response as it stands"
				span.EndWith(model.TraceSpanError, "timeout")
			} else {
				span.End(err)
			}
			slog.WarnContext(ctx, msg,
				slog.String("node", en.Node.ID),
				slog.String("type", string(en.Node.Type)),
				slog.Any("error", err),
			)
			continue
		}
		span.End(nil)
		if result.ModifiedResponseContent != "" {
			current = result.ModifiedResponseContent
		}
		if result.ModifiedToolCallsJSON != "" {
			currentToolCalls = result.ModifiedToolCallsJSON
			rewrittenToolCalls = result.ModifiedToolCallsJSON
		}
	}
	return BackwardOutcome{ResponseContent: current, ToolCallsJSON: rewrittenToolCalls}, nil
}

// MayModifyResponse reports whether the backward pass of this execution could
// rewrite the response content. It is false for the common case — no node
// declares a POST_RESPONSE capability — which lets callers stream the response
// straight through instead of buffering it to have the full text on hand.
//
// It is conservative by construction: any executor that does not implement
// ResponseModifier counts as a potential modifier only if its Backward is not
// known to be a no-op, so new node types default to the safe (buffered) path.
func (e *Engine) MayModifyResponse(ctx context.Context, exec *ForwardExecution) bool {
	if exec == nil {
		return false
	}
	for _, en := range exec.ExecutedNodes {
		// The node already told us during its forward pass that it will leave
		// this response alone, which is more precise than what its type can say.
		if en.NoResponseRewrite {
			continue
		}
		ex, ok := e.registry.Get(en.Node.Type)
		if !ok {
			// Unknown type: RunBackward skips it entirely.
			continue
		}
		rm, ok := ex.(ResponseModifier)
		if !ok {
			// No declared capability: assume it may rewrite the response.
			return true
		}
		if rm.ModifiesResponse(ctx, en.Node) {
			return true
		}
	}
	return false
}

// ModelAdmission tells whether the gateway would accept a request for a
// model. It answers with the refusal the gateway would return, nil when the
// request passes the gateway-side checks (budget, plan). A model that cannot
// be checked is admitted, leaving the answer to the hooks that follow the
// pipeline.
type ModelAdmission interface {
	Admit(ctx context.Context, name string) (refusal *genaiProxy.ProxyResponse)
}

// ModelRefusalError is returned when every candidate of a model_fallback
// node is refused by the gateway (budget exhausted, plan in cooldown). It
// carries the refusal of the first candidate, which the proxy answers as is,
// so the client receives the same 429 a plain model node would give.
type ModelRefusalError struct {
	NodeID   string
	Response *genaiProxy.ProxyResponse
}

func (e *ModelRefusalError) Error() string {
	return fmt.Sprintf("model_fallback node %s: every candidate was refused by the gateway", e.NodeID)
}

// RejectionError is returned when a pipeline node blocks the request.
type RejectionError struct {
	Reason string
}

func (e *RejectionError) Error() string {
	if e.Reason != "" {
		return "request rejected by pipeline: " + e.Reason
	}
	return "request rejected by pipeline"
}

// As lets the proxy answer a refusal with a 403 and its reason. A node that
// refuses before the model call goes through the pipeline hook, which builds
// that answer itself; a tool result refused inside the model loop surfaces as
// the error of the model call, which the proxy would otherwise report as a
// failure of the provider, with a 500 and a generic message.
func (e *RejectionError) As(target any) bool {
	apiErr, ok := target.(**genaiProxy.APIError)
	if !ok {
		return false
	}
	*apiErr = &genaiProxy.APIError{
		StatusCode: http.StatusForbidden,
		Type:       "permission_error",
		Message:    e.Error(),
	}
	return true
}

// validateGraph checks graph structure: generator + sink present, sink connected.
func validateGraph(g *model.PipelineGraph) error {
	hasGenerator := false
	var sinkIDs []string
	for _, n := range g.Nodes {
		switch n.Type {
		case model.NodeTypeGenerator:
			hasGenerator = true
		case model.NodeTypeSink:
			sinkIDs = append(sinkIDs, n.ID)
		}
	}
	if !hasGenerator {
		return errors.New("pipeline must have a generator node")
	}
	if len(sinkIDs) == 0 {
		return errors.New("pipeline must have a sink node")
	}
	// Every sink must have at least one incoming edge.
	for _, sinkID := range sinkIDs {
		connected := false
		for _, e := range g.Edges {
			if e.Target == sinkID {
				connected = true
				break
			}
		}
		if !connected {
			return errors.New("sink node has no incoming edge: connect a terminal node's response port to the sink")
		}
	}
	return nil
}

// topoSort returns nodes in topological order using Kahn's algorithm.
func topoSort(g *model.PipelineGraph) ([]string, error) {
	inDegree := make(map[string]int, len(g.Nodes))
	adj := make(map[string][]string, len(g.Nodes))
	for _, n := range g.Nodes {
		inDegree[n.ID] = 0
		adj[n.ID] = nil
	}
	for _, e := range g.Edges {
		adj[e.Source] = append(adj[e.Source], e.Target)
		inDegree[e.Target]++
	}

	terminal := make(map[string]bool, len(g.Nodes))
	queue := make([]string, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		terminal[n.ID] = isTerminalNodeType(n.Type)
		if inDegree[n.ID] == 0 {
			queue = append(queue, n.ID)
		}
	}

	var order []string
	for len(queue) > 0 {
		// The forward pass stops at the first node resolving a client. Among
		// the nodes ready to run, take the non-terminal ones first so that a
		// trace, a guard or any node not feeding the model still runs,
		// whatever the order in which the edges were drawn.
		pick := 0
		for i, id := range queue {
			if !terminal[id] {
				pick = i
				break
			}
		}
		cur := queue[pick]
		queue = append(queue[:pick], queue[pick+1:]...)
		order = append(order, cur)
		for _, next := range adj[cur] {
			inDegree[next]--
			if inDegree[next] == 0 {
				queue = append(queue, next)
			}
		}
	}

	if len(order) != len(g.Nodes) {
		return nil, errors.New("cycle detected in pipeline graph")
	}
	return order, nil
}

// isTerminalNodeType reports whether a node of that type resolves the LLM
// client and thereby ends the forward pass.
func isTerminalNodeType(t model.PipelineNodeType) bool {
	return t == model.NodeTypeModel || t == model.NodeTypeModelFallback
}

func nodeByID(g *model.PipelineGraph, id string) *model.PipelineNode {
	for i := range g.Nodes {
		if g.Nodes[i].ID == id {
			return &g.Nodes[i]
		}
	}
	return nil
}

// modelSpanOf returns the span the call to the model opens under: the node of
// the innermost pipeline that resolved the client, this node's own otherwise.
func modelSpanOf(result *ForwardResult, span *Span) int {
	if result.NestedModelSpan != nil && *result.NestedModelSpan >= 0 {
		return *result.NestedModelSpan
	}
	return span.Index()
}
