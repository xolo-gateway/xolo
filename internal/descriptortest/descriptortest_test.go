package descriptortest

import (
	"slices"
	"testing"

	"github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

func TestMissingDescriptions(t *testing.T) {
	got := missingDescriptions(t, " ",
		[]*proto.PortDescriptor{{Name: "request", Description: "The request."}, {Name: "bare_in"}},
		[]*proto.PortDescriptor{{Name: "bare_out"}},
		`{"properties":{"told":{"description":"Said."},"bare":{"title":"Bare"}}}`)
	want := []string{"the node", "the input bare_in", "the output bare_out", "the setting bare"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
