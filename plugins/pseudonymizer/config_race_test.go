package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// Two nodes configured differently serve requests at once: each reads with its
// own settings. The plugin once held the anonymizers of one configuration at a
// time, and a request could pick the one another node had just put there, which
// left in clear what its own node had to mask. They now share the files of the
// language, and nothing else.
func TestPreRequest_ConcurrentNodesKeepTheirSettings(t *testing.T) {
	if testing.Short() {
		t.Skip("needs the French CRF model")
	}
	messages, err := json.Marshal([]map[string]any{{"role": "user", "content": "Écris à marie.martin@example.com."}})
	if err != nil {
		t.Fatal(err)
	}
	p := newPlugin()
	(&captureHost{HostClient: newFakeUIHost()}).attachTo(p)

	nodes := []struct {
		id, config string
		masks      bool
	}{
		{"masking", `{"language":"fr"}`, true},
		{"skipping", `{"language":"fr","skip_types":["EMAIL"]}`, false},
	}
	var wg sync.WaitGroup
	for _, node := range nodes {
		for range 2 {
			wg.Go(func() {
				for range 4 {
					out, err := p.PreRequest(context.Background(), &proto.PreRequestInput{
						Ctx:          &proto.RequestContext{OrgId: "org-1", UserId: "user-1", NodeId: node.id, ConfigJson: node.config},
						MessagesJson: string(messages),
					})
					if err != nil {
						t.Errorf("PreRequest: %v", err)
						return
					}
					if !out.Allowed || out.ModifiedMessagesJson == "" {
						t.Errorf("node %q: the request was not read: %+v", node.id, out)
						return
					}
					masked := !strings.Contains(out.ModifiedMessagesJson, "marie.martin@example.com")
					if masked != node.masks {
						t.Errorf("node %q: address masked = %v, want %v", node.id, masked, node.masks)
					}
				}
			})
		}
	}
	wg.Wait()
}

// The languages the detector chooses among follow the same rule: those of the
// models the node's own store publishes.
func TestGetDetector_ConcurrentNodesKeepTheirLanguages(t *testing.T) {
	p := newPlugin()
	var wg sync.WaitGroup
	for _, lang := range []string{"fr", "en"} {
		cfg := defaultConfig()
		cfg.Offline = true
		cfg.CacheDir = t.TempDir()
		for name, content := range map[string]string{
			".manifest.json": fmt.Sprintf(`{"schema_version":1,"version":"1","published_at":"2026-01-01T00:00:00Z",
				"models":{%q:{"url":"https://example.com/model","sha256":"00","size_bytes":1}}}`, lang),
			".manifest-meta.json": `{}`,
		} {
			if err := os.WriteFile(filepath.Join(cfg.CacheDir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for range 4 {
			wg.Go(func() {
				for range 200 {
					_, candidates, err := p.getDetector(context.Background(), cfg)
					if err != nil {
						t.Errorf("getDetector: %v", err)
						return
					}
					if !slices.Equal(candidates, []string{lang}) {
						t.Errorf("node reading %q was given the languages %v", lang, candidates)
						return
					}
				}
			})
		}
	}
	wg.Wait()
}
