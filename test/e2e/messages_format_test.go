//go:build e2e

package e2e

import (
	"encoding/json"
	"reflect"
	"testing"
)

// answerSchema is a JSON schema of one required property, whose name tells
// which field of the request a schema came from.
func answerSchema(property string) map[string]any {
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{property: map[string]any{"type": "string"}},
		"required":   []any{property},
	}
}

func jsonSchemaFormat(property string) map[string]any {
	return map[string]any{"type": "json_schema", "schema": answerSchema(property)}
}

// messagesWithFormat returns a Messages request carrying the given fields.
func messagesWithFormat(modelName string, fields map[string]any) map[string]any {
	body := map[string]any{
		"model":      modelName,
		"max_tokens": 256,
		"messages":   []map[string]any{{"role": "user", "content": "Donne la capitale de la France."}},
	}
	for name, value := range fields {
		body[name] = value
	}
	return body
}

// The structured output a Messages client asks for reaches the provider in
// the terms of its own API, as openapi.yaml describes it.
func TestMessagesRoute_OutputFormatReachesTheProvider(t *testing.T) {
	formats := []struct {
		name   string
		fields map[string]any
		// want is the property of the schema the provider must receive, empty
		// when it must receive no format at all.
		want string
	}{
		{"output_config.format", map[string]any{"output_config": map[string]any{"format": jsonSchemaFormat("current")}}, "current"},
		{"output_format of the beta", map[string]any{"output_format": jsonSchemaFormat("beta")}, "beta"},
		{"output_config.format wins", map[string]any{
			"output_config": map[string]any{"format": jsonSchemaFormat("current")},
			"output_format": jsonSchemaFormat("beta"),
		}, "current"},
		{"another type is ignored", map[string]any{"output_config": map[string]any{"format": map[string]any{"type": "xml"}}}, ""},
	}
	providers := []struct {
		name, model string
		schema      func(t *testing.T, raw string) any
	}{
		{"openai", modelFast, openAISchema},
		{"anthropic", modelClaudeDirect, anthropicSchema},
	}

	for _, p := range providers {
		for _, f := range formats {
			t.Run(p.name+"/"+f.name, func(t *testing.T) {
				before := len(env.provider.Requests())
				res := postMessages(t, tokenAlice, messagesWithFormat(p.model, f.fields))
				if res.Status != 200 {
					t.Fatalf("status = %d, body = %s", res.Status, res.Body)
				}
				upstream := env.provider.RequestsSince(before)
				if len(upstream) != 1 {
					t.Fatalf("upstream calls = %d, want 1", len(upstream))
				}

				var want any
				if f.want != "" {
					want = answerSchema(f.want)
				}
				if got := p.schema(t, upstream[0].Raw); !reflect.DeepEqual(got, want) {
					t.Errorf("schema sent to the provider = %v, want %v\nsent: %s", got, want, upstream[0].Raw)
				}
			})
		}
	}
}

// A type the gateway does not know is left to a provider that speaks the
// Messages API, when it relays the stream as is.
func TestMessagesRoute_RelayedStreamKeepsAnUnknownOutputFormat(t *testing.T) {
	before := len(env.provider.Requests())
	config := map[string]any{"format": map[string]any{"type": "xml"}}
	res := postMessages(t, tokenAlice, messagesWithFormat(modelClaudeDirect, map[string]any{"output_config": config, "stream": true}))
	if res.Status != 200 {
		t.Fatalf("status = %d, body = %s", res.Status, res.Body)
	}
	upstream := env.provider.RequestsSince(before)
	if len(upstream) != 1 {
		t.Fatalf("upstream calls = %d, want 1", len(upstream))
	}
	var sent struct {
		OutputConfig map[string]any `json:"output_config"`
	}
	if err := json.Unmarshal([]byte(upstream[0].Raw), &sent); err != nil {
		t.Fatalf("decode the upstream request: %v", err)
	}
	if !reflect.DeepEqual(sent.OutputConfig, config) {
		t.Errorf("output_config sent to the provider = %v, want %v", sent.OutputConfig, config)
	}
}

// A json_schema format without an object schema is refused before any call to
// the provider, streamed and relayed requests included.
func TestMessagesRoute_OutputFormatWithoutSchemaIsRefused(t *testing.T) {
	noSchema := map[string]any{"type": "json_schema"}
	for _, tc := range []struct {
		name   string
		model  string
		fields map[string]any
	}{
		{"no schema", modelFast, map[string]any{"output_config": map[string]any{"format": noSchema}}},
		{"schema is not an object", modelFast, map[string]any{"output_config": map[string]any{"format": map[string]any{"type": "json_schema", "schema": "object"}}}},
		{"output_format of the beta", modelFast, map[string]any{"output_format": noSchema}},
		{"anthropic", modelClaudeDirect, map[string]any{"output_config": map[string]any{"format": noSchema}}},
		{"relayed stream", modelClaudeDirect, map[string]any{"output_config": map[string]any{"format": noSchema}, "stream": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(env.provider.Requests())
			res := postMessages(t, tokenAlice, messagesWithFormat(tc.model, tc.fields))
			if res.Status != 400 {
				t.Fatalf("status = %d, want 400, body = %s", res.Status, res.Body)
			}

			var envelope struct {
				Type  string `json:"type"`
				Error struct {
					Type string `json:"type"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(res.Body), &envelope); err != nil {
				t.Fatalf("decode the error: %v, body = %s", err, res.Body)
			}
			if envelope.Type != "error" || envelope.Error.Type != "invalid_request_error" {
				t.Errorf("not an Anthropic invalid_request_error: %s", res.Body)
			}
			if calls := len(env.provider.RequestsSince(before)); calls != 0 {
				t.Errorf("upstream calls = %d, want none", calls)
			}
		})
	}
}

// openAISchema returns the schema of the response_format of an upstream chat
// completion request, nil when it has no response_format.
func openAISchema(t *testing.T, raw string) any {
	t.Helper()
	var body struct {
		ResponseFormat map[string]any `json:"response_format"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("decode the upstream request: %v", err)
	}
	if body.ResponseFormat == nil {
		return nil
	}
	named, _ := body.ResponseFormat["json_schema"].(map[string]any)
	if body.ResponseFormat["type"] != "json_schema" || named["name"] == nil || named["schema"] == nil {
		t.Fatalf("not a json_schema response_format: %v", body.ResponseFormat)
	}
	return named["schema"]
}

// anthropicSchema returns the schema of the output_config.format of an
// upstream Messages request, nil when it has no format. The field of the beta
// must never be left next to it.
func anthropicSchema(t *testing.T, raw string) any {
	t.Helper()
	var body struct {
		OutputConfig struct {
			Format map[string]any `json:"format"`
		} `json:"output_config"`
		OutputFormat any `json:"output_format"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("decode the upstream request: %v", err)
	}
	if body.OutputFormat != nil {
		t.Errorf("output_format was sent to the provider: %v", body.OutputFormat)
	}
	if body.OutputConfig.Format == nil {
		return nil
	}
	if body.OutputConfig.Format["type"] != "json_schema" || body.OutputConfig.Format["schema"] == nil {
		t.Fatalf("not a json_schema format: %v", body.OutputConfig.Format)
	}
	return body.OutputConfig.Format["schema"]
}
