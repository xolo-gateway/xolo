// Command pipeline-check checks pipeline graphs and runs script-processor
// scripts outside the server. Built for GOOS=wasip1, it is the module the
// pipeline editor loads in the browser, where the design assistant calls it
// from its shell: it reads the files it is given, and reaches neither the
// server nor a model.
//
// It is several commands in one, picked by the name it is run by, or else by
// its first argument:
//
//	validate [-types FILE] [GRAPH]
//	script-check [SCRIPT]
//	script-run [-ctx FILE] [-timeout MS] [SCRIPT]
//	jq [OPTIONS] FILTER [FILE...]
//
// The last one is gojq, which the assistant edits the graph with.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/itchyny/gojq/cli"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/pipelinecheck"
	"github.com/xolo-gateway/xolo/internal/scriptrunner"
)

const (
	exitOK = iota
	// exitProblems: the command ran, and what it checked does not hold.
	exitProblems
	// exitUsage: the command could not run, its arguments or files being wrong.
	exitUsage
)

type command func(args []string, stdin io.Reader, stdout, stderr io.Writer) int

var commands = map[string]command{
	"validate":     validate,
	"script-check": scriptCheck,
	"script-run":   scriptRun,
	"jq":           jq,
}

func main() {
	os.Exit(run(os.Args, os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		if cmd, ok := commands[filepath.Base(args[0])]; ok {
			return cmd(args[1:], stdin, stdout, stderr)
		}
	}
	if len(args) > 1 {
		if cmd, ok := commands[args[1]]; ok {
			return cmd(args[2:], stdin, stdout, stderr)
		}
	}
	fmt.Fprintln(stderr, "usage: pipeline-check validate|script-check|script-run|jq [options] [file]")
	return exitUsage
}

// validate prints the problems of a graph, one per line. The script of a
// script-processor node is compiled too: the file scripts/<node id>.tengo next
// to the graph when there is one, the one in the settings of the node
// otherwise. Warnings alone leave the graph valid. For a valid graph, it then
// tells which model answers for each combination of conditions.
func validate(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	flags := newFlags("validate", "[-types FILE] [GRAPH]", stderr)
	typesFile := flags.String("types", "node-types.json", "catalogue of the node types")
	if err := flags.Parse(args); err != nil {
		return usageCode(err)
	}
	graphFile := flags.Arg(0)
	if graphFile == "" {
		graphFile = "graph.json"
	}

	var types []pipelinecheck.NodeType
	if err := readJSON(*typesFile, &types); err != nil {
		return failure(stderr, "validate", err)
	}
	var graph model.PipelineGraph
	if err := readJSON(graphFile, &graph); err != nil {
		return failure(stderr, "validate", err)
	}

	var scriptProblems []pipelinecheck.Problem
	for i, node := range graph.Nodes {
		script, err := nodeScript(node, filepath.Dir(graphFile))
		if err != nil {
			return failure(stderr, "validate", err)
		}
		if script == "" {
			continue
		}
		graph.Nodes[i] = withScript(node, script)
		if err := scriptrunner.Check(script); err != nil {
			scriptProblems = append(scriptProblems, pipelinecheck.Problem{Node: node.ID, Message: err.Error()})
		}
	}
	problems := append(pipelinecheck.Check(&graph, types), scriptProblems...)
	code := exitOK
	for _, problem := range problems {
		fmt.Fprintln(stdout, problem)
		if !problem.Warning {
			code = exitProblems
		}
	}
	if code == exitOK {
		fmt.Fprintln(stdout, "ok")
		if routes := pipelinecheck.Routes(&graph, types); len(routes) > 0 {
			fmt.Fprintln(stdout, "\nWhere requests go, by the value of the conditions:")
			for _, route := range routes {
				fmt.Fprintln(stdout, "- "+route.String())
			}
		}
	}
	return code
}

// withScript puts the script of a node, read from its file, in its settings.
func withScript(node model.PipelineNode, script string) model.PipelineNode {
	var data map[string]any
	if json.Unmarshal(node.Data, &data) != nil {
		return node
	}
	config, _ := data["config"].(map[string]any)
	if config == nil {
		config = map[string]any{}
	}
	config["script"] = script
	data["config"] = config
	if raw, err := json.Marshal(data); err == nil {
		node.Data = raw
	}
	return node
}

// nodeScript returns the script of a script-processor node, empty for any
// other node.
func nodeScript(node model.PipelineNode, dir string) (string, error) {
	if node.Type != model.NodeTypePlugin {
		return "", nil
	}
	var data model.PluginNodeData
	if json.Unmarshal(node.Data, &data) != nil || data.PluginName != "script-processor" {
		return "", nil
	}
	// A node ID may hold a slash, but never leads out of scripts.
	if file := filepath.FromSlash(node.ID) + ".tengo"; filepath.IsLocal(file) {
		raw, err := os.ReadFile(filepath.Join(dir, "scripts", file))
		if err == nil {
			return string(raw), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	var config struct {
		Script string `json:"script"`
	}
	_ = json.Unmarshal(data.Config, &config)
	return config.Script, nil
}

// scriptCheck compiles a script as the script-processor plugin does.
func scriptCheck(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := newFlags("script-check", "[SCRIPT]", stderr)
	if err := flags.Parse(args); err != nil {
		return usageCode(err)
	}
	script, err := readScript(flags.Arg(0), stdin)
	if err != nil {
		return failure(stderr, "script-check", err)
	}
	if err := scriptrunner.Check(script); err != nil {
		fmt.Fprintln(stdout, err)
		return exitProblems
	}
	fmt.Fprintln(stdout, "ok")
	return exitOK
}

// scriptRun runs a script and prints the map it returned, as JSON.
func scriptRun(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := newFlags("script-run", "[-ctx FILE] [-timeout MS] [SCRIPT]", stderr)
	ctxFile := flags.String("ctx", "", `JSON file holding the context of the script: {"request": {}, "inputs": {}, "headers": {}}`)
	timeout := flags.Int("timeout", 0, "time limit in milliseconds, the timeout_ms of the node; 500 when unset, at most 10000")
	if err := flags.Parse(args); err != nil {
		return usageCode(err)
	}
	script, err := readScript(flags.Arg(0), stdin)
	if err != nil {
		return failure(stderr, "script-run", err)
	}
	var input struct {
		Request map[string]any `json:"request"`
		Inputs  map[string]any `json:"inputs"`
		Headers map[string]any `json:"headers"`
	}
	if *ctxFile != "" {
		if err := readJSON(*ctxFile, &input); err != nil {
			return failure(stderr, "script-run", err)
		}
	}
	result, err := scriptrunner.Run(context.Background(), script, scriptrunner.Input(input), scriptrunner.Timeout(*timeout))
	if err != nil {
		fmt.Fprintln(stdout, err)
		return exitProblems
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(result); err != nil {
		return failure(stderr, "script-run", err)
	}
	return exitOK
}

// jq runs gojq, which reads the arguments and the streams of the process.
func jq(args []string, _ io.Reader, _, _ io.Writer) int {
	os.Args = append([]string{"jq"}, args...)
	return cli.Run()
}

func newFlags(name, usage string, stderr io.Writer) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintf(stderr, "usage: %s %s\n", name, usage)
		flags.PrintDefaults()
	}
	return flags
}

func usageCode(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return exitOK
	}
	return exitUsage
}

func failure(stderr io.Writer, name string, err error) int {
	fmt.Fprintf(stderr, "%s: %v\n", name, err)
	return exitUsage
}

func readJSON(file string, into any) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}

// readScript reads a script from file, or from stdin without one.
func readScript(file string, stdin io.Reader) (string, error) {
	if file == "" || file == "-" {
		raw, err := io.ReadAll(stdin)
		return string(raw), err
	}
	raw, err := os.ReadFile(file)
	return string(raw), err
}
