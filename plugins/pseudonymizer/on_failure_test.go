package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bornholm/go-anon/pkg/anonymizer"
	"github.com/stretchr/testify/require"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

func requireRefused(t *testing.T, out *proto.PreRequestOutput, host *captureHost, reason, secret string) {
	t.Helper()
	require.False(t, out.Allowed)
	require.Empty(t, out.ModifiedMessagesJson)
	require.Empty(t, out.OutputsJson)
	require.Contains(t, out.RejectionReason, reason)
	require.Contains(t, out.RejectionReason, "administrateur")
	evt := host.waitForEventOfType(t, "request.blocked")
	require.Equal(t, "error", evt.Severity)
	require.Equal(t, reason, evt.Attributes["reason"])
	require.NotEmpty(t, evt.Attributes["error"])
	if secret != "" {
		data, err := json.Marshal(evt)
		require.NoError(t, err)
		require.NotContains(t, string(data)+out.RejectionReason, secret)
	}
}

// Whatever keeps the node from reading the request refuses it.
func TestOnFailureBlock_NothingCouldBePseudonymized(t *testing.T) {
	unavailable := `{"offline":true,"cache_dir":"` + t.TempDir() + `","language":"fr","on_failure":"block"}`
	const messages = `[{"role":"user","content":"Bonjour Jean Dupont"}]`
	for name, tc := range map[string]struct {
		config, body, messages, reason string
	}{
		"model unavailable":              {unavailable, "", messages, passthroughAnonymizerInit},
		"indecis model unavailable":      {strings.Replace(unavailable, "{", `{"engine":"indecis",`, 1), "", messages, passthroughAnonymizerInit},
		"unreadable body":                {`{"on_failure":"block"}`, "{", messages, passthroughRequestParse},
		"unreadable messages":            {`{"on_failure":"block"}`, "", "{", passthroughMessagesParse},
		"configuration, refused setting": {`{"on_failure":"block","engine":"nope"}`, "", messages, passthroughConfigError},
	} {
		t.Run(name, func(t *testing.T) {
			host := &captureHost{HostClient: newFakeUIHost()}
			p := newPlugin()
			host.attachTo(p)
			out, err := p.PreRequest(t.Context(), &proto.PreRequestInput{
				Ctx:          &proto.RequestContext{OrgId: "org-1", UserId: "user-1", NodeId: "node-1", ConfigJson: tc.config},
				Model:        tc.body,
				MessagesJson: tc.messages,
			})
			require.NoError(t, err)
			requireRefused(t, out, host, tc.reason, "Dupont")
		})
	}
}

// One content that fails refuses the request, wherever it is, even when the
// others were pseudonymized; "allow" keeps forwarding it.
func TestOnFailure_OneContentFails(t *testing.T) {
	failing := "le code " + failingMarker + " de marc@example.org"
	block := func(b map[string]any) map[string]any { return map[string]any{"role": "user", "content": []any{b}} }
	for name, message := range map[string]map[string]any{
		"string":        {"role": "user", "content": failing},
		"text part":     block(map[string]any{"type": "text", "text": failing}),
		"search result": block(map[string]any{"type": "search_result", "source": "s", "title": "t", "content": []any{map[string]any{"type": "text", "text": failing}}}),
		"tool result":   block(map[string]any{"type": "tool_result", "tool_use_id": "1", "content": failing}),
		"tool call": {"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
			"id": "1", "type": "function", "function": map[string]any{"name": "f", "arguments": `{"q":"` + failing + `"}`},
		}}},
	} {
		t.Run(name, func(t *testing.T) {
			messages := func() []map[string]any {
				data, err := json.Marshal([]map[string]any{{"role": "user", "content": "écris à jeanne@example.org"}, message})
				require.NoError(t, err)
				var copied []map[string]any
				require.NoError(t, json.Unmarshal(data, &copied))
				return copied
			}
			cfg := attachmentConfig(t)
			anon := anonymizer.New(failingRecognizer{}, anonymizer.Config{Strategy: anonymizer.TagReplace, ConsistentMap: true})

			cfg.OnFailure = failureBlock
			out, host := preRequestWith(t, cfg, anon, messages())
			requireRefused(t, out, host, reasonAnonymizeFailed, "example.org")

			cfg.OnFailure = failureAllow
			out, host = preRequestWith(t, cfg, anon, messages())
			require.True(t, out.Allowed)
			require.Contains(t, out.ModifiedMessagesJson, "marc@example.org")
			require.Equal(t, reasonAnonymizeFailed, host.waitForEventOfType(t, "passthrough").Attributes["reason"])
		})
	}
}

// A node saved before the setting follows its behaviour on leaks.
func TestBlocksOnFailure(t *testing.T) {
	const leakBlocks = `"verification_strict":true,"verification_on_leak":"block"`
	for config, want := range map[string]bool{
		"":                             false,
		"{}":                           false,
		`{"on_failure":"allow"}`:       false,
		`{"on_failure":"block"}`:       true,
		"{" + leakBlocks + "}":         true,
		`{"verification_strict":true}`: false,
		`{"on_failure":"allow",` + leakBlocks + "}": false,
	} {
		cfg, err := parseConfig(config)
		require.NoError(t, err)
		require.Equal(t, want, cfg.blocksOnFailure(), config)
	}
}

// A configuration the node cannot read refuses the request, unless it still
// says "allow".
func TestUnreadableConfiguration(t *testing.T) {
	for config, want := range map[string]bool{
		"{":                                 true,
		`{"engine":"nope"}`:                 true,
		`{"engine":1}`:                      true,
		`{"on_failure":"nope"}`:             true,
		`{"on_failure":true}`:               true,
		`{"on_failure":"block","engine":1}`: true,
		`{"on_failure":"allow","engine":1}`: false,
	} {
		_, err := parseConfig(config)
		require.Error(t, err, config)
		out, _ := preRequestFR(t, config, "Bonjour Jean Dupont")
		require.Equal(t, !want, out.Allowed, config)
	}
}

// configHost serves one saved configuration and keeps what the page saves.
type configHost struct {
	*fakeUIHost
	config string
	err    error
}

func (h *configHost) GetConfig(context.Context, string, string) (string, error) {
	return h.config, h.err
}

func (h *configHost) SaveConfig(_ context.Context, _, _, config string) error {
	h.config = config
	return nil
}

// The page of a node whose configuration cannot be read shows what the node
// does, says why, and does not change it when saved as is.
func TestUnreadableConfiguration_Page(t *testing.T) {
	for config, want := range map[string]string{
		`{"engine":1}`:                      failureBlock,
		"{":                                 failureBlock,
		`{"on_failure":"allow","engine":1}`: failureAllow,
	} {
		host := &configHost{fakeUIHost: newFakeUIHost(), config: config}
		ui := &pluginUI{plugin: newPlugin()}
		pd, err := ui.loadPageData(uiRequest(http.MethodGet, "/", "", "org-1", "node-1", host))
		require.NoError(t, err)
		require.NotEmpty(t, pd.Error, config)
		require.Equal(t, want == failureBlock, pd.Config.blocksOnFailure(), config)

		// A form without the choice, as an old page would send it.
		rec := httptest.NewRecorder()
		ui.handleSaveConfig(rec, uiRequest(http.MethodPost, "/api/config", "strategy=tag", "org-1", "node-1", host))
		require.Equal(t, http.StatusFound, rec.Code)
		saved, err := parseConfig(host.config)
		require.NoError(t, err)
		require.Equal(t, want, saved.OnFailure, config)
	}
}

// A configuration the host cannot give is neither shown as the defaults nor
// saved over.
func TestUnavailableConfiguration_Page(t *testing.T) {
	const config = `{"on_failure":"block","skip_types":["MISC"]}`
	host := &configHost{fakeUIHost: newFakeUIHost(), config: config, err: errors.New("host down")}
	ui := &pluginUI{plugin: newPlugin()}
	for _, serve := range []func(*httptest.ResponseRecorder){
		func(rec *httptest.ResponseRecorder) {
			ui.handleIndex(rec, uiRequest(http.MethodGet, "/", "", "org-1", "node-1", host))
		},
		func(rec *httptest.ResponseRecorder) {
			ui.handleSaveConfig(rec, uiRequest(http.MethodPost, "/api/config", "on_failure=allow", "org-1", "node-1", host))
		},
	} {
		rec := httptest.NewRecorder()
		serve(rec)
		require.Equal(t, http.StatusInternalServerError, rec.Code)
		require.Equal(t, config, host.config)
	}
}

func TestConfigFromForm_OnFailure(t *testing.T) {
	for form, want := range map[string]string{
		"on_failure=allow": failureAllow, "on_failure=block": failureBlock, "on_failure=nope": failureBlock, "": failureBlock,
	} {
		base := defaultConfig()
		base.OnFailure = failureBlock
		require.Equal(t, want, configFromForm(uiRequest(http.MethodPost, "/api/config", form, "org-1", "node-1", newFakeUIHost()), base).OnFailure, form)
	}
}
