package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// Two nodes configured differently serve requests at once: each reads with its
// own settings. The plugin holds the anonymizers of one configuration at a
// time, and a request once picked the one another node had just put there,
// which left in clear what its own node had to mask.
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
					// A request left as it is comes back without messages.
					masked := out.ModifiedMessagesJson != "" && !strings.Contains(out.ModifiedMessagesJson, "marie.martin@example.com")
					if masked != node.masks {
						t.Errorf("node %q: address masked = %v, want %v", node.id, masked, node.masks)
					}
				}
			})
		}
	}
	wg.Wait()
}
