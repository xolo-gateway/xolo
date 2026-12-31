package api

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/http/handler/apidocs"
	"github.com/xolo-gateway/xolo/internal/pipeline"
	"github.com/xolo-gateway/xolo/internal/pipelinecheck"
)

// builtinTypes reads the built-in node types as the editor receives them.
func builtinTypes(t *testing.T) []pipelinecheck.NodeType {
	t.Helper()
	rec := httptest.NewRecorder()
	(&Handler{}).handlePipelineNodeTypes(rec, nil)
	var types []pipelinecheck.NodeType
	if err := json.Unmarshal(rec.Body.Bytes(), &types); err != nil {
		t.Fatal(err)
	}
	return types
}

// The API description names every node type of the catalogue, and no other:
// a client generated from it would refuse a type left out.
func TestTheOpenAPIDescriptionNamesEveryNodeType(t *testing.T) {
	spec, err := apidocs.Spec()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{string(model.NodeTypePlugin)}
	for _, nodeType := range builtinTypes(t) {
		want = append(want, string(nodeType.Type))
	}
	slices.Sort(want)
	at := func(node any, path ...string) any {
		for _, key := range path {
			node = node.(map[string]any)[key]
		}
		return node
	}
	for _, schema := range []string{"PipelineNode", "NodeTypeDescriptor"} {
		var got []string
		for _, name := range at(spec, "components", "schemas", schema, "properties", "type", "enum").([]any) {
			got = append(got, name.(string))
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s describes %v, the catalogue has %v", schema, got, want)
		}
	}
}

// The published example pipelines run: the checker finds nothing to say on
// them, given the catalogue the API serves and the ports of their plugins.
func TestPipelineCheckAcceptsTheGuides(t *testing.T) {
	port := func(name string, kind model.PortType) pipelinecheck.Port {
		return pipelinecheck.Port{Name: name, Type: kind}
	}
	request := []pipelinecheck.Port{{Name: "request", Type: model.PortTypeRequest, Required: true}}
	plugin := func(name string, outputs ...pipelinecheck.Port) pipelinecheck.NodeType {
		return pipelinecheck.NodeType{Type: model.NodeTypePlugin, PluginName: name, InputPorts: request, OutputPorts: outputs}
	}
	types := append(builtinTypes(t),
		plugin("system-prompt", port("request", model.PortTypeRequest)),
		plugin("mcp-bridge", port("request", model.PortTypeRequest)),
		plugin("pseudonymizer", port("request", model.PortTypeRequest)),
		plugin("prompt-guard", port("risk", model.PortTypeNumber), port("segment", model.PortTypeString),
			port("top_rule", model.PortTypeString), port("pressure", model.PortTypeNumber)),
		plugin("budget-pressure", port("budget_pressure", model.PortTypeNumber), port("daily_pressure", model.PortTypeNumber),
			port("monthly_pressure", model.PortTypeNumber), port("yearly_pressure", model.PortTypeNumber)),
		plugin("complexity-scorer", port("complexity", model.PortTypeNumber), port("level", model.PortTypeString)),
		plugin("request-inspector", port("has_vision", model.PortTypeBoolean)),
	)

	bundles, err := filepath.Glob("../../../../docs/fr/guides/*.bundle.json")
	if err != nil || len(bundles) == 0 {
		t.Fatalf("no example pipeline found (%v)", err)
	}
	for _, path := range bundles {
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var bundle model.PipelineBundle
			if err := json.Unmarshal(raw, &bundle); err != nil {
				t.Fatal(err)
			}
			for _, problem := range pipelinecheck.Check(bundle.Graph, types) {
				t.Errorf("unexpected problem: %s", problem)
			}
		})
	}
}

// The catalogue offers every value the context node emits: a port it leaves
// out cannot be wired in the editor.
func TestContextNodeCatalogueMatchesTheEngine(t *testing.T) {
	result, err := pipeline.NewContextExecutor().Forward(t.Context(), model.PipelineNode{ID: "ctx", Type: model.NodeTypeContext}, nil, pipeline.ExecutionContext{})
	if err != nil {
		t.Fatal(err)
	}
	var emitted, offered []string
	for name := range result.OutputValues {
		emitted = append(emitted, name)
	}
	for _, nodeType := range builtinTypes(t) {
		if nodeType.Type == model.NodeTypeContext {
			for _, port := range nodeType.OutputPorts {
				offered = append(offered, port.Name)
			}
		}
	}
	slices.Sort(emitted)
	slices.Sort(offered)
	if !slices.Equal(emitted, offered) {
		t.Errorf("the catalogue offers %v, the engine emits %v", offered, emitted)
	}
}
