package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/pkg/pluginsdk"

	goanon "github.com/bornholm/go-anon"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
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
	if first == 0 {
		t.Fatal("the first turn never filled the verification cache")
	}

	// The verification output of a conversation is not verified again on
	// replay: the cache serves the report of the first turn.
	lookups := counted.lookups
	preRequestAs(t, p, "user-1", cfg, messages)
	if counted.stores != first {
		t.Errorf("%d stores after the replay, want the %d of the first turn", counted.stores, first)
	}
	if counted.lookups == lookups {
		t.Error("the replay never asked the verification cache")
	}
	// A different text is verified anew.
	preRequestAs(t, p, "user-1", cfg, append(messages, map[string]any{"role": "user", "content": "Et pour Alice ?"}))
	if counted.stores == first {
		t.Error("a new text was served from the verification cache")
	}
}

// Nothing verified for one member answers another, in the same organization or
// not: the time of a request would tell what someone else sent. The hash
// strategy gives the members of an organization the same output.
func TestPreRequest_VerificationCacheIsPerMember(t *testing.T) {
	if testing.Short() {
		t.Skip("needs the French CRF model")
	}
	host := newFakeUIHost()
	for _, org := range []string{"org-1", "org-2"} {
		host.secrets[[4]string{org, "pseudonymizer", "node-1", secretKeyHashHMAC}] = uiHexKey
	}
	raw, err := json.Marshal([]map[string]any{
		{"role": "system", "content": "Tu réponds en une phrase."},
		{"role": "user", "content": "Écris à Marie Martin (marie.martin@example.com)."},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, strategy := range []string{"tag", "hash"} {
		p := newPlugin()
		(&captureHost{HostClient: host}).attachTo(p)
		counted := &countingVerificationCache{VerificationCache: p.verifications}
		p.verifications = counted
		// send returns how many verifications ran, and how many were asked
		// of the cache.
		send := func(org, user string) (int, int) {
			t.Helper()
			stores, lookups := counted.stores, counted.lookups
			out, err := p.PreRequest(context.Background(), &proto.PreRequestInput{
				Ctx:          &proto.RequestContext{OrgId: org, UserId: user, NodeId: "node-1", SecretScopeId: org, ConfigJson: fmt.Sprintf(`{"language":"fr","strategy":%q}`, strategy)},
				MessagesJson: string(raw),
			})
			if err != nil || !out.Allowed {
				t.Fatalf("%s: PreRequest: %v, %+v", strategy, err, out)
			}
			return counted.stores - stores, counted.lookups - lookups
		}

		for _, who := range [][2]string{{"org-1", "user-1"}, {"org-1", "user-2"}, {"org-2", "user-1"}} {
			if ran, asked := send(who[0], who[1]); asked == 0 || ran != asked {
				t.Errorf("%s: first request of %v: %d verifications for %d lookups, want one each", strategy, who, ran, asked)
			}
		}
		if ran, asked := send("org-1", "user-1"); asked == 0 || ran != 0 {
			t.Errorf("%s: replay: %d verifications for %d lookups, want none", strategy, ran, asked)
		}
		if _, asked := send("org-1", ""); asked != 0 {
			t.Errorf("%s: a request without a user asked the cache %d times", strategy, asked)
		}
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
	newNode := func() (*Plugin, *captureHost, *countingVerificationCache) {
		host := &captureHost{HostClient: secrets}
		p := newPlugin()
		// Each node keeps a live cache: only the option decides.
		counted := &countingVerificationCache{VerificationCache: p.verifications}
		p.verifications = counted
		host.attachTo(p)
		return p, host, counted
	}
	cached, cachedHost, cachedCount := newNode()
	plain, plainHost, plainCount := newNode()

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
		if g, w := emitted(cachedHost), emitted(plainHost); !slices.Equal(g, w) {
			t.Errorf("turn %d: the events differ\ncache: %q\n  none: %q", turns, g, w)
		}
		if turns == 1 && cachedCount.stores == 0 {
			t.Error("the first turn never filled the verification cache")
		}
		if plainCount.lookups != 0 || plainCount.stores != 0 {
			t.Errorf("turn %d: the disabled cache was consulted (%d lookups, %d stores)", turns, plainCount.lookups, plainCount.stores)
		}
	}
}

// A leak reported by a blind recognizer is still reported when the report
// comes from the cache, and strict mode still blocks on it.
func TestPreRequest_VerificationCacheServesLeaks(t *testing.T) {
	for _, strict := range []bool{false, true} {
		cfg := attachmentConfig(t)
		cfg.Verification = true
		cfg.VerificationStrict = strict
		cfg.VerificationOnLeak = "allow"
		if strict {
			cfg.VerificationOnLeak = "block"
		}
		host := &captureHost{HostClient: newFakeUIHost()}
		p := newPlugin()
		counted := &countingVerificationCache{VerificationCache: p.verifications}
		p.verifications = counted
		host.attachTo(p)
		p.mu.Lock()
		if _, err := p.ensureStore(cfg); err != nil {
			t.Fatalf("ensure store: %v", err)
		}
		p.anons[cfg.Language] = goanon.NewAnonymizer(blindRecognizer{}, goanon.Config{Strategy: goanon.TagReplace, ConsistentMap: true})
		p.mu.Unlock()

		cfgJSON, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		msgs := []map[string]any{{"role": "user", "content": "Écrire à jean.dupont@example.com demain."}}
		run := func() *proto.PreRequestOutput {
			raw, err := json.Marshal(msgs)
			if err != nil {
				t.Fatal(err)
			}
			out, err := p.PreRequest(context.Background(), &proto.PreRequestInput{
				Ctx:          &proto.RequestContext{OrgId: "org-1", UserId: "user-1", NodeId: "node-1", ConfigJson: string(cfgJSON)},
				MessagesJson: string(raw),
			})
			if err != nil {
				t.Fatalf("PreRequest: %v", err)
			}
			return out
		}

		first := run()
		stored := counted.stores
		if stored == 0 {
			t.Fatal("the first turn never filled the verification cache")
		}
		firstEvent := host.waitForEventOfType(t, "sensitive-data.leak")
		host.settle()
		if strict && first.Allowed {
			t.Fatal("strict mode let the leak through on the first turn")
		}
		if !strict && !first.Allowed {
			t.Fatal("observation mode blocked the request on the first turn")
		}

		lookups := counted.lookups
		second := run()
		if counted.stores != stored {
			t.Fatalf("strict=%v: the replay verified again (%d stores, want %d)", strict, counted.stores, stored)
		}
		if counted.lookups == lookups {
			t.Fatalf("strict=%v: the replay never asked the verification cache", strict)
		}
		evts := waitForEventCount(t, host, "sensitive-data.leak", 2)
		if len(evts) != 2 {
			t.Fatalf("strict=%v: %d leak events after the replay, want 2", strict, len(evts))
		}
		if !slices.Equal(mapValues(evts[0].Attributes), mapValues(evts[1].Attributes)) || evts[0].Attributes["action"] != firstEvent.Attributes["action"] {
			t.Errorf("strict=%v: the replayed leak event differs: %v vs %v", strict, evts[1].Attributes, evts[0].Attributes)
		}
		if strict && second.Allowed {
			t.Error("strict mode let the leak through on the replay")
		}
		if !strict && !second.Allowed {
			t.Error("observation mode blocked the request on the replay")
		}
	}
}

// waitForEventCount waits until host holds want events of type. emitLeakEvent
// publishes from a goroutine that settling does not track.
func waitForEventCount(t *testing.T, host *captureHost, typ string, want int) []pluginsdk.Event {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if evts := host.eventsOfType(typ); len(evts) >= want {
			return evts
		}
		time.Sleep(10 * time.Millisecond)
	}
	return host.eventsOfType(typ)
}

func mapValues(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k + "=" + m[k]
	}
	return out
}

// The verification cache is shared by every request of the process: parallel
// requests replaying a history must not race on it.
func TestPreRequest_VerificationCacheConcurrentRequests(t *testing.T) {
	if testing.Short() {
		t.Skip("needs the French CRF model")
	}
	p := newPlugin()
	(&captureHost{HostClient: newFakeUIHost()}).attachTo(p)
	cfg := `{"language":"fr"}`

	var wg sync.WaitGroup
	errs := make(chan string, 4)
	for i := range 4 {
		wg.Go(func() {
			messages := conversation(2)
			messages = append(messages, map[string]any{"role": "user", "content": fmt.Sprintf("Tour de contrôle %d pour Alice Martin.", i)})
			raw, err := json.Marshal(messages)
			if err != nil {
				errs <- err.Error()
				return
			}
			for range 3 {
				out, err := p.PreRequest(context.Background(), &proto.PreRequestInput{
					Ctx:          &proto.RequestContext{OrgId: "org-1", UserId: fmt.Sprintf("user-%d", i), NodeId: "node-1", SecretScopeId: "org-1", ConfigJson: cfg},
					MessagesJson: string(raw),
				})
				if err != nil {
					errs <- err.Error()
					return
				}
				if !out.Allowed || out.ModifiedMessagesJson == "" {
					errs <- fmt.Sprintf("user-%d: nothing was pseudonymized: %+v", i, out)
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
