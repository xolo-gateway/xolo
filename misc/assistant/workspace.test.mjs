// Runs the workspace of the assistant, as the editor uses it, on the shell
// `make assistant-assets` built.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { gunzipSync } from "node:zlib";
import { SCRIPT_EXAMPLE } from "../../frontend/src/assistant/prompt.ts";
import { COMMANDS, Workspace } from "../../frontend/src/assistant/workspace.ts";

const dir = new URL("../../internal/http/handler/webui/pipeline/assets/assistant/", import.meta.url);
const { Hardness } = await import(new URL("hardness.js", dir));
const wasm = name => gunzipSync(readFileSync(new URL(`${name}.wasm.gz`, dir)));
const source = await WebAssembly.compile(wasm("pipeline-check"));

const request = { name: "request", port_type: "request", required: true };
const types = [
  { type: "generator", label: "", description: "", inputPorts: [], outputPorts: [request] },
  { type: "sink", label: "", description: "", inputPorts: [{ name: "response", port_type: "response", required: true }], outputPorts: [] },
  {
    type: "model",
    label: "",
    description: "",
    inputPorts: [request, { name: "model_name", port_type: "string" }],
    outputPorts: [{ name: "response", port_type: "response" }],
    configSchema: '{"type":"object"}',
  },
  { type: "plugin", pluginName: "script-processor", label: "", description: "", inputPorts: [], outputPorts: [] },
  { type: "plugin", pluginName: "tuned", label: "", description: "", inputPorts: [], outputPorts: [], configSchema: '{"properties":{"text":{"type":"string"}}}' },
];
const models = [{ proxyName: "gpt", id: "1", kind: "model" }];
const position = { x: 0, y: 0 };
const script = "export func(ctx) { return {outputs: {name: \"gpt\"}} }";
const graph = {
  nodes: [
    { id: "gen", type: "generator", position, data: {} },
    { id: "llm", type: "model", position, data: { proxyName: "gpt" } },
    { id: "sink", type: "sink", position, data: {} },
    { id: "it's", type: "plugin", position, data: { pluginName: "script-processor", config: { script, outputs: [{ name: "name", portType: "string" }] } } },
  ],
  edges: [
    { id: "a", source: "gen", sourcePort: "request", target: "llm", targetPort: "request" },
    { id: "b", source: "llm", sourcePort: "response", target: "sink", targetPort: "response" },
  ],
};
const signal = new AbortController().signal;

async function open() {
  const modules = Object.fromEntries(COMMANDS.map(name => [name, { source }]));
  const workspace = await Workspace.open(await Hardness.load(wasm("hardness"), { modules }), types, models);
  return { workspace, run: async command => (await workspace.run(command, signal)).stdout };
}

test("the graph goes to the files and back unchanged", async () => {
  const { workspace, run } = await open();
  assert.equal(await workspace.load(graph), false);
  assert.equal(await run(`cat scripts/it\\'s.tengo`), script);
  assert.equal(await run("grep -c 'export func' graph.json"), "0\n", "the script is in its file only");
  assert.equal(await run("jq -r .configSchema.type nodes/model.json; ls nodes"), "object\ngenerator.json\nmodel.json\nscript-processor.json\nsink.json\ntuned.json\n");
  const back = await workspace.collect(signal);
  assert.deepEqual(back.graph.nodes.find(n => n.id === "it's").data.config, graph.nodes[3].data.config);
  assert.deepEqual(back.graph.edges, graph.edges);
});

test("the files of the agent are kept until the canvas changes", async () => {
  const { workspace, run } = await open();
  await workspace.load(graph);
  await run("echo draft > scripts/draft.tengo");
  assert.equal(await workspace.load(graph), false);
  const moved = graph.nodes.map(n => ({ ...n, position: { x: 50, y: 50 } }));
  assert.equal(await workspace.load({ ...graph, nodes: moved }), false, "a node that moved changes nothing");
  assert.equal(await run("cat scripts/draft.tengo"), "draft\n");
  await workspace.beside(graph);
  assert.equal(await workspace.load({ ...graph, nodes: graph.nodes.slice(0, 3) }), true);
  assert.equal(await run("ls scripts; ls | grep canvas"), "");
});

test("a graph that would not run is not collected", async () => {
  const { workspace, run } = await open();
  await workspace.load(graph);
  await run(`cd /tmp; echo 'export func(ctx) { return nope }' > "$HOME/scripts/it's.tengo"`);
  assert.match((await workspace.collect(signal)).problems, /^it's: script-processor: compile: .*'nope'/);
  await workspace.load({ ...graph, edges: [] });
  assert.match((await workspace.collect(signal)).problems, /sink\.response: required input/);
  await workspace.load(graph);
  await run(`cd ~; jq '(.nodes[] | select(.id == "llm") | .data.proxyName) = "claude"' graph.json > g && mv g graph.json`);
  assert.deepEqual(await workspace.collect(signal), { problems: 'llm: there is no model named "claude"; see models.json' });
});

test("a setting the node would ignore holds the graph back once", async () => {
  const { workspace } = await open();
  const tuned = { id: "t", type: "plugin", position, data: { pluginName: "tuned", config: { txt: "x" } } };
  await workspace.load({ ...graph, nodes: [...graph.nodes, tuned] });
  assert.match((await workspace.collect(signal)).problems, /^warning: t: unknown setting "txt"; it has text\n.*propose again/);
  assert.ok("graph" in (await workspace.collect(signal)));
});

test("every command starts from the workspace", async () => {
  const { run } = await open();
  await run("cd /tmp");
  assert.equal(await run("pwd"), "/home/user\n");
});

test("a next proposal starts from the names the canvas gave the nodes", async () => {
  const { workspace, run } = await open();
  await workspace.load(graph);
  const { graph: collected } = await workspace.collect(signal);
  const shown = { ...collected, nodes: collected.nodes.map(n => (n.id === "it's" ? { ...n, id: "mine-1x" } : n)) };
  await workspace.proposed(shown);
  assert.equal(await workspace.load(shown), false, "the member changed nothing");
  assert.equal(await run("ls scripts"), "mine-1x.tengo\n");
  assert.deepEqual((await workspace.collect(signal)).graph, shown);

  // A model writes the graph again from memory, under the first names.
  await run(`jq '(.nodes[] | select(.id == "mine-1x") | .id) = "it\\u0027s"' graph.json > g && mv g graph.json; mv scripts/mine-1x.tengo "scripts/it's.tengo"`);
  assert.equal(await run("ls scripts"), "it's.tengo\n");
  assert.deepEqual((await workspace.collect(signal)).graph, shown);
});

test("the example of a script given to the model runs", async () => {
  const { workspace, run } = await open();
  await workspace.load(graph);
  await run(`cat > scripts/ex.tengo <<'EOF'\n${SCRIPT_EXAMPLE}\nEOF`);
  const found = async content => {
    await run(`cat > ctx.json <<'EOF'\n${JSON.stringify({ request: { messages: [{ role: "user", content }] } })}\nEOF`);
    return run("script-run -ctx ctx.json scripts/ex.tengo | jq .outputs.found");
  };
  assert.equal(await found("see AB123456"), "true\n");
  assert.equal(await found("nothing"), "false\n");
  assert.deepEqual(Object.keys(await workspace.scriptsOf(`script-run "scripts/it's.tengo"`)), ["it's.tengo"]);
  assert.deepEqual(await workspace.scriptsOf("script-run scripts/an-ex.tengo"), {}, "not ex.tengo");
  assert.deepEqual(Object.keys(await workspace.scriptsOf("script-run scripts/it\\'s.tengo")), ["it's.tengo"]);
  assert.deepEqual(await workspace.scriptsOf("cd scripts && script-run ex.tengo; cat no.tengo"), { "ex.tengo": `${SCRIPT_EXAMPLE}\n` });
});

test("a long output is cut in the middle", async () => {
  const { workspace } = await open();
  const { stdout } = await workspace.run("seq 1 20000", signal);
  assert.ok(stdout.length < 12_200);
  assert.match(stdout, /^1\n2\n[\s\S]*characters left out[\s\S]*20000\n$/);
});
