package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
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
	// maxDetectors bounds the language detectors, one per source.
	maxDetectors = 16
	// maxAnonymizers bounds the configurations an anonymizer is kept for, per
	// language. One is cheap to build again once the files are loaded.
	maxAnonymizers = 128
	// manifestTimeout bounds the wait for the list of the languages, which
	// detection can do without.
	manifestTimeout = 30 * time.Second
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

type languageKey struct {
	store    storeKey
	language string
}

// languageFiles is what the CRF engine reads a language with. It is only read
// once loaded, so that the anonymizers of every configuration share it.
type languageFiles struct {
	model      *goanon.Model
	gazetteers map[string]*goanon.Gazetteer
	firstnames *goanon.Gazetteer
	clusters   *goanon.BrownClusters
	// identity names the content of the files: a new release of one of them,
	// or one that could not be fetched, changes it. It is empty when they
	// cannot be named.
	identity string
	// complete tells that every file published for the language was fetched.
	complete bool

	// anons holds the anonymizers built on these files, by configuration:
	// they go with them.
	anons *lru.Cache[string, *anonymizer.Anonymizer]
}

// languageDetector chooses among the languages a store publishes: restricting
// it makes detection far more reliable on short texts.
type languageDetector struct {
	detector   goanon.LanguageDetector
	candidates []string
}

// languages holds what the CRF engine reads with, loaded once for every node.
// Both are refreshed as often as go-anon reads the manifest again, which is how
// a new release of a model comes in.
type languages struct {
	files     *refreshed[languageKey, *languageFiles]
	detectors *refreshed[storeKey, *languageDetector]

	// reading lets one load run at a time. go-anon keeps the gazetteers of
	// every language under the same file names: a load would otherwise read
	// those another one has just put there. It holds for every source, which
	// also bounds the memory the loads take on top of the files in use.
	reading chan struct{}
}

func newLanguages() *languages {
	return &languages{
		files:     newRefreshed[languageKey, *languageFiles](maxLanguageFiles, downloadTimeout),
		detectors: newRefreshed[storeKey, *languageDetector](maxDetectors, manifestTimeout),
		reading:   make(chan struct{}, 1),
	}
}

// get returns the files of language, downloading and loading them on the first
// call.
func (l *languages) get(ctx context.Context, cfg Config, language string) (*languageFiles, error) {
	key := languageKey{store: storeKeyOf(cfg), language: language}
	return l.files.get(ctx, key, func(ctx context.Context, current *languageFiles) (*languageFiles, time.Duration, error) {
		select {
		case l.reading <- struct{}{}:
			defer func() { <-l.reading }()
		case <-ctx.Done():
			return nil, 0, fmt.Errorf("wait for the load of another language: %w", ctx.Err())
		}
		return loadLanguageFiles(ctx, cfg, language, current)
	})
}

// detector returns the language detector of the store of cfg.
func (l *languages) detector(ctx context.Context, cfg Config) (*languageDetector, error) {
	return l.detectors.get(ctx, storeKeyOf(cfg), func(ctx context.Context, current *languageDetector) (*languageDetector, time.Duration, error) {
		store, err := newStore(cfg)
		if err != nil {
			return nil, 0, err
		}
		delay := modelstore.DefaultManifestTTL
		if _, err := store.Available(ctx); err != nil {
			if current != nil {
				return nil, 0, fmt.Errorf("list the available languages: %w", err)
			}
			// Served with the full list meanwhile: see supportedLanguages.
			delay = refreshFailureDelay
			store = nil
			slog.WarnContext(ctx, "pseudonymizer: could not list available models, using full language list",
				slog.Any("error", err),
			)
		}
		candidates := supportedLanguages(ctx, store)
		slog.DebugContext(ctx, "pseudonymizer: language detector ready", slog.Any("candidates", candidates))
		return &languageDetector{detector: goanon.NewWhatlangDetector(candidates...), candidates: candidates}, delay, nil
	})
}

// newStore returns the model store of cfg. A store reads the manifest once: a
// new one is needed to see a new release.
func newStore(cfg Config) (*modelstore.Store, error) {
	store, err := modelstore.New(storeOptionsFromConfig(cfg)...)
	if err != nil {
		return nil, fmt.Errorf("create model store: %w", err)
	}
	return store, nil
}

// loadLanguageFiles downloads the CRF model of language and loads it, with the
// gazetteers and clusters published with it. Those two are optional: detection
// is less good without them, and they are looked for again sooner. It returns
// current when the files have not changed, or when current has every file and one
// the new release announces is out of reach: it would find less than what is in
// use. A list the release no longer announces was withdrawn by its publisher,
// and is no longer read.
func loadLanguageFiles(ctx context.Context, cfg Config, language string, current *languageFiles) (*languageFiles, time.Duration, error) {
	store, err := newStore(cfg)
	if err != nil {
		return nil, 0, err
	}
	modelPath, err := store.Get(ctx, language)
	if err != nil {
		return nil, 0, fmt.Errorf("get model for language %q: %w", language, err)
	}
	complete := true
	gazetteerPaths, err := store.GetGazetteers(ctx, language)
	if err != nil {
		slog.WarnContext(ctx, "pseudonymizer: failed to get gazetteers",
			slog.String("language", language),
			slog.Any("error", err),
		)
		complete = false
	}
	clustersPath, err := store.GetClusters(ctx, language)
	if err != nil {
		slog.WarnContext(ctx, "pseudonymizer: failed to get brown clusters",
			slog.String("language", language),
			slog.Any("error", err),
		)
		complete = false
	}
	delay := modelstore.DefaultManifestTTL
	if !complete {
		delay = refreshFailureDelay
		if current != nil && current.complete {
			return current, delay, nil
		}
	}

	paths := map[string]string{"model": modelPath}
	for name, path := range gazetteerPaths {
		paths["gazetteer:"+name] = path
	}
	if clustersPath != "" {
		paths["clusters"] = clustersPath
	}
	identity, err := filesIdentity(paths)
	if err != nil {
		// The files may still load: only the cache does without them. An error
		// here would let the request through in clear.
		slog.WarnContext(ctx, "pseudonymizer: detections not cached, the model files could not be identified",
			slog.String("language", language),
			slog.Any("error", err),
		)
	}
	if current != nil && identity != "" && identity == current.identity {
		return current, delay, nil
	}

	f, err := os.Open(modelPath)
	if err != nil {
		return nil, 0, fmt.Errorf("open model file: %w", err)
	}
	defer f.Close()
	model, err := goanon.LoadModel(f)
	if err != nil {
		return nil, 0, fmt.Errorf("load model: %w", err)
	}

	files := &languageFiles{
		model:    model,
		identity: identity,
		complete: complete,
		anons:    newLRU[string, *anonymizer.Anonymizer](maxAnonymizers),
	}
	files.gazetteers, files.firstnames = loadGazetteers(ctx, gazetteerPaths)
	files.clusters = loadClusters(ctx, clustersPath)
	return files, delay, nil
}

// loadClusters reads the Brown clusters at path, nil when there are none.
//
// A store that publishes none is not an error: a model published before the
// store started distributing them still works, only with a degraded feature
// set — Recognizer.Warnings() then reports the mismatch, which crfRecognizer
// relays.
func loadClusters(ctx context.Context, path string) *goanon.BrownClusters {
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		slog.WarnContext(ctx, "pseudonymizer: failed to open brown clusters", slog.Any("error", err))
		return nil
	}
	defer f.Close()
	clusters, err := goanon.LoadBrownClusters(f)
	if err != nil {
		slog.WarnContext(ctx, "pseudonymizer: failed to load brown clusters", slog.Any("error", err))
		return nil
	}
	return clusters
}
