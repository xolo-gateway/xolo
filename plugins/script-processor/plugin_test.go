package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/d5/tengo/v2"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// The script reads the allowed request headers in ctx.headers, by canonical
// name, and finds the others undefined.
func TestPreRequest_ExposesHeaders(t *testing.T) {
	script := `export func(ctx) {
	return {outputs: {project: ctx.headers["X-Xolo-Project"], auth: is_undefined(ctx.headers["Authorization"])}}
}`
	config, _ := json.Marshal(Config{
		Script:  script,
		Outputs: []PortDef{{Name: "project", PortType: "string"}, {Name: "auth", PortType: "boolean"}},
	})

	for name, tc := range map[string]struct {
		headers string
		want    string
	}{
		"allowed header": {`{"X-Xolo-Project":"xolo-gateway/xolo"}`, `{"auth":true,"project":"xolo-gateway/xolo"}`},
		"no header":      {"", `{"auth":true,"project":null}`},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := (&Plugin{}).PreRequest(context.Background(), &proto.PreRequestInput{
				Ctx:   &proto.RequestContext{ConfigJson: string(config), HeadersJson: tc.headers},
				Model: `{"model":"m","messages":[]}`,
			})
			if err != nil {
				t.Fatalf("PreRequest: %v", err)
			}
			if out.GetOutputsJson() != tc.want {
				t.Fatalf("outputs = %s, want %s", out.GetOutputsJson(), tc.want)
			}
		})
	}
}

// On the Messages route the host folds the top-level system prompt into the
// messages and leaves the body as sent: the script reads the messages entering
// the node, so that returning them keeps the system prompt.
func TestPreRequest_ReadsTheMessagesEnteringTheNode(t *testing.T) {
	const body = `{"system":"policy","messages":[{"role":"user","content":"Jean"}]}`
	const folded = `[{"content":"policy","role":"system"},{"content":"Jean","role":"user"}]`
	for name, tc := range map[string]struct{ messages, want string }{
		"system prompt folded by the host": {folded, folded},
		"messages of the body":             {"", `[{"content":"Jean","role":"user"}]`},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := json.Marshal(map[string]any{"script": `export func(ctx) { return { messages: ctx.request["messages"] } }`})
			if err != nil {
				t.Fatal(err)
			}
			out, err := (&Plugin{}).PreRequest(context.Background(), &proto.PreRequestInput{
				Ctx: &proto.RequestContext{ConfigJson: string(cfg)}, Model: body, MessagesJson: tc.messages,
			})
			if err != nil {
				t.Fatal(err)
			}
			if out.ModifiedMessagesJson != tc.want {
				t.Errorf("messages = %s, want %s", out.ModifiedMessagesJson, tc.want)
			}
		})
	}
}

// A loop that allocates nothing still has to stop at the script's time
// limit: the node fails and the VM's goroutine ends instead of spinning.
func TestPreRequest_BoundsTheRunOfALoop(t *testing.T) {
	for name, tc := range map[string]struct {
		config Config
		// bound is the time PreRequest may take: a handful of the limit,
		// not the default's, so a configured limit has to be honoured.
		bound time.Duration
	}{
		"default limit": {
			config: Config{Script: `export func(ctx) { for { } }`},
			bound:  2 * time.Second,
		},
		"configured limit": {
			config: Config{Script: `export func(ctx) { for { } }`, TimeoutMs: 50},
			bound:  300 * time.Millisecond,
		},
	} {
		t.Run(name, func(t *testing.T) {
			config, err := json.Marshal(tc.config)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			_, err = (&Plugin{}).PreRequest(context.Background(), &proto.PreRequestInput{
				Ctx: &proto.RequestContext{ConfigJson: string(config)},
			})
			if err == nil {
				t.Fatal("PreRequest: want an error, got nil")
			}
			if elapsed := time.Since(start); elapsed > tc.bound {
				t.Errorf("PreRequest returned after %s, want less than %s", elapsed, tc.bound)
			}
			if want := "script-processor: script exceeded its time limit"; !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want it to contain %q", err, want)
			}
			// Uncounted goroutines named after the VM show up here; others
			// (timers of the runtime, other tests) are ignored.
			// RunContext waits for the VM's goroutine before returning.
			deadline := time.Now().Add(time.Second)
			for vmGoroutines() && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if vmGoroutines() {
				t.Error("the script's VM goroutine outlived PreRequest")
			}
		})
	}
}

// A caller shorter than timeout_ms whose deadline fires before the run is the
// caller's failure, not the script's limit: the script never got to spend its
// budget.
func TestPreRequest_CallerDeadlineBeforeTheRunIsNotTheScriptLimit(t *testing.T) {
	config, err := json.Marshal(Config{Script: `export func(ctx) { return {} }`, TimeoutMs: 5000})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	_, err = (&Plugin{}).PreRequest(ctx, &proto.PreRequestInput{
		Ctx: &proto.RequestContext{ConfigJson: string(config)},
	})
	if err == nil {
		t.Fatal("PreRequest: want an error, got nil")
	}
	if strings.Contains(err.Error(), "time limit") {
		t.Errorf("error = %q, want no script-limit attribution", err)
	}
	if want := "script-processor: run:"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want it to contain %q", err, want)
	}
}

// A caller's deadline is not the script's own limit: the failure names it
// as a run error, not as a script overrun.
func TestPreRequest_CallerDeadlineIsNotTheScriptLimit(t *testing.T) {
	config, err := json.Marshal(Config{Script: `export func(ctx) { for { } }`, TimeoutMs: 5000})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = (&Plugin{}).PreRequest(ctx, &proto.PreRequestInput{
		Ctx: &proto.RequestContext{ConfigJson: string(config)},
	})
	if err == nil {
		t.Fatal("PreRequest: want an error, got nil")
	}
	if strings.Contains(err.Error(), "time limit") {
		t.Errorf("error = %q, want no script-limit attribution", err)
	}
	if want := "script-processor: run:"; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want it to contain %q", err, want)
	}
}

// A run whose budget is already spent when it ends fails as a time-limit
// failure, even if RunContext returned before the VM noticed.
func TestScriptRunError(t *testing.T) {
	callerCanceled, cancelCaller := context.WithCancel(context.Background())
	cancelCaller()
	spent, cancelSpent := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelSpent()
	live := context.Background()

	for name, tc := range map[string]struct {
		ctx, runCtx context.Context
		err         error
		want        string
	}{
		"script limit":             {live, spent, context.DeadlineExceeded, "script exceeded its time limit"},
		"caller deadline first":    {spent, spent, context.DeadlineExceeded, "script-processor: run:"},
		"caller canceled":          {callerCanceled, callerCanceled, context.Canceled, "script-processor: run:"},
		"script failure, ctx live": {live, live, errors.New("boom"), "script-processor: run:"},
	} {
		t.Run(name, func(t *testing.T) {
			got := scriptRunError(tc.ctx, tc.runCtx, tc.err)
			if !strings.Contains(got.Error(), tc.want) {
				t.Errorf("error = %q, want it to contain %q", got, tc.want)
			}
		})
	}
}

// A compile that consumes the whole limit still fails: RunContext can return
// before the VM notices its context is over.
func TestPreRequest_LimitConsumedByCompile(t *testing.T) {
	// A script as large as the bound allows: compiling it takes far more
	// than 1 ms, while still fitting in maxScriptLength.
	var body strings.Builder
	body.WriteString("export func(ctx) {\n")
	for i := 0; body.Len()+32 < maxScriptLength; i++ {
		fmt.Fprintf(&body, "\tx%d := 1 + 1\n", i)
	}
	body.WriteString("\treturn {}\n}")
	if body.Len() > maxScriptLength {
		t.Fatalf("test script is %d bytes, want at most %d", body.Len(), maxScriptLength)
	}
	config, err := json.Marshal(Config{Script: body.String(), TimeoutMs: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = (&Plugin{}).PreRequest(context.Background(), &proto.PreRequestInput{
		Ctx: &proto.RequestContext{ConfigJson: string(config)},
	})
	if err == nil {
		// On a fast machine, compile and run both fit in 1 ms: the case
		// cannot be exercised here rather than the code being wrong.
		t.Skip("compile and run fit in the 1 ms limit on this machine")
	}
	if !strings.Contains(err.Error(), "script exceeded its time limit") {
		t.Errorf("error = %q, want a script time-limit failure", err)
	}
}

// A run that starts with the budget spent by the compile is a time-limit
// failure only while the caller is still live: an expiry of the caller's own
// belongs to the caller, and both wording paths must agree on that.
func TestClassifyRunError_CompileConsumedTheLimit(t *testing.T) {
	spent, cancelSpent := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelSpent()
	callerCanceled, cancelCaller := context.WithCancel(context.Background())
	cancelCaller()
	live := context.Background()

	t.Run("script overrun, caller live", func(t *testing.T) {
		err := classifyRunError(live, spent, true, context.DeadlineExceeded)
		if !strings.Contains(err.Error(), "script exceeded its time limit") {
			t.Errorf("error = %q, want a script time-limit failure", err)
		}
	})
	t.Run("script overrun, caller stopped too", func(t *testing.T) {
		err := classifyRunError(spent, spent, true, context.DeadlineExceeded)
		if strings.Contains(err.Error(), "time limit") {
			t.Errorf("error = %q, want no script-limit attribution", err)
		}
	})
	t.Run("budget intact at run start", func(t *testing.T) {
		err := classifyRunError(spent, live, false, context.DeadlineExceeded)
		if strings.Contains(err.Error(), "time limit") {
			t.Errorf("error = %q, want no script-limit attribution", err)
		}
	})
	t.Run("caller's deadline expired during the compile, budget intact", func(t *testing.T) {
		err := classifyRunError(spent, spent, false, context.DeadlineExceeded)
		if strings.Contains(err.Error(), "time limit") {
			t.Errorf("error = %q, want no script-limit attribution", err)
		}
	})
	t.Run("caller's deadline fired during the compile, script overran too", func(t *testing.T) {
		err := classifyCompileOverrun(spent, spent, time.Now().Add(-time.Second))
		if strings.Contains(err.Error(), "time limit") {
			t.Errorf("error = %q, want no script-limit attribution", err)
		}
	})
	t.Run("caller canceled while the compile overran", func(t *testing.T) {
		err := classifyCompileOverrun(callerCanceled, callerCanceled, time.Now().Add(-time.Second))
		if strings.Contains(err.Error(), "time limit") {
			t.Errorf("error = %q, want no script-limit attribution", err)
		}
	})
	t.Run("compile overrun, caller live", func(t *testing.T) {
		err := classifyCompileOverrun(live, spent, time.Now().Add(-time.Second))
		if !strings.Contains(err.Error(), "script exceeded its time limit") {
			t.Errorf("error = %q, want a script time-limit failure", err)
		}
	})
	t.Run("script overrun with the budget not spent", func(t *testing.T) {
		err := classifyCompileOverrun(live, spent, time.Now().Add(time.Hour))
		if strings.Contains(err.Error(), "time limit") {
			t.Errorf("error = %q, want no script-limit attribution", err)
		}
	})
	t.Run("genuine script error during a compile overrun", func(t *testing.T) {
		err := classifyRunError(spent, spent, true, errors.New("boom"))
		if strings.Contains(err.Error(), "time limit") {
			t.Errorf("error = %q, want no script-limit attribution", err)
		}
	})
}

// An empty limit keeps the default, and a configured limit is capped.
func TestConfig_ScriptTimeout(t *testing.T) {
	for name, tc := range map[string]struct {
		ms   int
		want time.Duration
	}{
		"unset uses the default":    {0, defaultScriptTimeout},
		"negative uses the default": {-1, defaultScriptTimeout},
		"configured":                {50, 50 * time.Millisecond},
		"capped":                    {60_000, maxScriptTimeout},
		"huge does not overflow":    {math.MaxInt, maxScriptTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			if got := (Config{TimeoutMs: tc.ms}).scriptTimeout(); got != tc.want {
				t.Errorf("scriptTimeout = %s, want %s", got, tc.want)
			}
		})
	}
}

// A script that sleeps past its time limit stops at the limit: the stock
// times.sleep would sleep on, uninterruptible, and outlive the deadline.
func TestPreRequest_BoundsASleep(t *testing.T) {
	for name, tc := range map[string]struct {
		script string
		bound  time.Duration
		limit  int
	}{
		"sleep longer than the limit": {
			// Ten minutes, far past the 50 ms configured limit.
			script: `export func(ctx) { times := import("times"); times.sleep(600000000000); return {} }`,
			bound:  300 * time.Millisecond,
			limit:  50,
		},
		"sleep within the limit": {
			// Generous budget: the limit starts before the compile, so a loaded
			// runner must not turn a valid run into a failure.
			script: `export func(ctx) { times := import("times"); times.sleep(1000000); return {outputs: {ok: true}} }`,
			bound:  1200 * time.Millisecond,
			limit:  1000,
		},
	} {
		t.Run(name, func(t *testing.T) {
			config, err := json.Marshal(Config{Script: tc.script, TimeoutMs: tc.limit})
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			_, err = (&Plugin{}).PreRequest(context.Background(), &proto.PreRequestInput{
				Ctx: &proto.RequestContext{ConfigJson: string(config)},
			})
			if elapsed := time.Since(start); elapsed > tc.bound {
				t.Errorf("PreRequest returned after %s, want less than %s", elapsed, tc.bound)
			}
			if name == "sleep longer than the limit" {
				if err == nil || !strings.Contains(err.Error(), "script exceeded its time limit") {
					t.Errorf("error = %v, want a script time-limit failure", err)
				}
				return
			}
			if err != nil {
				t.Errorf("PreRequest: %v", err)
			}
		})
	}
}

// The sleep replacement keeps the module's other members and its error
// shapes.
func TestSleepableTimes_KeepsTheRestOfTheModule(t *testing.T) {
	attrs := sleepableTimes(context.Background())
	for _, name := range []string{"sleep", "parse_duration", "since", "until", "nanosecond"} {
		if _, ok := attrs[name]; !ok {
			t.Errorf("times module lost %q", name)
		}
	}
	sleep := attrs["sleep"]
	if _, err := sleep.Call(); err == nil {
		t.Error("sleep() with no argument: want an error")
	}
	if _, err := sleep.Call(&tengo.String{Value: "x"}); err == nil {
		t.Error("sleep(\"x\"): want an error")
	}
	if _, err := sleep.Call(&tengo.Int{Value: -1}); err != nil {
		t.Errorf("sleep(-1): %v", err)
	}
}

// A sleep whose context is already over fails, so the VM records the
// cancellation itself instead of finishing the script as a success.
func TestSleepUntilCanceled_ReturnsTheContextError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	attrs := sleepableTimes(ctx)
	if _, err := attrs["sleep"].Call(&tengo.Int{Value: int64(time.Minute)}); !errors.Is(err, context.Canceled) {
		t.Errorf("sleep on a cancelled context: error = %v, want context.Canceled", err)
	}
}

// vmGoroutines reports whether a goroutine running tengo's VM is alive.
func vmGoroutines() bool {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	return bytes.Contains(buf[:n], []byte("github.com/d5/tengo/v2.(*VM)."))
}
