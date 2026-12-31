// Package pipelinecheck tells what keeps a pipeline graph from running: a
// required port nothing feeds, an edge between ports of different types, a
// cycle. A save does not require any of it, since the editor saves graphs
// being built (see ValidateStructure), and the engine only finds
// it out on the first request.
//
// It holds no reference to the server, so that it also builds as a
// WebAssembly module for the pipeline editor (cmd/pipeline-check).
package pipelinecheck

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// NodeType describes a node type or a plugin, as the node type catalogue of
// the API does (GET /api/orgs/{orgSlug}/pipeline-node-types).
type NodeType struct {
	Type        model.PipelineNodeType `json:"type"`
	PluginName  string                 `json:"pluginName,omitempty"`
	InputPorts  []Port                 `json:"inputPorts"`
	OutputPorts []Port                 `json:"outputPorts"`
	// ConfigSchema is the JSON schema of the settings, empty when the type
	// declares none.
	ConfigSchema string `json:"configSchema,omitempty"`
}

// Port is a port of a node type.
type Port struct {
	Name     string         `json:"name"`
	Type     model.PortType `json:"port_type"`
	Required bool           `json:"required,omitempty"`
}

// Problem is one reason the graph would not run as drawn.
type Problem struct {
	// Node is the ID of the node to look at, empty for the whole graph.
	Node string `json:"node,omitempty"`
	// Port is the port of Node to look at, when there is one.
	Port    string `json:"port,omitempty"`
	Message string `json:"message"`
	// Warning tells a problem that lets the graph run, probably not as meant.
	Warning bool `json:"warning,omitempty"`
}

func (p Problem) String() string {
	if p.Warning {
		p.Warning = false
		return "warning: " + p.String()
	}
	switch {
	case p.Port != "":
		return fmt.Sprintf("%s.%s: %s", p.Node, p.Port, p.Message)
	case p.Node != "":
		return fmt.Sprintf("%s: %s", p.Node, p.Message)
	}
	return p.Message
}

// Check returns the problems of graph, none when it can run. types is the
// catalogue of the node types and plugins it may use.
func Check(graph *model.PipelineGraph, types []NodeType) []Problem {
	if graph == nil {
		return []Problem{{Message: "the graph is empty"}}
	}
	// Past a malformed graph, the other checks would only repeat it.
	if err := ValidateStructure(graph); err != nil {
		return []Problem{{Message: err.Error()}}
	}
	c := newChecker(graph, types)
	c.checkEnds()
	c.checkEdges()
	for _, node := range graph.Nodes {
		c.checkNode(node)
	}
	if !c.checkCycle() {
		c.checkBlocks()
	}
	return c.problems
}

type portKey struct{ node, port string }

type nodePorts struct{ inputs, outputs []Port }

type checker struct {
	graph *model.PipelineGraph
	nodes map[string]model.PipelineNode
	// ports holds the ports of the nodes whose type is in the catalogue.
	ports map[string]nodePorts
	// answering holds the plugin nodes that answer the request themselves.
	answering map[string]bool
	// feeds holds the edges reaching each input port.
	feeds    map[portKey][]model.PipelineEdge
	problems []Problem
}

func newChecker(graph *model.PipelineGraph, types []NodeType) *checker {
	c := &checker{
		graph: graph,
		nodes: map[string]model.PipelineNode{},
		ports: map[string]nodePorts{},
		feeds: map[portKey][]model.PipelineEdge{},

		answering: map[string]bool{},
	}
	for _, node := range graph.Nodes {
		c.nodes[node.ID] = node
		plugin := pluginName(node)
		i := slices.IndexFunc(types, func(t NodeType) bool {
			return t.Type == node.Type && t.PluginName == plugin
		})
		if i < 0 {
			if plugin != "" {
				c.report(node.ID, "", "plugin %q is not available", plugin)
			} else {
				c.report(node.ID, "", "node type %q is not available", node.Type)
			}
			continue
		}
		c.ports[node.ID] = resolvePorts(node, types[i])
		c.checkSettings(node, types[i])
		c.answering[node.ID] = node.Type == model.NodeTypePlugin && slices.ContainsFunc(types[i].OutputPorts, func(p Port) bool {
			return p.Type == model.PortTypeResponse
		})
	}
	for _, edge := range graph.Edges {
		key := portKey{edge.Target, edge.TargetPort}
		c.feeds[key] = append(c.feeds[key], edge)
	}
	return c
}

func (c *checker) report(node, port, format string, args ...any) {
	c.problems = append(c.problems, Problem{Node: node, Port: port, Message: fmt.Sprintf(format, args...)})
}

func (c *checker) fed(node, port string) bool {
	return len(c.feeds[portKey{node, port}]) > 0
}

// checkEnds requires what every run goes through: the request, a model and
// the response.
func (c *checker) checkEnds() {
	has := map[model.PipelineNodeType]bool{}
	for _, node := range c.graph.Nodes {
		has[node.Type] = true
	}
	if !has[model.NodeTypeGenerator] {
		c.report("", "", "the graph has no generator node, where the request enters")
	}
	if !has[model.NodeTypeSink] {
		c.report("", "", "the graph has no sink node, where the response leaves")
	}
	if !slices.ContainsFunc(c.graph.Nodes, c.answers) {
		c.report("", "", "the graph has no model, model_fallback or answering plugin node, so nothing answers the request")
	}
}

// answers reports whether a node ends the forward pass by answering the
// request: a model, or a plugin that answers itself. The catalogue tells the
// latter by its response output; a port declared in the settings of a node
// gives a plugin no such ability.
func (c *checker) answers(node model.PipelineNode) bool {
	return node.Type == model.NodeTypeModel || node.Type == model.NodeTypeModelFallback || c.answering[node.ID]
}

// checkEdges requires each edge to join two existing ports of the same type,
// and each input port to have a single source.
func (c *checker) checkEdges() {
	seen := map[portKey]model.PipelineEdge{}
	for _, edge := range c.graph.Edges {
		source, sourceKnown := c.ports[edge.Source]
		target, targetKnown := c.ports[edge.Target]
		out, outOK := findPort(source.outputs, edge.SourcePort)
		in, inOK := findPort(target.inputs, edge.TargetPort)
		if sourceKnown && !outOK {
			c.report(edge.Source, edge.SourcePort, "no such output port; it has %s", portNames(source.outputs))
		}
		if targetKnown && !inOK {
			c.report(edge.Target, edge.TargetPort, "no such input port; it has %s", portNames(target.inputs))
		}
		if outOK && inOK && !compatible(out.Type, in.Type) {
			c.report(edge.Target, edge.TargetPort, "expects a %s, but %s.%s is a %s", in.Type, edge.Source, edge.SourcePort, out.Type)
		}

		key := portKey{edge.Target, edge.TargetPort}
		first, taken := seen[key]
		if !taken {
			seen[key] = edge
		} else if first.Source != edge.Source || first.SourcePort != edge.SourcePort {
			c.report(edge.Target, edge.TargetPort, "is fed by both %s.%s and %s.%s; keep one", first.Source, first.SourcePort, edge.Source, edge.SourcePort)
		}
	}
}

// checkNode requires the required inputs of a node to be fed, and the
// settings that its type alone cannot express.
func (c *checker) checkNode(node model.PipelineNode) {
	for _, port := range c.ports[node.ID].inputs {
		if port.Required && !c.fed(node.ID, port.Name) {
			c.report(node.ID, port.Name, "required input, nothing feeds it")
		}
	}
	switch node.Type {
	case model.NodeTypeModel:
		var data model.ModelNodeData
		c.decode(node, &data)
		if data.ProxyName == "" && !data.Passthrough && !c.fed(node.ID, "model_name") {
			c.report(node.ID, "", "names no model: set proxyName or feed its model_name port")
		}
	case model.NodeTypeModelRef:
		var data model.ModelRefNodeData
		c.decode(node, &data)
		if data.ProxyName == "" {
			c.report(node.ID, "", "names no model: set proxyName")
		}
	case model.NodeTypeModelFallback:
		var data model.ModelFallbackNodeData
		c.decode(node, &data)
		named := slices.ContainsFunc(data.Models, func(name string) bool { return name != "" })
		if !named && !c.fed(node.ID, "model_name") {
			c.report(node.ID, "", "names no model: list some in models or feed its model_name port")
		}
	case model.NodeTypeCompare:
		c.checkCompare(node)
	case model.NodeTypeDateRange:
		var data model.DateRangeNodeData
		if c.decode(node, &data) {
			if err := data.Check(); err != nil {
				c.report(node.ID, "", "%v", err)
			}
		}
	}
}

// compareOps are the operators of a compare node.
var compareOps = []string{"gt", "gte", "lt", "lte", "eq", "ne"}

// checkCompare applies the rules of the compare executor: a number on value
// or a string on text, and a text compared to an expected string for
// equality only.
func (c *checker) checkCompare(node model.PipelineNode) {
	var data model.CompareNodeData
	c.decode(node, &data)
	hasValue, hasText := c.fed(node.ID, "value"), c.fed(node.ID, "text")
	if data.Op != "" && !slices.Contains(compareOps, data.Op) {
		c.report(node.ID, "", "unknown operator %q; use one of %s", data.Op, strings.Join(compareOps, ", "))
		return
	}
	switch {
	case hasValue && hasText:
		c.report(node.ID, "", "value and text are both connected; keep one")
	case !hasValue && !hasText:
		c.report(node.ID, "", "neither value nor text is connected")
	case hasText:
		if strings.TrimSpace(data.Expected) == "" {
			c.report(node.ID, "", "text is connected, but expected is empty")
		}
		if data.Op != "" && data.Op != "eq" && data.Op != "ne" {
			c.report(node.ID, "", "operator %q does not apply to text; use eq or ne", data.Op)
		}
	}
}

// decode reads the settings of a node into data, and reports settings of
// another shape, which the executor of the node would refuse. It tells
// whether data holds the settings.
func (c *checker) decode(node model.PipelineNode, data any) bool {
	if len(node.Data) == 0 {
		return true
	}
	if err := json.Unmarshal(node.Data, data); err != nil {
		c.report(node.ID, "", "invalid settings: %v", err)
		return false
	}
	return true
}

// checkCycle reports the nodes of a cycle, and whether there is one.
func (c *checker) checkCycle() bool {
	next := map[string][]string{}
	for _, edge := range c.graph.Edges {
		next[edge.Source] = append(next[edge.Source], edge.Target)
	}
	const (
		visiting = 1
		done     = 2
	)
	state := map[string]int{}
	var path []string
	var visit func(id string) []string
	visit = func(id string) []string {
		state[id] = visiting
		path = append(path, id)
		for _, to := range next[id] {
			switch state[to] {
			case visiting:
				return append(slices.Clone(path[slices.Index(path, to):]), to)
			case 0:
				if cycle := visit(to); cycle != nil {
					return cycle
				}
			}
		}
		state[id] = done
		path = path[:len(path)-1]
		return nil
	}
	for _, node := range c.graph.Nodes {
		if state[node.ID] != 0 {
			continue
		}
		if cycle := visit(node.ID); cycle != nil {
			c.report("", "", "the graph has a cycle: %s", strings.Join(cycle, " -> "))
			return true
		}
	}
	return false
}

// checkBlocks refuses a block node that waits for the output of a model: the
// forward pass ends there, so its policy would never apply. Before a model,
// the engine runs every node that does not depend on it, whatever the order
// of the edges (see topoSort). It gives no such precedence over a plugin that
// answers itself: a block beside one may then be refused at run time, by the
// order of the edges, which this check does not tell.
func (c *checker) checkBlocks() {
	reached := map[string]bool{}
	var queue []string
	for _, node := range c.graph.Nodes {
		if c.answers(node) {
			queue = append(queue, node.ID)
		}
	}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, edge := range c.graph.Edges {
			if edge.Source == id && !reached[edge.Target] {
				reached[edge.Target] = true
				queue = append(queue, edge.Target)
			}
		}
	}
	for _, node := range c.graph.Nodes {
		if node.Type == model.NodeTypeBlock && reached[node.ID] {
			c.report(node.ID, "", "depends on the output of a model and would never run; feed its condition from nodes before the model")
		}
	}
}

// compatible reports whether an input of type in reads a value of type out:
// the same type, or a number and a boolean, either way round. The engine reads
// a boolean as 0 or 1, and a number as true when it is not zero.
func compatible(out, in model.PortType) bool {
	return out == in ||
		out == model.PortTypeBoolean && in == model.PortTypeNumber ||
		out == model.PortTypeNumber && in == model.PortTypeBoolean
}

func pluginName(node model.PipelineNode) string {
	if node.Type != model.NodeTypePlugin {
		return ""
	}
	var data model.PluginNodeData
	_ = json.Unmarshal(node.Data, &data)
	return data.PluginName
}

// resolvePorts returns the ports a node has once configured, by the rules
// the editor draws them with: a plugin whose configuration declares ports has
// those, a trace adds the ones it declares to its own, and a value emits the
// type it is set to.
func resolvePorts(node model.PipelineNode, t NodeType) nodePorts {
	ports := nodePorts{inputs: t.InputPorts, outputs: t.OutputPorts}
	switch node.Type {
	case model.NodeTypePlugin:
		var data model.PluginNodeData
		_ = json.Unmarshal(node.Data, &data)
		var config struct {
			Inputs  *[]declaredPort `json:"inputs"`
			Outputs *[]declaredPort `json:"outputs"`
		}
		// A plugin is free to give these fields another shape: it then
		// declares no port.
		if json.Unmarshal(data.Config, &config) != nil {
			return ports
		}
		if config.Inputs != nil {
			ports.inputs = declaredPorts(*config.Inputs, model.PortTypeNumber)
		}
		if config.Outputs != nil {
			ports.outputs = declaredPorts(*config.Outputs, model.PortTypeNumber)
		}
	case model.NodeTypeTrace:
		var data struct {
			Inputs []declaredPort `json:"inputs"`
		}
		_ = json.Unmarshal(node.Data, &data)
		ports.inputs = append(slices.Clone(t.InputPorts), declaredPorts(data.Inputs, model.PortTypeString)...)
	case model.NodeTypeValue:
		var data model.ValueNodeData
		_ = json.Unmarshal(node.Data, &data)
		if data.PortType != "" {
			ports.outputs = slices.Clone(t.OutputPorts)
			for i := range ports.outputs {
				ports.outputs[i].Type = model.PortType(data.PortType)
			}
		}
	}
	return ports
}

// declaredPort is a port declared by the settings of a node.
type declaredPort struct {
	Name     string         `json:"name"`
	PortType model.PortType `json:"portType"`
}

func declaredPorts(declared []declaredPort, fallback model.PortType) []Port {
	ports := make([]Port, 0, len(declared))
	for _, p := range declared {
		if p.Name == "" {
			continue
		}
		if p.PortType == "" {
			p.PortType = fallback
		}
		ports = append(ports, Port{Name: p.Name, Type: p.PortType})
	}
	return ports
}

func findPort(ports []Port, name string) (Port, bool) {
	i := slices.IndexFunc(ports, func(p Port) bool { return p.Name == name })
	if i < 0 {
		return Port{}, false
	}
	return ports[i], true
}

func portNames(ports []Port) string {
	if len(ports) == 0 {
		return "none"
	}
	names := make([]string, len(ports))
	for i, p := range ports {
		names[i] = p.Name
	}
	return strings.Join(names, ", ")
}
