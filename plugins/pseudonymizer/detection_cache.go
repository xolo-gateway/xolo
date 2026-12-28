package main

import (
	"container/list"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unsafe"

	goanon "github.com/bornholm/go-anon"
	"github.com/bornholm/go-anon/pkg/ner"
)

const (
	// maxDetectionCacheBytes bounds what the detection cache holds, all users
	// together. A message without entities costs about 200 bytes.
	maxDetectionCacheBytes = 32 << 20
	// detectionCacheTTL is how long an entry stays without being read: long
	// enough for the pauses of an agent session.
	detectionCacheTTL = time.Hour
)

// detectionKey identifies a text read by one recognizer for one user.
type detectionKey [sha256.Size]byte

// cachedEntity is an entity without its surface form, cut again from the text
// of the request that reads the cache.
type cachedEntity struct {
	typ        ner.EntityType
	start, end int
	confidence float64
	// words locates the words of a surface form that is not the text between
	// start and end. Nil when it is.
	words []span
}

// span is a part of a text, in bytes.
type span struct {
	start, end int
}

// surface returns the surface form of e, found in text.
func (e cachedEntity) surface(text string) string {
	if e.words == nil {
		return text[e.start:e.end]
	}
	words := make([]string, len(e.words))
	for i, w := range e.words {
		words[i] = text[w.start:w.end]
	}
	return strings.Join(words, " ")
}

// locateWords returns where the words of surface are in text[start:end], in
// order. The crf engine joins the tokens of an entity with a space, whatever
// separates them in the text: "a/b" comes back as "a / b". It reports false
// for a surface form that its words do not give back.
func locateWords(text string, start, end int, surface string) ([]span, bool) {
	var words []span
	for word := range strings.SplitSeq(surface, " ") {
		i := strings.Index(text[start:end], word)
		if word == "" || i < 0 {
			return nil, false
		}
		words = append(words, span{start: start + i, end: start + i + len(word)})
		start += i + len(word)
	}
	return words, true
}

type detectionEntry struct {
	key      detectionKey
	entities []cachedEntity
	size     int
	lastRead time.Time
}

// detectionEntryOverhead is about what an entry costs besides its entities:
// the entry, its list element and its slot in the map.
const detectionEntryOverhead = int(unsafe.Sizeof(detectionEntry{})) + 128

// detectionCache remembers what the recognizers found in the texts they read.
// An agent sends its whole history back on every request: without it, each
// turn reads the whole conversation again (#418).
//
// It sits below go-anon, which assigns the placeholders from what the
// recognizer returns: the numbering, the mapping and the verification run on
// every request as they do without a cache.
//
// It holds no text and no value found in one: the positions of the entities,
// under a digest keyed with a secret of the process. It lives in memory only.
type detectionCache struct {
	maxBytes int
	ttl      time.Duration
	now      func() time.Time
	secret   []byte

	mu sync.Mutex
	// entries indexes recent by key. recent goes from the last entry read to
	// the one unread for the longest, which is then the first to expire too.
	entries map[detectionKey]*list.Element
	recent  *list.List
	bytes   int
}

func newDetectionCache(maxBytes int, ttl time.Duration) *detectionCache {
	secret := make([]byte, sha256.Size)
	// Never fails: crypto/rand crashes the program rather than return an error.
	_, _ = rand.Read(secret)
	return &detectionCache{
		maxBytes: maxBytes,
		ttl:      ttl,
		now:      time.Now,
		secret:   secret,
		entries:  map[detectionKey]*list.Element{},
		recent:   list.New(),
	}
}

// key derives the key of text, read for scope by the recognizer identity
// names. Every field carries its length, so that two sets of fields never
// give the same bytes.
func (c *detectionCache) key(scope detectionScope, identity, text string) detectionKey {
	mac := hmac.New(sha256.New, c.secret)
	for _, field := range []string{scope.orgID, scope.userID, identity, text} {
		writeField(mac, field)
	}
	return detectionKey(mac.Sum(nil))
}

func writeField(h hash.Hash, field string) {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(field)))
	h.Write(length[:])
	_, _ = io.WriteString(h, field)
}

// get returns the entities of text kept under key.
func (c *detectionCache) get(key detectionKey, text string) ([]ner.Entity, bool) {
	c.mu.Lock()
	now := c.now()
	c.evict(now)
	elem, ok := c.entries[key]
	if !ok {
		c.mu.Unlock()
		return nil, false
	}
	entry := elem.Value.(*detectionEntry)
	entry.lastRead = now
	c.recent.MoveToFront(elem)
	// Never modified once stored: readable without the lock.
	cached := entry.entities
	c.mu.Unlock()

	entities := make([]ner.Entity, len(cached))
	for i, e := range cached {
		entities[i] = ner.Entity{Text: e.surface(text), Type: e.typ, Start: e.start, End: e.end, Confidence: e.confidence}
	}
	return entities, true
}

// put keeps the entities found in text under key. A result the cache could not
// give back as it is, an entity whose surface form cannot be cut again from
// the text, is not kept.
func (c *detectionCache) put(key detectionKey, text string, entities []ner.Entity) {
	cached := make([]cachedEntity, len(entities))
	size := detectionEntryOverhead + len(cached)*int(unsafe.Sizeof(cachedEntity{}))
	for i, e := range entities {
		if e.Start < 0 || e.End < e.Start || e.End > len(text) {
			return
		}
		cached[i] = cachedEntity{typ: e.Type, start: e.Start, end: e.End, confidence: e.Confidence}
		if text[e.Start:e.End] == e.Text {
			continue
		}
		words, ok := locateWords(text, e.Start, e.End, e.Text)
		if !ok {
			return
		}
		cached[i].words = words
		size += cap(words) * int(unsafe.Sizeof(span{}))
	}
	if size > c.maxBytes {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if elem, ok := c.entries[key]; ok {
		// Two requests read the same text at once.
		c.remove(elem)
	}
	c.entries[key] = c.recent.PushFront(&detectionEntry{key: key, entities: cached, size: size, lastRead: now})
	c.bytes += size
	c.evict(now)
}

// evict drops the entries that expired, then the oldest ones until the cache
// fits its bound. c.mu is held.
func (c *detectionCache) evict(now time.Time) {
	for elem := c.recent.Back(); elem != nil; elem = c.recent.Back() {
		if c.bytes <= c.maxBytes && now.Sub(elem.Value.(*detectionEntry).lastRead) < c.ttl {
			return
		}
		c.remove(elem)
	}
}

// remove drops elem. c.mu is held.
func (c *detectionCache) remove(elem *list.Element) {
	entry := c.recent.Remove(elem).(*detectionEntry)
	delete(c.entries, entry.key)
	c.bytes -= entry.size
}

// detectionScope is who a text is read for. Nothing found for one user is
// given to another: the time a request takes would otherwise tell that someone
// else sent the same text. A text read for no known user is not kept; one read
// for a user outside any organization is, for that user alone.
type detectionScope struct {
	orgID, userID string
}

type detectionScopeKey struct{}

// withDetectionScope names who the texts read under ctx belong to. go-anon
// hands ctx to the recognizer as it is.
func withDetectionScope(ctx context.Context, orgID, userID string) context.Context {
	return context.WithValue(ctx, detectionScopeKey{}, detectionScope{orgID: orgID, userID: userID})
}

// cachingRecognizer answers from cache the texts its recognizer already read
// for the same user. identity names everything the result depends on besides
// the text.
type cachingRecognizer struct {
	rec      goanon.Recognizer
	cache    *detectionCache
	identity string
}

var _ goanon.Recognizer = cachingRecognizer{}

func (r cachingRecognizer) Recognize(ctx context.Context, text string) ([]ner.Entity, error) {
	scope, _ := ctx.Value(detectionScopeKey{}).(detectionScope)
	if scope.userID == "" || text == "" {
		return r.rec.Recognize(ctx, text)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := r.cache.key(scope, r.identity, text)
	if entities, ok := r.cache.get(key, text); ok {
		return entities, nil
	}
	entities, err := r.rec.Recognize(ctx, text)
	if err != nil {
		return nil, err
	}
	r.cache.put(key, text, entities)
	return entities, nil
}

// recognizerIdentity names what a recognizer built from cfg reads with. The
// whole configuration goes in, the settings that do not change detection
// included: a new setting is then never forgotten here. model names the files
// it loaded, which can change under the same configuration.
func recognizerIdentity(cfg Config, language, model string) string {
	if cfg.Engine == engineIndecis {
		// One model reads every language.
		language = ""
	}
	h := sha256.New()
	for _, field := range []string{buildCfgKey(cfg), language, model} {
		writeField(h, field)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// filesIdentity digests the content of files, paths by role.
func filesIdentity(files map[string]string) (string, error) {
	h := sha256.New()
	for _, role := range slices.Sorted(maps.Keys(files)) {
		f, err := os.Open(files[role])
		if err != nil {
			return "", fmt.Errorf("open %s: %w", role, err)
		}
		digest := sha256.New()
		_, err = io.Copy(digest, f)
		f.Close()
		if err != nil {
			return "", fmt.Errorf("read %s: %w", role, err)
		}
		writeField(h, role)
		writeField(h, string(digest.Sum(nil)))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
