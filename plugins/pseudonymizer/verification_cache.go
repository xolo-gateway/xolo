package main

import (
	"crypto/sha256"
	"time"

	goanon "github.com/bornholm/go-anon"

	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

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

// memberVerifications gives one member its own entries in the shared cache.
// go-anon's key only covers the material verified: without the member in it,
// the time a request takes would tell that someone else sent the same text, as
// detectionScope avoids for the detections.
type memberVerifications struct {
	goanon.VerificationCache
	orgID, userID string
}

// verificationsOf returns the part of cache the sender of reqCtx may read. It
// is nil, which verifies every time, for a request without a known user.
func verificationsOf(cache goanon.VerificationCache, reqCtx *proto.RequestContext) goanon.VerificationCache {
	if cache == nil || reqCtx.GetUserId() == "" {
		return nil
	}
	return memberVerifications{VerificationCache: cache, orgID: reqCtx.GetOrgId(), userID: reqCtx.GetUserId()}
}

func (c memberVerifications) Lookup(key goanon.VerificationKey) (*goanon.VerificationReport, bool) {
	return c.VerificationCache.Lookup(c.scoped(key))
}

func (c memberVerifications) Store(key goanon.VerificationKey, report *goanon.VerificationReport) {
	c.VerificationCache.Store(c.scoped(key), report)
}

// scoped derives the key of the member from key, already keyed with a secret
// of the process.
func (c memberVerifications) scoped(key goanon.VerificationKey) goanon.VerificationKey {
	h := sha256.New()
	for _, field := range []string{c.orgID, c.userID, string(key[:])} {
		writeField(h, field)
	}
	return goanon.VerificationKey(h.Sum(nil))
}
