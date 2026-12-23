package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// fakeAuthServer is an MCP server protected by its own OAuth authorization
// server: dynamic registration, PKCE, refresh tokens rotated on use and
// revoked with the whole authorization when replayed.
type fakeAuthServer struct {
	*httptest.Server

	mu       sync.Mutex
	codes    map[string]string // code -> PKCE challenge
	access   map[string]bool
	refresh  map[string]bool
	used     map[string]bool
	revoked  bool
	counter  int
	lastAuth string
}

func newFakeAuthServer(t *testing.T) *fakeAuthServer {
	t.Helper()
	s := &fakeAuthServer{codes: map[string]string{}, access: map[string]bool{}, refresh: map[string]bool{}, used: map[string]bool{}}

	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "v1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "echoes text"}, echo)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)

	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		s.mu.Lock()
		valid := s.access[token] && !s.revoked
		s.lastAuth = token
		s.mu.Unlock()
		if !valid {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.URL+`/.well-known/oauth-protected-resource/mcp"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"resource": s.URL + "/mcp", "authorization_servers": []string{s.URL}})
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"issuer":                           s.URL,
			"authorization_endpoint":           s.URL + "/authorize",
			"token_endpoint":                   s.URL + "/token",
			"registration_endpoint":            s.URL + "/register",
			"response_types_supported":         []string{"code"},
			"code_challenge_methods_supported": []string{"S256"},
		})
	})
	mux.HandleFunc("POST /register", func(w http.ResponseWriter, r *http.Request) {
		var metadata map[string]any
		json.NewDecoder(r.Body).Decode(&metadata)
		metadata["client_id"] = "client-1"
		w.WriteHeader(http.StatusCreated)
		writeJSON(w, metadata)
	})
	// The user is deemed to consent at once.
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("resource") != s.URL+"/mcp" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.counter++
		code := fmt.Sprintf("code-%d", s.counter)
		s.codes[code] = q.Get("code_challenge")
		s.mu.Unlock()
		redirect, _ := url.Parse(q.Get("redirect_uri"))
		redirect.RawQuery = url.Values{"code": {code}, "state": {q.Get("state")}}.Encode()
		http.Redirect(w, r, redirect.String(), http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		s.mu.Lock()
		defer s.mu.Unlock()
		switch r.FormValue("grant_type") {
		case "authorization_code":
			challenge, ok := s.codes[r.FormValue("code")]
			delete(s.codes, r.FormValue("code"))
			sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
			if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
		case "refresh_token":
			token := r.FormValue("refresh_token")
			if s.used[token] {
				s.revoked = true
			}
			if !s.refresh[token] || s.revoked {
				http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
				return
			}
			delete(s.refresh, token)
			s.used[token] = true
		default:
			http.Error(w, `{"error":"unsupported_grant_type"}`, http.StatusBadRequest)
			return
		}
		s.counter++
		access, refresh := fmt.Sprintf("access-%d", s.counter), fmt.Sprintf("refresh-%d", s.counter)
		s.access[access], s.refresh[refresh] = true, true
		w.Header().Set("Content-Type", "application/json")
		writeJSON(w, map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": 3600, "refresh_token": refresh})
	})

	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// uiRequest runs a request through the plugin UI as the Xolo proxy would.
func uiRequest(t *testing.T, ui http.Handler, method, target, userID string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	req := httptest.NewRequest(method, target, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("X-Xolo-Org-Id", "~:"+userID)
	req.Header.Set("X-Xolo-User-Id", userID)
	req.Header.Set("X-Xolo-Plugin-Base-Path", "/profile/plugins/mcp-bridge/ui/")
	req.Header.Set("X-Xolo-Public-Base-URL", "https://xolo.example.net")
	rec := httptest.NewRecorder()
	ui.ServeHTTP(rec, req)
	return rec
}

// offerLink calls the connect tool as the user and returns the connect page
// path it gives, relative to the plugin UI.
func offerLink(t *testing.T, p *Plugin, userID, nodeID, endpoint string) string {
	t.Helper()
	reqCtx := oauthRequestContext(endpoint, userID)
	reqCtx.NodeId = nodeID
	out, err := p.CallTool(context.Background(), &proto.CallToolInput{Ctx: reqCtx, Name: connectToolName, ArgumentsJson: "{}"})
	if err != nil || out.IsError {
		t.Fatalf("connect tool: %+v %v", out, err)
	}
	const prefix = "https://xolo.example.net/profile/plugins/mcp-bridge/ui"
	i := strings.Index(out.ResultText, prefix)
	if i < 0 {
		t.Fatalf("no connect link in %q", out.ResultText)
	}
	link := out.ResultText[i+len(prefix):]
	if strings.Contains(link, "endpoint") {
		t.Fatalf("the connect link must not carry the endpoint: %s", link)
	}
	return link
}

// authorize runs the whole authorization of the user through the plugin UI.
func authorize(t *testing.T, p *Plugin, ui http.Handler, userID, nodeID, endpoint string) {
	t.Helper()
	callback := authorizeUntilCallback(t, p, ui, userID, nodeID, endpoint)
	if rec := uiRequest(t, ui, http.MethodGet, callback, userID, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "désormais") {
		t.Fatalf("callback: %d %s", rec.Code, rec.Body.String())
	}
}

// authorizeUntilCallback runs the authorization of the user up to the
// authorization server's redirect, and returns the callback path it gives,
// relative to the plugin UI.
func authorizeUntilCallback(t *testing.T, p *Plugin, ui http.Handler, userID, nodeID, endpoint string) string {
	t.Helper()

	connect := offerLink(t, p, userID, nodeID, endpoint)
	if rec := uiRequest(t, ui, http.MethodGet, connect, userID, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Autoriser") {
		t.Fatalf("connect page: %d %s", rec.Code, rec.Body.String())
	}

	rec := uiRequest(t, ui, http.MethodPost, "/connect", userID, url.Values{"nodeId": {nodeID}, "endpoint": {endpoint}})
	if rec.Code != http.StatusFound {
		t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
	}
	authURL := rec.Header().Get("Location")

	res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get(authURL)
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	res.Body.Close()
	callback, _ := url.Parse(res.Header.Get("Location"))
	if !strings.HasPrefix(callback.String(), "https://xolo.example.net/profile/plugins/mcp-bridge/ui/callback?") {
		t.Fatalf("unexpected redirect uri %s", callback)
	}
	return "/callback?" + callback.RawQuery
}

func newOAuthPlugin(t *testing.T) (*Plugin, http.Handler, *fakeHostClient) {
	t.Helper()
	hc := newFakeHostClient()
	p := &Plugin{}
	// The plugin keeps an MCP session per conversation open between requests:
	// it has to close them, or the fake server's teardown waits on the stream.
	t.Cleanup(p.Close)
	p.SetHostClient(hc)
	p.oauthClient().host = func(context.Context) (pluginsdk.HostClient, string) { return hc, "mcp-bridge" }
	return p, newUIHandler(p.oauthClient()), hc
}

func oauthRequestContext(endpoint, userID string) *proto.RequestContext {
	return &proto.RequestContext{
		OrgId:         "org-1",
		SecretScopeId: "org-1",
		NodeId:        "node-1",
		UserId:        userID,
		ConfigJson:    `{"endpoint":"` + endpoint + `","authMode":"oauth","publicBaseURL":"https://xolo.example.net"}`,
	}
}

func toolNames(t *testing.T, p *Plugin, reqCtx *proto.RequestContext) []string {
	t.Helper()
	out, err := p.ListTools(context.Background(), &proto.ListToolsInput{Ctx: reqCtx})
	if err != nil {
		t.Fatalf("ListTools: %+v", err)
	}
	var names []string
	for _, tool := range out.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestPlugin_OAuth_ConnectThenCall(t *testing.T) {
	as := newFakeAuthServer(t)
	endpoint := as.URL + "/mcp"
	p, ui, hc := newOAuthPlugin(t)
	reqCtx := oauthRequestContext(endpoint, "user-1")

	if names := toolNames(t, p, reqCtx); len(names) != 1 || names[0] != connectToolName {
		t.Fatalf("expected the connect tool only before authorizing, got %v", names)
	}
	out, err := p.CallTool(context.Background(), &proto.CallToolInput{Ctx: reqCtx, Name: connectToolName, ArgumentsJson: "{}"})
	if err != nil || out.IsError || !strings.Contains(out.ResultText, "https://xolo.example.net/profile/plugins/mcp-bridge/ui/connect?") {
		t.Fatalf("expected the connect link, got %+v %v", out, err)
	}
	if out, _ := p.CallTool(context.Background(), &proto.CallToolInput{Ctx: reqCtx, Name: "echo", ArgumentsJson: `{"text":"hi"}`}); !out.IsError {
		t.Error("expected a tool call before authorizing to fail")
	}

	authorize(t, p, ui, "user-1", "node-1", endpoint)
	if _, found, _ := hc.GetSecret(t.Context(), "~:user-1", "mcp-bridge", "node-1", oauthSecretKey("user-1", endpoint)); !found {
		t.Fatal("authorization must belong to the personal profile")
	}
	if _, found, _ := hc.GetSecret(t.Context(), "org-1", "mcp-bridge", "node-1", oauthSecretKey("user-1", endpoint)); found {
		t.Fatal("authorization leaked into organization scope")
	}
	reqCtx.OrgId, reqCtx.SecretScopeId = "org-2", "org-2"

	if names := toolNames(t, p, reqCtx); len(names) != 1 || names[0] != "echo" {
		t.Fatalf("expected the server tools once authorized, got %v", names)
	}
	out, err = p.CallTool(context.Background(), &proto.CallToolInput{Ctx: reqCtx, Name: "echo", ArgumentsJson: `{"text":"hi"}`})
	if err != nil || out.IsError || out.ResultText != "echo: hi" {
		t.Fatalf("CallTool: %+v %v", out, err)
	}

	// Another user of the same node has not authorized anything.
	if names := toolNames(t, p, oauthRequestContext(endpoint, "user-2")); len(names) != 1 || names[0] != connectToolName {
		t.Errorf("expected the connect tool for another user, got %v", names)
	}
	// A token is never sent to another server than the one it was obtained for.
	if names := toolNames(t, p, oauthRequestContext(as.URL+"/other", "user-1")); len(names) != 1 || names[0] != connectToolName {
		t.Errorf("expected the connect tool for another endpoint, got %v", names)
	}
}

func TestPlugin_OAuth_RefreshRotatesTheToken(t *testing.T) {
	as := newFakeAuthServer(t)
	endpoint := as.URL + "/mcp"
	p, ui, hc := newOAuthPlugin(t)
	reqCtx := oauthRequestContext(endpoint, "user-1")
	authorize(t, p, ui, "user-1", "node-1", endpoint)

	expire := func() {
		var token oauthToken
		json.Unmarshal([]byte(hc.secrets[[4]string{"~:user-1", "mcp-bridge", "node-1", oauthSecretKey("user-1", endpoint)}]), &token)
		token.Expiry = time.Now().Add(-time.Minute)
		data, _ := json.Marshal(token)
		hc.secrets[[4]string{"~:user-1", "mcp-bridge", "node-1", oauthSecretKey("user-1", endpoint)}] = string(data)
	}

	// Two refreshes in a row: the second one must present the rotated
	// refresh token, or the server revokes the authorization.
	for i := range 2 {
		reqCtx.OrgId, reqCtx.SecretScopeId = fmt.Sprintf("org-%d", i), fmt.Sprintf("org-%d", i)
		expire()
		if names := toolNames(t, p, reqCtx); len(names) != 1 || names[0] != "echo" {
			t.Fatalf("refresh %d: expected the server tools, got %v", i, names)
		}
	}
	as.mu.Lock()
	revoked := as.revoked
	as.mu.Unlock()
	if revoked {
		t.Fatal("a refresh token was replayed")
	}

	// Once the authorization is revoked, the user is asked to authorize again.
	as.mu.Lock()
	as.revoked = true
	as.mu.Unlock()
	expire()
	if names := toolNames(t, p, reqCtx); len(names) != 1 || names[0] != connectToolName {
		t.Errorf("expected the connect tool after a revocation, got %v", names)
	}
}

func TestPlugin_OAuth_CallbackOfAnotherUserIsRejected(t *testing.T) {
	as := newFakeAuthServer(t)
	endpoint := as.URL + "/mcp"
	p, ui, hc := newOAuthPlugin(t)
	offerLink(t, p, "user-1", "node-1", endpoint)
	offered := len(hc.secrets)

	rec := uiRequest(t, ui, http.MethodPost, "/connect", "user-1", url.Values{"nodeId": {"node-1"}, "endpoint": {endpoint}})
	res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get(rec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	res.Body.Close()
	callback, _ := url.Parse(res.Header.Get("Location"))

	if rec := uiRequest(t, ui, http.MethodGet, "/callback?"+callback.RawQuery, "user-2", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("expected the callback of another user to be rejected, got %d", rec.Code)
	}
	if len(hc.secrets) != offered {
		t.Errorf("expected no token to be stored, got %v", hc.secrets)
	}
	// The request is consumed: the legitimate user cannot replay it either.
	if rec := uiRequest(t, ui, http.MethodGet, "/callback?"+callback.RawQuery, "user-1", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("expected a consumed request to be rejected, got %d", rec.Code)
	}
}

func TestPlugin_OAuth_ConnectRejectsInvalidLinks(t *testing.T) {
	_, ui, _ := newOAuthPlugin(t)
	for _, target := range []string{"/connect?nodeId=node-1&endpoint=javascript:alert(1)", "/connect?endpoint=https://example.net/mcp", "/connect?nodeId=node-1"} {
		if rec := uiRequest(t, ui, http.MethodGet, target, "user-1", nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d", target, rec.Code)
		}
	}
}

// The connect page never reaches a server named by the request: only the
// endpoint of the node the user was offered to authorize.
func TestPlugin_OAuth_ConnectIgnoresRequestEndpoint(t *testing.T) {
	as := newFakeAuthServer(t)
	endpoint := as.URL + "/mcp"

	var hits sync.Map
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Store(r.URL.Path, true)
		http.NotFound(w, r)
	}))
	t.Cleanup(target.Close)
	forged := target.URL + "/internal"

	p, ui, hc := newOAuthPlugin(t)

	// No link was ever offered for the node: refused, nothing reached.
	if rec := uiRequest(t, ui, http.MethodPost, "/connect", "user-1", url.Values{"nodeId": {"node-1"}, "endpoint": {forged}}); rec.Code != http.StatusBadRequest {
		t.Errorf("expected a node never offered to be rejected, got %d", rec.Code)
	}

	// Once offered, a forged endpoint is ignored: the configured one is used.
	offerLink(t, p, "user-1", "node-1", endpoint)
	rec := uiRequest(t, ui, http.MethodGet, "/connect?"+url.Values{"nodeId": {"node-1"}, "endpoint": {forged}}.Encode(), "user-1", nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), target.URL) || !strings.Contains(rec.Body.String(), endpoint) {
		t.Fatalf("connect page: %d %s", rec.Code, rec.Body.String())
	}
	// A forged endpoint posted is never a target: it only differs from the
	// offer, so the page asks to confirm the offered server again.
	rec = uiRequest(t, ui, http.MethodPost, "/connect", "user-1", url.Values{"nodeId": {"node-1"}, "endpoint": {forged}})
	if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), target.URL) || !strings.Contains(rec.Body.String(), endpoint) {
		t.Fatalf("start with a forged endpoint: %d %s", rec.Code, rec.Body.String())
	}
	rec = uiRequest(t, ui, http.MethodPost, "/connect", "user-1", url.Values{"nodeId": {"node-1"}, "endpoint": {endpoint}})
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), as.URL+"/authorize?") {
		t.Fatalf("start: %d %s", rec.Code, rec.Header().Get("Location"))
	}

	// Another user cannot use the link offered to the first one.
	if rec := uiRequest(t, ui, http.MethodPost, "/connect", "user-2", url.Values{"nodeId": {"node-1"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("expected another user to be rejected, got %d", rec.Code)
	}

	hits.Range(func(path, _ any) bool {
		t.Errorf("the forged endpoint was reached: %v", path)
		return true
	})
	if _, found, _ := hc.GetSecret(t.Context(), "~:user-2", "mcp-bridge", "node-1", oauthEndpointKey("user-2")); found {
		t.Error("no endpoint must be recorded for a user never offered the link")
	}
}

func TestPlugin_OAuth_NoLegacyScopeFallback(t *testing.T) {
	p, _, hc := newOAuthPlugin(t)
	endpoint := "https://mcp.example.test/mcp"
	token := &oauthToken{Endpoint: endpoint, AccessToken: "legacy", Expiry: time.Now().Add(time.Hour)}
	data, err := json.Marshal(token)
	if err != nil {
		t.Fatal(err)
	}
	if err := hc.SetSecret(t.Context(), "org-1", "mcp-bridge", "node-1", oauthSecretKey("user-1", endpoint), string(data)); err != nil {
		t.Fatal(err)
	}
	if names := toolNames(t, p, oauthRequestContext(endpoint, "user-1")); len(names) != 1 || names[0] != connectToolName {
		t.Fatalf("unexpected legacy token fallback: %v", names)
	}
}

func TestPlugin_OAuth_ConcurrentRefresh(t *testing.T) {
	as := newFakeAuthServer(t)
	endpoint := as.URL + "/mcp"
	p, ui, hc := newOAuthPlugin(t)
	authorize(t, p, ui, "user-1", "node-1", endpoint)
	raw, found, err := hc.GetSecret(t.Context(), "~:user-1", "mcp-bridge", "node-1", oauthSecretKey("user-1", endpoint))
	if err != nil || !found {
		t.Fatalf("token not found: %v", err)
	}
	var token oauthToken
	if err := json.Unmarshal([]byte(raw), &token); err != nil {
		t.Fatal(err)
	}
	token.Expiry = time.Now().Add(-time.Minute)
	if err := saveToken(t.Context(), hc, "mcp-bridge", "node-1", "user-1", &token); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			_, err := p.oauthClient().accessToken(t.Context(), hc, "mcp-bridge", "node-1", "user-1", endpoint)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	if as.revoked || len(as.used) != 1 {
		t.Fatalf("refresh must rotate exactly once, rotations=%d revoked=%v", len(as.used), as.revoked)
	}
}

// An offer expires, and is consumed by the authorization it led to: a link
// cannot outlive the node configuration it was given for.
func TestPlugin_OAuth_ConnectOfferLifecycle(t *testing.T) {
	as := newFakeAuthServer(t)
	endpoint := as.URL + "/mcp"
	p, ui, hc := newOAuthPlugin(t)
	key := [4]string{"~:user-1", "mcp-bridge", "node-1", oauthEndpointKey("user-1")}

	// A fresh offer of the same endpoint is not written again.
	offerLink(t, p, "user-1", "node-1", endpoint)
	first := hc.secrets[key]
	offerLink(t, p, "user-1", "node-1", endpoint)
	if hc.secrets[key] != first {
		t.Error("a fresh offer must not be rewritten")
	}

	// An expired offer is refused, with a message asking for a new link.
	data, _ := json.Marshal(connectOffer{Endpoint: endpoint, OfferedAt: time.Now().Add(-connectOfferTTL - time.Minute)})
	hc.secrets[key] = string(data)
	rec := uiRequest(t, ui, http.MethodGet, "/connect?nodeId=node-1", "user-1", nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "expiré") {
		t.Fatalf("expected an expired offer to be refused, got %d %s", rec.Code, rec.Body.String())
	}

	// A new tool call offers again; once authorized, the offer is gone.
	authorize(t, p, ui, "user-1", "node-1", endpoint)
	if _, found := hc.secrets[key]; found {
		t.Error("the offer must be discarded once the authorization is stored")
	}
	if rec := uiRequest(t, ui, http.MethodGet, "/connect?nodeId=node-1", "user-1", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("expected a used offer to be refused, got %d", rec.Code)
	}
}

// Without a user or a host to record the offer, the tool still tells the
// model the user must authorize, without a link.
func TestPlugin_OAuth_ConnectWithoutOffer(t *testing.T) {
	as := newFakeAuthServer(t)
	endpoint := as.URL + "/mcp"

	withHost, _, _ := newOAuthPlugin(t)
	noHost := &Plugin{}
	t.Cleanup(noHost.Close)

	for name, tc := range map[string]struct {
		p      *Plugin
		userID string
	}{
		"no user": {withHost, ""},
		"no host": {noHost, "user-1"},
	} {
		out, err := tc.p.CallTool(context.Background(), &proto.CallToolInput{Ctx: oauthRequestContext(endpoint, tc.userID), Name: connectToolName, ArgumentsJson: "{}"})
		if err != nil {
			t.Fatalf("%s: CallTool: %+v", name, err)
		}
		if out.IsError || strings.Contains(out.ResultText, "/connect") || !strings.Contains(out.ResultText, "autoriser") {
			t.Errorf("%s: unexpected answer %+v", name, out)
		}
	}
}

// The user authorizes the server the page showed them: when the offer was
// replaced since, the start is refused and the new server shown instead.
func TestPlugin_OAuth_ConnectOfferChangedSinceShown(t *testing.T) {
	first, second := newFakeAuthServer(t), newFakeAuthServer(t)
	p, ui, _ := newOAuthPlugin(t)

	link := offerLink(t, p, "user-1", "node-1", first.URL+"/mcp")
	if rec := uiRequest(t, ui, http.MethodGet, link, "user-1", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), first.URL) {
		t.Fatalf("connect page: %d %s", rec.Code, rec.Body.String())
	}
	// The node is repointed and the user asks the assistant again.
	offerLink(t, p, "user-1", "node-1", second.URL+"/mcp")

	rec := uiRequest(t, ui, http.MethodPost, "/connect", "user-1", url.Values{"nodeId": {"node-1"}, "endpoint": {first.URL + "/mcp"}})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), second.URL) || !strings.Contains(rec.Body.String(), "a changé") {
		t.Fatalf("expected the changed server to be shown, got %d %s", rec.Code, rec.Body.String())
	}
}

// An internal failure is not worded as an invalid link.
func TestPlugin_OAuth_ConnectWithoutHost(t *testing.T) {
	p, ui, _ := newOAuthPlugin(t)
	p.oauthClient().host = func(context.Context) (pluginsdk.HostClient, string) { return nil, "mcp-bridge" }
	rec := uiRequest(t, ui, http.MethodGet, "/connect?nodeId=node-1", "user-1", nil)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "invalide") {
		t.Fatalf("expected a neutral internal error, got %d %s", rec.Code, rec.Body.String())
	}
}

// TestPlugin_OAuth_EndpointPerRequest checks an OAuth node whose endpoint
// depends on the request: the connect offer records the resolved destination,
// not the template, and an authorization for one destination is not used for
// another.
func TestPlugin_OAuth_EndpointPerRequest(t *testing.T) {
	as := newFakeAuthServer(t)
	p, ui, hc := newOAuthPlugin(t)
	reqCtx := func(project string) *proto.RequestContext {
		rc := oauthRequestContext(as.URL+"/{{header:X-Xolo-Project}}", "user-1")
		rc.HeadersJson = `{"X-Xolo-Project":"` + project + `"}`
		return rc
	}

	out, err := p.CallTool(context.Background(), &proto.CallToolInput{Ctx: reqCtx("mcp"), Name: connectToolName, ArgumentsJson: "{}"})
	if err != nil || out.IsError || !strings.Contains(out.ResultText, "/connect?") {
		t.Fatalf("expected a connect link, got %+v %v", out, err)
	}
	offer, err := readOffer(t.Context(), hc, "mcp-bridge", "node-1", "user-1")
	if err != nil || offer == nil || offer.Endpoint != as.URL+"/mcp" {
		t.Fatalf("expected the offer to record the resolved endpoint, got %+v %v", offer, err)
	}

	authorize(t, p, ui, "user-1", "node-1", as.URL+"/mcp")
	if names := toolNames(t, p, reqCtx("mcp")); len(names) != 1 || names[0] != "echo" {
		t.Fatalf("expected the server tools once authorized, got %v", names)
	}
	if names := toolNames(t, p, reqCtx("other")); len(names) != 1 || names[0] != connectToolName {
		t.Errorf("expected the connect tool for a destination not authorized, got %v", names)
	}
}

// TestOAuth_LocksAreReleased checks the lock of a token key is dropped once
// nobody holds or waits for it: the key carries the endpoint resolved from the
// request, so keeping every lock would grow memory with each value a client
// sends.
func TestOAuth_LocksAreReleased(t *testing.T) {
	hc := newFakeHostClient()
	c := newOAuthClient()
	for i := range 50 {
		endpoint := fmt.Sprintf("https://mcp.example.com/project-%d", i)
		if _, err := c.accessToken(t.Context(), hc, "mcp-bridge", "node-1", "user-1", endpoint); err == nil {
			t.Fatalf("%s: expected no token", endpoint)
		}
	}
	c.mu.Lock()
	n := len(c.locks)
	c.mu.Unlock()
	if n != 0 {
		t.Errorf("expected every lock released, %d left", n)
	}
}

// TestOAuth_LockExcludesWhileWaited checks a released lock still excludes the
// callers waiting for it, and is dropped after the last one.
func TestOAuth_LockExcludesWhileWaited(t *testing.T) {
	c := newOAuthClient()
	key := [4]string{"~:user-1", "mcp-bridge", "node-1", "k"}
	var (
		wg      sync.WaitGroup
		inside  atomic.Int32
		overlap atomic.Bool
	)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := c.lock(key)
			if inside.Add(1) > 1 {
				overlap.Store(true)
			}
			time.Sleep(time.Millisecond)
			inside.Add(-1)
			unlock()
		}()
	}
	wg.Wait()
	if overlap.Load() {
		t.Error("expected one holder at a time")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.locks) != 0 {
		t.Errorf("expected the lock dropped after the last holder, %d left", len(c.locks))
	}
}

// TestPlugin_OAuth_ExpiredOfferDiscarded checks an expired offer is deleted
// when it is read, instead of staying stored until a new one replaces it.
func TestPlugin_OAuth_ExpiredOfferDiscarded(t *testing.T) {
	as := newFakeAuthServer(t)
	_, ui, hc := newOAuthPlugin(t)
	key := [4]string{"~:user-1", "mcp-bridge", "node-1", oauthEndpointKey("user-1")}
	data, _ := json.Marshal(connectOffer{Endpoint: as.URL + "/mcp", OfferedAt: time.Now().Add(-connectOfferTTL - time.Minute)})
	hc.secrets[key] = string(data)

	if rec := uiRequest(t, ui, http.MethodGet, "/connect?nodeId=node-1", "user-1", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected the expired offer refused, got %d", rec.Code)
	}
	if _, found := hc.secrets[key]; found {
		t.Error("expected the expired offer deleted")
	}
}

// TestPlugin_OAuth_ExpiredOfferKeepsFreshOne checks discarding an expired
// offer never deletes a fresh one written by a concurrent tool call: the
// read and the deletion happen under the offer's lock.
func TestPlugin_OAuth_ExpiredOfferKeepsFreshOne(t *testing.T) {
	as := newFakeAuthServer(t)
	p, ui, hc := newOAuthPlugin(t)
	c := p.oauthClient()
	key := [4]string{"~:user-1", "mcp-bridge", "node-1", oauthEndpointKey("user-1")}
	expired, _ := json.Marshal(connectOffer{Endpoint: as.URL + "/mcp", OfferedAt: time.Now().Add(-connectOfferTTL - time.Minute)})
	hc.secrets[key] = string(expired)

	// Hold the offer's lock, as a tool call writing a new offer would.
	unlock := c.lock(offerLock("mcp-bridge", "node-1", "user-1"))
	done := make(chan int)
	go func() {
		done <- uiRequest(t, ui, http.MethodGet, "/connect?nodeId=node-1", "user-1", nil).Code
	}()
	deadline := time.Now().Add(5 * time.Second)
	for waiting := false; !waiting; {
		if time.Now().After(deadline) {
			unlock()
			t.Fatal("expected /connect to wait for the offer's lock")
		}
		c.mu.Lock()
		waiting = c.locks[offerLock("mcp-bridge", "node-1", "user-1")].holders == 2
		c.mu.Unlock()
		runtime.Gosched()
	}
	fresh, _ := json.Marshal(connectOffer{Endpoint: as.URL + "/mcp", OfferedAt: time.Now()})
	if err := hc.SetSecret(t.Context(), key[0], key[1], key[2], key[3], string(fresh)); err != nil {
		t.Fatal(err)
	}
	unlock()

	if code := <-done; code == http.StatusBadRequest {
		t.Errorf("expected the fresh offer used, got %d", code)
	}
	if got, found, _ := hc.GetSecret(t.Context(), key[0], key[1], key[2], key[3]); !found || got != string(fresh) {
		t.Errorf("expected the fresh offer kept, got %q (found %v)", got, found)
	}
}

// The callback discards the offer it used under the offer's lock, and keeps an
// offer of another endpoint written by a tool call meanwhile: its link was
// already handed to the user.
func TestPlugin_OAuth_CallbackKeepsAnotherEndpointsOffer(t *testing.T) {
	as := newFakeAuthServer(t)
	endpoint := as.URL + "/mcp"
	p, ui, hc := newOAuthPlugin(t)
	c := p.oauthClient()
	key := [4]string{"~:user-1", "mcp-bridge", "node-1", oauthEndpointKey("user-1")}
	callback := authorizeUntilCallback(t, p, ui, "user-1", "node-1", endpoint)

	// Hold the offer's lock, as a tool call writing a new offer would.
	unlock := c.lock(offerLock("mcp-bridge", "node-1", "user-1"))
	done := make(chan *httptest.ResponseRecorder)
	go func() {
		done <- uiRequest(t, ui, http.MethodGet, callback, "user-1", nil)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for waiting := false; !waiting; {
		if time.Now().After(deadline) {
			unlock()
			t.Fatal("expected the callback to wait for the offer's lock")
		}
		c.mu.Lock()
		waiting = c.locks[offerLock("mcp-bridge", "node-1", "user-1")].holders == 2
		c.mu.Unlock()
		runtime.Gosched()
	}
	// Older than the authorization: only its endpoint keeps it.
	other, _ := json.Marshal(connectOffer{Endpoint: as.URL + "/mcp/other", OfferedAt: time.Now().Add(-time.Minute)})
	if err := hc.SetSecret(t.Context(), key[0], key[1], key[2], key[3], string(other)); err != nil {
		t.Fatal(err)
	}
	unlock()

	if rec := <-done; rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "désormais") {
		t.Fatalf("callback: %d %s", rec.Code, rec.Body.String())
	}
	if got, found, _ := hc.GetSecret(t.Context(), key[0], key[1], key[2], key[3]); !found || got != string(other) {
		t.Errorf("expected the offer of the other endpoint kept, got %q (found %v)", got, found)
	}
	if _, found := hc.secrets[[4]string{"~:user-1", "mcp-bridge", "node-1", oauthSecretKey("user-1", endpoint)}]; !found {
		t.Error("expected the authorization stored")
	}
}

// An offer of the authorized endpoint written once the authorization started
// is kept too: its link was handed to the user after the one being completed.
func TestPlugin_OAuth_CallbackKeepsAnOfferWrittenSinceItStarted(t *testing.T) {
	as := newFakeAuthServer(t)
	endpoint := as.URL + "/mcp"
	p, ui, hc := newOAuthPlugin(t)
	key := [4]string{"~:user-1", "mcp-bridge", "node-1", oauthEndpointKey("user-1")}
	callback := authorizeUntilCallback(t, p, ui, "user-1", "node-1", endpoint)

	// A tool call rewrites an offer past half its life: age the one the
	// authorization was built from, then let a tool call offer again.
	aged, _ := json.Marshal(connectOffer{Endpoint: endpoint, OfferedAt: time.Now().Add(-connectOfferTTL/2 - time.Minute)})
	hc.secrets[key] = string(aged)
	offerLink(t, p, "user-1", "node-1", endpoint)
	rewritten := hc.secrets[key]
	if rewritten == string(aged) {
		t.Fatal("expected the tool call to rewrite the offer")
	}

	if rec := uiRequest(t, ui, http.MethodGet, callback, "user-1", nil); rec.Code != http.StatusOK {
		t.Fatalf("callback: %d %s", rec.Code, rec.Body.String())
	}
	if got, found := hc.secrets[key]; !found || got != rewritten {
		t.Errorf("expected the offer written since the authorization started kept, got %q (found %v)", got, found)
	}
	if _, found := hc.secrets[[4]string{"~:user-1", "mcp-bridge", "node-1", oauthSecretKey("user-1", endpoint)}]; !found {
		t.Error("expected the authorization stored")
	}
}

// TestCallbackURLPutsTheBasePathOnce: the plugin base path is the one the
// browser sees and already starts with the path of the public base URL, so
// the redirect URI takes only the origin of the latter (#381).
func TestCallbackURLPutsTheBasePathOnce(t *testing.T) {
	for _, tc := range []struct{ public, base, want string }{
		{"https://host/xolo", "/xolo/profile/plugins/mcp-bridge/ui/", "https://host/xolo/profile/plugins/mcp-bridge/ui/callback"},
		{"https://xolo.example.net", "/profile/plugins/mcp-bridge/ui/", "https://xolo.example.net/profile/plugins/mcp-bridge/ui/callback"},
		{"https://host:8443/xolo/", "/xolo/profile/plugins/mcp-bridge/ui", "https://host:8443/xolo/profile/plugins/mcp-bridge/ui/callback"},
	} {
		got, err := callbackURL(tc.public, tc.base)
		if err != nil || got != tc.want {
			t.Errorf("callbackURL(%q, %q) = %q, %v, want %q", tc.public, tc.base, got, err, tc.want)
		}
	}
}
