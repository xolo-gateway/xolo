// Runs the commands of the assistant in its shell, as the browser will, from
// the files `make assistant-assets` built.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { before, test } from "node:test";
import { gunzipSync } from "node:zlib";

const dir = new URL("../../internal/http/handler/webui/pipeline/assets/assistant/", import.meta.url);
const { Hardness } = await import(new URL("hardness.js", dir));
const wasm = name => gunzipSync(readFileSync(new URL(`${name}.wasm.gz`, dir)));

const nodeTypes = [
  { type: "generator", outputPorts: [{ name: "request", port_type: "request" }] },
  { type: "sink", inputPorts: [{ name: "response", port_type: "response", required: true }] },
  {
    type: "model",
    inputPorts: [{ name: "request", port_type: "request", required: true }],
    outputPorts: [{ name: "response", port_type: "response" }],
  },
];
const graph = {
  nodes: [{ id: "gen", type: "generator" }, { id: "llm", type: "model", data: {} }, { id: "sink", type: "sink" }],
  edges: [{ id: "a", source: "gen", sourcePort: "request", target: "llm", targetPort: "request" }],
};

let shell;
before(async () => {
  const source = await WebAssembly.compile(wasm("pipeline-check"));
  const modules = Object.fromEntries(["validate", "script-check", "script-run", "jq"].map(name => [name, { source }]));
  shell = await Hardness.load(wasm("hardness"), { modules });
  shell.writeFile("node-types.json", JSON.stringify(nodeTypes));
  shell.writeFile("graph.json", JSON.stringify(graph));
});

function run(script) {
  const { stdout, stderr, exit_code } = shell.exec(script);
  return { stdout, stderr, exit_code };
}

test("a graph is corrected with jq until it is valid", () => {
  assert.deepEqual(run("validate"), {
    stdout: "llm: names no model: set proxyName or feed its model_name port\nsink.response: required input, nothing feeds it\n",
    stderr: "",
    exit_code: 1,
  });
  const fix = `jq '(.nodes[] | select(.id == "llm") | .data.proxyName) = "m"
    | .edges += [{id: "b", source: "llm", sourcePort: "response", target: "sink", targetPort: "response"}]' graph.json > new.json && mv new.json graph.json && validate`;
  assert.deepEqual(run(fix), { stdout: "ok\n", stderr: "", exit_code: 0 });
});

test("a script is checked, then run on a context", () => {
  shell.writeFile("scripts/n1.tengo", "export func(ctx) { return {outputs: {n: ctx.inputs.n * 2}} }");
  assert.equal(run("script-check scripts/n1.tengo").stdout, "ok\n");
  assert.equal(run(`echo '{"inputs": {"n": 21}}' > ctx.json && script-run -ctx ctx.json scripts/n1.tengo | jq -c .outputs`).stdout, '{"n":42}\n');
  const bad = run("echo 'export func(ctx) { return nope }' | script-check");
  assert.equal(bad.exit_code, 1);
  assert.match(bad.stdout, /unresolved reference 'nope'\n\tat process:1:27/);
});

test("a file whose name needs a backslash is written where it is read", () => {
  assert.deepEqual(run(String.raw`echo ok > scripts/it\'s.tengo && cat "scripts/it's.tengo"`), { stdout: "ok\n", stderr: "", exit_code: 0 });
  assert.equal(run(String.raw`name=a\ b; echo "$name"`).stdout, "a b\n");
});

test("the shell reaches nothing else", () => {
  assert.equal(run("curl http://localhost/").exit_code, 127);
});
