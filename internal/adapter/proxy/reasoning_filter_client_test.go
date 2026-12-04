package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/bornholm/genai/llm"
	genaiProxy "github.com/bornholm/genai/proxy"
)

// optionsRecorderClient records the options and relayed body it receives.
type optionsRecorderClient struct {
	opts *llm.ChatCompletionOptions
	body []byte
}

func (c *optionsRecorderClient) ChatCompletion(_ context.Context, funcs ...llm.ChatCompletionOptionFunc) (llm.ChatCompletionResponse, error) {
	c.opts = llm.NewChatCompletionOptions(funcs...)
	return llm.NewChatCompletionResponse(llm.NewMessage(llm.RoleAssistant, "ok"), nil), nil
}

func (c *optionsRecorderClient) ChatCompletionStream(_ context.Context, funcs ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	c.opts = llm.NewChatCompletionOptions(funcs...)
	ch := make(chan llm.StreamChunk)
	close(ch)
	return ch, nil
}

func (c *optionsRecorderClient) Embeddings(context.Context, []string, ...llm.EmbeddingsOptionFunc) (llm.EmbeddingsResponse, error) {
	return nil, llm.ErrUnavailable
}

func (c *optionsRecorderClient) Transcription(context.Context, []byte, ...llm.TranscriptionOptionFunc) (llm.TranscriptionResponse, error) {
	return nil, llm.ErrUnavailable
}

func (c *optionsRecorderClient) RelayMessages(_ context.Context, body []byte, _ http.Header) (<-chan llm.StreamChunk, error) {
	c.body = body
	ch := make(chan llm.StreamChunk)
	close(ch)
	return ch, nil
}

// chatOptions parses an OpenAI chat completion body as the proxy does.
func chatOptions(t *testing.T, body string) []llm.ChatCompletionOptionFunc {
	t.Helper()
	_, _, opts, err := genaiProxy.ParseChatCompletionRequest(json.RawMessage(body))
	if err != nil {
		t.Fatal(err)
	}
	return opts
}

const reasoningChatBody = `{
	"model": "virtual",
	"messages": [{"role": "user", "content": "hi"}],
	"reasoning_effort": "high",
	"reasoning": {"effort": "high"},
	"thinking": {"type": "enabled", "budget_tokens": 1024},
	"enable_thinking": true,
	"top_p": 0.5
}`

func TestReasoningFilter_RemovesInstructionsForModelWithoutReasoning(t *testing.T) {
	for _, stream := range []bool{false, true} {
		recorder := &optionsRecorderClient{}
		client := newReasoningFilterClient(recorder, "plain", false)

		var err error
		if stream {
			_, err = client.ChatCompletionStream(context.Background(), chatOptions(t, reasoningChatBody)...)
		} else {
			_, err = client.ChatCompletion(context.Background(), chatOptions(t, reasoningChatBody)...)
		}
		if err != nil {
			t.Fatal(err)
		}

		if recorder.opts.Reasoning != nil {
			t.Errorf("stream=%v: reasoning options reached the provider: %+v", stream, recorder.opts.Reasoning)
		}
		for _, field := range reasoningRequestFields {
			if _, ok := recorder.opts.ExtraFields[field]; ok {
				t.Errorf("stream=%v: field %q reached the provider", stream, field)
			}
		}
		if recorder.opts.ExtraFields["top_p"] != 0.5 {
			t.Errorf("stream=%v: other fields must be kept, got %v", stream, recorder.opts.ExtraFields)
		}
		if len(recorder.opts.Messages) != 1 {
			t.Errorf("stream=%v: messages must be kept, got %d", stream, len(recorder.opts.Messages))
		}
	}
}

func TestReasoningFilter_KeepsInstructionsForReasoningModel(t *testing.T) {
	recorder := &optionsRecorderClient{}
	client := newReasoningFilterClient(recorder, "thinker", true)
	if client != llm.Client(recorder) {
		t.Fatal("a reasoning model's client must not be wrapped")
	}
}

func TestReasoningFilter_KeepsOperatorExtraBody(t *testing.T) {
	recorder := &optionsRecorderClient{}
	operator := map[string]any{"thinking": map[string]any{"type": "disabled"}, "reasoning_split": true}
	client := newReasoningFilterClient(newExtraFieldsClient(recorder, operator), "plain", false)

	if _, err := client.ChatCompletion(context.Background(), chatOptions(t, reasoningChatBody)...); err != nil {
		t.Fatal(err)
	}

	if recorder.opts.Reasoning != nil {
		t.Errorf("client reasoning options reached the provider")
	}
	thinking, _ := recorder.opts.ExtraFields["thinking"].(map[string]any)
	if thinking["type"] != "disabled" {
		t.Errorf("operator thinking must be kept, got %v", recorder.opts.ExtraFields["thinking"])
	}
	if recorder.opts.ExtraFields["reasoning_split"] != true {
		t.Errorf("operator reasoning_split must be kept, got %v", recorder.opts.ExtraFields)
	}
	for _, field := range []string{"reasoning_effort", "reasoning", "enable_thinking"} {
		if _, ok := recorder.opts.ExtraFields[field]; ok {
			t.Errorf("client field %q reached the provider", field)
		}
	}
}

func TestReasoningFilter_RemovesNoneEffort(t *testing.T) {
	recorder := &optionsRecorderClient{}
	client := newReasoningFilterClient(recorder, "plain", false)
	body := `{"model": "virtual", "messages": [{"role": "user", "content": "hi"}], "reasoning_effort": "none"}`

	if _, err := client.ChatCompletion(context.Background(), chatOptions(t, body)...); err != nil {
		t.Fatal(err)
	}
	if recorder.opts.Reasoning != nil {
		t.Errorf("reasoning_effort none must be removed too")
	}
}

func TestReasoningFilter_TranslatedMessagesRequest(t *testing.T) {
	recorder := &optionsRecorderClient{}
	client := newReasoningFilterClient(recorder, "plain", false)
	body := `{
		"model": "virtual", "max_tokens": 2048, "stream": true,
		"thinking": {"type": "enabled", "budget_tokens": 1024},
		"messages": [{"role": "user", "content": "hi"}]
	}`
	_, _, opts, err := genaiProxy.ParseMessagesRequest(json.RawMessage(body))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := client.ChatCompletionStream(context.Background(), opts...); err != nil {
		t.Fatal(err)
	}
	if recorder.opts.Reasoning != nil {
		t.Errorf("thinking reached the provider: %+v", recorder.opts.Reasoning)
	}
}

func TestReasoningFilter_RelayedMessagesRequest(t *testing.T) {
	body := `{"model":"virtual","max_tokens":2048,"stream":true,` +
		`"thinking":{"type":"enabled","budget_tokens":1024},` +
		`"messages":[{"role":"user","content":"hi"},` +
		`{"role":"assistant","content":[{"type":"thinking","thinking":"hmm","signature":"sig"},{"type":"text","text":"<b>"}]}]}`

	t.Run("without reasoning", func(t *testing.T) {
		recorder := &optionsRecorderClient{}
		client := newReasoningFilterClient(recorder, "plain", false)
		if _, err := llm.RelayMessages(context.Background(), client, []byte(body), nil); err != nil {
			t.Fatal(err)
		}

		var relayed map[string]json.RawMessage
		if err := json.Unmarshal(recorder.body, &relayed); err != nil {
			t.Fatal(err)
		}
		if _, ok := relayed["thinking"]; ok {
			t.Errorf("top-level thinking reached the provider: %s", recorder.body)
		}
		for _, field := range []string{"model", "max_tokens", "stream"} {
			if _, ok := relayed[field]; !ok {
				t.Errorf("field %q must be kept: %s", field, recorder.body)
			}
		}
		want := `[{"role":"user","content":"hi"},` +
			`{"role":"assistant","content":[{"type":"thinking","thinking":"hmm","signature":"sig"},{"type":"text","text":"<b>"}]}]`
		if string(relayed["messages"]) != want {
			t.Errorf("history must reach the provider as sent:\n got %s\nwant %s", relayed["messages"], want)
		}
	})

	t.Run("without instruction, the body is untouched", func(t *testing.T) {
		recorder := &optionsRecorderClient{}
		client := newReasoningFilterClient(recorder, "plain", false)
		plain := `{"model":"virtual","max_tokens":2048,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
		if _, err := llm.RelayMessages(context.Background(), client, []byte(plain), nil); err != nil {
			t.Fatal(err)
		}
		if string(recorder.body) != plain {
			t.Errorf("body changed:\n got %s\nwant %s", recorder.body, plain)
		}
	})

	t.Run("a body that is not a JSON object is relayed as is", func(t *testing.T) {
		for _, raw := range []string{"", "null", `[{"thinking":true}]`, "not json"} {
			recorder := &optionsRecorderClient{}
			client := newReasoningFilterClient(recorder, "plain", false)
			if _, err := llm.RelayMessages(context.Background(), client, []byte(raw), nil); err != nil {
				t.Fatalf("body %q: the filter must not fail the relay: %v", raw, err)
			}
			if string(recorder.body) != raw {
				t.Errorf("body %q changed: got %q", raw, recorder.body)
			}
		}
		recorder := &optionsRecorderClient{}
		client := newReasoningFilterClient(recorder, "plain", false)
		if _, err := llm.RelayMessages(context.Background(), client, nil, nil); err != nil {
			t.Fatalf("nil body: the filter must not fail the relay: %v", err)
		}
		if recorder.body != nil {
			t.Errorf("nil body changed: got %q", recorder.body)
		}
	})

	t.Run("operator extra body is merged after the filter", func(t *testing.T) {
		recorder := &optionsRecorderClient{}
		operator := map[string]any{"thinking": map[string]any{"type": "disabled"}}
		client := newReasoningFilterClient(newExtraFieldsClient(recorder, operator), "plain", false)
		if _, err := llm.RelayMessages(context.Background(), client, []byte(body), nil); err != nil {
			t.Fatal(err)
		}
		var relayed map[string]json.RawMessage
		if err := json.Unmarshal(recorder.body, &relayed); err != nil {
			t.Fatal(err)
		}
		if string(relayed["thinking"]) != `{"type":"disabled"}` {
			t.Errorf("operator thinking must be kept, got %s", relayed["thinking"])
		}
	})
}
