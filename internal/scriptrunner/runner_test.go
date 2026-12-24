package scriptrunner

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/d5/tengo/v2"
)

// Check compiles a script as Run does, without running it: what it accepts
// may still fail at run time, what it refuses never runs.
func TestCheck(t *testing.T) {
	for name, tc := range map[string]struct{ script, want string }{
		"valid":              {`export func(ctx) { return {outputs: {n: 1}} }`, ""},
		"not run":            {`export func(ctx) { for { } }`, ""},
		"imports":            {`text := import("text"); export func(ctx) { return {outputs: {s: text.to_upper("a")}} }`, ""},
		"unresolved name":    {`export func(ctx) { return nope }`, "process:1:27"},
		"unavailable module": {`os := import("os"); export func(ctx) { return {} }`, "module 'os' not found"},
		"too long":           {strings.Repeat("a", MaxScriptLength+1), "at most"},
	} {
		t.Run(name, func(t *testing.T) {
			err := Check(tc.script)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("Check: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// A script reads the three parts of its context, empty rather than undefined
// when the caller has none, and returns a map.
func TestRun(t *testing.T) {
	script := `export func(ctx) { return {outputs: {n: ctx.inputs.n, model: ctx.request.model, h: ctx.headers["X-A"]}} }`
	got, err := Run(context.Background(), script, Input{
		Request: map[string]interface{}{"model": "m"},
		Inputs:  map[string]interface{}{"n": 2.5},
		Headers: map[string]interface{}{"X-A": "b"},
	}, MaxTimeout)
	if err != nil {
		t.Fatal(err)
	}
	outputs, _ := got["outputs"].(map[string]interface{})
	if outputs["n"] != 2.5 || outputs["model"] != "m" || outputs["h"] != "b" {
		t.Errorf("outputs = %v", outputs)
	}

	if _, err := Run(context.Background(), `export func(ctx) { return {outputs: {n: len(ctx.inputs) + len(ctx.request) + len(ctx.headers)}} }`, Input{}, MaxTimeout); err != nil {
		t.Errorf("empty input: %v", err)
	}
	// No limit given is the default one, not a budget already spent.
	for _, timeout := range []time.Duration{0, -time.Second} {
		if _, err := Run(context.Background(), `export func(ctx) { return {} }`, Input{}, timeout); err != nil {
			t.Errorf("timeout %s: %v", timeout, err)
		}
	}
	if _, err := Run(context.Background(), `export func(ctx) { return 1 }`, Input{}, MaxTimeout); err == nil || !strings.Contains(err.Error(), "must return a map") {
		t.Errorf("error = %v, want a map to be required", err)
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
func TestTimeout(t *testing.T) {
	for name, tc := range map[string]struct {
		ms   int
		want time.Duration
	}{
		"unset uses the default":    {0, DefaultTimeout},
		"negative uses the default": {-1, DefaultTimeout},
		"configured":                {50, 50 * time.Millisecond},
		"capped":                    {60_000, MaxTimeout},
		"huge does not overflow":    {math.MaxInt, MaxTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Timeout(tc.ms); got != tc.want {
				t.Errorf("Timeout = %s, want %s", got, tc.want)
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
