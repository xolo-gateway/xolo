//go:build e2e

// Package e2e drives a real Xolo server, built from the working tree, against
// a seeded SQLite database and a fake OpenAI-compatible provider. Every test
// talks to the server over HTTP exactly like a client would, so the whole
// chain is exercised: authentication, middlewares, plugin subprocesses, the
// upstream call and the events recorded along the way.
//
// Run with `make test-e2e` (the `e2e` build tag keeps it out of `go test ./...`).
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"
	"github.com/ncruces/go-sqlite3/gormlite"
	gormadapter "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Values pinned by cmd/seed (see cmd/seed/README.md).
const (
	seedSecretKey = "0e2ec2e6d5aa74c1b96c65d1b4a0f4d9ad48c6b1f3ff7a1c5f0f5f2ae4c1d3b7"
	orgAcme       = "00000000-0000-4000-8000-000000000001"
	tokenAlice    = "xolo-e2e-alice-acme"
	tokenCarol    = "xolo-e2e-carol-acme" // Carol carries a user quota, Alice does not

	// tokenAppAcmeCI belongs to the seeded application "app-acme-ci" (see
	// cmd/seed/fixtures.go). The application's shadow user has no
	// membership, so #48 used to make GET /api/v1/models return an empty
	// catalogue with this token.
	tokenAppAcmeCI = "xolo-e2e-app-acme-ci"

	providerAcmeOpenAI = "prov-acme-openai"
	modelAcmeGPT4oMini = "mdl-acme-gpt4o-mini"
	modelAcmeGPT4o     = "mdl-acme-gpt4o"

	// Proxy names of the models each e2e middleware wraps.
	modelTagStrategy  = "acme/gpt-4o-mini" // pseudonymizer, strategy tag
	modelHashStrategy = "acme/gpt-4o"      // pseudonymizer, strategy hash, no HMAC key
)

// env is the shared state of the whole test binary, built once by TestMain.
var env struct {
	baseURL  string
	dsn      string
	provider *fakeProvider
	// mcp is the MCP server of the tooled agent guide.
	mcp *fakeMCP
	// catalogURL serves the test release of the model catalog: Xolo embeds
	// none and reads it from its URL.
	catalogURL string
	logPath    string

	// serverBin and pluginsDir let a test start another server process with
	// its own configuration.
	serverBin  string
	pluginsDir string
}

// stopFailures collects what stopping a server found wrong. stop has no
// *testing.T (TestMain stops the main server), so TestMain fails the run.
var stopFailures struct {
	sync.Mutex
	messages []string
}

func reportStopFailure(format string, args ...any) {
	stopFailures.Lock()
	defer stopFailures.Unlock()
	stopFailures.messages = append(stopFailures.messages, fmt.Sprintf(format, args...))
}

func TestMain(m *testing.M) {
	code, err := run(m)
	if len(stopFailures.messages) > 0 {
		err = errors.Join(err, fmt.Errorf("stopping servers:\n%s", strings.Join(stopFailures.messages, "\n")))
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2e: %v\n", err)
		if env.logPath != "" {
			if logs, readErr := os.ReadFile(env.logPath); readErr == nil {
				fmt.Fprintf(os.Stderr, "---- server log ----\n%s\n", logs)
			}
		}
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

func run(m *testing.M) (int, error) {
	root, err := repoRoot()
	if err != nil {
		return 1, err
	}

	work, err := os.MkdirTemp("", "xolo-e2e-")
	if err != nil {
		return 1, err
	}
	// XOLO_E2E_KEEP=1 leaves the work directory (binaries, database, server
	// log) in place for a post-mortem.
	if os.Getenv("XOLO_E2E_KEEP") != "" {
		fmt.Fprintf(os.Stderr, "e2e: keeping work directory %s\n", work)
	} else {
		defer os.RemoveAll(work)
	}

	serverBin := filepath.Join(work, "server")
	pluginsDir := filepath.Join(work, "plugins")
	env.serverBin, env.pluginsDir = serverBin, pluginsDir
	if err := os.MkdirAll(pluginsDir, 0o755); err != nil {
		return 1, err
	}

	// Build from the working tree so the tests exercise the code under
	// review, not whatever bin/ holds.
	if err := goRun(root, "build", "-o", serverBin, "./cmd/server"); err != nil {
		return 1, fmt.Errorf("build server: %w", err)
	}
	for _, name := range e2ePlugins {
		if err := goRunEnv(root, pluginBuildEnv[name], "build", "-o", filepath.Join(pluginsDir, name), "./plugins/"+name); err != nil {
			return 1, fmt.Errorf("build %s plugin: %w", name, err)
		}
	}

	env.dsn = filepath.Join(work, "e2e.sqlite")
	if err := goRun(root, "run", "./cmd/seed", "-dsn", env.dsn, "-force", "-days", "1"); err != nil {
		return 1, fmt.Errorf("seed database: %w", err)
	}

	env.provider = newFakeProvider()
	defer env.provider.Close()

	release, err := os.ReadFile(filepath.Join(root, "internal", "catalog", "testdata", "catalog.json"))
	if err != nil {
		return 1, fmt.Errorf("read the test catalog: %w", err)
	}
	catalogServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(release)
	}))
	defer catalogServer.Close()
	env.catalogURL = catalogServer.URL

	env.mcp = newFakeMCP()
	defer env.mcp.Close()

	if err := prepareDatabase(env.dsn, env.provider.baseURL(), env.mcp.URL()); err != nil {
		return 1, fmt.Errorf("prepare database: %w", err)
	}

	port, err := freePort()
	if err != nil {
		return 1, err
	}
	env.baseURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	env.logPath = filepath.Join(work, "server.log")

	stop, err := startServer(serverBin, pluginsDir, port)
	if err != nil {
		return 1, err
	}
	defer stop()

	if err := waitReady(env.baseURL, 90*time.Second); err != nil {
		return 1, err
	}

	return m.Run(), nil
}

// repoRoot resolves the repository root from this file's location.
func repoRoot() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", fmt.Errorf("cannot locate the test source file")
	}
	return filepath.Abs(filepath.Join(filepath.Dir(file), "..", ".."))
}

// pluginBuildEnv holds the build environment of the plugins built as the
// release builds them (Makefile, .goreleaser.yaml).
var pluginBuildEnv = map[string][]string{
	"pseudonymizer": {"GOEXPERIMENT=simd"},
}

func goRun(dir string, args ...string) error {
	return goRunEnv(dir, nil, args...)
}

// goRunEnv runs go with extra environment variables, which override those of
// the test process.
func goRunEnv(dir string, extra []string, args ...string) error {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "CGO_ENABLED=0"), extra...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return nil
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// startServer launches the server binary on the seeded database and returns
// a function stopping it.
func startServer(bin, pluginsDir string, port int) (func(), error) {
	provisioningEnv, endpoint, err := configureProvisioning(filepath.Dir(env.logPath))
	if err != nil {
		return nil, err
	}
	provisioningEndpoint = endpoint

	return launchServer(bin, env.logPath, append(serverEnv(pluginsDir, port, env.baseURL, env.dsn), provisioningEnv...))
}

// serverEnv is the configuration every server process of the suite shares.
func serverEnv(pluginsDir string, port int, baseURL, dsn string) []string {
	return []string{
		"XOLO_HTTP_ADDRESS=127.0.0.1:" + fmt.Sprint(port),
		"XOLO_HTTP_BASE_URL=" + baseURL,
		"XOLO_HTTP_SESSION_KEYS=e2e-session-key-0000000000000001,e2e-session-encryption-key-00001",
		"XOLO_STORAGE_DATABASE_DSN=" + dsn,
		"XOLO_SECRET_KEY=" + seedSecretKey,
		"XOLO_PLUGINS_DIR=" + pluginsDir,
		// The headers plugins may read, in a case the server canonicalizes
		// (TestPlugins_RequestHeaders).
		"XOLO_PLUGINS_HEADER_ALLOWLIST=" + pluginHeaderAllowlist,
		"XOLO_LOGGER_LEVEL=0",
		"XOLO_CATALOG_URL=" + env.catalogURL,
	}
}

// launchServer runs the server binary with the given configuration, logging
// to logPath, and returns a function stopping it.
func launchServer(bin, logPath string, config []string) (func(), error) {
	logFile, err := os.Create(logPath)
	if err != nil {
		return nil, err
	}

	cmd := exec.Command(bin)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = append(os.Environ(), config...)
	isolateServer(cmd)
	if err := cmd.Start(); err != nil {
		logFile.Close()
		return nil, fmt.Errorf("start server: %w", err)
	}

	return func() {
		_ = cmd.Process.Signal(os.Interrupt)
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		graceful := true
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			graceful = false
			_ = cmd.Process.Kill()
			<-done
		}
		logFile.Close()

		// On Linux the plugins die with the server whatever it does: only
		// its log tells whether it stopped them itself.
		if graceful {
			if logs, err := os.ReadFile(logPath); err == nil && !bytes.Contains(logs, []byte("plugins stopped")) {
				reportStopFailure("%s: the server exited without stopping its plugins", logPath)
			}
		}
		if stopServerGroup(cmd) {
			reportStopFailure("%s: plugins outlived the server", logPath)
		}
	}, nil
}

// waitReady polls the models endpoint with a valid token until the server,
// its database and its authentication chain answer.
func waitReady(baseURL string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 2 * time.Second}
	var last string
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/models", nil)
		req.Header.Set("Authorization", "Bearer "+tokenAlice)
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			last = resp.Status
		} else {
			last = err.Error()
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("server not ready after %s (last: %s)", timeout, last)
}

func openDB(dsn string) (*gorm.DB, error) {
	return gorm.Open(gormlite.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// ── Fake provider ────────────────────────────────────────────────────────────

// fakeProvider is a chat completion endpoint with fully predictable answers:
// it echoes the last user message back, so a test can check both what
// reached the provider and what the client got back. It speaks both wire
// formats Xolo's providers use: OpenAI chat completions and Anthropic
// Messages (server-sent events).
type fakeProvider struct {
	srv *httptest.Server

	mu       sync.Mutex
	requests []chatRequest
}

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	// Raw keeps the body as received, for assertions on anything else.
	Raw string `json:"-"`
	// Header keeps the request headers, for the Messages endpoint only.
	Header http.Header `json:"-"`
	Stream bool        `json:"stream"`
	// ToolChoice is "none" when the gateway forces the final answer of a
	// tool loop.
	ToolChoice any `json:"tool_choice"`
	Tools      []struct {
		// Name is an Anthropic tool's, Function.Name an OpenAI one's.
		Name     string `json:"name"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

func newFakeProvider() *fakeProvider {
	p := &fakeProvider{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", p.handleChat)
	mux.HandleFunc("POST /v1/messages", p.handleMessages)
	mux.HandleFunc("POST /v1/systemone", p.handleDecision)
	p.srv = httptest.NewServer(mux)
	return p
}

// handleDecision answers the TypeSafe evaluation endpoint: every question
// gets a yes/no answer of 0.75, whatever its type, and the usage is fixed so
// the billing can be asserted downstream. The request is recorded with its
// model and raw body.
func (p *fakeProvider) handleDecision(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var req struct {
		Model     string                     `json:"model"`
		Questions map[string]json.RawMessage `json:"questions"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	p.mu.Lock()
	p.requests = append(p.requests, chatRequest{Model: req.Model, Raw: string(body), Header: r.Header.Clone()})
	p.mu.Unlock()

	answers := map[string]any{}
	for id := range req.Questions {
		answers[id] = map[string]any{"type": "noul", "noul": 0.75}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"model":   req.Model + "-2026-09",
		"answers": answers,
		"usage":   map[string]any{"input_tokens": 200, "output_tokens": 2},
	})
}

func (p *fakeProvider) baseURL() string { return p.srv.URL + "/v1" }
func (p *fakeProvider) Close()          { p.srv.Close() }

func (p *fakeProvider) handleChat(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var req chatRequest
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req.Raw = string(body)

	p.mu.Lock()
	p.requests = append(p.requests, req)
	p.mu.Unlock()

	if req.Model == realModelBroken {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
			"type": "server_error", "message": "e2e: this model is always down",
		}})
		return
	}

	if req.Stream && len(req.Tools) > 0 {
		p.streamToolCall(w, req)
		return
	}

	if call, ok := guideToolCall(req); ok {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(call)
		return
	}

	answer := "Bien reçu : " + lastUserText(req.Messages)
	if result := lastToolResult(req.Messages); result != "" {
		answer += " — d'après l'outil : " + result
	}
	resp := map[string]any{
		"id":      "chatcmpl-e2e",
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   req.Model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": answer},
			"finish_reason": "stop",
		}},
		"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// placeholderPattern matches a pseudonymizer placeholder, ⟦LABEL_index_nonce⟧.
var placeholderPattern = regexp.MustCompile(`⟦[A-Z_]+_[0-9]+_[0-9a-f]+⟧`)

// streamToolCall answers a streamed request offering tools the way a model
// acts on what it read: a call to the first tool, its arguments quoting the
// first placeholder of the request after a sentence naming it, streamed in
// fragments that split the placeholder.
func (p *fakeProvider) streamToolCall(w http.ResponseWriter, req chatRequest) {
	placeholder := placeholderPattern.FindString(req.Raw)
	args := string(mustJSON(map[string]any{"query": "SELECT * FROM clients WHERE nom = '" + placeholder + "'"}))
	cut := strings.Index(args, "⟦") + len("⟦") + 3
	if cut < len("⟦")+3 || cut > len(args) {
		cut = len(args) / 2
	}

	chunk := func(delta map[string]any, finish any, usage any) map[string]any {
		c := map[string]any{
			"id": "chatcmpl-e2e-tool", "object": "chat.completion.chunk", "created": time.Now().Unix(), "model": req.Model,
			"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
		}
		if usage != nil {
			c["usage"] = usage
		}
		return c
	}
	toolDelta := func(call map[string]any) map[string]any {
		call["index"] = 0
		return map[string]any{"tool_calls": []map[string]any{call}}
	}
	chunks := []map[string]any{
		chunk(map[string]any{"role": "assistant", "content": ""}, nil, nil),
		chunk(map[string]any{"content": "Je cherche " + placeholder + "."}, nil, nil),
		chunk(toolDelta(map[string]any{"id": "call_e2e", "type": "function",
			"function": map[string]any{"name": req.Tools[0].Function.Name, "arguments": ""}}), nil, nil),
		chunk(toolDelta(map[string]any{"function": map[string]any{"arguments": args[:cut]}}), nil, nil),
		chunk(toolDelta(map[string]any{"function": map[string]any{"arguments": args[cut:]}}), nil, nil),
		chunk(map[string]any{}, "tool_calls", map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}),
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	for _, c := range chunks {
		fmt.Fprintf(w, "data: %s\n\n", mustJSON(c))
		if flusher != nil {
			flusher.Flush()
		}
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// streamToolUse answers a Messages request offering tools like
// streamToolCall: a tool_use block whose input quotes the first placeholder
// of the request, streamed in fragments that split it.
func (p *fakeProvider) streamToolUse(w http.ResponseWriter, req chatRequest) {
	placeholder := placeholderPattern.FindString(req.Raw)
	input := string(mustJSON(map[string]any{"query": "SELECT * FROM clients WHERE nom = '" + placeholder + "'"}))
	cut := strings.Index(input, "⟦") + len("⟦") + 3
	if cut < len("⟦")+3 || cut > len(input) {
		cut = len(input) / 2
	}

	events := []map[string]any{
		{"type": "message_start", "message": map[string]any{
			"id": "msg_e2e_tool", "type": "message", "role": "assistant", "model": req.Model,
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": fakeMessagesInputTokens, "output_tokens": 1},
		}},
		{"type": "content_block_start", "index": 0, "content_block": map[string]any{
			"type": "tool_use", "id": "toolu_e2e", "name": req.Tools[0].Name, "input": map[string]any{},
		}},
		{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": input[:cut]}},
		{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": input[cut:]}},
		{"type": "content_block_stop", "index": 0},
		{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use", "stop_sequence": nil},
			"usage": map[string]any{"output_tokens": fakeMessagesOutputTokens}},
		{"type": "message_stop"},
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	for _, ev := range events {
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev["type"], mustJSON(ev))
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// handleMessages answers an Anthropic Messages request with the SSE stream
// the official SDK expects, echoing the last user message like handleChat.
// The usage reports a cached prefix so the cache accounting can be asserted
// downstream.
func (p *fakeProvider) handleMessages(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var req chatRequest
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req.Raw = string(body)
	req.Header = r.Header.Clone()

	p.mu.Lock()
	p.requests = append(p.requests, req)
	p.mu.Unlock()

	// The API takes system instructions in the top-level field only.
	for _, m := range req.Messages {
		if m.Role == "system" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{
				"type": "invalid_request_error", "message": `messages: Unexpected role "system"`,
			}})
			return
		}
	}

	// Like the real API, answer a request for classifier review with a
	// verdict on message_delta — none here, the turn calls no tool.
	messageDelta := map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}
	if strings.Contains(req.Raw, `"safeguards"`) {
		messageDelta["safeguard_results"] = []any{map[string]any{
			"type":   "dangerous_tool_use",
			"status": map[string]any{"type": "available", "tool_uses": map[string]any{}},
		}}
	}

	if len(req.Tools) > 0 {
		p.streamToolUse(w, req)
		return
	}

	answer := "Bien reçu : " + lastUserText(req.Messages)
	events := []struct {
		name string
		data map[string]any
	}{
		{"message_start", map[string]any{"type": "message_start", "message": map[string]any{
			"id": "msg_e2e", "type": "message", "role": "assistant", "model": req.Model,
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]any{
				"input_tokens": fakeMessagesInputTokens, "output_tokens": 1,
				"cache_read_input_tokens": fakeMessagesCacheReadTokens, "cache_creation_input_tokens": fakeMessagesCacheCreationTokens,
			},
		}}},
		{"content_block_start", map[string]any{"type": "content_block_start", "index": 0,
			"content_block": map[string]any{"type": "text", "text": ""}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": answer}}},
		{"content_block_stop", map[string]any{"type": "content_block_stop", "index": 0}},
		{"message_delta", map[string]any{"type": "message_delta",
			"delta": messageDelta,
			"usage": map[string]any{"output_tokens": fakeMessagesOutputTokens}}},
		{"message_stop", map[string]any{"type": "message_stop"}},
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	for _, ev := range events {
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.name, mustJSON(ev.data))
		// Deliver each event on its own so the server's streaming path is
		// really exercised, not a whole body handed over at the end.
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// Token counts reported by the fake Messages endpoint.
const (
	fakeMessagesInputTokens     = 10
	fakeMessagesCacheReadTokens = 100
	// Cache writes: counted in the prompt, billed at the full prompt rate
	// by Xolo (the usage record has no dedicated column yet).
	fakeMessagesCacheCreationTokens = 20
	fakeMessagesOutputTokens        = 5
)

// lastUserText returns the text of the last user message, whether it is a
// plain string or an array of content parts.
func lastUserText(messages []chatMessage) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role != "user" {
			continue
		}
		switch c := messages[i].Content.(type) {
		case string:
			return c
		case []any:
			var parts []string
			for _, part := range c {
				if m, ok := part.(map[string]any); ok {
					if text, ok := m["text"].(string); ok {
						parts = append(parts, text)
					}
				}
			}
			return strings.Join(parts, "\n")
		}
	}
	return ""
}

// RequestsSince returns the chat requests received after the first n.
func (p *fakeProvider) RequestsSince(n int) []chatRequest {
	all := p.Requests()
	if n > len(all) {
		return nil
	}
	return all[n:]
}

// Requests returns a copy of every chat request received so far.
func (p *fakeProvider) Requests() []chatRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]chatRequest(nil), p.requests...)
}

// ── Client helpers ───────────────────────────────────────────────────────────

type chatResult struct {
	Status  int
	Body    string
	Content string // choices[0].message.content when the call succeeded
}

// chat sends a non-streamed, single-message chat completion through the gateway.
func chat(t *testing.T, token, modelName, userText string) chatResult {
	t.Helper()
	return chatMessages(t, token, modelName, []map[string]any{{"role": "user", "content": userText}})
}

// chatMessages sends a non-streamed chat completion with the given messages.
func chatMessages(t *testing.T, token, modelName string, messages []map[string]any) chatResult {
	t.Helper()
	return chatMessagesWithHeaders(t, token, modelName, messages, nil)
}

// chatMessagesWithHeaders sends a non-streamed chat completion with the given
// messages and extra request headers.
func chatMessagesWithHeaders(t *testing.T, token, modelName string, messages []map[string]any, headers http.Header) chatResult {
	t.Helper()
	payload := mustJSON(map[string]any{
		"model":    modelName,
		"messages": messages,
	})
	req, err := http.NewRequest(http.MethodPost, env.baseURL+"/api/v1/chat/completions", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range headers {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	// The first call may download the NER model: leave it room.
	client := &http.Client{Timeout: 3 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("chat completion: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	res := chatResult{Status: resp.StatusCode, Body: string(body)}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(body, &parsed) == nil && len(parsed.Choices) > 0 {
		res.Content = parsed.Choices[0].Message.Content
	}
	return res
}

// ── Events ───────────────────────────────────────────────────────────────────

// eventSnapshot is the set of event IDs recorded for the org at one point in
// time. Comparing snapshots isolates the events a single request produced,
// which a timestamp window cannot do reliably: events are written by a
// background worker and the previous test's event may land a moment later.
type eventSnapshot map[model.EventID]struct{}

func snapshotEvents(t *testing.T) eventSnapshot {
	t.Helper()
	snap := eventSnapshot{}
	for _, evt := range queryEvents(t) {
		snap[evt.ID()] = struct{}{}
	}
	return snap
}

// newEvents returns the events of the given type recorded since the snapshot.
func newEvents(t *testing.T, snap eventSnapshot, eventType string) []model.Event {
	t.Helper()
	var out []model.Event
	for _, evt := range queryEvents(t) {
		if _, seen := snap[evt.ID()]; seen || evt.Type() != eventType {
			continue
		}
		out = append(out, evt)
	}
	return out
}

// waitForEvent polls the events store until an event of the given type is
// recorded after the snapshot, or fails the test.
func waitForEvent(t *testing.T, snap eventSnapshot, eventType string) model.Event {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if events := newEvents(t, snap, eventType); len(events) > 0 {
			return events[0]
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("no %q event recorded within 10s", eventType)
	return nil
}

// assertNoEvent checks that no event of the given type was recorded after
// the snapshot, waiting long enough for the async writer to have flushed.
func assertNoEvent(t *testing.T, snap eventSnapshot, eventType string) {
	t.Helper()
	time.Sleep(time.Second)
	if events := newEvents(t, snap, eventType); len(events) > 0 {
		t.Fatalf("unexpected %q event: %s", eventType, events[0].Message())
	}
}

func queryEvents(t *testing.T) []model.Event {
	t.Helper()
	db, err := openDB(env.dsn)
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()

	orgID := model.OrgID(orgAcme)
	events, err := gormadapter.NewStore(db).QueryEvents(context.Background(), port.EventFilter{
		OrgID:    &orgID,
		AllUsers: true,
	})
	if err != nil {
		t.Fatalf("query events: %v", err)
	}
	return events
}
