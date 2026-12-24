package scriptrunner

import (
	"context"
	"time"

	"github.com/d5/tengo/v2"
	"github.com/d5/tengo/v2/stdlib"
)

// sleepableTimes returns the stdlib "times" module with a sleep that stops
// with ctx: the stock builtin calls time.Sleep on its whole argument, so the
// VM's abort flag, only read between instructions, cannot interrupt it and a
// long sleep would outlive the script's deadline. Every other member of the
// module computes on time values (even `after` compares two times, it is not
// a timer), so none of them can outlive the VM: sleep is the only member
// that has to yield to ctx.
func sleepableTimes(ctx context.Context) map[string]tengo.Object {
	src := stdlib.BuiltinModules["times"]
	attrs := make(map[string]tengo.Object, len(src))
	for name, object := range src {
		attrs[name] = object
	}
	attrs["sleep"] = &tengo.UserFunction{
		Name:  "sleep",
		Value: sleepUntilCanceled(ctx),
	}
	return attrs
}

// sleepUntilCanceled sleeps for the duration in nanoseconds the script asks
// for, returning as soon as ctx ends. A normal return yields undefined, like
// the stock function; an expired ctx yields ctx.Err() so the VM records the
// failure itself, whichever branch of RunContext's select wakes first. A bad
// argument is a runtime error (the same type the stdlib reports).
func sleepUntilCanceled(ctx context.Context) func(args ...tengo.Object) (tengo.Object, error) {
	return func(args ...tengo.Object) (tengo.Object, error) {
		if len(args) != 1 {
			return nil, tengo.ErrWrongNumArguments
		}
		ns, ok := tengo.ToInt64(args[0])
		if !ok {
			return nil, tengo.ErrInvalidArgumentType{
				Name:     "first",
				Expected: "int(compatible)",
				Found:    args[0].TypeName(),
			}
		}
		if ns <= 0 {
			return tengo.UndefinedValue, nil
		}
		timer := time.NewTimer(time.Duration(ns))
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return tengo.UndefinedValue, nil
		}
	}
}
