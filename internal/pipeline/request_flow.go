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
	// rewriters are the executed nodes that rewrote the messages.
	rewriters []string
}

func newRequestFlow(graph *model.PipelineGraph, ec ExecutionContext) *requestFlow {
	return &requestFlow{
		graph:    graph,
		original: requestValue{body: ec.BodyJSON, messages: ec.MessagesJSON, bodyMessages: ec.BodyMessagesJSON},
		emitted:  map[string]requestValue{},
	}
}

// enter returns the request entering a node, and sets the inputs fed by an
// edge carrying a request. A node with several request ports works on the one
// named "request", or else the first by name, so that the order in which the
// edges were drawn does not matter.
func (f *requestFlow) enter(node model.PipelineNode, inputs map[string]interface{}) requestValue {
	in, from := f.original, ""
	for _, edge := range f.graph.Edges {
		if edge.Target != node.ID || !f.carriesRequest(edge, node) {
			continue
		}
		value, ok := f.emitted[edge.Source]
		if !ok {
			continue
		}
		if edge.TargetPort == messagesPort {
			inputs[edge.TargetPort] = value.messages
		} else {
			inputs[edge.TargetPort] = value.body
		}
		if from == "" || edge.TargetPort == requestPort || (from != requestPort && edge.TargetPort <= from) {
			in, from = value, edge.TargetPort
		}
	}
	return in
}

// leave records the request a node emits: the one it received, or the one it
// rewrote.
func (f *requestFlow) leave(nodeID string, in requestValue, inputs, outputs map[string]interface{}) {
	out := in
	body, _ := outputs[requestPort].(string)
	messages, _ := outputs[messagesPort].(string)
	// A node passing its inputs through rewrites nothing.
	rewrote := messages != "" && messages != inputs[messagesPort]
	if messages == "" {
		// A plugin may emit the rewritten body alone.
		if messages, rewrote = f.emittedMessages(body, in); rewrote {
			body = withMessages(body, messages)
		}
	}

	if rewrote {
		f.rewriters = append(f.rewriters, nodeID)
		out.messages = messages
		out.rewriters = append(slices.Clone(in.rewriters), nodeID)
	}
	switch {
	case body != "" && body != in.body:
		out.body = body
		out.bodyMessages = pluginsdk.BodyMessages(body)
	case rewrote:
		out.body = withMessages(in.body, messages)
		out.bodyMessages = pluginsdk.BodyMessages(out.body)
	}
	f.emitted[nodeID] = out
}

// emittedMessages returns the messages of a body a node emitted, and whether
// they differ from those it received. The system prompt of the Messages route
// is folded into them, as the host does for the incoming request.
func (f *requestFlow) emittedMessages(body string, in requestValue) (string, bool) {
	if body == "" || body == in.body {
		return "", false
	}
	var fields struct {
		System   json.RawMessage   `json:"system"`
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &fields); err != nil || fields.Messages == nil {
		return "", false
	}
	all := fields.Messages
	folded := f.original.messages != f.original.bodyMessages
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
	var before, after any
	if json.Unmarshal([]byte(in.messages), &before) == nil && json.Unmarshal(emitted, &after) == nil && reflect.DeepEqual(before, after) {
		return "", false
	}
	return string(emitted), true
}

// checkModelInput refuses a request some node rewrote without the rewriting
// reaching the model. Sending it would hand the model, silently, the text a
// pseudonymizer exists to hide.
func (f *requestFlow) checkModelInput(nodeID string, in requestValue) error {
	for _, id := range f.rewriters {
		// The model node itself is listed when the nested pipeline it ran
		// rewrote the messages: that rewriting is what the model receives.
		if id != nodeID && !slices.Contains(in.rewriters, id) {
			return errors.Errorf("node %s rewrites the messages but is not on the request path of the model node %s, which would receive them without its changes; place it between the generator and the model, through its request output", id, nodeID)
		}
	}
	return nil
}

// carriesRequest reports whether an edge carries a request: one of its ends is
// a request port, by name or as declared in the configuration of its node.
func (f *requestFlow) carriesRequest(edge model.PipelineEdge, target model.PipelineNode) bool {
	if edge.SourcePort == requestPort || edge.TargetPort == requestPort || edge.SourcePort == messagesPort {
		return true
	}
	_, inputs, _ := declaredPorts(target)
	if slices.Contains(inputs, edge.TargetPort) {
		return true
	}
	source := nodeByID(f.graph, edge.Source)
	if source == nil {
		return false
	}
	_, _, outputs := declaredPorts(*source)
	return slices.Contains(outputs, edge.SourcePort)
}

// declaredPorts returns the plugin of a node, "" when it is not a plugin node,
// and the request ports its configuration declares, as script-processor does.
func declaredPorts(node model.PipelineNode) (plugin string, inputs, outputs []string) {
	if node.Type != model.NodeTypePlugin {
		return "", nil, nil
	}
	data, err := parsePluginNodeData(node)
	if err != nil {
		return "", nil, nil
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
		return data.PluginName, nil, nil
	}
	names := func(ports []port) (out []string) {
		for _, p := range ports {
			if p.PortType == requestPort {
				out = append(out, p.Name)
			}
		}
		return out
	}
	return data.PluginName, names(config.Inputs), names(config.Outputs)
}

// warnRawClassifiers logs the llm-classifier nodes that read a request no
// pseudonymizer of the graph processed: they send it to the model they are
// configured with. It is not refused, since that model may be a local one.
func (f *requestFlow) warnRawClassifiers(ctx context.Context, ref model.PipelineGraphRef) {
	var pseudonymizers, classifiers []string
	for _, node := range f.graph.Nodes {
		switch plugin, _, _ := declaredPorts(node); plugin {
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
// of the given nodes.
func (f *requestFlow) downstreamOfAny(nodeID string, ancestors []string) bool {
	seen := map[string]bool{nodeID: true}
	for queue := []string{nodeID}; len(queue) > 0; queue = queue[1:] {
		node := nodeByID(f.graph, queue[0])
		if node == nil {
			continue
		}
		for _, edge := range f.graph.Edges {
			if edge.Target != node.ID || seen[edge.Source] || !f.carriesRequest(edge, *node) {
				continue
			}
			if slices.Contains(ancestors, edge.Source) {
				return true
			}
			seen[edge.Source] = true
			queue = append(queue, edge.Source)
		}
	}
	return false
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
