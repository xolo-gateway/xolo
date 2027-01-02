package main

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bornholm/go-anon/pkg/anonymizer"
	"github.com/bornholm/go-anon/pkg/modelstore"
)

// useAnonymizer makes p read the language of cfg with anon, without any model.
func useAnonymizer(t *testing.T, p *Plugin, cfg Config, anon *anonymizer.Anonymizer) {
	t.Helper()
	key := languageKey{store: storeKeyOf(cfg), language: cfg.Language}
	p.languages.mu.Lock()
	defer p.languages.mu.Unlock()
	files, ok := p.languages.loaded.Peek(key)
	if !ok {
		files = &languageFiles{anons: newLRU[string, *anonymizer.Anonymizer](maxAnonymizers)}
		p.languages.loaded.Add(key, files)
	}
	files.anons.Add(buildCfgKey(cfg), anon)
}

func emptyLanguageFiles() *languageFiles {
	return &languageFiles{anons: newLRU[string, *anonymizer.Anonymizer](maxAnonymizers)}
}

func languageConfig(t *testing.T) Config {
	t.Helper()
	cfg := defaultConfig()
	cfg.CacheDir = t.TempDir()
	cfg.Offline = true
	return cfg
}

// Nodes that differ by anything but the source of the files share them: going
// from one to the other loads nothing (#422).
func TestLanguages_SharedByTheSettings(t *testing.T) {
	l := newLanguages()
	var loads atomic.Int32
	l.load = func(context.Context, *modelstore.Store, string) (*languageFiles, error) {
		loads.Add(1)
		return emptyLanguageFiles(), nil
	}
	first := languageConfig(t)
	second := first
	second.SkipTypes = []string{"EMAIL"}
	second.MinConfidence = 0.9

	var want *languageFiles
	for range 3 {
		for _, cfg := range []Config{first, second} {
			got, err := l.get(t.Context(), cfg, "fr")
			if err != nil {
				t.Fatal(err)
			}
			if want == nil {
				want = got
			}
			if got != want {
				t.Error("the two nodes do not read with the same files")
			}
		}
	}
	if n := loads.Load(); n != 1 {
		t.Errorf("%d loads, want 1", n)
	}

	elsewhere := first
	elsewhere.CacheDir = t.TempDir()
	if got, err := l.get(t.Context(), elsewhere, "fr"); err != nil || got == want {
		t.Errorf("a node with its own cache directory got the files of another (err %v)", err)
	}
}

// A language being loaded does not hold the requests of one that is, nor does
// it load along with another: go-anon keeps their gazetteers under the same
// names.
func TestLanguages_LoadHoldsNoOtherRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLanguages()
		release := make(chan struct{})
		var running, most atomic.Int32
		l.load = func(_ context.Context, _ *modelstore.Store, language string) (*languageFiles, error) {
			most.Store(max(most.Load(), running.Add(1)))
			defer running.Add(-1)
			if language != "fr" {
				<-release
			}
			return emptyLanguageFiles(), nil
		}
		cfg := languageConfig(t)
		if _, err := l.get(t.Context(), cfg, "fr"); err != nil {
			t.Fatal(err)
		}

		var wg sync.WaitGroup
		for _, language := range []string{"en", "es"} {
			wg.Go(func() {
				if _, err := l.get(t.Context(), cfg, language); err != nil {
					t.Error(err)
				}
			})
		}
		synctest.Wait()

		if _, err := l.get(t.Context(), cfg, "fr"); err != nil {
			t.Error(err)
		}
		close(release)
		wg.Wait()
		if n := most.Load(); n != 1 {
			t.Errorf("%d loads at once, want 1", n)
		}
	})
}

// A request that gives up does not stop the load: the next one finds it done.
func TestLanguages_LoadOutlivesItsRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLanguages()
		var loads atomic.Int32
		l.load = func(ctx context.Context, _ *modelstore.Store, _ string) (*languageFiles, error) {
			loads.Add(1)
			select {
			case <-time.After(time.Minute):
				return emptyLanguageFiles(), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		cfg := languageConfig(t)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := l.get(ctx, cfg, "fr"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error = %v, want the end of the request", err)
		}
		if _, err := l.get(t.Context(), cfg, "fr"); err != nil {
			t.Fatal(err)
		}
		if n := loads.Load(); n != 1 {
			t.Errorf("%d loads, want 1", n)
		}
	})
}

// A failed load is tried again by the next request.
func TestLanguages_FailedLoadIsTriedAgain(t *testing.T) {
	l := newLanguages()
	failure := errors.New("unreachable")
	l.load = func(context.Context, *modelstore.Store, string) (*languageFiles, error) { return nil, failure }
	cfg := languageConfig(t)
	if _, err := l.get(t.Context(), cfg, "fr"); !errors.Is(err, failure) {
		t.Fatalf("error = %v, want %v", err, failure)
	}
	l.load = func(context.Context, *modelstore.Store, string) (*languageFiles, error) {
		return emptyLanguageFiles(), nil
	}
	if _, err := l.get(t.Context(), cfg, "fr"); err != nil {
		t.Errorf("second request: %v", err)
	}
}

// Files loaded without one of them serve the requests until they are loaded
// whole, and go on serving them when that fails.
func TestLanguages_IncompleteFilesAreLoadedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLanguages()
		cfg := languageConfig(t)
		get := func() *languageFiles {
			t.Helper()
			files, err := l.get(t.Context(), cfg, "fr")
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			return files
		}
		var loads atomic.Int32
		whole := emptyLanguageFiles()
		l.load = func(context.Context, *modelstore.Store, string) (*languageFiles, error) {
			switch loads.Add(1) {
			case 1:
				files := emptyLanguageFiles()
				files.retryAt = time.Now().Add(incompleteRetryDelay)
				return files, nil
			case 2:
				return nil, errors.New("unreachable")
			default:
				return whole, nil
			}
		}

		incomplete := get()
		if get(); loads.Load() != 1 {
			t.Fatalf("%d loads before the delay, want 1", loads.Load())
		}
		time.Sleep(incompleteRetryDelay)
		if got := get(); got != incomplete {
			t.Error("the request did not get the files in use")
		}
		if got := get(); got != incomplete || loads.Load() != 2 {
			t.Errorf("after a failed load: %d loads, files kept = %v", loads.Load(), got == incomplete)
		}
		time.Sleep(incompleteRetryDelay)
		get()
		if got := get(); got != whole || loads.Load() != 3 {
			t.Errorf("after a whole load: %d loads, files replaced = %v", loads.Load(), got == whole)
		}
		time.Sleep(24 * time.Hour)
		if get(); loads.Load() != 3 {
			t.Errorf("whole files were loaded again")
		}
	})
}

// The memory is bounded, whatever the sources the nodes are given.
func TestLanguages_Bounded(t *testing.T) {
	l := newLanguages()
	l.load = func(context.Context, *modelstore.Store, string) (*languageFiles, error) {
		return emptyLanguageFiles(), nil
	}
	for range maxLanguageFiles + 2 {
		if _, err := l.get(t.Context(), languageConfig(t), "fr"); err != nil {
			t.Fatal(err)
		}
	}
	if n := l.loaded.Len(); n != maxLanguageFiles {
		t.Errorf("%d languages in memory, want %d", n, maxLanguageFiles)
	}
}
