package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/xolo-gateway/xolo/internal/pipeline"
)

func decodeBody(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("invalid body %s: %v", body, err)
	}
	return decoded
}

// The client's blocks came through the pipeline as the leading system
// message, and the pseudonymizer appended its instruction to them: the body
// gets them back as they left the pipeline, the other fields untouched.
func TestWithPipelineMessages_HoistsTheLeadingSystemMessages(t *testing.T) {
	body := `{"model":"m","system":[{"type":"text","text":"attribution"},{"type":"text","text":"client <rules>","cache_control":{"type":"ephemeral"}}],` +
		`"messages":[{"role":"user","content":"Hi Jean <3"}],"safeguards":[{"type":"dangerous_tool_use"}]}`
	wantSystem := `[{"type":"text","text":"attribution"},{"type":"text","text":"client <rules>","cache_control":{"type":"ephemeral"}},{"type":"text","text":"Keep <PERSON_1> as is."}]`
	final := `[{"role":"system","content":` + wantSystem + `},{"role":"user","content":"Hi PERSON_1 <3"}]`

	out, err := withPipelineMessages([]byte(body), final)
	if err != nil {
		t.Fatal(err)
	}
	got := decodeBody(t, out)

	if string(got["system"]) != wantSystem {
		t.Errorf("system = %s", got["system"])
	}
	if string(got["messages"]) != `[{"role":"user","content":"Hi PERSON_1 <3"}]` {
		t.Errorf("messages = %s", got["messages"])
	}
	if string(got["safeguards"]) != `[{"type":"dangerous_tool_use"}]` {
		t.Errorf("safeguards = %s", got["safeguards"])
	}
	if strings.Contains(string(out), "\\u003c") {
		t.Errorf("body was HTML-escaped: %s", out)
	}
}

// The leading system messages replace the client's field: a node that
// replaced, kept or dropped the client's prompt decides what is relayed.
func TestWithPipelineMessages_SystemReplacesTheClients(t *testing.T) {
	for name, tc := range map[string]struct{ final, want string }{
		"replaced":   {`[{"role":"system","content":"configured"},{"role":"user","content":"hi"}]`, `"configured"`},
		"kept as is": {`[{"role":"system","content":"client"},{"role":"user","content":"hi"}]`, `"client"`},
		"several messages are joined as blocks": {
			`[{"role":"system","content":"client"},{"role":"system","content":[{"type":"text","text":"injected"}]},{"role":"user","content":"hi"}]`,
			`[{"type":"text","text":"client"},{"type":"text","text":"injected"}]`,
		},
		"an empty message does not change the shape": {
			`[{"role":"system","content":""},{"role":"system","content":"client"},{"role":"system","content":[]},{"role":"user","content":"hi"}]`,
			`"client"`,
		},
		"dropped":          {`[{"role":"user","content":"hi"}]`, ``},
		"left empty":       {`[{"role":"system","content":""},{"role":"user","content":"hi"}]`, ``},
		"mid-conversation": {`[{"role":"user","content":"hi"},{"role":"system","content":"mid"}]`, ``},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := withPipelineMessages([]byte(`{"system":"client","messages":[{"role":"user","content":"hi"}]}`), tc.final)
			if err != nil {
				t.Fatal(err)
			}
			got := decodeBody(t, out)
			system, ok := got["system"]
			if tc.want == "" {
				if ok {
					t.Errorf("system = %s, want none", system)
				}
				return
			}
			if string(system) != tc.want {
				t.Errorf("system = %s, want %s", system, tc.want)
			}
			if !strings.Contains(string(got["messages"]), `"role":"user"`) {
				t.Errorf("messages = %s", got["messages"])
			}
		})
	}
}

func TestWithPipelineMessages_EmptyConversationStaysAnArray(t *testing.T) {
	out, err := withPipelineMessages([]byte(`{"messages":[]}`), `[{"role":"system","content":"only"}]`)
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeBody(t, out)["messages"]; string(got) != `[]` {
		t.Errorf("messages = %s, want []", got)
	}
}

func TestWithPipelineMessages_RefusesASystemItCannotHoist(t *testing.T) {
	final := `[{"role":"system","content":{"unexpected":"object"}},{"role":"user","content":"hi"}]`
	if _, err := withPipelineMessages([]byte(`{"messages":[]}`), final); err == nil {
		t.Error("a system message that cannot be hoisted must fail, not be relayed in place")
	}
}

// A Messages request whose body cannot carry the rewritten conversation must
// be refused: relayed, it would go upstream without the pipeline's rewrite.
func TestApplyModifiedMessages_FailsWhenTheBodyCannotCarryTheRewrite(t *testing.T) {
	ec := pipeline.ExecutionContext{MessagesJSON: `[{"role":"user","content":"Jean"}]`}
	forwardExec := &pipeline.ForwardExecution{FinalMessagesJSON: `[{"role":"user","content":"PERSON_1"}]`}
	req := &genaiProxy.ProxyRequest{Type: genaiProxy.RequestTypeMessage, Body: []byte(`not json`)}

	if err := applyModifiedMessages(context.Background(), req, ec, forwardExec); err == nil {
		t.Error("expected an error")
	}
	if len(req.ChatOptions) != 0 {
		t.Errorf("ChatOptions = %d, want none on failure", len(req.ChatOptions))
	}
}

// A conversion failure must reach the client as the pipeline error, and keep
// the execution out of the request: nothing is sent upstream (#285).
func TestFinishForwardExecution_RefusesMessagesItCannotConvert(t *testing.T) {
	for name, reqType := range map[string]genaiProxy.RequestType{
		"chat completion": genaiProxy.RequestTypeChatCompletion,
		"messages":        genaiProxy.RequestTypeMessage,
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"model":"acme/vm","messages":[{"role":"user","content":"Jean"}]}`
			ec := pipeline.ExecutionContext{MessagesJSON: `[{"role":"user","content":"Jean"}]`}
			forwardExec := &pipeline.ForwardExecution{
				FinalMessagesJSON: `"PERSON_1"`,
				ResolvedClient:    NewDummyLLMClient("hello", "dummy"),
			}
			req := &genaiProxy.ProxyRequest{
				Type:     reqType,
				Model:    "acme/vm",
				Body:     []byte(body),
				Metadata: map[string]any{},
			}

			result := (&PipelineHookAdapter{}).finishForwardExecution(context.Background(), req, ec, forwardExec, nil)

			if result == nil || result.Response == nil {
				t.Fatal("expected the request to be refused")
			}
			if result.Response.StatusCode != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500", result.Response.StatusCode)
			}
			errBody, _ := result.Response.Body.(map[string]any)["error"].(map[string]any)
			if errBody["code"] != "pipeline_error" {
				t.Errorf("error = %v, want code pipeline_error", errBody)
			}
			if _, ok := req.Metadata[metaPipelineExecution]; ok {
				t.Error("the execution must not be stored for ResolveModel")
			}
			if string(req.Body) != body || len(req.ChatOptions) != 0 {
				t.Error("the request must be left as the client sent it")
			}
		})
	}
}
