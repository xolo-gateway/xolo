package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"slices"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
)

const (
	requestPort  = "request"
	messagesPort = "messages_json"

	pseudonymizerPlugin = "pseudonymizer"
	llmClassifierPlugin = "llm-classifier"
)

// requestValue is what a request port carries. The messages travel beside the
// body because the two differ on the Anthropic Messages route: the host folds
// the top-level system prompt into the messages, and leaves the body as sent.
type requestValue struct {
	body     string
	messages string
	// bodyMessages are the messages held by body, as pluginsdk.BodyMessages
	// returns them, empty when unknown.
	bodyMessages string
	// rewriters are the nodes whose rewriting the value went through.
	rewriters []string
}

// requestFlow follows the request along the edges of one graph.
type requestFlow struct {
	graph *model.PipelineGraph
	// original is the request entering the graph: what the generator emits,
	// and what a node without a request edge reads.
	original requestValue
	// emitted is the request each executed node leaves on its output ports.
	emitted map[string]requestValue
	// rewrites are the messages the executed nodes returned.
	rewrites []rewrite
	// ports are the request ports the plugin nodes declare, by node: their
	// configurations, which may hold a whole script, are decoded once.
	ports map[string]nodePorts
}

// rewrite is the messages a node received and those it returned. They may hold
// the same value: a node returning its messages as they came rewrites nothing.
type rewrite struct {
	nodeID, before, after string
}

// nodePorts is the plugin of a node and the request ports its configuration
// declares.
type nodePorts struct {
	plugin          string
	inputs, outputs []string
}

func newRequestFlow(graph *model.PipelineGraph, ec ExecutionContext) *requestFlow {
	flow := &requestFlow{
		graph:    graph,
		original: requestValue{body: ec.BodyJSON, messages: ec.MessagesJSON, bodyMessages: ec.BodyMessagesJSON},
		emitted:  map[string]requestValue{},
		ports:    map[string]nodePorts{},
	}
	for _, node := range graph.Nodes {
		if node.Type == model.NodeTypePlugin {
			flow.ports[node.ID] = declaredPorts(node)
		}
	}
	return flow
}

// checkSharedPorts refuses a graph where several edges bring a request to the
// same input of a node: the node would read the one drawn last, which nothing
// on the canvas shows.
func (f *requestFlow) checkSharedPorts() error {
	type port struct{ node, name string }
	sources := map[port]model.PipelineEdge{}
	for _, edge := range f.graph.Edges {
		if !f.carriesRequest(edge) {
			continue
		}
		key := port{edge.Target, edge.TargetPort}
		first, ok := sources[key]
		if !ok {
			sources[key] = edge
			continue
		}
		if first.Source != edge.Source || first.SourcePort != edge.SourcePort {
			return errors.Errorf("node %s receives a request on its %s input from both %s.%s and %s.%s; keep one of these edges", edge.Target, edge.TargetPort, first.Source, first.SourcePort, edge.Source, edge.SourcePort)
		}
	}
	return nil
}

// enter returns the request entering a node, and sets the inputs fed by an
// edge carrying a request.
func (f *requestFlow) enter(node model.PipelineNode, inputs map[string]interface{}) requestValue {
	for _, edge := range f.graph.Edges {
		if edge.Target != node.ID || !f.carriesRequest(edge) {
			continue
		}
		value, ok := f.emitted[edge.Source]
		if !ok {
			continue
		}
		if messagesOnly(edge) {
			inputs[edge.TargetPort] = value.messages
		} else {
			inputs[edge.TargetPort] = value.body
		}
	}
	edge, ok := f.requestEdge(node.ID, func(id string) bool {
		_, ran := f.emitted[id]
		return ran
	})
	if !ok {
		return f.original
	}
	return f.emitted[edge.Source]
}

// requestEdge returns the edge a node takes its request from, among those
// whose source ran when ran is given. It is one of its request ports: the one
// named "request", or else the first by name, so that the order in which the
// edges were drawn does not matter. An edge carrying the messages alone is
// taken only by a node without a request edge. The warnings walk the graph
// through the same edges, so that they describe what the nodes read.
func (f *requestFlow) requestEdge(nodeID string, ran func(string) bool) (model.PipelineEdge, bool) {
	var chosen model.PipelineEdge
	found, chosenIsRequestPort := false, false
	for _, edge := range f.graph.Edges {
		if edge.Target != nodeID || !f.carriesRequest(edge) || (ran != nil && !ran(edge.Source)) {
			continue
		}
		isRequestPort := !messagesOnly(edge) &&
			(edge.TargetPort == requestPort || slices.Contains(f.ports[nodeID].inputs, edge.TargetPort))
		if found && chosenIsRequestPort && !isRequestPort {
			continue
		}
		if !found || isRequestPort != chosenIsRequestPort || precedes(edge.TargetPort, chosen.TargetPort) {
			chosen, found, chosenIsRequestPort = edge, true, isRequestPort
		}
	}
	return chosen, found
}

// messagesOnly reports whether an edge, from or to a messages port, carries
// the messages alone.
func messagesOnly(edge model.PipelineEdge) bool {
	return edge.TargetPort == messagesPort || edge.SourcePort == messagesPort
}

// precedes reports whether the request of port a is preferred to that of port
// b: the port named "request", or else the first by name.
func precedes(a, b string) bool {
	return a == requestPort || (b != requestPort && a <= b)
}

// leave records the request a node emits: the one it received, or the one it
// rewrote.
func (f *requestFlow) leave(nodeID string, in requestValue, outputs map[string]interface{}) {
	out := in
	body, _ := outputs[requestPort].(string)
	messages, _ := outputs[messagesPort].(string)
	// A rewrite is messages other than those of the request the node worked
	// on, whatever its inputs hold.
	rewrote := messages != "" && messages != in.messages
	if !rewrote {
		// A plugin may emit the rewritten body alone.
		messages, rewrote = f.emittedMessages(body, in)
	}

	if rewrote {
		f.rewrites = append(f.rewrites, rewrite{nodeID, in.messages, messages})
		out.messages = messages
		out.rewriters = append(slices.Clone(in.rewriters), nodeID)
	}
	if body != "" {
		out.body = body
	}
	if rewrote {
		// The messages win over those of an emitted body, which may still hold
		// the text the node rewrote.
		out.body = withMessages(out.body, messages)
	}
	if out.body != in.body {
		out.bodyMessages = pluginsdk.BodyMessages(out.body)
	}
	f.emitted[nodeID] = out
}

// emittedMessages returns the messages of a body a node emitted, and whether
// they differ from those it received. The system prompt of the Messages route
// is folded into them, as the host does for the incoming request, and so is
// one the node added or changed: withMessages drops the field.
func (f *requestFlow) emittedMessages(body string, in requestValue) (string, bool) {
	if body == "" || body == in.body {
		return "", false
	}
	var fields, received struct {
		System   json.RawMessage   `json:"system"`
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &fields); err != nil || fields.Messages == nil {
		return "", false
	}
	all := fields.Messages
	// A field the host did not fold is not a system prompt of the request,
	// and a node leaving it as it came changes nothing.
	_ = json.Unmarshal([]byte(in.body), &received)
	folded := f.original.messages != f.original.bodyMessages || !sameJSON(string(fields.System), string(received.System))
	if system := string(fields.System); folded && system != "" && system != "null" {
		message, err := json.Marshal(map[string]any{"role": "system", "content": fields.System})
		if err != nil {
			return "", false
		}
		all = append([]json.RawMessage{message}, all...)
	}
	emitted, err := json.Marshal(all)
	if err != nil {
		return "", false
	}
	if sameJSON(string(emitted), in.messages) {
		return "", false
	}
	return string(emitted), true
}

// sameJSON reports whether two JSON documents hold the same value, whatever
// the order of their keys and their spacing.
func sameJSON(a, b string) bool {
	if a == b {
		return true
	}
	var x, y any
	return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal([]byte(b), &y) == nil && reflect.DeepEqual(x, y)
}

// checkModelInput refuses a request some node rewrote without the rewriting
// reaching the model. Sending it would hand the model, silently, the text a
// pseudonymizer exists to hide.
func (f *requestFlow) checkModelInput(nodeID string, in requestValue) error {
	for _, r := range f.rewrites {
		// The model node itself is listed when the nested pipeline it ran
		// rewrote the messages: that rewriting is what the model receives.
		if r.nodeID == nodeID || slices.Contains(in.rewriters, r.nodeID) {
			continue
		}
		// Comparing the values decodes the whole conversation twice: only a
		// node off the path is worth it.
		if !sameJSON(r.before, r.after) {
			return errors.Errorf("node %s rewrites the messages but is not on the request path of the model node %s, which would receive them without its changes; place it between the generator and the model, through its request output", r.nodeID, nodeID)
		}
	}
	return nil
}

// warnPseudonymizersOffPath logs the pseudonymizer nodes that are not on the
// request path of the model node. Such a graph runs as long as they find
// nothing to mask, and is refused at the first request they rewrite.
func (f *requestFlow) warnPseudonymizersOffPath(ctx context.Context, nodeID string, ref model.PipelineGraphRef) {
	for _, node := range f.graph.Nodes {
		if f.ports[node.ID].plugin != pseudonymizerPlugin || f.downstreamOfAny(nodeID, []string{node.ID}) {
			continue
		}
		slog.WarnContext(ctx, "pipeline: pseudonymizer is not on the request path of the model; a request it has something to mask in will be refused; place it between the generator and the model, through its request output",
			slog.String("node", node.ID),
			slog.String("graph_kind", string(ref.Kind)),
			slog.String("graph_id", ref.ID))
	}
}

// carriesRequest reports whether an edge carries a request: one of its ends is
// a request port, by name or as declared in the configuration of its node.
func (f *requestFlow) carriesRequest(edge model.PipelineEdge) bool {
	return edge.SourcePort == requestPort || edge.TargetPort == requestPort || edge.SourcePort == messagesPort ||
		slices.Contains(f.ports[edge.Target].inputs, edge.TargetPort) ||
		slices.Contains(f.ports[edge.Source].outputs, edge.SourcePort)
}

// declaredPorts returns the plugin of a plugin node and the request ports its
// configuration declares, as script-processor does.
func declaredPorts(node model.PipelineNode) nodePorts {
	data, err := parsePluginNodeData(node)
	if err != nil {
		return nodePorts{}
	}
	type port struct {
		Name     string `json:"name"`
		PortType string `json:"portType"`
	}
	var config struct {
		Inputs  []port `json:"inputs"`
		Outputs []port `json:"outputs"`
	}
	// A plugin is free to give these fields another shape: it then declares
	// no port.
	if json.Unmarshal(data.Config, &config) != nil {
		return nodePorts{plugin: data.PluginName}
	}
	names := func(ports []port) (out []string) {
		for _, p := range ports {
			if p.PortType == requestPort {
				out = append(out, p.Name)
			}
		}
		return out
	}
	return nodePorts{plugin: data.PluginName, inputs: names(config.Inputs), outputs: names(config.Outputs)}
}

// warnRawClassifiers logs the llm-classifier nodes that read a request no
// pseudonymizer of the graph processed: they send it to the model they are
// configured with. It is not refused, since that model may be a local one.
func (f *requestFlow) warnRawClassifiers(ctx context.Context, ref model.PipelineGraphRef) {
	var pseudonymizers, classifiers []string
	for _, node := range f.graph.Nodes {
		switch f.ports[node.ID].plugin {
		case pseudonymizerPlugin:
			pseudonymizers = append(pseudonymizers, node.ID)
		case llmClassifierPlugin:
			classifiers = append(classifiers, node.ID)
		}
	}
	if len(pseudonymizers) == 0 {
		return
	}
	for _, id := range classifiers {
		if f.downstreamOfAny(id, pseudonymizers) {
			continue
		}
		slog.WarnContext(ctx, "pipeline: llm-classifier sends its model a request that is not pseudonymized; connect it to the request output of the pseudonymizer unless that model may read it",
			slog.String("node", id),
			slog.String("graph_kind", string(ref.Kind)),
			slog.String("graph_id", ref.ID))
	}
}

// downstreamOfAny reports whether the request entering a node went through one
// of the given nodes, following the edge each node takes its request from.
func (f *requestFlow) downstreamOfAny(nodeID string, ancestors []string) bool {
	seen := map[string]bool{nodeID: true}
	for {
		edge, ok := f.requestEdge(nodeID, nil)
		if !ok || seen[edge.Source] {
			return false
		}
		if slices.Contains(ancestors, edge.Source) {
			return true
		}
		seen[edge.Source] = true
		nodeID = edge.Source
	}
}

// withMessages returns body holding the given messages. The top-level system
// prompt of the Messages route is dropped: it is part of the messages, and the
// field would carry its original text past the rewriting.
func withMessages(body, messages string) string {
	if body == "" {
		return ""
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(body), &fields); err != nil || fields == nil {
		// Never fall back on the original body: it holds the text the node
		// rewrote.
		fields = map[string]json.RawMessage{}
	}
	if _, ok := fields["system"]; !ok && string(fields["messages"]) == messages {
		return body
	}
	fields["messages"] = json.RawMessage(messages)
	delete(fields, "system")

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(fields); err != nil {
		// The messages are not valid JSON: the proxy refuses the request when
		// it converts them.
		return "{}"
	}
	return string(bytes.TrimSpace(buf.Bytes()))
}
