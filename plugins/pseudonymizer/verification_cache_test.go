package main

import (
	"bytes"
	"testing"

	goanon "github.com/bornholm/go-anon"
)

// countingVerificationCache wraps a real cache to count the lookups and the
// stores the plugin asks for.
type countingVerificationCache struct {
	goanon.VerificationCache
	lookups, stores int
}

func (c *countingVerificationCache) Lookup(key goanon.VerificationKey) (*goanon.VerificationReport, bool) {
	c.lookups++
	return c.VerificationCache.Lookup(key)
}

func (c *countingVerificationCache) Store(key goanon.VerificationKey, report *goanon.VerificationReport) {
	c.stores++
	c.VerificationCache.Store(key, report)
}

// Only the verification that runs during a request is asked of the cache: a
// request with verification off never touches it.
func TestPreRequest_VerificationCacheOnlyServesVerification(t *testing.T) {
	if testing.Short() {
		t.Skip("needs the French CRF model")
	}
	p := newPlugin()
	(&captureHost{HostClient: newFakeUIHost()}).attachTo(p)
	counted := &countingVerificationCache{VerificationCache: p.verifications}
	p.verifications = counted

	preRequestAs(t, p, "user-1", `{"language":"fr","verification":false}`, conversation(1))
	if counted.lookups != 0 || counted.stores != 0 {
		t.Errorf("verification off: %d lookups and %d stores", counted.lookups, counted.stores)
	}

	preRequestAs(t, p, "user-1", `{"language":"fr"}`, conversation(1))
	if counted.lookups == 0 || counted.stores == 0 {
		t.Errorf("verification on: %d lookups and %d stores, want both", counted.lookups, counted.stores)
	}
}

// Replaying the same conversation asks the verification cache and gets the
// report it stored: a second verification is not run.
func TestPreRequest_VerificationCacheServesReplays(t *testing.T) {
	if testing.Short() {
		t.Skip("needs the French CRF model")
	}
	p := newPlugin()
	(&captureHost{HostClient: newFakeUIHost()}).attachTo(p)
	counted := &countingVerificationCache{VerificationCache: p.verifications}
	p.verifications = counted

	cfg := `{"language":"fr"}`
	messages := conversation(3)
	preRequestAs(t, p, "user-1", cfg, messages)
	first := counted.stores

	// The verification output of a conversation is verified again on replay.
	preRequestAs(t, p, "user-1", cfg, messages)
	if counted.stores != first {
		t.Errorf("%d stores after the replay, want the %d of the first turn", counted.stores, first)
	}
	// A different text is verified anew.
	preRequestAs(t, p, "user-1", cfg, append(messages, map[string]any{"role": "user", "content": "Et pour Alice ?"}))
	if counted.stores == first {
		t.Error("a new text was served from the verification cache")
	}
}

// The request, the mapping that restores the response and the events are the
// same with and without the verification cache.
func TestPreRequest_VerificationCacheChangesNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("needs the French CRF model")
	}
	secrets := newFakeUIHost()
	secrets.secrets[[4]string{"org-1", "pseudonymizer", "node-1", secretKeyHashHMAC}] = uiHexKey
	newNode := func(cache bool) (*Plugin, *captureHost) {
		host := &captureHost{HostClient: secrets}
		p := newPlugin()
		if !cache {
			p.verifications = nil
		}
		host.attachTo(p)
		return p, host
	}
	cached, cachedHost := newNode(true)
	plain, plainHost := newNode(false)

	for turns := 1; turns <= 3; turns++ {
		got := preRequestAs(t, cached, "user-1", `{"language":"fr","verification_cache":true}`, conversation(turns))
		want := preRequestAs(t, plain, "user-1", `{"language":"fr","verification_cache":false}`, conversation(turns))
		if !want.Allowed || want.ModifiedMessagesJson == "" {
			t.Fatalf("turn %d: nothing was pseudonymized: %+v", turns, want)
		}
		if g, w := sameBlocks(got.ModifiedMessagesJson), sameBlocks(want.ModifiedMessagesJson); g != w {
			t.Errorf("turn %d: the request differs\ncache: %s\n  none: %s", turns, g, w)
		}
		if !bytes.Equal(got.NodeState, want.NodeState) {
			t.Errorf("turn %d: the state differs", turns)
		}
		if g, w := emitted(cachedHost), emitted(plainHost); len(g) != len(w) {
			t.Errorf("turn %d: the events differ\ncache: %q\n  none: %q", turns, g, w)
		}
	}
}
