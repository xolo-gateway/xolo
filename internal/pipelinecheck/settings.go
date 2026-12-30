package pipelinecheck

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// settingsSchema is the part of a JSON schema the settings of plugins use.
type settingsSchema struct {
	Required   []string `json:"required"`
	Properties map[string]struct {
		Type string `json:"type"`
		Enum []any  `json:"enum"`
	} `json:"properties"`
}

// checkSettings compares the settings of a plugin node with the schema of the
// plugin. A plugin ignores a setting it does not know: misnamed, it has no
// effect, and nothing says so. These are warnings, as the schema of a plugin
// may leave a setting out.
func (c *checker) checkSettings(node model.PipelineNode, t NodeType) {
	if node.Type != model.NodeTypePlugin {
		return
	}
	c.checkMisplacedSettings(node)
	if t.ConfigSchema == "" {
		return
	}
	var schema settingsSchema
	if json.Unmarshal([]byte(t.ConfigSchema), &schema) != nil || len(schema.Properties) == 0 {
		return
	}
	var data model.PluginNodeData
	_ = json.Unmarshal(node.Data, &data)
	var config map[string]any
	if len(data.Config) > 0 && json.Unmarshal(data.Config, &config) != nil {
		c.warn(node.ID, "its settings are not a JSON object")
		return
	}
	for _, name := range schema.Required {
		if value, ok := config[name]; !ok || value == "" {
			c.warn(node.ID, "the setting %q is required", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(config)) {
		property, known := schema.Properties[name]
		value := config[name]
		switch {
		case !known:
			c.warn(node.ID, "unknown setting %q; it has %s", name, strings.Join(slices.Sorted(maps.Keys(schema.Properties)), ", "))
		case value == nil:
		case !hasType(value, property.Type):
			c.warn(node.ID, "the setting %q must be of type %s", name, property.Type)
		case len(property.Enum) > 0 && value != "" && !slices.Contains(property.Enum, value):
			c.warn(node.ID, "the setting %q must be one of %s", name, strings.Trim(fmt.Sprint(property.Enum), "[]"))
		}
	}
}

// checkMisplacedSettings warns about what the data of a plugin node holds
// beside its config: the plugin never receives it, whatever its schema.
func (c *checker) checkMisplacedSettings(node model.PipelineNode) {
	var data map[string]json.RawMessage
	_ = json.Unmarshal(node.Data, &data)
	for _, name := range slices.Sorted(maps.Keys(data)) {
		// Decoding model.PluginNodeData ignores the case of its fields too.
		if !strings.EqualFold(name, "pluginName") && !strings.EqualFold(name, "config") {
			c.warn(node.ID, "%q is ignored beside \"config\": settings go inside it", name)
		}
	}
}

func (c *checker) warn(node, format string, args ...any) {
	c.problems = append(c.problems, Problem{Node: node, Message: fmt.Sprintf(format, args...), Warning: true})
}

// hasType reports whether a decoded JSON value is of a JSON schema type.
func hasType(value any, kind string) bool {
	switch v := value.(type) {
	case string:
		return kind == "string" || kind == ""
	case bool:
		return kind == "boolean" || kind == ""
	case float64:
		return kind == "number" || kind == "" || kind == "integer" && v == math.Trunc(v)
	case []any:
		return kind == "array" || kind == ""
	case map[string]any:
		return kind == "object" || kind == ""
	}
	return true
}
