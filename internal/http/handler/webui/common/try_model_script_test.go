package common

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// tryModelScriptHarness loads xolo.js over a document reduced to the panel's
// container and two buttons, and plays the clicks around the loading of the
// bundle.
const tryModelScriptHarness = `
const fs = require("fs");
const assert = require("assert");
const handlers = {};
let head = [];
let root;
function container() {
  return {
    isConnected: true,
    cleared: 0,
    getAttribute(name) { return { "data-style-url": "/editor.css?v=1", "data-script-url": "/editor.js?v=1" }[name]; },
    replaceChildren() { this.cleared++; },
  };
}
function button(name) {
  const attrs = { "data-try-model": name };
  return {
    attrs,
    closest(selector) { return selector === "[data-try-model]" ? this : null; },
    getAttribute(attr) { return attrs[attr]; },
    setAttribute(attr, value) { attrs[attr] = value; },
    removeAttribute(attr) { delete attrs[attr]; },
  };
}
global.window = {};
global.document = {
  addEventListener(name, handler) { (handlers[name] = handlers[name] || []).push(handler); },
  querySelectorAll() { return []; },
  querySelector(selector) { return head.find((node) => node.href && selector.includes(node.href)) || null; },
  getElementById(id) { return id === "model-chat-root" ? root : null; },
  createElement(tag) { return { tag, remove() { head = head.filter((node) => node !== this); } }; },
  head: { appendChild(node) { head.push(node); } },
};
console.error = () => {};
eval(fs.readFileSync(process.argv[2], "utf8"));
const fire = (name, event) => (handlers[name] || []).forEach((handler) => handler(event));
const click = (target) => fire("click", { target });
const settle = () => new Promise((resolve) => setTimeout(resolve));
const loading = () => head.map((node) => node.src || node.href);

(async () => {
  const small = button("acme/small"), large = button("acme/large");
  root = container();
  assert.deepEqual(loading(), [], "nothing is loaded with the page");

  click(small);
  assert.deepEqual(loading(), ["/editor.css?v=1"]);
  assert.equal(small.attrs["aria-busy"], "true");
  click(large);
  assert.equal(root.triedModel, "acme/large", "the last model clicked wins");
  head[0].onload();
  await settle();
  assert.deepEqual(loading(), ["/editor.css?v=1", "/editor.js?v=1"], "one load for both clicks");

  head[1].onerror();
  await settle();
  assert.deepEqual(loading(), ["/editor.css?v=1"], "a failed script is removed");
  assert.ok(!("aria-busy" in small.attrs));

  click(small);
  await settle();
  assert.deepEqual(loading(), ["/editor.css?v=1", "/editor.js?v=1"], "the next click tries again");
  root.mounted = true;
  head[1].onload();
  await settle();
  click(large);
  await settle();
  assert.deepEqual(loading(), ["/editor.css?v=1"], "the mounted bundle hears the clicks itself");
  assert.equal(root.triedModel, "acme/small");

  fire("htmx:historyRestore", {});
  assert.equal(root.cleared, 0, "a live panel is kept");
  root = container();
  fire("htmx:historyRestore", {});
  assert.equal(root.cleared, 1, "a restored panel is a dead copy");
})().catch((error) => { console.log(error.stack); process.exit(1); });
`

// The bundle of the conversation panel is only worth its download once a model
// is tried (#433). Skipped where Node.js is not installed.
func TestTryModelScriptLoadsTheBundleOnTheFirstClick(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	script, err := assetsFS.ReadFile("assets/js/xolo.js")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "xolo.js")
	harnessPath := filepath.Join(dir, "harness.js")
	if err := os.WriteFile(scriptPath, script, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(harnessPath, []byte(tryModelScriptHarness), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, harnessPath, scriptPath).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
