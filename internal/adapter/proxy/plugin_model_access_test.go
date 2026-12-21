package proxy

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/pipeline"
	"github.com/xolo-gateway/xolo/internal/pipeline/pipelinetest"
	"github.com/xolo-gateway/xolo/internal/plugin"
)

// A plugin of a personal virtual model calling a model through the host is
// held to the access of the request it serves: a model off the API is refused,
// as when the request names it.
func TestCompleteHoldsThePluginToTheRequestsAccess(t *testing.T) {
	w := newTeamsWorld(t)
	w.unpublish("mistral")
	access := newRequestModelAccess(w.org, "", "", teamsOrgStore{w: w}, teamsProviderStore{w: w}, w.vms)
	req := plugin.ModelCompletionRequest{
		OrgID:     w.org.ID(),
		UserID:    w.user.ID(),
		ProxyName: "mistral",
		Messages:  []plugin.ChatMessage{{Role: "user", Content: "Classify this."}},
	}

	req.Access = access
	_, err := w.adapter().Complete(w.orgWide(), req)
	var denied *pipeline.ModelAccessError
	require.ErrorAs(t, err, &denied)

	// Without access to hold it to, a plugin of a delegating graph reaches
	// the model: the call only fails upstream, the world having none.
	req.Access = nil
	_, err = w.adapter().Complete(w.orgWide(), req)
	require.Error(t, err)
	require.NotErrorAs(t, err, &denied)
}

// The models handed to the plugins of a personal virtual model leave out those
// off the API; a delegating graph still hands its static references.
func TestPluginModelListsLeaveOutTheModelsOffTheAPI(t *testing.T) {
	w := newTeamsWorld(t)
	w.unpublish("mistral")
	a := w.adapter()
	access := newRequestModelAccess(w.org, "", "", teamsOrgStore{w: w}, teamsProviderStore{w: w}, w.vms)

	personal := a.withProtoLists(w.orgWide(), pipeline.ExecutionContext{Access: access}, w.org.ID())
	require.Equal(t, []string{"gpt"}, protoModelNames(personal))

	graph := pipelinetest.NewGraph().Generator("in").ModelWithProxy("m", "mistral").Sink("out").
		Edge("in", "request", "m", "request").Edge("m", "response", "out", "response").Build()
	delegating := a.withProtoLists(w.orgWide(), pipeline.ExecutionContext{Access: access, OrgSlug: w.org.Slug()}.Delegating(graph), w.org.ID())
	require.ElementsMatch(t, []string{"gpt", "mistral"}, protoModelNames(delegating))
}

func protoModelNames(ec pipeline.ExecutionContext) []string {
	names := make([]string, 0, len(ec.ProtoModels))
	for _, m := range ec.ProtoModels {
		names = append(names, m.ProxyName)
	}
	return names
}
