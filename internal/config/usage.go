package config

import (
	"fmt"
	"time"
)

// Usage configures what is kept of the requests beside their usage records.
type Usage struct {
	// TracesRetention is how long the trace of a request is kept — the spans
	// of its upstream attempts and pipeline nodes, which the request details
	// show — and the record of a request the provider failed. The usage
	// records the costs are read from are not affected. "0" keeps them
	// forever.
	TracesRetention time.Duration `env:"TRACES_RETENTION,expand" envDefault:"720h"`
	// FailureRecordTimeout bounds the write of a request the provider failed.
	// The write runs before the error response is sent, like the usage of a
	// successful request before its answer: it is how long a slow database
	// may delay that response. A write that runs out of it is dropped and
	// logged; the client gets its error all the same. Lower it to favour the
	// error latency over keeping every failure. "0" uses the default.
	FailureRecordTimeout time.Duration `env:"FAILURE_RECORD_TIMEOUT,expand" envDefault:"5s"`
}

func (c Usage) Validate() error {
	if c.FailureRecordTimeout < 0 || c.FailureRecordTimeout > time.Minute {
		return fmt.Errorf("XOLO_USAGE_FAILURE_RECORD_TIMEOUT must be between 0 and 1m")
	}
	if c.TracesRetention < 0 {
		return fmt.Errorf("XOLO_USAGE_TRACES_RETENTION must not be negative")
	}
	if c.TracesRetention > 0 && c.TracesRetention < time.Hour {
		return fmt.Errorf("XOLO_USAGE_TRACES_RETENTION must be at least 1h, or 0 to keep the traces forever")
	}
	return nil
}
