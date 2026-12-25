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
		// for none.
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
		schema      func(t *testing.T, raw string) map[string]any
	}{
		{"openai", modelFast, openAIResponseSchema},
		{"anthropic", modelClaudeDirect, anthropicOutputSchema},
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

				var want map[string]any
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

// A json_schema format without an object schema is refused before any call to
// the provider, streamed and relayed requests included.
func TestMessagesRoute_OutputFormatWithoutSchemaIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		model  string
		format map[string]any
		stream bool
	}{
		{"no schema", modelFast, map[string]any{"type": "json_schema"}, false},
		{"schema is not an object", modelFast, map[string]any{"type": "json_schema", "schema": "object"}, false},
		{"relayed stream", modelClaudeDirect, map[string]any{"type": "json_schema"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(env.provider.Requests())
			res := postMessages(t, tokenAlice, messagesWithFormat(tc.model, map[string]any{
				"output_config": map[string]any{"format": tc.format},
				"stream":        tc.stream,
			}))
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

// openAIResponseSchema returns the schema of the response_format of an
// upstream chat completion request, nil when it has none.
func openAIResponseSchema(t *testing.T, raw string) map[string]any {
	t.Helper()
	var body struct {
		ResponseFormat struct {
			JSONSchema struct {
				Schema map[string]any `json:"schema"`
			} `json:"json_schema"`
		} `json:"response_format"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("decode the upstream request: %v", err)
	}
	return body.ResponseFormat.JSONSchema.Schema
}

// anthropicOutputSchema returns the schema of the output_config.format of an
// upstream Messages request, nil when it has none.
func anthropicOutputSchema(t *testing.T, raw string) map[string]any {
	t.Helper()
	var body struct {
		OutputConfig struct {
			Format struct {
				Schema map[string]any `json:"schema"`
			} `json:"format"`
		} `json:"output_config"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("decode the upstream request: %v", err)
	}
	return body.OutputConfig.Format.Schema
}
