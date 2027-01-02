package main

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	goanon "github.com/bornholm/go-anon"
	"github.com/bornholm/go-anon/pkg/ner"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// countingRecognizer finds every "Alice" and records the texts it reads.
type countingRecognizer struct {
	mu    sync.Mutex
	reads []string
	err   error
	// surface replaces the surface form of the entities, when set.
	surface string
}

func (r *countingRecognizer) Recognize(_ context.Context, text string) ([]ner.Entity, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads = append(r.reads, text)
	if r.err != nil {
		return nil, r.err
	}
	var entities []ner.Entity
	for _, m := range regexp.MustCompile("Alice").FindAllStringIndex(text, -1) {
		e := ner.Entity{Text: text[m[0]:m[1]], Type: goanon.TypePER, Start: m[0], End: m[1], Confidence: 0.9}
		if r.surface != "" {
			e.Text = r.surface
		}
		entities = append(entities, e)
	}
	return entities, nil
}

func (r *countingRecognizer) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.reads)
}

func mustRecognize(t *testing.T, r goanon.Recognizer, ctx context.Context, text string) []ner.Entity {
	t.Helper()
	entities, err := r.Recognize(ctx, text)
	if err != nil {
		t.Fatalf("Recognize(%q): %v", text, err)
	}
	return entities
}

func TestCachingRecognizer_ReadsATextOnce(t *testing.T) {
	rec := &countingRecognizer{}
	cached := cachingRecognizer{rec: rec, cache: newDetectionCache(1<<20, time.Hour), identity: "a"}
	ctx := withDetectionScope(context.Background(), "org", "user")

	first := mustRecognize(t, cached, ctx, "Bonjour Alice")
	want := slices.Clone(first)
	// The caller may modify what it receives: the cache must not see it.
	first[0].Text, first[0].Start = "changed", 0

	second := mustRecognize(t, cached, ctx, "Bonjour Alice")
	if !slices.Equal(second, want) {
		t.Errorf("from the cache: %+v, want %+v", second, want)
	}
	second[0].Type = "changed"
	if third := mustRecognize(t, cached, ctx, "Bonjour Alice"); !slices.Equal(third, want) {
		t.Errorf("after a change by the caller: %+v, want %+v", third, want)
	}
	if rec.count() != 1 {
		t.Errorf("%d reads, want 1", rec.count())
	}

	// A text without entities is remembered too.
	mustRecognize(t, cached, ctx, "Bonjour")
	mustRecognize(t, cached, ctx, "Bonjour")
	if rec.count() != 2 {
		t.Errorf("%d reads, want 2", rec.count())
	}
}

func TestCachingRecognizer_SharesNothing(t *testing.T) {
	cache := newDetectionCache(1<<20, time.Hour)
	rec := &countingRecognizer{}
	reads := []struct {
		name, org, user, identity string
	}{
		{"first", "org", "user", "a"},
		{"another user", "org", "user-2", "a"},
		{"another organization", "org-2", "user", "a"},
		{"another recognizer", "org", "user", "b"},
		{"fields cut elsewhere", "orgu", "ser", "a"},
	}
	for i, read := range reads {
		ctx := withDetectionScope(context.Background(), read.org, read.user)
		mustRecognize(t, cachingRecognizer{rec: rec, cache: cache, identity: read.identity}, ctx, "Bonjour Alice")
		if rec.count() != i+1 {
			t.Errorf("%s: answered from the cache", read.name)
		}
	}
}

// The crf engine joins the tokens of an entity with a space, whatever separates
// them in the text.
func TestCachingRecognizer_KeepsSurfaceFormsJoinedAgain(t *testing.T) {
	tests := []struct{ name, text, surface string }{
		{"tokens glued in the text", "Voir Alice/Bob-Bob ici", "Alice / Bob - Bob"},
		{"tokens split by a tab", "Voir Alice\tBob-Bob ici", "Alice Bob-Bob"},
		{"a token left out", "Voir Alice (Bob-Bob ici", "Alice Bob-Bob"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &fixedRecognizer{entities: []ner.Entity{{
				Text: tt.surface, Type: goanon.TypePER, Start: len("Voir "), End: len(tt.text) - len(" ici"), Confidence: 0.9,
			}}}
			cache := newDetectionCache(1<<20, time.Hour)
			cached := cachingRecognizer{rec: rec, cache: cache, identity: "a"}
			ctx := withDetectionScope(context.Background(), "org", "user")
			for range 2 {
				if got := mustRecognize(t, cached, ctx, tt.text); !slices.Equal(got, rec.entities) {
					t.Errorf("entities = %+v, want %+v", got, rec.entities)
				}
			}
			if rec.reads != 1 {
				t.Errorf("%d reads, want 1", rec.reads)
			}
			if plain := detectionEntryOverhead + int(unsafe.Sizeof(cachedEntity{})); cache.bytes <= plain {
				t.Errorf("%d bytes counted: the words are left out", cache.bytes)
			}
		})
	}
}

// fixedRecognizer finds the same entities in every text.
type fixedRecognizer struct {
	entities []ner.Entity
	reads    int
}

func (r *fixedRecognizer) Recognize(context.Context, string) ([]ner.Entity, error) {
	r.reads++
	return slices.Clone(r.entities), nil
}

func TestCachingRecognizer_LeavesOutWhatItCannotKeep(t *testing.T) {
	user := withDetectionScope(context.Background(), "org", "user")
	tests := []struct {
		name string
		ctx  context.Context
		rec  *countingRecognizer
	}{
		{"no scope", context.Background(), &countingRecognizer{}},
		{"no user", withDetectionScope(context.Background(), "org", ""), &countingRecognizer{}},
		{"an error", user, &countingRecognizer{err: errModelBusy}},
		{"a surface form that is not in the text", user, &countingRecognizer{surface: "Bob"}},
		{"a surface form with its words in another order", user, &countingRecognizer{surface: "ice Al"}},
		{"a surface form with a space too many", user, &countingRecognizer{surface: "Al  ice"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cache := newDetectionCache(1<<20, time.Hour)
			cached := cachingRecognizer{rec: tt.rec, cache: cache, identity: "a"}
			for range 2 {
				if _, err := cached.Recognize(tt.ctx, "Bonjour Alice"); !errors.Is(err, tt.rec.err) {
					t.Fatalf("error = %v, want %v", err, tt.rec.err)
				}
			}
			if tt.rec.count() != 2 || len(cache.entries) != 0 {
				t.Errorf("%d reads and %d entries, want 2 and 0", tt.rec.count(), len(cache.entries))
			}
		})
	}

	t.Run("a cancelled request", func(t *testing.T) {
		cached := cachingRecognizer{rec: &countingRecognizer{}, cache: newDetectionCache(1<<20, time.Hour), identity: "a"}
		mustRecognize(t, cached, user, "Bonjour Alice")
		ctx, cancel := context.WithCancel(user)
		cancel()
		if _, err := cached.Recognize(ctx, "Bonjour Alice"); !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
	})
}

func TestDetectionCache_StaysWithinItsBounds(t *testing.T) {
	now := time.Unix(0, 0)
	cache := newDetectionCache(3*detectionEntryOverhead, time.Hour)
	cache.now = func() time.Time { return now }
	put := func(text string, entities int) detectionKey {
		key := cache.key(detectionScope{"org", "user"}, "a", text)
		cache.put(key, text, make([]ner.Entity, entities))
		return key
	}
	kept := func(key detectionKey, text string) bool {
		_, ok := cache.get(key, text)
		return ok
	}

	a, b, c := put("a", 0), put("b", 0), put("c", 0)
	if !kept(a, "a") {
		t.Fatal("a dropped while the cache has room")
	}
	d := put("d", 0)
	if kept(b, "b") {
		t.Error("b kept, though unread for the longest")
	}
	if !kept(a, "a") || !kept(c, "c") || !kept(d, "d") {
		t.Error("an entry read since was dropped")
	}

	// The entities count, not only the entries: ten empty entries fit, and one
	// with entities worth seven of them leaves room for two.
	cache = newDetectionCache(10*detectionEntryOverhead, time.Hour)
	cache.now = func() time.Time { return now }
	for i := range 10 {
		put(fmt.Sprint(i), 0)
	}
	if len(cache.entries) != 10 {
		t.Fatalf("%d empty entries, want 10", len(cache.entries))
	}
	entities := 7 * detectionEntryOverhead / int(unsafe.Sizeof(cachedEntity{}))
	put("e", entities)
	if cache.bytes > cache.maxBytes || len(cache.entries) != 3 {
		t.Errorf("%d bytes in %d entries, want at most %d in 3", cache.bytes, len(cache.entries), cache.maxBytes)
	}
	before := len(cache.entries)
	put("f", 10_000)
	if len(cache.entries) != before {
		t.Error("an entry larger than the cache emptied it")
	}

	// Written twice, an entry counts once.
	cache = newDetectionCache(1<<20, time.Hour)
	cache.now = func() time.Time { return now }
	a = put("a", 1)
	size := cache.bytes
	put("a", 1)
	if cache.bytes != size || len(cache.entries) != 1 || cache.recent.Len() != 1 {
		t.Errorf("written twice: %d bytes in %d entries, want %d in 1", cache.bytes, len(cache.entries), size)
	}

	// Each read gives the entry another hour.
	now = now.Add(59 * time.Minute)
	if !kept(a, "a") {
		t.Error("dropped before it expired")
	}
	now = now.Add(59 * time.Minute)
	if !kept(a, "a") {
		t.Error("dropped an hour after it was written, though read since")
	}
	now = now.Add(time.Hour)
	if kept(a, "a") || cache.bytes != 0 || len(cache.entries) != 0 {
		t.Errorf("expired, but %d bytes in %d entries are left", cache.bytes, len(cache.entries))
	}
}

func TestDetectionCache_ConcurrentRequests(t *testing.T) {
	cached := cachingRecognizer{rec: &countingRecognizer{}, cache: newDetectionCache(5*detectionEntryOverhead, time.Hour), identity: "a"}
	var wg sync.WaitGroup
	for user := range 8 {
		wg.Go(func() {
			ctx := withDetectionScope(context.Background(), "org", fmt.Sprint(user%4))
			for i := range 200 {
				text := fmt.Sprintf("message %d de Alice", i%7)
				entities, err := cached.Recognize(ctx, text)
				if err != nil || len(entities) != 1 || entities[0].Text != "Alice" {
					t.Errorf("%q: %+v, %v", text, entities, err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestRecognizerIdentity(t *testing.T) {
	crf := defaultConfig()
	indecis := defaultConfig()
	indecis.Engine = engineIndecis
	stricter := crf
	stricter.MinConfidence = 0.5
	blocked := crf
	blocked.Blocklist = map[string][]string{"PER": {"Alice"}}

	base := recognizerIdentity(crf, "fr", "v1")
	for name, other := range map[string]string{
		"engine":    recognizerIdentity(indecis, "fr", "v1"),
		"threshold": recognizerIdentity(stricter, "fr", "v1"),
		"blocklist": recognizerIdentity(blocked, "fr", "v1"),
		"language":  recognizerIdentity(crf, "en", "v1"),
		"model":     recognizerIdentity(crf, "fr", "v2"),
	} {
		if other == base {
			t.Errorf("another %s keeps the identity", name)
		}
	}
	if recognizerIdentity(indecis, "fr", "v1") != recognizerIdentity(indecis, "en", "v1") {
		t.Error("the language changes the identity of the indecis engine, whose model reads them all")
	}
}

func TestFilesIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model")
	identity := func(content string, roles ...string) string {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		files := map[string]string{}
		for _, role := range roles {
			files[role] = path
		}
		id, err := filesIdentity(files)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	base := identity("v1", "model", "clusters")
	if identity("v1", "clusters", "model") != base {
		t.Error("the same files give another identity")
	}
	if identity("v2", "model", "clusters") == base {
		t.Error("a new release of a file keeps the identity")
	}
	if identity("v1", "model") == base {
		t.Error("a missing file keeps the identity")
	}
	if _, err := filesIdentity(map[string]string{"model": path + ".missing"}); err == nil {
		t.Error("no error for a file that cannot be read")
	}
}

// conversation returns the first turns of an agent session, each request
// sending the history back.
func conversation(turns int) []map[string]any {
	messages := []map[string]any{{"role": "system", "content": "Tu assistes Jean Dupont, de la mairie de Lyon."}}
	for i := range turns {
		id := fmt.Sprintf("call-%d", i)
		messages = append(messages,
			map[string]any{"role": "user", "content": fmt.Sprintf("Étape %d : écris à Marie Martin (marie.martin@example.com), à Grenoble, au sujet de Jean Dupont.", i)},
			map[string]any{"role": "assistant", "content": "D'accord.", "tool_calls": []any{map[string]any{
				"id": id, "type": "function",
				"function": map[string]any{"name": "send", "arguments": fmt.Sprintf(`{"to":"marie.martin@example.com","body":"Rendez-vous %d avec Paul Bernard"}`, i)},
			}}},
			map[string]any{"role": "tool", "tool_call_id": id, "content": fmt.Sprintf("Envoyé à Marie Martin, 06 12 34 56 %02d.", i)},
		)
	}
	return messages
}

func preRequestAs(t testing.TB, p *Plugin, user, cfgJSON string, messages []map[string]any) *proto.PreRequestOutput {
	t.Helper()
	raw, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	out, err := p.PreRequest(context.Background(), &proto.PreRequestInput{
		Ctx:          &proto.RequestContext{OrgId: "org-1", UserId: user, NodeId: "node-1", SecretScopeId: "org-1", ConfigJson: cfgJSON},
		MessagesJson: string(raw),
	})
	if err != nil {
		t.Fatalf("PreRequest: %v", err)
	}
	return out
}

// The request, the mapping that restores the response and the event are the
// same with and without the cache, whatever the engine and the strategy.
func TestPreRequest_DetectionCacheChangesNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("needs the detection models")
	}
	for _, engine := range []string{engineCRF, engineIndecis} {
		cfg := defaultConfig()
		cfg.Engine = engine
		if src, err := modelSourceFromConfig(cfg); engine == engineIndecis && (err != nil || !src.cached()) {
			continue // needs the indecis model in the default cache
		}
		for _, strategy := range []string{"tag", "consistent", "hash", "redact"} {
			t.Run(engine+"/"+strategy, func(t *testing.T) {
				config := func(cache bool) string {
					return fmt.Sprintf(`{"engine":%q,"language":"fr","strategy":%q,"reversible_secrets":true,"detection_cache":%t}`, engine, strategy, cache)
				}
				// One store of secrets: the placeholders are numbered with a
				// key drawn at the first use.
				secrets := newFakeUIHost()
				secrets.secrets[[4]string{"org-1", "pseudonymizer", "node-1", secretKeyHashHMAC}] = uiHexKey
				newNode := func() (*Plugin, *captureHost) {
					host := &captureHost{HostClient: secrets}
					p := newPlugin()
					host.attachTo(p)
					return p, host
				}
				cached, cachedHost := newNode()
				plain, plainHost := newNode()

				for turns := 1; turns <= 3; turns++ {
					before := len(cached.detections.entries)
					got := preRequestAs(t, cached, "user-1", config(true), conversation(turns))
					want := preRequestAs(t, plain, "user-1", config(false), conversation(turns))
					if !want.Allowed || want.ModifiedMessagesJson == "" {
						t.Fatalf("turn %d: nothing was pseudonymized: %+v", turns, want)
					}
					if g, w := sameBlocks(got.ModifiedMessagesJson), sameBlocks(want.ModifiedMessagesJson); g != w {
						t.Errorf("turn %d: the request differs\ncache: %s\n  none: %s", turns, g, w)
					}
					if !bytes.Equal(got.NodeState, want.NodeState) {
						t.Errorf("turn %d: the state differs\ncache: %s\n  none: %s", turns, got.NodeState, want.NodeState)
					}
					if g, w := emitted(cachedHost), emitted(plainHost); !slices.Equal(g, w) {
						t.Errorf("turn %d: the events differ\ncache: %q\n  none: %q", turns, g, w)
					} else if len(w) == 0 && strategy != "redact" { // redact keeps no mapping to report
						t.Errorf("turn %d: no event", turns)
					}
					if len(cached.detections.entries) == before {
						t.Errorf("turn %d: nothing was cached", turns)
					}
				}
				if len(plain.detections.entries) != 0 {
					t.Errorf("%d entries cached by a node that turned the cache off", len(plain.detections.entries))
				}
			})
		}
	}
}

// emitted returns the events host received so far, in no order of emission.
func emitted(host *captureHost) []string {
	host.settle()
	host.mu.Lock()
	defer host.mu.Unlock()
	var events []string
	for _, e := range host.events {
		events = append(events, fmt.Sprint(e))
	}
	slices.Sort(events)
	return events
}

// sameBlocks gives one length to the blocks of the redact strategy, drawn at
// random by go-anon.
func sameBlocks(text string) string {
	return regexp.MustCompile("█+").ReplaceAllString(text, "█")
}

// A request that adds a turn to the conversation reads the new texts only.
func TestPreRequest_ReadsOnlyTheNewTexts(t *testing.T) {
	cfg := attachmentConfig(t)
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := attachmentPlugin(t, cfg)
	rec := &countingRecognizer{}
	useAnonymizer(t, p, cfg, goanon.NewAnonymizer(
		cachingRecognizer{rec: rec, cache: p.detections, identity: "a"}, anonymizerConfig(cfg)))

	history := conversation(3)
	preRequestAs(t, p, "user-1", string(raw), history)
	if rec.count() == 0 {
		t.Fatal("the first request read nothing")
	}

	rec.reads = nil
	preRequestAs(t, p, "user-1", string(raw), history)
	if rec.count() != 0 {
		t.Errorf("the same request read again %q", rec.reads)
	}

	preRequestAs(t, p, "user-1", string(raw), append(history, map[string]any{"role": "user", "content": "Et pour Alice ?"}))
	if !slices.Equal(rec.reads, []string{"Et pour Alice ?"}) {
		t.Errorf("read %q, want the new message only", rec.reads)
	}

	rec.reads = nil
	preRequestAs(t, p, "user-2", string(raw), history)
	if rec.count() == 0 {
		t.Error("another user was answered from the cache")
	}
}

// Two nodes configured differently take turns: each keeps its own entries.
func TestPreRequest_DetectionCacheOutlivesTheAnonymizers(t *testing.T) {
	if testing.Short() {
		t.Skip("needs the French CRF model")
	}
	p := newPlugin()
	(&captureHost{HostClient: newFakeUIHost()}).attachTo(p)
	a, b := `{"language":"fr"}`, `{"language":"fr","min_confidence":0.5}`
	preRequestAs(t, p, "user-1", a, conversation(1))
	preRequestAs(t, p, "user-1", b, conversation(1))
	entries := len(p.detections.entries)
	preRequestAs(t, p, "user-1", a, conversation(1))
	preRequestAs(t, p, "user-1", b, conversation(1))
	if got := len(p.detections.entries); got != entries {
		t.Errorf("%d entries, want the %d of the first requests", got, entries)
	}
}

// BenchmarkPreRequest_Conversation is the last request of a conversation of
// about 100,000 characters, the turns before it read already or not.
func BenchmarkPreRequest_Conversation(b *testing.B) {
	messages := conversation(20)
	for i, m := range messages {
		if content, ok := m["content"].(string); ok && m["role"] == "tool" {
			messages[i]["content"] = strings.Repeat(content+" Le dossier suit son cours.\n", 80)
		}
	}
	history := messages[:len(messages)-3]
	for _, engine := range []string{engineCRF, engineIndecis} {
		for _, warm := range []bool{false, true} {
			b.Run(fmt.Sprintf("%s/warm=%t", engine, warm), func(b *testing.B) {
				cfg := fmt.Sprintf(`{"engine":%q,"language":"fr"}`, engine)
				p := newPlugin()
				(&captureHost{HostClient: newFakeUIHost()}).attachTo(p)
				preRequestAs(b, p, "user-1", cfg, conversation(1))
				for b.Loop() {
					b.StopTimer()
					p.detections.entries = map[detectionKey]*list.Element{}
					p.detections.recent.Init()
					p.detections.bytes = 0
					if warm {
						preRequestAs(b, p, "user-1", cfg, history)
					}
					b.StartTimer()
					preRequestAs(b, p, "user-1", cfg, messages)
				}
			})
		}
	}
}
