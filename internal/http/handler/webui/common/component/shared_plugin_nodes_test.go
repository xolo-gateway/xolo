package component

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

func TestSharedPluginNodes(t *testing.T) {
	var empty bytes.Buffer
	if err := SharedPluginNodes(nil).Render(context.Background(), &empty); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(empty.String()) != "" {
		t.Fatalf("expected nothing without a shared node, got %q", empty.String())
	}

	var out bytes.Buffer
	shared := []model.SharedPluginPlacement{{
		PluginPlacement: model.PluginPlacement{Plugin: "mcp-bridge", Node: "memory"},
		Pipelines:       []string{"legal", "support"},
	}}
	if err := SharedPluginNodes(shared).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"data-shared-plugin-nodes", "memory", "mcp-bridge", "legal, support"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("expected %q in %q", want, out.String())
		}
	}
}
