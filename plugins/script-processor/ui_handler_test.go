package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/scriptrunner"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// The time limit field is bounded where it is saved, so the stored
// configuration can never contradict the schema (1..10000 ms) nor the
// runtime's cap. An empty or unreadable field keeps the default.
func TestParseTimeoutMs(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want int
	}{
		"empty":      {"", 0},
		"blank":      {"  ", 0},
		"unreadable": {"abc", 0},
		"negative":   {"-5", 0},
		"zero":       {"0", 0},
		"configured": {"50", 50},
		"at maximum": {"10000", 10000},
		"above max":  {"60000", 10000},
		"huge":       {"99999999999999999999999", 10000},
	} {
		t.Run(name, func(t *testing.T) {
			if got := parseTimeoutMs(tc.raw); got != tc.want {
				t.Errorf("parseTimeoutMs(%q) = %d, want %d", tc.raw, got, tc.want)
			}
		})
	}
}

// The schema announces the same bound the form and the runtime enforce: the
// editor cannot offer a script that saving refuses.
func TestConfigSchema_ScriptMaxLength(t *testing.T) {
	var schema struct {
		Properties map[string]struct {
			MaxLength int `json:"maxLength"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(configSchemaJSON), &schema); err != nil {
		t.Fatal(err)
	}
	if got := schema.Properties["script"].MaxLength; got != scriptrunner.MaxScriptLength {
		t.Errorf("schema maxLength %d, want %d", got, scriptrunner.MaxScriptLength)
	}
}

func TestValidateScript(t *testing.T) {
	if err := scriptrunner.Validate(strings.Repeat("a", scriptrunner.MaxScriptLength)); err != nil {
		t.Errorf("a script at the bound was refused: %v", err)
	}
	// Multi-byte characters count as one each, like the schema's maxLength.
	if err := scriptrunner.Validate(strings.Repeat("é", scriptrunner.MaxScriptLength)); err != nil {
		t.Errorf("an accented script at the bound was refused: %v", err)
	}
	err := scriptrunner.Validate(strings.Repeat("a", scriptrunner.MaxScriptLength+1))
	if err == nil {
		t.Fatal("a script past the bound was accepted")
	}
	if want := "at most 65536 are allowed"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want it to contain %q", err, want)
	}
}

type savingHostClient struct {
	saved string
}

func (c *savingHostClient) GetConfig(context.Context, string, string) (string, error) {
	return "{}", nil
}
func (c *savingHostClient) SaveConfig(_ context.Context, _, _, configJSON string) error {
	c.saved = configJSON
	return nil
}
func (c *savingHostClient) ListModels(context.Context, string) ([]*proto.ModelInfo, error) {
	return nil, nil
}
func (c *savingHostClient) GetSecret(context.Context, string, string, string, string) (string, bool, error) {
	return "", false, nil
}
func (c *savingHostClient) SetSecret(context.Context, string, string, string, string, string) error {
	return nil
}
func (c *savingHostClient) DeleteSecret(context.Context, string, string, string, string) error {
	return nil
}
func (c *savingHostClient) EmitEvent(context.Context, pluginsdk.Event) error { return nil }
func (c *savingHostClient) ChatCompletion(context.Context, *proto.HostChatCompletionRequest) (*proto.HostChatCompletionResponse, error) {
	return nil, nil
}

var _ pluginsdk.HostClient = (*savingHostClient)(nil)

func saveConfigRequest(t *testing.T, script string) (*httptest.ResponseRecorder, *savingHostClient) {
	t.Helper()
	hc := &savingHostClient{}
	form := url.Values{"script": {script}}
	req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Xolo-Org-Id", "org-1")
	req = req.WithContext(pluginsdk.ContextWithPluginNameForTest(
		pluginsdk.ContextWithHostClientForTest(req.Context(), hc), PluginName))
	rec := httptest.NewRecorder()
	handleSaveConfig(rec, req)
	return rec, hc
}

func TestHandleSaveConfig_RefusesOversizedScript(t *testing.T) {
	script := strings.Repeat("a", scriptrunner.MaxScriptLength+1)
	rec, hc := saveConfigRequest(t, script)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
	if hc.saved != "" {
		t.Errorf("configuration was saved despite the refusal: %q", hc.saved)
	}
	// The page is re-rendered with the submitted script, not an error page.
	if body := rec.Body.String(); !strings.Contains(body, script) {
		t.Error("the refusal lost the submitted script")
	}
	if body := rec.Body.String(); !strings.Contains(body, "65536") {
		t.Errorf("the refusal does not state the bound; body = %q", body)
	}
}

// Characters, not bytes: the schema and the textarea count characters, so an
// accented script at the bound is accepted by both.
func TestHandleSaveConfig_MultiByteScriptAtTheBound(t *testing.T) {
	script := strings.Repeat("é", scriptrunner.MaxScriptLength)
	if len(script) <= scriptrunner.MaxScriptLength {
		t.Fatalf("test script is %d bytes, want more than %d", len(script), scriptrunner.MaxScriptLength)
	}
	rec, hc := saveConfigRequest(t, script)
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusFound)
	}
	var saved Config
	if err := json.Unmarshal([]byte(hc.saved), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Script != script {
		t.Errorf("saved script of %d characters, want %d", len([]rune(saved.Script)), scriptrunner.MaxScriptLength)
	}
}

func TestHandleSaveConfig_KeepsScriptAtTheBound(t *testing.T) {
	script := strings.Repeat("a", scriptrunner.MaxScriptLength)
	rec, hc := saveConfigRequest(t, script)
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusFound)
	}
	var saved Config
	if err := json.Unmarshal([]byte(hc.saved), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Script != script {
		t.Errorf("saved script of %d bytes, want %d", len(saved.Script), len(script))
	}
}
