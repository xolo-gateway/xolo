package model

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestOpenCodeEntry(t *testing.T) {
	tests := []struct {
		name      string
		caps      ModelCapabilities
		ctx, out  int64
		wantCaps  OpenCodeCapabilities
		wantLimit *OpenCodeLimit
	}{
		{
			name:     "no caps, no limits",
			caps:     ModelCapabilities{},
			wantCaps: OpenCodeCapabilities{Input: []string{"text"}, Output: []string{"text"}},
		},
		{
			name:     "vision only",
			caps:     ModelCapabilities{Vision: true},
			wantCaps: OpenCodeCapabilities{Input: []string{"text", "image"}, Output: []string{"text"}},
		},
		{
			name:     "audio only",
			caps:     ModelCapabilities{Audio: true},
			wantCaps: OpenCodeCapabilities{Input: []string{"text", "audio"}, Output: []string{"text", "audio"}},
		},
		{
			name: "all caps, full limits",
			caps: ModelCapabilities{Vision: true, Audio: true, Tools: true, Reasoning: true},
			ctx:  128000,
			out:  8192,
			wantCaps: OpenCodeCapabilities{
				Tools:     true,
				Input:     []string{"text", "image", "audio"},
				Output:    []string{"text", "audio"},
				Reasoning: &OpenCodeReasoning{Supported: true},
			},
			wantLimit: &OpenCodeLimit{Context: 128000, Output: 8192},
		},
		{
			name:      "ctx only, no out",
			caps:      ModelCapabilities{Tools: true},
			ctx:       100000,
			wantCaps:  OpenCodeCapabilities{Tools: true, Input: []string{"text"}, Output: []string{"text"}},
			wantLimit: &OpenCodeLimit{Context: 100000},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entry := OpenCodeEntry(tt.caps, tt.ctx, tt.out)

			if !reflect.DeepEqual(entry.Capabilities, tt.wantCaps) {
				t.Errorf("Capabilities: got %+v, want %+v", entry.Capabilities, tt.wantCaps)
			}
			if !reflect.DeepEqual(entry.Limit, tt.wantLimit) {
				t.Errorf("Limit: got %+v, want %+v", entry.Limit, tt.wantLimit)
			}
		})
	}
}

// TestNewOpenCodeConfigFormat pins the OpenCode 2 format: the legacy keys of
// OpenCode 1 are ignored by OpenCode 2, with a warning, or hide the provider.
func TestNewOpenCodeConfigFormat(t *testing.T) {
	entry := OpenCodeEntry(ModelCapabilities{Vision: true, Tools: true, Reasoning: true}, 1048576, 131072)
	entry.Name = "acme/thinker"
	cfg := NewOpenCodeConfig("https://xolo.test/api/v1", map[string]OpenCodeModelEntry{entry.Name: entry})

	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(`{
		"$schema": "https://opencode.ai/config.json",
		"providers": {
			"xolo": {
				"name": "Xolo",
				"package": "@ai-sdk/openai-compatible",
				"settings": {"baseURL": "https://xolo.test/api/v1", "apiKey": "{env:XOLO_API_KEY}"},
				"models": {
					"acme/thinker": {
						"name": "acme/thinker",
						"limit": {"context": 1048576, "output": 131072},
						"capabilities": {
							"tools": true,
							"input": ["text", "image"],
							"output": ["text"],
							"reasoning": {"supported": true}
						}
					}
				}
			}
		}
	}`), &want); err != nil {
		t.Fatalf("want: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("config mismatch:\ngot  %s", data)
	}

	for _, legacy := range []string{`"provider"`, `"npm"`, `"options"`, `"attachment"`, `"modalities"`} {
		if strings.Contains(string(data), legacy+":") {
			t.Errorf("the legacy key %s must not be emitted, got %s", legacy, data)
		}
	}
}

func TestNewOpenCodeConfigWithoutModels(t *testing.T) {
	data, err := json.Marshal(NewOpenCodeConfig("https://xolo.test/api/v1", nil))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(data), `"models":{}`) {
		t.Errorf("an empty catalog must declare an empty object, got %s", data)
	}
}
