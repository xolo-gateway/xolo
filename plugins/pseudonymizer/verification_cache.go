package main

import "time"

const (
	// maxVerificationCacheBytes bounds what the verification cache holds, all
	// requests together. An entry costs go-anon's overhead plus its leaks.
	maxVerificationCacheBytes = 32 << 20
	// verificationCacheTTL is how long a report stays without being read:
	// long enough for the pauses of an agent session.
	verificationCacheTTL = time.Hour
)

// The verification cache lives in go-anon, which owns the key: it is built
// once per process, here, and handed to every Anonymize call of the plugin.
// The detection cache underneath already spares the recognizer on the texts
// it read; the verification still ran over the whole output on every request
// (#424), about a fifth of the time of a request replaying a long history.
// What is kept is the leaks a report holds, never the text nor the values
// found in it, under a digest keyed with a secret of the process.
