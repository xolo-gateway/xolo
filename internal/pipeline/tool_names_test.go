package pipeline_test

import (
	"context"
	"strings"
	"testing"

	"github.com/bornholm/genai/llm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/pipeline"
	"github.com/xolo-gateway/xolo/internal/pipeline/pipelinetest"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// toolsRecorder answers once and records the tools each call offers.
type toolsRecorder struct {
	scriptedClient
	tools [][]string
}

func (c *toolsRecorder) ChatCompletion(ctx context.Context, funcs ...llm.ChatCompletionOptionFunc) (llm.ChatCompletionResponse, error) {
	var names []string
	for _, tool := range llm.NewChatCompletionOptions(funcs...).Tools {
		names = append(names, tool.Name())
	}
	c.tools = append(c.tools, names)
	return c.scriptedClient.ChatCompletion(ctx, funcs...)
}

func (c *toolsRecorder) ChatCompletionStream(ctx context.Context, funcs ...llm.ChatCompletionOptionFunc) (<-chan llm.StreamChunk, error) {
	var names []string
	for _, tool := range llm.NewChatCompletionOptions(funcs...).Tools {
		names = append(names, tool.Name())
	}
	c.tools = append(c.tools, names)
	return c.scriptedClient.ChatCompletionStream(ctx, funcs...)
}

// toolProviders runs a graph whose two tool-provider nodes expose the given
// tool names, and returns the error of its forward pass.
func toolProviders(t *testing.T, first, second []string) (*pipeline.ForwardExecution, *toolsRecorder, error) {
	t.Helper()
	lister := func(names []string) func(context.Context, *proto.ListToolsInput) (*proto.ListToolsOutput, error) {
		return func(context.Context, *proto.ListToolsInput) (*proto.ListToolsOutput, error) {
			out := &proto.ListToolsOutput{}
			for _, name := range names {
				out.Tools = append(out.Tools, &proto.ToolDescriptor{Name: name, Description: name})
			}
			return out, nil
		}
	}
	plugins := pipelinetest.NewPluginProvider().
		Register("first", pipelinetest.ToolProviderDescriptor("first"), &pipelinetest.PluginClient{ListToolsFunc: lister(first)}).
		Register("second", pipelinetest.ToolProviderDescriptor("second"), &pipelinetest.PluginClient{ListToolsFunc: lister(second)})
	modelClient := &toolsRecorder{scriptedClient: scriptedClient{responses: []*scriptedResponse{{content: "done"}}}}
	graph := pipelinetest.NewGraph().
		Generator("gen").
		Plugin("one", "first").
		Plugin("two", "second").
		ModelWithProxy("mdl", "org/gpt").
		Sink("sink").
		Edge("gen", "request", "one", "request").
		Edge("one", "request", "two", "request").
		Edge("two", "request", "mdl", "request").
		Edge("mdl", "response", "sink", "response").
		Build()
	h := pipelinetest.New(
		pipelinetest.WithPlugins(plugins),
		pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithModel("org/gpt", modelClient)),
	)
	exec, err := h.Engine().RunForward(context.Background(), graph, pipelinetest.NewExecutionContext())
	return exec, modelClient, err
}

// Two tool providers exposing the same name refuse the request, naming the
// tool and both nodes (#300).
func TestPipeline_DuplicateToolNamesAcrossNodes(t *testing.T) {
	_, _, err := toolProviders(t, []string{"recall", "projet_recall"}, []string{"projet_recall"})
	if err == nil {
		t.Fatal("expected two nodes exposing projet_recall to be refused")
	}
	for _, want := range []string{`"projet_recall"`, "one", "two", "toolPrefix"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("expected the error to mention %s, got %q", want, err)
		}
	}
}

// A node exposing the same name twice is refused as well.
func TestPipeline_DuplicateToolNamesInANode(t *testing.T) {
	_, _, err := toolProviders(t, []string{"recall", "recall"}, nil)
	if err == nil || !strings.Contains(err.Error(), `node one exposes the tool "recall" twice`) {
		t.Fatalf("expected a node exposing recall twice to be refused, got %v", err)
	}
}

// Distinct names pass, and the model receives each once.
func TestPipeline_DistinctToolNames(t *testing.T) {
	exec, modelClient, err := toolProviders(t, []string{"memory_recall"}, []string{"wiki_recall"})
	if err != nil {
		t.Fatalf("RunForward: %v", err)
	}
	if _, err := exec.ResolvedClient.ChatCompletion(context.Background(), llm.WithMessages(llm.NewMessage(llm.RoleUser, "hi"))); err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}
	got := strings.Join(modelClient.tools[0], ",")
	if strings.Count(got, "memory_recall") != 1 || strings.Count(got, "wiki_recall") != 1 {
		t.Errorf("expected each tool once, got %q", got)
	}
}

// A tool of the request named like a tool of the pipeline is dropped: the
// loop runs every call of that name, and the model sees the name once.
func TestToolLoopClient_PipelineToolShadowsRequestTool(t *testing.T) {
	inner := &toolsRecorder{scriptedClient: scriptedClient{responses: []*scriptedResponse{{content: "done"}}}}
	c := pipeline.NewToolLoopClient(inner, []llm.Tool{newEchoTool("search")}, 0, 0, nil)
	_, err := c.ChatCompletion(context.Background(),
		llm.WithMessages(llm.NewMessage(llm.RoleUser, "hi")),
		llm.WithTools(newEchoTool("search"), newEchoTool("weather")))
	if err != nil {
		t.Fatalf("ChatCompletion: %v", err)
	}
	if got := strings.Join(inner.tools[0], ","); got != "weather,search" {
		t.Errorf("expected the request's search dropped, got %q", got)
	}
}

// nestedToolProviders runs a graph whose tool-provider node exposes outer and
// whose model node calls a virtual model whose tool-provider node exposes
// inner.
func nestedToolProviders(t *testing.T, outer, inner []string) error {
	t.Helper()
	lister := func(names []string) func(context.Context, *proto.ListToolsInput) (*proto.ListToolsOutput, error) {
		return func(context.Context, *proto.ListToolsInput) (*proto.ListToolsOutput, error) {
			out := &proto.ListToolsOutput{}
			for _, name := range names {
				out.Tools = append(out.Tools, &proto.ToolDescriptor{Name: name, Description: name})
			}
			return out, nil
		}
	}
	plugins := pipelinetest.NewPluginProvider().
		Register("first", pipelinetest.ToolProviderDescriptor("first"), &pipelinetest.PluginClient{ListToolsFunc: lister(outer)}).
		Register("second", pipelinetest.ToolProviderDescriptor("second"), &pipelinetest.PluginClient{ListToolsFunc: lister(inner)})
	assistant := model.NewVirtualModel("test-org", "assistant", "")
	assistant.SetGraph(pipelinetest.NewGraph().
		Generator("gen").
		Plugin("memory", "second").
		ModelWithProxy("mdl", "org/gpt").
		Sink("sink").
		Edge("gen", "request", "memory", "request").
		Edge("memory", "request", "mdl", "request").
		Edge("mdl", "response", "sink", "response").
		Build())
	graph := pipelinetest.NewGraph().
		Generator("gen").
		Plugin("wiki", "first").
		ModelWithProxy("assistant", "test-org/assistant").
		Sink("sink").
		Edge("gen", "request", "wiki", "request").
		Edge("wiki", "request", "assistant", "request").
		Edge("assistant", "response", "sink", "response").
		Build()
	h := pipelinetest.New(
		pipelinetest.WithPlugins(plugins),
		pipelinetest.WithModelResolver(pipelinetest.NewModelResolver().WithResponse("org/gpt", "ok")),
		pipelinetest.WithVirtualModelStore(pipelinetest.NewVirtualModelStore(assistant)),
	)
	_, err := h.Engine().RunForward(context.Background(), graph, pipelinetest.NewExecutionContext())
	return err
}

// A tool of the graph named like a tool of the virtual model it calls is
// refused too: the nested loop, the innermost, would run every call of that
// name, and the graph's tool never.
func TestPipeline_DuplicateToolNamesWithANestedPipeline(t *testing.T) {
	err := nestedToolProviders(t, []string{"recall"}, []string{"recall"})
	if err == nil {
		t.Fatal("expected a tool named like one of the nested virtual model to be refused")
	}
	for _, want := range []string{`"recall"`, "wiki", "assistant"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("expected the error to mention %s, got %q", want, err)
		}
	}
	if err := nestedToolProviders(t, []string{"wiki_recall"}, []string{"memory_recall"}); err != nil {
		t.Fatalf("distinct names across the nesting pass, got %v", err)
	}
}

// The streaming loop drops a request tool named like a pipeline tool too.
func TestToolLoopClient_PipelineToolShadowsRequestToolWhenStreaming(t *testing.T) {
	inner := &toolsRecorder{scriptedClient: scriptedClient{responses: []*scriptedResponse{{content: "done"}}}}
	c := pipeline.NewToolLoopClient(inner, []llm.Tool{newEchoTool("search")}, 0, 0, nil)
	stream, err := c.ChatCompletionStream(context.Background(),
		llm.WithMessages(llm.NewMessage(llm.RoleUser, "hi")),
		llm.WithTools(newEchoTool("search"), newEchoTool("weather")))
	if err != nil {
		t.Fatalf("ChatCompletionStream: %v", err)
	}
	for range stream {
	}
	if len(inner.tools) == 0 {
		t.Fatal("the model was never called")
	}
	if got := strings.Join(inner.tools[0], ","); got != "weather,search" {
		t.Errorf("expected the request's search dropped, got %q", got)
	}
}
