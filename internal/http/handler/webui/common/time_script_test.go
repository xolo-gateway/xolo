package common

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// timeScriptHarness loads xolo.js over a document reduced to what the
// timestamp conversion touches, fires the events it listens to, twice, and
// prints what each <time> element ended up with.
const timeScriptHarness = `
const fs = require("fs");
const handlers = {};
function element(datetime, layout) {
  const attrs = { datetime: datetime, "data-xolo-time": layout };
  let text = "fallback";
  const node = {
    writes: 0,
    title: "",
    getAttribute(name) { return name in attrs ? attrs[name] : null; },
    setAttribute(name, value) { attrs[name] = value; },
  };
  Object.defineProperty(node, "textContent", {
    get() { return text; },
    set(value) { text = value; node.writes++; },
  });
  return node;
}
const nodes = [
  element("2026-12-21T09:38:20Z", "02/01 15:04:05"),
  element("2026-12-21T23:30:00Z", "01/02/2006"),
  element("2026-07-01T12:00:00Z", "2006-01-02 15:04"),
  element("not a date", "15:04"),
];
global.window = {};
global.document = {
  addEventListener(name, handler) { (handlers[name] = handlers[name] || []).push(handler); },
  querySelectorAll(selector) { return selector === "time[data-xolo-time]" ? nodes : []; },
  querySelector() { return null; },
  getElementById() { return null; },
};
eval(fs.readFileSync(process.argv[2], "utf8"));
for (const name of ["DOMContentLoaded", "htmx:afterSettle", "htmx:oobAfterSwap", "htmx:historyRestore"]) {
  if (!handlers[name]) throw new Error("xolo.js does not listen to " + name);
  for (const handler of handlers[name]) handler({ target: document, detail: {} });
}
console.log(JSON.stringify(nodes.map((node) => ({ text: node.textContent, title: node.title, writes: node.writes }))));
`

// The fix of #309 is carried by the browser: the server only writes the
// instant and a fallback. This runs the conversion of xolo.js as a browser in
// each zone would, and is skipped where Node.js is not installed.
func TestTimeScriptRendersInTheBrowserZone(t *testing.T) {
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
	if err := os.WriteFile(harnessPath, []byte(timeScriptHarness), 0o600); err != nil {
		t.Fatal(err)
	}

	type rendered struct {
		Text   string `json:"text"`
		Title  string `json:"title"`
		Writes int    `json:"writes"`
	}
	// The elements of the harness, in order: a winter instant, an instant
	// near midnight UTC shown as a day, a summer instant, an unreadable one.
	cases := map[string][]rendered{
		"Europe/Paris": {
			{"21/12 10:38:20", "2026-12-21 10:38:20 UTC+01:00", 1},
			{"12/22/2026", "2026-12-22 00:30:00 UTC+01:00", 1},
			{"2026-07-01 14:00", "2026-07-01 14:00:00 UTC+02:00", 1},
			{"fallback", "", 0},
		},
		"UTC": {
			{"21/12 09:38:20", "2026-12-21 09:38:20 UTC+00:00", 1},
			{"12/21/2026", "2026-12-21 23:30:00 UTC+00:00", 1},
			{"2026-07-01 12:00", "2026-07-01 12:00:00 UTC+00:00", 1},
			{"fallback", "", 0},
		},
		"America/St_Johns": {
			{"21/12 06:08:20", "2026-12-21 06:08:20 UTC-03:30", 1},
			{"12/21/2026", "2026-12-21 20:00:00 UTC-03:30", 1},
			{"2026-07-01 09:30", "2026-07-01 09:30:00 UTC-02:30", 1},
			{"fallback", "", 0},
		},
		"Asia/Kolkata": {
			{"21/12 15:08:20", "2026-12-21 15:08:20 UTC+05:30", 1},
			{"12/22/2026", "2026-12-22 05:00:00 UTC+05:30", 1},
			{"2026-07-01 17:30", "2026-07-01 17:30:00 UTC+05:30", 1},
			{"fallback", "", 0},
		},
	}
	for zone, want := range cases {
		t.Run(zone, func(t *testing.T) {
			cmd := exec.Command(node, harnessPath, scriptPath)
			cmd.Env = append(os.Environ(), "TZ="+zone)
			out, err := cmd.Output()
			if err != nil {
				if exit, ok := err.(*exec.ExitError); ok {
					t.Fatalf("node failed: %v\n%s", err, exit.Stderr)
				}
				t.Fatal(err)
			}
			var got []rendered
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("unreadable output %q: %v", out, err)
			}
			if len(got) != len(want) {
				t.Fatalf("got %d elements, want %d", len(got), len(want))
			}
			for i := range want {
				if got[i] != want[i] {
					t.Errorf("element %d: got %+v, want %+v", i, got[i], want[i])
				}
			}
		})
	}
}
