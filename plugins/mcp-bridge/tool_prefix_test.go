package main

import (
	"bytes"
	"context"
	"encoding/json"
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
	// The longest prefix leaves half of a tool name to the server's own name.
	longest := strings.Repeat("p", maxToolPrefixLength)
	if len(exposedToolName(longest, strings.Repeat("t", maxToolNameLength/2))) != maxToolNameLength {
		t.Fatalf("the longest prefix must leave %d characters to the server's name", maxToolNameLength/2)
	}
	if err := validateToolPrefix(longest); err != nil {
		t.Errorf("a prefix of %d characters: unexpected error %v", maxToolPrefixLength, err)
	}
	for _, invalid := range []string{"mon projet", "projet.x", "projet/x", "é", longest + "p"} {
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

// A stored prefix too long for the connect tool leaves it out: the request
// goes on without the node rather than failing at the provider.
func TestPlugin_ToolPrefix_ConnectToolTooLongLeftOut(t *testing.T) {
	as := newFakeAuthServer(t)
	p, _, _ := newOAuthPlugin(t)
	reqCtx := oauthRequestContext(as.URL+"/mcp", "user-1")
	prefix := strings.Repeat("p", maxToolNameLength-len(toolPrefixSeparator)-len(connectToolName)+1)
	reqCtx.ConfigJson = strings.TrimSuffix(reqCtx.ConfigJson, "}") + `,"toolPrefix":"` + prefix + `"}`

	if names := toolNames(t, p, reqCtx); len(names) != 0 {
		t.Fatalf("expected no tool, got %v", names)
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

	for _, invalid := range []string{"mon projet", strings.Repeat("p", maxToolPrefixLength+1)} {
		hc.saved = ""
		if rec := save(invalid); rec.Code != http.StatusBadRequest {
			t.Fatalf("%q: expected an invalid prefix refused, got %d", invalid, rec.Code)
		}
		if hc.saved != "" {
			t.Errorf("%q: expected nothing saved, got %s", invalid, hc.saved)
		}
	}
}

// The configuration schema bounds the prefix like the plugin does.
func TestToolPrefix_SchemaMaxLength(t *testing.T) {
	var schema struct {
		Properties map[string]struct {
			MaxLength int `json:"maxLength"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(configSchemaJSON), &schema); err != nil {
		t.Fatal(err)
	}
	if got := schema.Properties["toolPrefix"].MaxLength; got != maxToolPrefixLength {
		t.Errorf("schema maxLength %d, want %d", got, maxToolPrefixLength)
	}
}

func TestToolPrefix_Exposable(t *testing.T) {
	prefix := strings.Repeat("p", maxToolPrefixLength)
	fits := strings.Repeat("t", maxToolNameLength-len(prefix)-1)
	cases := []struct {
		prefix, name string
		want         bool
	}{
		// Without a prefix, the server's names are passed as they are.
		{"", strings.Repeat("t", maxToolNameLength+10), true},
		{prefix, fits, true},
		{prefix, fits + "t", false},
		{prefix, strings.Repeat("t", maxToolNameLength+1), false},
	}
	for _, tc := range cases {
		if got := exposableToolName(tc.prefix, tc.name); got != tc.want {
			t.Errorf("%q + %q (%d): got %v, want %v", tc.prefix, tc.name, len(exposedToolName(tc.prefix, tc.name)), got, tc.want)
		}
	}
}

// A tool whose prefixed name exceeds the providers' limit is left out; the
// node's other tools are still offered.
func TestPlugin_ToolPrefix_TooLongToolLeftOut(t *testing.T) {
	long := strings.Repeat("t", 40)
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "v1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "echoes text"}, echo)
	mcp.AddTool(server, &mcp.Tool{Name: long, Description: "a tool with a long name"}, echo)
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
	})

	p := newTestPlugin(t)
	prefix := strings.Repeat("p", maxToolPrefixLength)
	out, err := p.ListTools(context.Background(), &proto.ListToolsInput{Ctx: requestContext(srv.URL, `,"toolPrefix":"`+prefix+`"`)})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(out.Tools) != 1 || out.Tools[0].GetName() != prefix+"_echo" {
		var names []string
		for _, tool := range out.Tools {
			names = append(names, tool.GetName())
		}
		t.Fatalf("expected only the prefixed echo tool, got %v", names)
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

// A prefix stored longer than the bound, before it existed, keeps its node
// working: only the tools it makes too long are left out.
func TestPlugin_ToolPrefix_StoredTooLongStillServes(t *testing.T) {
	srv, _ := newCountingMCPServer(t)
	p := newTestPlugin(t)
	prefix := strings.Repeat("p", maxToolPrefixLength+9)
	if validateToolPrefix(prefix) == nil {
		t.Fatal("the prefix must be refused on save")
	}
	out, err := p.ListTools(context.Background(), &proto.ListToolsInput{Ctx: requestContext(srv.URL, `,"toolPrefix":"`+prefix+`"`)})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(out.Tools) != 1 || out.Tools[0].GetName() != prefix+"_echo" {
		t.Fatalf("expected the prefixed echo tool, got %v", out.Tools)
	}
}
