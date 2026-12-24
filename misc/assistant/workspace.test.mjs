// Runs the workspace of the assistant, as the editor uses it, on the shell
// `make assistant-assets` built.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { gunzipSync } from "node:zlib";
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
  assert.equal(await run("jq -r .configSchema.type nodes/model.json; ls nodes"), "object\ngenerator.json\nmodel.json\nscript-processor.json\nsink.json\n");
  const back = await workspace.collect(signal);
  assert.deepEqual(back.graph.nodes.find(n => n.id === "it's").data.config, graph.nodes[3].data.config);
  assert.deepEqual(back.graph.edges, graph.edges);
});

test("the files of the agent are kept until the canvas changes", async () => {
  const { workspace, run } = await open();
  await workspace.load(graph);
  await run("echo draft > scripts/draft.tengo");
  assert.equal(await workspace.load(graph), false);
  assert.equal(await run("cat scripts/draft.tengo"), "draft\n");
  assert.equal(await workspace.load({ ...graph, nodes: graph.nodes.slice(0, 3) }), true);
  assert.equal(await run("ls scripts"), "");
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

test("a long output is cut in the middle", async () => {
  const { workspace } = await open();
  const { stdout } = await workspace.run("seq 1 20000", signal);
  assert.ok(stdout.length < 12_200);
  assert.match(stdout, /^1\n2\n[\s\S]*characters left out[\s\S]*20000\n$/);
});
