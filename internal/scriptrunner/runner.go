// Package scriptrunner compiles and runs the Tengo scripts of the
// script-processor nodes. The plugin that serves the requests and the module
// that checks scripts in the pipeline editor share it, so that a script tried
// in the editor behaves as it will in production.
package scriptrunner

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/d5/tengo/v2"
	"github.com/d5/tengo/v2/stdlib"
)

const (
	// DefaultTimeout is the time a script may run before the node fails.
	DefaultTimeout = 500 * time.Millisecond
	// MaxTimeout caps what an administrator may configure: a script is a
	// small transformation on the request path, not a computation.
	MaxTimeout = 10 * time.Second
	// MaxScriptLength bounds the script a node may hold, in characters. Compiling
	// cannot be interrupted, so the only way to bound it is to bound its
	// input. The schema's maxLength and the textarea's maxlength are counted
	// in UTF-16 units, at least one per character: the editor is at least as
	// strict as this count, so it never accepts a script the save refuses.
	MaxScriptLength = 64 << 10
	// maxAllocs caps the objects a run allocates.
	maxAllocs = 1 << 20
)

// runnerScript imports the user's module, calls it with ctx, and stores the result.
// Uses := at top-level so the global pre-declaration is updated.
const runnerScript = `proc := import("process"); result = proc(ctx)`

// Input is what a script receives as its ctx argument.
type Input struct {
	// Request is the LLM request body entering the node, with the messages
	// entering it.
	Request map[string]interface{}
	// Inputs holds the values of the connected input ports.
	Inputs map[string]interface{}
	// Headers holds the request headers the instance allows plugins to read.
	Headers map[string]interface{}
}

// Validate reports a script too large to be compiled within the bound.
// It counts characters (code points); the editor's UTF-16 count is never
// smaller for the same text, so an accepted script passes here too.
func Validate(script string) error {
	if n := utf8.RuneCountInString(script); n > MaxScriptLength {
		return fmt.Errorf("script-processor: script is %d characters, at most %d are allowed", n, MaxScriptLength)
	}
	return nil
}

// Timeout is the limit a node configures in milliseconds: DefaultTimeout when
// unset, capped at MaxTimeout.
func Timeout(ms int) time.Duration {
	if ms <= 0 {
		return DefaultTimeout
	}
	// Compare before multiplying: a huge value would overflow the Duration
	// and come out negative.
	if time.Duration(ms) > MaxTimeout/time.Millisecond {
		return MaxTimeout
	}
	return time.Duration(ms) * time.Millisecond
}

// Check reports whether script compiles as Run would compile it, without
// running it.
func Check(script string) error {
	_, err := compile(context.Background(), script, Input{})
	return err
}

// Run calls the function script exports with input and returns the map it
// returned: {outputs: {...}, messages: [...]}. A script that is too long is
// refused rather than compiled unbounded: a configuration may have been saved
// before the bound existed, or seeded past the form.
//
// timeout bounds the compile and the run, time.sleep included, whatever the
// deadline of ctx; zero or less means DefaultTimeout. It needs a runtime with several threads: under WebAssembly
// nothing wakes the timer while the script runs, and the host has to
// interrupt the module itself.
func Run(ctx context.Context, script string, input Input, timeout time.Duration) (map[string]interface{}, error) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	// The script's own deadline bounds the run, including time.sleep. Record
	// the moment it ends so a failure can tell it from the caller's deadline
	// or cancellation: only a budget that has actually run out is the limit.
	budgetEnd := time.Now().Add(timeout)
	runCtx, cancel := context.WithDeadline(ctx, budgetEnd)
	defer cancel()

	compiled, err := compile(runCtx, script, input)
	if err != nil {
		return nil, err
	}
	expiredBeforeRun := runCtx.Err() != nil
	if err := compiled.RunContext(runCtx); err != nil {
		return nil, classifyRunError(ctx, runCtx, expiredBeforeRun && !time.Now().Before(budgetEnd), err)
	}
	if expiredBeforeRun && runCtx.Err() != nil {
		// Compiling consumed the whole limit: RunContext may have finished
		// before the VM noticed its context was over.
		return nil, classifyCompileOverrun(ctx, runCtx, budgetEnd)
	}

	result, ok := compiled.Get("result").Value().(map[string]interface{})
	if !ok {
		return nil, errors.New("script-processor: script must return a map {outputs: {...}, messages: [...]}")
	}
	return result, nil
}

// compile validates and compiles script, its times.sleep bound to ctx.
func compile(ctx context.Context, script string, input Input) (*tengo.Compiled, error) {
	if err := Validate(script); err != nil {
		return nil, err
	}

	// Register user script as a source module named "process".
	mods := stdlib.GetModuleMap("json", "math", "text", "rand", "times")
	mods.AddBuiltinModule("times", sleepableTimes(ctx))
	mods.AddSourceModule("process", []byte(script))

	s := tengo.NewScript([]byte(runnerScript))
	s.SetImports(mods)
	s.SetMaxAllocs(maxAllocs)

	if err := s.Add("ctx", map[string]interface{}{
		"request": orEmpty(input.Request),
		"inputs":  orEmpty(input.Inputs),
		"headers": orEmpty(input.Headers),
	}); err != nil {
		return nil, fmt.Errorf("script-processor: inject ctx: %w", err)
	}
	if err := s.Add("result", map[string]interface{}{}); err != nil {
		return nil, fmt.Errorf("script-processor: init result: %w", err)
	}

	compiled, err := s.Compile()
	if err != nil {
		return nil, fmt.Errorf("script-processor: compile: %w", err)
	}
	return compiled, nil
}

// orEmpty gives a script an empty map to read rather than none.
func orEmpty(m map[string]interface{}) map[string]interface{} {
	if m == nil {
		return map[string]interface{}{}
	}
	return m
}

// scriptLimitExceeded words a failure of the script's own limit, keeping the
// wrapped error for the caller.
func scriptLimitExceeded(err error) error {
	return fmt.Errorf("script-processor: script exceeded its time limit: %w", err)
}

// classifyCompileOverrun words a failure of a run that started with its
// context already expired. The script's own limit is named only when that
// budget has ended, the expiry is a deadline, and the caller is still live:
// a cancellation, a caller deadline that fired first, or an expiry before the
// budget's end was the caller's and keeps the generic wording.
func classifyCompileOverrun(ctx, runCtx context.Context, budgetEnd time.Time) error {
	if !time.Now().Before(budgetEnd) && errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		return scriptLimitExceeded(runCtx.Err())
	}
	return fmt.Errorf("script-processor: run: %w", runCtx.Err())
}

// classifyRunError words an error returned by RunContext. A run that started
// with the script's own budget already spent by the compile is a time-limit
// failure, provided the caller is still live: the limit ran out before the
// script ran, whoever else has given up. When the caller's own deadline or
// cancellation is the one that expired, the error keeps the generic wording.
//
// Repeated in classifyCompileOverrun, which words the same failure when
// RunContext returned no error: both paths must attribute alike.
func classifyRunError(ctx, runCtx context.Context, budgetSpent bool, err error) error {
	if budgetSpent && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return scriptLimitExceeded(err)
	}
	return scriptRunError(ctx, runCtx, err)
}

// scriptRunError tells the script's own time limit from a failure of the run
// or the end of the caller's deadline. A genuine script error that happens to
// coincide with the expiry keeps its own message: only an error that is the
// context's own is attributed to the limit.
func scriptRunError(ctx, runCtx context.Context, err error) error {
	// The script's own limit only: when the caller's deadline has expired,
	// the cutoff is not the script's fault.
	if errors.Is(err, context.DeadlineExceeded) && errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		return scriptLimitExceeded(err)
	}
	return fmt.Errorf("script-processor: run: %w", err)
}
