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
		`{"properties":{"told":{"description":"Said."},"bare":{"title":"Bare"},
			"list":{"description":"Said.","items":{"properties":{"told":{"description":"Said."},"deep":{}}}}}}`)
	want := []string{"the node", "the input bare_in", "the output bare_out", "the setting bare", "the setting list.deep"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
