package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testTypes = `[
		{"type":"generator","outputPorts":[{"name":"request","port_type":"request"}]},
		{"type":"sink","inputPorts":[{"name":"response","port_type":"response","required":true}]},
		{"type":"model","inputPorts":[{"name":"request","port_type":"request","required":true}],"outputPorts":[{"name":"response","port_type":"response"}]},
		{"type":"plugin","pluginName":"script-processor","configSchema":"{\"required\":[\"script\"],\"properties\":{\"script\":{\"type\":\"string\"}}}"}]`
	testGraph = `{"nodes":[
		{"id":"gen","type":"generator"},
		{"id":"llm","type":"model","data":{"proxyName":"m"}},
		{"id":"sink","type":"sink"},
		{"id":"n1","type":"plugin","data":{"pluginName":"script-processor","config":{"script":"export func(ctx) { return {} }"}}}],
		"edges":[
		{"id":"a","source":"gen","sourcePort":"request","target":"llm","targetPort":"request"},
		{"id":"b","source":"llm","sourcePort":"response","target":"sink","targetPort":"response"}]}`
)

func TestRun(t *testing.T) {
	for name, tc := range map[string]struct {
		files map[string]string
		args  []string
		stdin string
		code  int
		out   string
		err   string
	}{
		"valid graph":           {args: []string{"validate"}, out: "ok\n"},
		"by its first argument": {args: []string{"pipeline-check", "validate", "graph.json"}, out: "ok\n"},
		"by its path":           {args: []string{"/usr/bin/validate", "-types", "node-types.json"}, out: "ok\n"},
		"graph problem": {files: map[string]string{"graph.json": strings.Replace(testGraph, `"targetPort":"request"`, `"targetPort":"nope"`, 1)},
			args: []string{"validate"}, code: exitProblems, out: "llm.nope: no such input port; it has request\nllm.request: required input, nothing feeds it\n"},
		"script in the settings": {files: map[string]string{"graph.json": strings.Replace(testGraph, "return {}", "return nope", 1)},
			args: []string{"validate"}, code: exitProblems, out: "n1: script-processor: compile: Compile Error: unresolved reference 'nope'\n\tat process:1:27\n"},
		"script file first": {files: map[string]string{"scripts/n1.tengo": "export func("},
			args: []string{"validate"}, code: exitProblems, out: "n1: script-processor: compile: Parse Error: expected 'IDENT', found 'EOF'\n\tat process:1:13\n"},
		"script file of an ID with a slash": {files: map[string]string{"graph.json": strings.Replace(testGraph, `"id":"n1"`, `"id":"a/n1"`, 1), "scripts/a/n1.tengo": "export func(ctx) { return nope }"},
			args: []string{"validate"}, code: exitProblems, out: "a/n1: script-processor: compile: Compile Error: unresolved reference 'nope'\n\tat process:1:27\n"},
		"script in its file only": {files: map[string]string{"graph.json": strings.Replace(testGraph, `"config":{"script":"export func(ctx) { return {} }"}`, `"config":{}`, 1), "scripts/n1.tengo": "export func(ctx) { return {} }"},
			args: []string{"validate"}, out: "ok\n"},
		"warning": {files: map[string]string{"graph.json": strings.Replace(testGraph, `"config":{`, `"config":{"scrpt":"",`, 1)},
			args: []string{"validate"}, out: "warning: n1: unknown setting \"scrpt\"; it has script\nok\n"},
		"missing graph":   {args: []string{"validate", "other.json"}, code: exitUsage, err: "other.json"},
		"broken graph":    {files: map[string]string{"graph.json": "{"}, args: []string{"validate"}, code: exitUsage, err: "graph.json: unexpected end of JSON input"},
		"script compiles": {args: []string{"script-check"}, stdin: "export func(ctx) { return {} }", out: "ok\n"},
		"script does not": {args: []string{"script-check", "-"}, stdin: "export func(ctx) { return nope }", code: exitProblems, out: "script-processor: compile: Compile Error: unresolved reference 'nope'\n\tat process:1:27\n"},
		"script runs": {files: map[string]string{"s.tengo": `export func(ctx) { return {outputs: {n: ctx.inputs.n * 2, m: ctx.request.model, h: ctx.headers["X-A"]}} }`, "ctx.json": `{"inputs":{"n":2.5},"request":{"model":"<m>"},"headers":{"X-A":"b"}}`},
			args: []string{"script-run", "-ctx", "ctx.json", "s.tengo"}, out: "{\n  \"outputs\": {\n    \"h\": \"b\",\n    \"m\": \"<m>\",\n    \"n\": 5\n  }\n}\n"},
		"script too slow": {args: []string{"script-run", "-timeout", "20"}, stdin: `export func(ctx) { for { } }`, code: exitProblems,
			out: "script-processor: script exceeded its time limit: context deadline exceeded\n"},
		"script fails": {args: []string{"script-run"}, stdin: `export func(ctx) { return ctx.inputs.n / 0 }`, code: exitProblems,
			out: "script-processor: run: Runtime Error: invalid operation: undefined / int\n\tat process:1:27\n\tat (main):1:37\n"},
		"no command": {args: []string{"pipeline-check"}, code: exitUsage, err: "usage: "},
		"bad option": {args: []string{"validate", "-nope"}, code: exitUsage, err: "usage: validate"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			files := map[string]string{"node-types.json": testTypes, "graph.json": testGraph}
			for file, content := range tc.files {
				files[file] = content
			}
			for file, content := range files {
				if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var stdout, stderr bytes.Buffer
			code := run(tc.args, strings.NewReader(tc.stdin), &stdout, &stderr)
			if code != tc.code {
				t.Errorf("exit code %d, want %d (stderr: %s)", code, tc.code, stderr.String())
			}
			if stdout.String() != tc.out {
				t.Errorf("stdout = %q, want %q", stdout.String(), tc.out)
			}
			if !strings.Contains(stderr.String(), tc.err) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tc.err)
			}
		})
	}
}

// The command must keep building for the browser: a dependency that does not
// support WebAssembly, reached through one of the shared packages, would only
// show when the editor is packaged.
func TestBuildsForWebAssembly(t *testing.T) {
	cmd := exec.Command("go", "build", "-o", filepath.Join(t.TempDir(), "module.wasm"), ".")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
}
