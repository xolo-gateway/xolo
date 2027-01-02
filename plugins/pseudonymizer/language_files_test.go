package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bornholm/go-anon/pkg/anonymizer"
	"github.com/bornholm/go-anon/pkg/model"
	"github.com/bornholm/go-anon/pkg/modelstore"
)

// useAnonymizer makes p read the language of cfg with anon, without any model.
func useAnonymizer(t *testing.T, p *Plugin, cfg Config, anon *anonymizer.Anonymizer) {
	t.Helper()
	files := &languageFiles{anons: newLRU[string, *anonymizer.Anonymizer](maxAnonymizers)}
	files.anons.Add(buildCfgKey(cfg), anon)
	p.languages.files.values.Add(
		languageKey{store: storeKeyOf(cfg), language: cfg.Language},
		refreshedValue[*languageFiles]{value: files, refreshAt: time.Now().Add(24 * time.Hour)},
	)
}

// release publishes in the cache directory of an offline store a model per
// language, with labels, and a list of first names when firstnames is not
// empty. The list is announced but missing when it is "missing".
func release(t *testing.T, dir string, labels []string, firstnames string, languages ...string) {
	t.Helper()
	write := func(name string, content []byte) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(content)
		return hex.EncodeToString(digest[:])
	}
	manifest := modelstore.Manifest{
		SchemaVersion: modelstore.SupportedSchemaVersion,
		Version:       "1",
		PublishedAt:   time.Now(),
		Models:        map[string]modelstore.ModelEntry{},
		Gazetteers:    map[string]modelstore.GazetteerEntry{},
	}
	var raw bytes.Buffer
	if err := model.NewCRFForTestAPI(labels).Save(&raw); err != nil {
		t.Fatal(err)
	}
	for _, language := range languages {
		manifest.Models[language] = modelstore.ModelEntry{URL: "https://example.com/model", SHA256: write(language+".crf.gz", raw.Bytes()), SizeBytes: 1}
	}
	switch firstnames {
	case "":
	case "missing":
		manifest.Gazetteers["names"] = modelstore.GazetteerEntry{URL: "https://example.com/names", SHA256: "00", SizeBytes: 1, Languages: languages, Type: "firstnames"}
	default:
		manifest.Gazetteers["names"] = modelstore.GazetteerEntry{URL: "https://example.com/names", SHA256: write("firstnames.txt", []byte(firstnames)), SizeBytes: 1, Languages: languages, Type: "firstnames"}
	}
	content, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	write(".manifest.json", content)
	write(".manifest-meta.json", []byte(`{}`))
}

func releaseConfig(t *testing.T) Config {
	t.Helper()
	cfg := defaultConfig()
	cfg.CacheDir = t.TempDir()
	cfg.Offline = true
	return cfg
}

// Nodes that differ by anything but the source of the files share them, and
// keep an anonymizer each (#422).
func TestGetAnonymizer_NodesShareTheFiles(t *testing.T) {
	p := newPlugin()
	first := releaseConfig(t)
	release(t, first.CacheDir, []string{"O", "B-PER"}, "", "fr")
	second := first
	second.SkipTypes = []string{"EMAIL"}

	anons := map[int]*anonymizer.Anonymizer{}
	var files *languageFiles
	for range 3 {
		for i, cfg := range []Config{first, second} {
			anon, err := p.getAnonymizer(t.Context(), cfg, "fr")
			if err != nil {
				t.Fatal(err)
			}
			if anons[i] == nil {
				anons[i] = anon
			}
			if anons[i] != anon {
				t.Errorf("node %d: its anonymizer was built again", i)
			}
			got, err := p.languages.get(t.Context(), cfg, "fr")
			if err != nil {
				t.Fatal(err)
			}
			if files == nil {
				files = got
			}
			if got != files {
				t.Errorf("node %d: the files were loaded again", i)
			}
		}
	}
	if anons[0] == anons[1] {
		t.Error("two nodes configured differently read with the same anonymizer")
	}

	elsewhere := releaseConfig(t)
	release(t, elsewhere.CacheDir, []string{"O", "B-PER"}, "", "fr")
	if got, err := p.languages.get(t.Context(), elsewhere, "fr"); err != nil || got == files {
		t.Errorf("a node with its own cache directory got the files of another (err %v)", err)
	}
}

// A new release comes in without a restart, for the model and for the list of
// the languages, and files that have not changed are not loaded again.
func TestLanguages_NewReleaseIsPickedUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPlugin()
		cfg := releaseConfig(t)
		release(t, cfg.CacheDir, []string{"O", "B-PER"}, "", "fr")
		read := func() (*languageFiles, *anonymizer.Anonymizer, []string) {
			t.Helper()
			anon, err := p.getAnonymizer(t.Context(), cfg, "fr")
			if err != nil {
				t.Fatal(err)
			}
			files, err := p.languages.get(t.Context(), cfg, "fr")
			if err != nil {
				t.Fatal(err)
			}
			_, candidates, err := p.getDetector(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			return files, anon, candidates
		}

		files, anon, _ := read()
		time.Sleep(modelstore.DefaultManifestTTL)
		read()
		if got, gotAnon, _ := read(); got != files || gotAnon != anon {
			t.Error("unchanged files were loaded again")
		}

		release(t, cfg.CacheDir, []string{"O", "B-PER", "I-PER"}, "", "fr", "en")
		time.Sleep(modelstore.DefaultManifestTTL)
		read()
		got, gotAnon, candidates := read()
		if got == files || got.identity == files.identity || gotAnon == anon {
			t.Error("the new release of the model is not used")
		}
		if !slices.Equal(candidates, []string{"fr", "en"}) {
			t.Errorf("languages = %v, want the new one too", candidates)
		}
	})
}

// A list that could not be fetched does not stop the node from reading, and
// comes in once it can be.
func TestLanguages_MissingListComesInLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPlugin()
		cfg := releaseConfig(t)
		labels := []string{"O", "B-PER"}
		release(t, cfg.CacheDir, labels, "missing", "fr")
		get := func() *languageFiles {
			t.Helper()
			files, err := p.languages.get(t.Context(), cfg, "fr")
			if err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			return files
		}
		without := get()
		if without.firstnames != nil {
			t.Fatal("the list was not expected")
		}
		time.Sleep(refreshFailureDelay)
		get()
		if get() != without {
			t.Error("the model was loaded again while the list is still missing")
		}
		release(t, cfg.CacheDir, labels, "marie\n", "fr")
		time.Sleep(refreshFailureDelay)
		get()
		if get().firstnames == nil {
			t.Error("the list did not come in")
		}
	})
}

// A list that stays out of reach does not hold a new release of the model back,
// unless the files in use have theirs.
func TestLanguages_NewReleaseWithAMissingList(t *testing.T) {
	old, next := []string{"O", "B-PER"}, []string{"O", "B-PER", "I-PER"}
	for _, test := range []struct {
		name, firstnames string
		replaced         bool
	}{
		{"the list was already missing", "missing", true},
		{"the files in use have the list", "marie\n", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPlugin()
				cfg := releaseConfig(t)
				release(t, cfg.CacheDir, old, test.firstnames, "fr")
				refreshedFiles := func() *languageFiles {
					t.Helper()
					var files *languageFiles
					for range 2 {
						var err error
						if files, err = p.languages.get(t.Context(), cfg, "fr"); err != nil {
							t.Fatal(err)
						}
						synctest.Wait()
					}
					return files
				}
				before := refreshedFiles()

				release(t, cfg.CacheDir, next, "missing", "fr")
				time.Sleep(modelstore.DefaultManifestTTL)
				if got := refreshedFiles(); (got != before) != test.replaced {
					t.Errorf("model replaced = %v, want %v", got != before, test.replaced)
				}

				release(t, cfg.CacheDir, next, "marie\njeanne\n", "fr")
				time.Sleep(refreshFailureDelay)
				if got := refreshedFiles(); got == before || got.firstnames == nil {
					t.Error("the whole release did not come in")
				}
			})
		})
	}
}

// Two languages are never loaded at once: go-anon keeps their gazetteers under
// the same names.
func TestLanguages_OneLoadAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPlugin()
		cfg := releaseConfig(t)
		release(t, cfg.CacheDir, []string{"O", "B-PER"}, "", "fr")
		p.languages.reading <- struct{}{}
		done := make(chan error, 1)
		go func() {
			_, err := p.languages.get(t.Context(), cfg, "fr")
			done <- err
		}()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("loaded during another load (err %v)", err)
		default:
		}
		<-p.languages.reading
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}
