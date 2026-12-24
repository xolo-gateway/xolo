package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bornholm/go-fuzzy/dsl"
)

// The example of the schema is what someone writing a graph without the page
// of the plugin starts from: it has to parse.
func TestTheExampleOfTheSchemaParses(t *testing.T) {
	var schema struct {
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(configSchemaJSON), &schema); err != nil {
		t.Fatal(err)
	}
	_, example, found := strings.Cut(schema.Properties["rules_dsl"].Description, "Exemple : ")
	if !found {
		t.Fatal("no example")
	}
	example = example[:strings.LastIndex(example, ";")+1]
	result, err := dsl.ParseRulesAndVariables(example)
	if err != nil {
		t.Fatalf("%s: %v", example, err)
	}
	if len(result.Variables) != 2 || len(result.Rules) != 1 {
		t.Errorf("%d variables and %d rules, want 2 and 1", len(result.Variables), len(result.Rules))
	}
}
