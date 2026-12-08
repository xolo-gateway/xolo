package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// newCountingMCPServer exposes the echo tool and counts the tools/call requests
// it receives, so a test can tell a refused call never reached the server.
func newCountingMCPServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "v1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "echoes text"}, echo)

	var calls atomic.Int32
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			body, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if bytes.Contains(body, []byte(`"tools/call"`)) {
				calls.Add(1)
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		mcpHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
	})
	return srv, &calls
}

func TestToolPrefix_Names(t *testing.T) {
	if got := exposedToolName("", "recall"); got != "recall" {
		t.Errorf("no prefix: got %q", got)
	}
	if got := exposedToolName("projet", "recall"); got != "projet_recall" {
		t.Errorf("prefix: got %q", got)
	}

	cases := []struct {
		prefix, exposed, want string
		ok                    bool
	}{
		{"", "recall", "recall", true},
		{"projet", "projet_recall", "recall", true},
		// The prefix is cut once: a server tool may itself start with it.
		{"projet", "projet_projet_recall", "projet_recall", true},
		{"projet", "recall", "", false},
		{"projet", "projet_", "", false},
		{"projet", "projetrecall", "", false},
		{"projet", "autre_recall", "", false},
	}
	for _, c := range cases {
		got, ok := serverToolName(c.prefix, c.exposed)
		if got != c.want || ok != c.ok {
			t.Errorf("serverToolName(%q, %q) = %q, %v; want %q, %v", c.prefix, c.exposed, got, ok, c.want, c.ok)
		}
	}
}

func TestToolPrefix_Validation(t *testing.T) {
	for _, valid := range []string{"", "projet", "mon-projet", "mem_1"} {
		if err := validateToolPrefix(valid); err != nil {
			t.Errorf("%q: unexpected error %v", valid, err)
		}
	}
	for _, invalid := range []string{"mon projet", "projet.x", "projet/x", "é"} {
		if err := validateToolPrefix(invalid); err == nil {
			t.Errorf("%q: expected an error", invalid)
		}
	}
}

// TestPlugin_ToolPrefix_ListAndCall checks the model sees the prefixed name and
// the server is called with its own.
func TestPlugin_ToolPrefix_ListAndCall(t *testing.T) {
	srv, calls := newCountingMCPServer(t)
	p := newTestPlugin(t)
	reqCtx := requestContext(srv.URL, `,"toolPrefix":"projet"`)

	out, err := p.ListTools(context.Background(), &proto.ListToolsInput{Ctx: reqCtx})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(out.Tools) != 1 || out.Tools[0].GetName() != "projet_echo" {
		t.Fatalf("expected the prefixed tool, got %v", out.Tools)
	}

	res, err := p.CallTool(context.Background(), &proto.CallToolInput{Ctx: reqCtx, Name: "projet_echo", ArgumentsJson: `{"text":"hi"}`})
	if err != nil || res.IsError || res.ResultText != "echo: hi" {
		t.Fatalf("CallTool: %+v %v", res, err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("expected one tools/call, got %d", n)
	}
}

// TestPlugin_ToolPrefix_UnprefixedCallRefused checks a call that does not carry
// the configured prefix is refused without reaching the server.
func TestPlugin_ToolPrefix_UnprefixedCallRefused(t *testing.T) {
	srv, calls := newCountingMCPServer(t)
	p := newTestPlugin(t)
	reqCtx := requestContext(srv.URL, `,"toolPrefix":"projet"`)

	for _, name := range []string{"echo", "autre_echo", "projet_"} {
		res, err := p.CallTool(context.Background(), &proto.CallToolInput{Ctx: reqCtx, Name: name, ArgumentsJson: `{"text":"hi"}`})
		if err != nil {
			t.Fatalf("%s: CallTool: %v", name, err)
		}
		if !res.IsError || !strings.Contains(res.ResultText, "projet_<outil>") {
			t.Errorf("%s: expected a refusal naming the expected format, got %+v", name, res)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("expected no tools/call to reach the server, got %d", n)
	}
}

// TestPlugin_ToolPrefix_FilterAndPrefetchUseServerNames checks the filter and
// the prefetch are configured with the server names, while the declared
// prefetch carries the name the host routes by.
func TestPlugin_ToolPrefix_FilterAndPrefetchUseServerNames(t *testing.T) {
	srv := newResourceMCPServer(t, nil)
	p := newTestPlugin(t)
	reqCtx := requestContext(srv.URL, `,"toolPrefix":"projet","toolFilter":["echo"],"prefetchTool":"echo"`)

	out, err := p.ListTools(context.Background(), &proto.ListToolsInput{Ctx: reqCtx})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(out.Tools) != 1 || out.Tools[0].GetName() != "projet_echo" {
		t.Fatalf("expected the filtered tool, prefixed, got %v", out.Tools)
	}
	if len(out.ConversationTools) != 1 || out.ConversationTools[0].GetTool().GetName() != "projet_echo" {
		t.Fatalf("expected the prefetch declared under the prefixed name, got %v", out.ConversationTools)
	}
}

func TestPlugin_ToolPrefix_InvalidIsAConfigurationError(t *testing.T) {
	srv, calls := newCountingMCPServer(t)
	p := newTestPlugin(t)
	reqCtx := requestContext(srv.URL, `,"toolPrefix":"mon projet"`)

	if _, err := p.ListTools(context.Background(), &proto.ListToolsInput{Ctx: reqCtx}); err == nil {
		t.Error("expected ListTools to fail on an invalid prefix")
	}
	if _, err := p.CallTool(context.Background(), &proto.CallToolInput{Ctx: reqCtx, Name: "mon projet_echo", ArgumentsJson: `{}`}); err == nil {
		t.Error("expected CallTool to fail on an invalid prefix")
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("expected no tools/call to reach the server, got %d", n)
	}
}

// TestPlugin_ToolPrefix_ConnectTool checks the OAuth connect tool carries the
// prefix too, so two OAuth nodes do not offer the model the same name.
func TestPlugin_ToolPrefix_ConnectTool(t *testing.T) {
	as := newFakeAuthServer(t)
	p, _, _ := newOAuthPlugin(t)
	reqCtx := oauthRequestContext(as.URL+"/mcp", "user-1")
	reqCtx.ConfigJson = strings.TrimSuffix(reqCtx.ConfigJson, "}") + `,"toolPrefix":"projet"}`

	connect := "projet_" + connectToolName
	if names := toolNames(t, p, reqCtx); len(names) != 1 || names[0] != connect {
		t.Fatalf("expected the prefixed connect tool, got %v", names)
	}
	out, err := p.CallTool(context.Background(), &proto.CallToolInput{Ctx: reqCtx, Name: connect, ArgumentsJson: "{}"})
	if err != nil || out.IsError || !strings.Contains(out.ResultText, "/profile/plugins/mcp-bridge/ui/connect?") {
		t.Fatalf("expected the connect link, got %+v %v", out, err)
	}
	out, err = p.CallTool(context.Background(), &proto.CallToolInput{Ctx: reqCtx, Name: connectToolName, ArgumentsJson: "{}"})
	if err != nil || !out.IsError {
		t.Fatalf("expected the unprefixed connect tool refused, got %+v %v", out, err)
	}
}

func TestUI_SaveConfig_ToolPrefix(t *testing.T) {
	hc := &savingHostClient{fakeHostClient: newFakeHostClient()}

	save := func(prefix string) *httptest.ResponseRecorder {
		form := url.Values{"endpoint": {"https://mcp.example.com/mcp"}, "tool_prefix": {prefix}}
		req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Xolo-Org-Id", "org-1")
		req = req.WithContext(pluginsdk.ContextWithPluginNameForTest(pluginsdk.ContextWithHostClientForTest(req.Context(), hc), "mcp-bridge"))
		rec := httptest.NewRecorder()
		handleSaveConfig(rec, req)
		return rec
	}

	if rec := save(" projet "); rec.Code != http.StatusFound {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	cfg, err := parseConfig(hc.saved)
	if err != nil || cfg.ToolPrefix != "projet" {
		t.Fatalf("expected the trimmed prefix saved, got %+v %v", cfg, err)
	}

	hc.saved = ""
	if rec := save("mon projet"); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected an invalid prefix refused, got %d", rec.Code)
	}
	if hc.saved != "" {
		t.Errorf("expected nothing saved, got %s", hc.saved)
	}
}

// savingHostClient records the configuration the UI saves.
type savingHostClient struct {
	*fakeHostClient
	saved string
}

func (c *savingHostClient) SaveConfig(_ context.Context, _, _, cfg string) error {
	c.saved = cfg
	return nil
}
