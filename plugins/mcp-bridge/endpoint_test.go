package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

func endpointRequestContext() *proto.RequestContext {
	return &proto.RequestContext{
		OrgId:       "org-1",
		UserId:      "user-1",
		TeamSlug:    "equipe",
		SessionId:   "session-1",
		HeadersJson: `{"X-Xolo-Project":"Mon-Orga/Mon-Projet"}`,
	}
}

func TestEndpoint_ParseErrors(t *testing.T) {
	for _, raw := range []string{
		"https://mcp.example.com/{{project}}",
		"https://mcp.example.com/{{user_id|upper}}",
		"https://mcp.example.com/{{user_id}",
		"https://mcp.example.com/{user_id}}",
		"https://mcp.example.com/{{header:}}",
		"https://mcp.example.com/{{header:X Project}}",
		"https://mcp.example.com/{{}}",
		// A brace left over, before, between or after the placeholders.
		"https://mcp.example.com/mcp/{{user_id}}}",
		"https://mcp.example.com/mcp/{{user_id}}/a{b",
		"https://mcp.example.com/a}/{{user_id}}",
		"https://mcp.example.com/{{{user_id}}}",
		"https://mcp.example.com/{{org_id}}{/{{user_id}}",
		"https://mcp.example.com/mcp}",
	} {
		if _, err := parseEndpointTemplate(raw); err == nil {
			t.Errorf("%s: expected a configuration error", raw)
		}
	}
}

func TestEndpoint_Resolve(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"https://mcp.example.com/mcp", "https://mcp.example.com/mcp"},
		{"https://mcp.example.com/{{org_id}}/{{user_id}}/mcp", "https://mcp.example.com/org-1/user-1/mcp"},
		{"https://mcp.example.com/{{ team_slug }}/{{session_id}}", "https://mcp.example.com/equipe/session-1"},
		// A value is one path segment: its "/" is escaped, never a new segment.
		{"https://mcp.example.com/{{header:X-Xolo-Project}}", "https://mcp.example.com/Mon-Orga%2FMon-Projet"},
		// The header name is case-insensitive, like HTTP.
		{"https://mcp.example.com/{{header:x-xolo-project | slug}}", "https://mcp.example.com/mon-orga-mon-projet"},
	}
	for _, c := range cases {
		tpl, err := parseEndpointTemplate(c.raw)
		if err != nil {
			t.Fatalf("%s: %v", c.raw, err)
		}
		got, missing := tpl.resolve(endpointRequestContext())
		if missing != "" || got != c.want {
			t.Errorf("%s: got %q, missing %q; want %q", c.raw, got, missing, c.want)
		}
	}
}

// TestEndpoint_ValueCannotAddParameters checks a client-supplied value stays
// one value wherever the variable sits: it adds no path segment, no query
// parameter, no fragment and no user info.
func TestEndpoint_ValueCannotAddParameters(t *testing.T) {
	tpl, err := parseEndpointTemplate("https://mcp.example.com/mcp/{{header:X-Xolo-Project}}?project={{header:X-Xolo-Project}}")
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"a&admin=1", "a/../b", "a#frag", "x@evil.example:1", "a b+c", "été"} {
		reqCtx := endpointRequestContext()
		data, _ := json.Marshal(map[string]string{"X-Xolo-Project": value})
		reqCtx.HeadersJson = string(data)
		resolved, missing := tpl.resolve(reqCtx)
		if missing != "" {
			t.Fatalf("%q: not resolved", value)
		}
		u, err := url.Parse(resolved)
		if err != nil {
			t.Fatalf("%q: %v", value, err)
		}
		if u.Host != "mcp.example.com" || u.User != nil || u.Fragment != "" {
			t.Errorf("%q: authority or fragment changed: %s", value, resolved)
		}
		if q := u.Query(); len(q) != 1 || q.Get("project") != value {
			t.Errorf("%q: query changed: %v", value, q)
		}
		if segment := strings.TrimPrefix(u.EscapedPath(), "/mcp/"); strings.Contains(segment, "/") {
			t.Errorf("%q: value added a path segment: %s", value, resolved)
		}
		if seg, _ := url.PathUnescape(strings.TrimPrefix(u.EscapedPath(), "/mcp/")); seg != value {
			t.Errorf("%q: path value changed: %q", value, seg)
		}
	}
}

func TestEndpoint_MissingValueNotApplicable(t *testing.T) {
	reqCtx := endpointRequestContext()
	reqCtx.TeamSlug = ""
	reqCtx.HeadersJson = `{"X-Xolo-Project":"///"}`
	for _, raw := range []string{
		"https://mcp.example.com/{{team_slug}}",
		"https://mcp.example.com/{{header:X-Other}}",
		// A value the filter empties has no value either.
		"https://mcp.example.com/{{header:X-Xolo-Project|slug}}",
	} {
		tpl, err := parseEndpointTemplate(raw)
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		got, missing := tpl.resolve(reqCtx)
		if missing == "" {
			t.Errorf("%s: expected not applicable, got %q", raw, got)
		}
	}
}

func TestEndpoint_Slugify(t *testing.T) {
	cases := map[string]string{
		"Mon-Orga/Mon-Projet": "mon-orga-mon-projet",
		"  Équipe  Données ":  "equipe-donnees",
		"a__b--c":             "a-b-c",
		"///":                 "",
	}
	for in, want := range cases {
		if got := slugify(in); got != want {
			t.Errorf("slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

// newProjectMCPServer serves one MCP server per "/mcp/{project}" path and
// records the paths it was asked for.
func newProjectMCPServer(t *testing.T) (*httptest.Server, func() map[string]int) {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "v1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "echoes text"}, echo)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)

	var mu sync.Mutex
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.EscapedPath()]++
		mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
	})
	return srv, func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		out := map[string]int{}
		for k, v := range hits {
			out[k] = v
		}
		return out
	}
}

// TestPlugin_EndpointPerRequest checks one node reaches the destination each
// request names, and offers nothing when the request names none.
func TestPlugin_EndpointPerRequest(t *testing.T) {
	srv, hits := newProjectMCPServer(t)
	p := newTestPlugin(t)

	reqCtx := func(project string) *proto.RequestContext {
		rc := requestContext(srv.URL+"/mcp/{{org_id}}/{{header:X-Xolo-Project|slug}}", `,"prefetchTool":"echo","resources":["file:///x"]`)
		if project != "" {
			rc.HeadersJson = `{"X-Xolo-Project":"` + project + `"}`
		}
		return rc
	}

	for _, project := range []string{"Orga/Alpha", "Orga/Beta"} {
		out, err := p.ListTools(context.Background(), &proto.ListToolsInput{Ctx: reqCtx(project)})
		if err != nil || len(out.Tools) != 1 {
			t.Fatalf("%s: ListTools: %v %v", project, out, err)
		}
		res, err := p.CallTool(context.Background(), &proto.CallToolInput{Ctx: reqCtx(project), Name: "echo", ArgumentsJson: `{"text":"hi"}`})
		if err != nil || res.IsError {
			t.Fatalf("%s: CallTool: %+v %v", project, res, err)
		}
	}
	got := hits()
	if got["/mcp/org-1/orga-alpha"] == 0 || got["/mcp/org-1/orga-beta"] == 0 {
		t.Fatalf("expected both destinations reached, got %v", got)
	}

	before := hits()
	out, err := p.ListTools(context.Background(), &proto.ListToolsInput{Ctx: reqCtx("")})
	if err != nil {
		t.Fatalf("ListTools without the header: %v", err)
	}
	if len(out.Tools) != 0 || len(out.ConversationTools) != 0 || len(out.ConversationValues) != 0 {
		t.Errorf("expected nothing offered without a destination, got %v", out)
	}
	res, err := p.CallTool(context.Background(), &proto.CallToolInput{Ctx: reqCtx(""), Name: "echo", ArgumentsJson: `{}`})
	if err != nil || !res.IsError {
		t.Errorf("expected a call without a destination refused, got %+v %v", res, err)
	}
	if after := hits(); len(after) != len(before) || after["/mcp/org-1/orga-alpha"] != before["/mcp/org-1/orga-alpha"] || after["/mcp/org-1/orga-beta"] != before["/mcp/org-1/orga-beta"] {
		t.Errorf("expected no server contacted without a destination, before %v after %v", before, after)
	}
}

// TestPlugin_EndpointKeysThePool checks one conversation on two destinations
// holds two sessions: a pooled session is never reused for another server.
func TestPlugin_EndpointKeysThePool(t *testing.T) {
	srv, _ := newProjectMCPServer(t)
	p := newTestPlugin(t)
	for _, project := range []string{"alpha", "beta"} {
		rc := requestContext(srv.URL+"/mcp/{{user_id}}/{{header:X-Xolo-Project}}", "")
		rc.HeadersJson = `{"X-Xolo-Project":"` + project + `"}`
		if _, err := p.ListTools(context.Background(), &proto.ListToolsInput{Ctx: rc}); err != nil {
			t.Fatalf("%s: %v", project, err)
		}
	}
	p.mu.Lock()
	n := len(p.sessions)
	p.mu.Unlock()
	if n != 2 {
		t.Errorf("expected one pooled session per destination, got %d", n)
	}
}

func TestPlugin_InvalidEndpointIsAConfigurationError(t *testing.T) {
	p := newTestPlugin(t)
	for _, endpoint := range []string{"https://mcp.example.com/{{project}}", "ftp://mcp.example.com/{{user_id}}"} {
		if _, err := p.ListTools(context.Background(), &proto.ListToolsInput{Ctx: requestContext(endpoint, "")}); err == nil {
			t.Errorf("%s: expected an error", endpoint)
		}
	}
}

// TestOAuth_TokenPerEndpoint checks a user keeps one authorization per
// destination of a node: authorizing a second one does not revoke the first.
func TestOAuth_TokenPerEndpoint(t *testing.T) {
	hc := newFakeHostClient()
	c := newOAuthClient()
	for _, endpoint := range []string{"https://mcp.example.com/alpha", "https://mcp.example.com/beta"} {
		token := &oauthToken{Endpoint: endpoint, AccessToken: "token-" + endpoint, Expiry: time.Now().Add(time.Hour)}
		if err := saveToken(t.Context(), hc, "mcp-bridge", "node-1", "user-1", token); err != nil {
			t.Fatal(err)
		}
	}
	for _, endpoint := range []string{"https://mcp.example.com/alpha", "https://mcp.example.com/beta"} {
		got, err := c.accessToken(t.Context(), hc, "mcp-bridge", "node-1", "user-1", endpoint)
		if err != nil || got != "token-"+endpoint {
			t.Errorf("%s: got %q, %v", endpoint, got, err)
		}
	}
}

// TestOAuth_LegacyTokenMoved checks a token stored before the key named its
// endpoint still works, and is moved to its current key.
func TestOAuth_LegacyTokenMoved(t *testing.T) {
	hc := newFakeHostClient()
	c := newOAuthClient()
	endpoint := "https://mcp.example.com/mcp"
	data, _ := json.Marshal(&oauthToken{Endpoint: endpoint, AccessToken: "legacy", Expiry: time.Now().Add(time.Hour)})
	if err := hc.SetSecret(t.Context(), "~:user-1", "mcp-bridge", "node-1", legacyOAuthSecretKey("user-1"), string(data)); err != nil {
		t.Fatal(err)
	}

	// A token obtained for another server is not taken.
	if _, err := c.accessToken(t.Context(), hc, "mcp-bridge", "node-1", "user-1", "https://other.example.com/mcp"); err == nil {
		t.Fatal("expected the legacy token refused for another endpoint")
	}

	got, err := c.accessToken(t.Context(), hc, "mcp-bridge", "node-1", "user-1", endpoint)
	if err != nil || got != "legacy" {
		t.Fatalf("expected the legacy token, got %q %v", got, err)
	}
	if _, found, _ := hc.GetSecret(t.Context(), "~:user-1", "mcp-bridge", "node-1", oauthSecretKey("user-1", endpoint)); !found {
		t.Error("expected the token moved to its current key")
	}
	if _, found, _ := hc.GetSecret(t.Context(), "~:user-1", "mcp-bridge", "node-1", legacyOAuthSecretKey("user-1")); found {
		t.Error("expected the legacy key removed")
	}
}

func TestUI_SaveConfig_InvalidEndpoint(t *testing.T) {
	hc := &savingHostClient{fakeHostClient: newFakeHostClient()}
	form := url.Values{"endpoint": {"https://mcp.example.com/{{project}}"}}
	req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Xolo-Org-Id", "org-1")
	req = req.WithContext(pluginsdk.ContextWithPluginNameForTest(pluginsdk.ContextWithHostClientForTest(req.Context(), hc), "mcp-bridge"))
	rec := httptest.NewRecorder()
	handleSaveConfig(rec, req)
	if rec.Code != http.StatusBadRequest || hc.saved != "" {
		t.Fatalf("expected an unknown variable refused, got %d (saved %q)", rec.Code, hc.saved)
	}
}

func TestEndpoint_VariablesOnlyInPath(t *testing.T) {
	cases := []struct {
		raw string
		ok  bool
	}{
		{"https://m.example.com/mcp", true},
		{"https://m.example.com/{{header:X-Xolo-Project|slug}}", true},
		{"https://m.example.com:8443/mcp/{{org_id}}/{{session_id}}", true},
		{"http://127.0.0.1:9000/{{user_id}}", true},
		{"https://m.example.com/mcp?project={{header:X-Xolo-Project}}", true},
		// The client, or the request, would pick the server.
		{"https://{{header:X-Host}}/mcp", false},
		{"https://{{org_id}}.m.example.com/mcp", false},
		{"https://m.example.com:{{header:X-Port}}/mcp", false},
		{"https://m.example.com.{{header:X-Zone}}/mcp", false},
		{"https://{{user_id}}@m.example.com/mcp", false},
		{"{{header:X-Url}}", false},
		{"https:///{{org_id}}", false},
		{"ftp://m.example.com/{{org_id}}", false},
	}
	for _, c := range cases {
		_, err := parseEndpointTemplate(c.raw)
		if (err == nil) != c.ok {
			t.Errorf("%s: got %v, want ok=%v", c.raw, err, c.ok)
		}
	}
}

// TestPlugin_HostVariableRefusedAtRuntime checks a configuration saved before
// the check, or by another path, cannot let a request pick the server: the node
// fails as misconfigured and contacts no server.
func TestPlugin_HostVariableRefusedAtRuntime(t *testing.T) {
	srv, hits := newProjectMCPServer(t)
	p := newTestPlugin(t)
	rc := requestContext("http://{{header:X-Host}}/mcp", "")
	rc.HeadersJson = `{"X-Host":"` + strings.TrimPrefix(srv.URL, "http://") + `"}`
	if _, err := p.ListTools(context.Background(), &proto.ListToolsInput{Ctx: rc}); err == nil {
		t.Error("expected ListTools to fail on a variable in the host")
	}
	if _, err := p.CallTool(context.Background(), &proto.CallToolInput{Ctx: rc, Name: "echo", ArgumentsJson: `{}`}); err == nil {
		t.Error("expected CallTool to fail on a variable in the host")
	}
	if got := hits(); len(got) != 0 {
		t.Errorf("expected no server contacted, got %v", got)
	}
}

func TestUI_SaveConfig_EndpointHostVariable(t *testing.T) {
	save := func(endpoint, authMode string) (int, string) {
		hc := &savingHostClient{fakeHostClient: newFakeHostClient()}
		form := url.Values{"endpoint": {endpoint}, "auth_mode": {authMode}}
		req := httptest.NewRequest(http.MethodPost, "/api/config", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Xolo-Org-Id", "org-1")
		req = req.WithContext(pluginsdk.ContextWithPluginNameForTest(pluginsdk.ContextWithHostClientForTest(req.Context(), hc), "mcp-bridge"))
		rec := httptest.NewRecorder()
		handleSaveConfig(rec, req)
		return rec.Code, hc.saved
	}

	for _, mode := range []string{"static", "oauth"} {
		if code, saved := save("https://{{header:X-Host}}/mcp", mode); code != http.StatusBadRequest || saved != "" {
			t.Errorf("%s: expected a variable in the host refused, got %d (saved %q)", mode, code, saved)
		}
		if code, _ := save("https://m.example.com/{{header:X-Xolo-Project|slug}}", mode); code != http.StatusFound {
			t.Errorf("%s: expected a variable in the path accepted, got %d", mode, code)
		}
	}
}

// TestPlugin_NotApplicableIsLogged checks an administrator can find out why a
// node offers nothing: the placeholder with no value is logged at debug level,
// and the values of the request are not.
func TestPlugin_NotApplicableIsLogged(t *testing.T) {
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	srv, _ := newProjectMCPServer(t)
	p := newTestPlugin(t)
	rc := requestContext(srv.URL+"/mcp/{{org_id}}/{{header:X-Xolo-Project|slug}}", "")
	if _, err := p.ListTools(context.Background(), &proto.ListToolsInput{Ctx: rc}); err != nil {
		t.Fatalf("ListTools: %v", err)
	}

	logged := buf.String()
	if !strings.Contains(logged, `"level":"DEBUG"`) || !strings.Contains(logged, `"variable":"{{header:X-Xolo-Project|slug}}"`) || !strings.Contains(logged, `"node_id":"node-1"`) {
		t.Errorf("expected the missing placeholder logged at debug level, got %s", logged)
	}
	if strings.Contains(logged, "org-1") {
		t.Errorf("expected no request value in the log, got %s", logged)
	}
}

func countEntries(m *sync.Map) int {
	n := 0
	m.Range(func(any, any) bool { n++; return true })
	return n
}

// TestPlugin_EndpointParsedOnce checks the endpoint and the prefix of a node are
// parsed on first use, then reused by the following requests, and parsed again
// once the node is saved with another value, which replaces the node's entry.
func TestPlugin_EndpointParsedOnce(t *testing.T) {
	srv, _ := newProjectMCPServer(t)
	p := newTestPlugin(t)
	raw := srv.URL + "/mcp/{{org_id}}/{{header:X-Xolo-Project}}"
	for range 3 {
		rc := requestContext(raw, `,"toolPrefix":"projet"`)
		rc.HeadersJson = `{"X-Xolo-Project":"alpha"}`
		if _, err := p.ListTools(context.Background(), &proto.ListToolsInput{Ctx: rc}); err != nil {
			t.Fatalf("ListTools: %v", err)
		}
	}
	if n := countEntries(&p.templates); n != 1 {
		t.Errorf("expected one parsed endpoint for repeated requests, got %d", n)
	}
	if n := countEntries(&p.prefixes); n != 1 {
		t.Errorf("expected one validated prefix for repeated requests, got %d", n)
	}

	first, err := p.endpointTemplate("node-1", raw)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := p.endpointTemplate("node-1", raw); again != first {
		t.Error("expected the parsed endpoint reused")
	}
	edited, err := p.endpointTemplate("node-1", raw+"/v2")
	if err != nil {
		t.Fatal(err)
	}
	if edited == first {
		t.Error("expected an edited endpoint parsed again")
	}
	if again, _ := p.endpointTemplate("node-1", raw+"/v2"); again != edited {
		t.Error("expected the edited endpoint reused")
	}
	if err := p.checkToolPrefix("node-1", "autre"); err != nil {
		t.Fatal(err)
	}
	if n, m := countEntries(&p.templates), countEntries(&p.prefixes); n != 1 || m != 1 {
		t.Errorf("expected an edit to replace the node's entry, got %d templates and %d prefixes", n, m)
	}
	if other, _ := p.endpointTemplate("node-2", raw); other == first || other == edited {
		t.Error("expected each node to hold its own entry")
	}
}

// TestPlugin_InvalidConfigNotCached checks a configuration error is reported
// on every request, not remembered as valid.
func TestPlugin_InvalidConfigNotCached(t *testing.T) {
	p := newTestPlugin(t)
	for range 2 {
		if _, err := p.endpointTemplate("node-1", "https://{{header:X-Host}}/mcp"); err == nil {
			t.Fatal("expected a variable in the host refused")
		}
		if err := p.checkToolPrefix("node-1", "pro jet"); err == nil {
			t.Fatal("expected an invalid prefix refused")
		}
	}
	if n, m := countEntries(&p.templates), countEntries(&p.prefixes); n != 0 || m != 0 {
		t.Errorf("expected no error cached, got %d templates and %d prefixes", n, m)
	}
}
