// Package descriptortest checks that a node type explains itself. The pipeline
// editor shows these texts, and its design assistant knows nothing else of a
// node: a port without a description is one it wires by its name alone.
package descriptortest

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// Describer is the part of a plugin that describes it.
type Describer interface {
	Describe(context.Context, *proto.DescribeRequest) (*proto.PluginDescriptor, error)
}

// CheckPlugin fails the test for each part of the plugin left unexplained.
func CheckPlugin(t *testing.T, plugin Describer) {
	t.Helper()
	d, err := plugin.Describe(t.Context(), &proto.DescribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	Check(t, d.GetName(), d.GetDescription(), d.GetInputPorts(), d.GetOutputPorts(), d.GetConfigSchema())
	Check(t, d.GetName()+", for each user", d.GetDescription(), nil, nil, d.GetUserConfigSchema())
}

// Check fails the test for each part of the node type left unexplained: the
// node itself, its ports and its settings.
func Check(t *testing.T, name, description string, inputs, outputs []*proto.PortDescriptor, configSchema string) {
	t.Helper()
	for _, missing := range missingDescriptions(t, description, inputs, outputs, configSchema) {
		t.Errorf("%s: %s has no description", name, missing)
	}
}

func missingDescriptions(t *testing.T, description string, inputs, outputs []*proto.PortDescriptor, configSchema string) []string {
	t.Helper()
	var missing []string
	add := func(what, text string) {
		if strings.TrimSpace(text) == "" {
			missing = append(missing, what)
		}
	}
	add("the node", description)
	for _, port := range inputs {
		add("the input "+port.GetName(), port.GetDescription())
	}
	for _, port := range outputs {
		add("the output "+port.GetName(), port.GetDescription())
	}
	if configSchema == "" {
		return missing
	}
	var schema setting
	if err := json.Unmarshal([]byte(configSchema), &schema); err != nil {
		t.Fatalf("the schema of the settings is not JSON: %v", err)
	}
	schema.walk("", func(name string, s *setting) { add("the setting "+name, s.Description) })
	return missing
}

// setting is the part of a JSON Schema the check reads.
type setting struct {
	Description string              `json:"description"`
	Properties  map[string]*setting `json:"properties"`
	Items       *setting            `json:"items"`
}

// walk visits the settings under s, those of the entries of a list included.
func (s *setting) walk(prefix string, visit func(name string, s *setting)) {
	for _, name := range slices.Sorted(maps.Keys(s.Properties)) {
		visit(prefix+name, s.Properties[name])
		s.Properties[name].walk(prefix+name+".", visit)
	}
	if s.Items != nil {
		s.Items.walk(prefix, visit)
	}
}
