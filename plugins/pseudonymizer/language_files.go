package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	goanon "github.com/bornholm/go-anon"
	"github.com/bornholm/go-anon/pkg/anonymizer"
	"github.com/bornholm/go-anon/pkg/modelstore"
	lru "github.com/hashicorp/golang-lru/v2"
)

const (
	// maxLanguageFiles bounds the languages held in memory, 100 to 160 MB
	// each: the three go-anon reads, what one node detecting the language can
	// need on its own.
	maxLanguageFiles = 3
	// maxModelStores bounds the stores, which hold a manifest each.
	maxModelStores = 16
	// maxAnonymizers bounds the configurations an anonymizer is kept for, per
	// language. One is cheap to build again once the files are loaded.
	maxAnonymizers = 128
	// incompleteRetryDelay is the time before the files of a language are
	// loaded again when one of them could not be.
	incompleteRetryDelay = 10 * time.Minute
)

// storeKey holds the settings that choose where the files of a language come
// from. The nodes that share them share the files, whatever their other
// settings.
type storeKey struct {
	cacheDir    string
	manifestURL string
	offline     bool
}

func storeKeyOf(cfg Config) storeKey {
	return storeKey{cacheDir: cfg.CacheDir, manifestURL: cfg.ManifestURL, offline: cfg.Offline}
}

// languageStore is a model store, with the languages it publishes and the
// detector restricted to them: restricting it makes detection far more
// reliable on short texts.
type languageStore struct {
	store *modelstore.Store

	once       sync.Once
	detector   goanon.LanguageDetector
	candidates []string
}

func (s *languageStore) detect(ctx context.Context) (goanon.LanguageDetector, []string) {
	s.once.Do(func() {
		// The result is kept for the next requests: it must not depend on
		// this one being canceled.
		s.candidates = supportedLanguages(context.WithoutCancel(ctx), s.store)
		s.detector = goanon.NewWhatlangDetector(s.candidates...)
		slog.DebugContext(ctx, "pseudonymizer: language detector ready",
			slog.Any("candidates", s.candidates),
		)
	})
	return s.detector, s.candidates
}

// languageFiles is what the CRF engine reads a language with. It is only read
// once loaded, so that the anonymizers of every configuration share it.
type languageFiles struct {
	model      *goanon.Model
	gazetteers map[string]*goanon.Gazetteer
	firstnames *goanon.Gazetteer
	clusters   *goanon.BrownClusters
	// identity names the content of the files: a new release of one of them,
	// or one that could not be loaded, changes it. It is empty when they
	// cannot be named.
	identity string
	// retryAt is when to load the files again, one of them being missing;
	// zero when none is. Guarded by languages.mu.
	retryAt time.Time

	// anons holds the anonymizers built on these files, by configuration:
	// they go with them.
	anons *lru.Cache[string, *anonymizer.Anonymizer]
}

type languageLoad struct {
	done  chan struct{}
	files *languageFiles
	err   error
}

type languageKey struct {
	store    storeKey
	language string
}

// languages loads the files of each language once, for every node. The
// requests whose language is loaded do not wait for the load of another.
type languages struct {
	mu      sync.Mutex
	stores  *lru.Cache[storeKey, *languageStore]
	loaded  *lru.Cache[languageKey, *languageFiles]
	loading map[languageKey]*languageLoad

	// reading lets one load run at a time. go-anon keeps the gazetteers of
	// every language under the same file names: a load would otherwise read
	// those another one has just put there.
	reading chan struct{}

	// load reads the files of a language. A field for the tests.
	load func(ctx context.Context, store *modelstore.Store, language string) (*languageFiles, error)
}

func newLanguages() *languages {
	return &languages{
		stores:  newLRU[storeKey, *languageStore](maxModelStores),
		loaded:  newLRU[languageKey, *languageFiles](maxLanguageFiles),
		loading: map[languageKey]*languageLoad{},
		reading: make(chan struct{}, 1),
		load:    loadLanguageFiles,
	}
}

// newLRU returns a cache of size entries. lru.New only fails on a size that is
// not positive.
func newLRU[K comparable, V any](size int) *lru.Cache[K, V] {
	cache, err := lru.New[K, V](size)
	if err != nil {
		panic(err)
	}
	return cache
}

// store returns the model store of cfg.
func (l *languages) store(cfg Config) (*languageStore, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := storeKeyOf(cfg)
	if s, ok := l.stores.Get(key); ok {
		return s, nil
	}
	store, err := modelstore.New(storeOptionsFromConfig(cfg)...)
	if err != nil {
		return nil, fmt.Errorf("create model store: %w", err)
	}
	s := &languageStore{store: store}
	l.stores.Add(key, s)
	return s, nil
}

// get returns the files of language, downloading and loading them on the first
// call. The load goes on when ctx ends, so that the next request finds it
// done; a failed load is tried again by the next call. Files loaded without
// one of them are served as they are, and loaded again in the background after
// incompleteRetryDelay.
func (l *languages) get(ctx context.Context, cfg Config, language string) (*languageFiles, error) {
	store, err := l.store(cfg)
	if err != nil {
		return nil, err
	}
	key := languageKey{store: storeKeyOf(cfg), language: language}

	l.mu.Lock()
	files, ok := l.loaded.Get(key)
	if ok && (files.retryAt.IsZero() || time.Now().Before(files.retryAt)) {
		l.mu.Unlock()
		return files, nil
	}
	load, running := l.loading[key]
	if !running {
		load = &languageLoad{done: make(chan struct{})}
		l.loading[key] = load
		go l.run(context.WithoutCancel(ctx), key, store.store, load)
	}
	l.mu.Unlock()
	if ok {
		return files, nil
	}

	select {
	case <-load.done:
		return load.files, load.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *languages) run(ctx context.Context, key languageKey, store *modelstore.Store, load *languageLoad) {
	defer close(load.done)
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()

	select {
	case l.reading <- struct{}{}:
		load.files, load.err = l.load(ctx, store, key.language)
		<-l.reading
	case <-ctx.Done():
		load.err = fmt.Errorf("wait for the load of another language: %w", ctx.Err())
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.loading, key)
	if load.err == nil {
		l.loaded.Add(key, load.files)
		return
	}
	if files, ok := l.loaded.Peek(key); ok {
		files.retryAt = time.Now().Add(incompleteRetryDelay)
		slog.WarnContext(ctx, "pseudonymizer: could not load again the files of a language, keeping the ones in use",
			slog.String("language", key.language),
			slog.Any("error", load.err),
		)
	}
}

// loadLanguageFiles downloads the CRF model of language and loads it, with the
// gazetteers and clusters published with it. Those two are optional: detection
// is less good without them.
func loadLanguageFiles(ctx context.Context, store *modelstore.Store, language string) (*languageFiles, error) {
	modelPath, err := store.Get(ctx, language)
	if err != nil {
		return nil, fmt.Errorf("get model for language %q: %w", language, err)
	}

	f, err := os.Open(modelPath)
	if err != nil {
		return nil, fmt.Errorf("open model file: %w", err)
	}
	defer f.Close()

	model, err := goanon.LoadModel(f)
	if err != nil {
		return nil, fmt.Errorf("load model: %w", err)
	}
	files := &languageFiles{model: model, anons: newLRU[string, *anonymizer.Anonymizer](maxAnonymizers)}
	paths := map[string]string{"model": modelPath}

	gazetteerPaths, err := store.GetGazetteers(ctx, language)
	if err != nil {
		slog.WarnContext(ctx, "pseudonymizer: failed to get gazetteers",
			slog.String("language", language),
			slog.Any("error", err),
		)
	}
	files.gazetteers, files.firstnames = loadGazetteers(ctx, gazetteerPaths)
	for name := range files.gazetteers {
		paths["gazetteer:"+name] = gazetteerPaths[name]
	}
	complete := err == nil && len(files.gazetteers) == len(gazetteerPaths)

	clusters, clustersPath, err := loadClusters(ctx, store, language)
	if err != nil {
		slog.WarnContext(ctx, "pseudonymizer: failed to load brown clusters",
			slog.String("language", language),
			slog.Any("error", err),
		)
		complete = false
	}
	if clusters != nil {
		files.clusters = clusters
		paths["clusters"] = clustersPath
	}
	if !complete {
		files.retryAt = time.Now().Add(incompleteRetryDelay)
	}

	files.identity, err = filesIdentity(paths)
	if err != nil {
		// The files work: only the cache does without them. An error here
		// would let the request through in clear.
		slog.WarnContext(ctx, "pseudonymizer: detections not cached, the model files could not be identified",
			slog.String("language", language),
			slog.Any("error", err),
		)
		files.identity = ""
	}
	return files, nil
}

// loadClusters fetches the Brown clusters published for language, and returns
// them with the path they were read from.
//
// A store that publishes none is not an error: a model published before the
// store started distributing them still works, only with a degraded feature
// set — Recognizer.Warnings() then reports the mismatch, which crfRecognizer
// relays.
func loadClusters(ctx context.Context, store *modelstore.Store, language string) (*goanon.BrownClusters, string, error) {
	path, err := store.GetClusters(ctx, language)
	if err != nil || path == "" {
		return nil, "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	clusters, err := goanon.LoadBrownClusters(f)
	if err != nil {
		return nil, "", err
	}
	return clusters, path, nil
}
