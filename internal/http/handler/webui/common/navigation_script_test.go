package common

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// navigationScriptHarness loads xolo.js over a document reduced to its <html>
// attributes, and plays the requests HTMX announces.
const navigationScriptHarness = `
const fs = require("fs");
const assert = require("assert");
const handlers = {};
const attrs = {};
let timers = [];
global.setTimeout = (callback) => { timers.push(callback); return callback; };
global.clearTimeout = (id) => { timers = timers.filter((callback) => callback !== id); };
global.window = {};
global.document = {
  addEventListener(name, handler) { (handlers[name] = handlers[name] || []).push(handler); },
  querySelectorAll() { return []; },
  documentElement: {
    offsetWidth: 0,
    setAttribute(name, value) { attrs[name] = value; },
    removeAttribute(name) { delete attrs[name]; },
  },
};
eval(fs.readFileSync(process.argv[2], "utf8"));
const state = () => attrs["data-navigation"];
const elapse = () => { const due = timers; timers = []; due.forEach((callback) => callback()); };
const send = (detail, name = "htmx:beforeSend") => {
  let end = () => {};
  const xhr = { addEventListener(event, handler) { assert.equal(event, "loadend"); end = handler; } };
  handlers[name].forEach((handler) => handler({ detail: { ...detail, xhr } }));
  return () => end();
};

const first = send({ boosted: true, target: { id: "content" } });
assert.equal(state(), "loading");
const second = send({ boosted: true, target: { id: "content" } });
first();
assert.equal(state(), "loading", "another page is still on its way");
second();
assert.equal(state(), "done");

const third = send({ target: { id: "content" } });
elapse();
assert.equal(state(), "loading", "the previous end does not hide a new navigation");
third();
elapse();
assert.equal(state(), undefined);

send({ target: { id: "users-rows" } });
send({});
assert.equal(state(), undefined, "a request for a part of the page shows nothing");

const back = send({ path: "/models" }, "htmx:historyCacheMiss");
assert.equal(state(), "loading");
back();
assert.equal(state(), "done");
`

// A boosted navigation shows nothing in the browser itself. Skipped where
// Node.js is not installed.
func TestNavigationScriptFollowsTheRequestsForAPage(t *testing.T) {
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
	if err := os.WriteFile(harnessPath, []byte(navigationScriptHarness), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, harnessPath, scriptPath).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
