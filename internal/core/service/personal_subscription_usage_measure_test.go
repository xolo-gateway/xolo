package service

import (
	"context"
	"errors"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// measureProviders lists the providers of an organization, or fails.
type measureProviders struct {
	err error
}

func (p measureProviders) ListProviders(context.Context, model.OrgID) ([]model.Provider, error) {
	return nil, p.err
}

func (p measureProviders) ListLLMModels(context.Context, model.OrgID) ([]model.LLMModel, error) {
	return nil, nil
}

// measureMembers counts the members of an organization, or fails.
type measureMembers struct {
	err error
}

func (m measureMembers) ListOrgMembers(context.Context, model.OrgID, port.ListOrgMembersOptions) ([]model.Membership, int64, error) {
	return nil, 3, m.err
}

func TestMeasure_TellsWhetherEveryReadSucceeded(t *testing.T) {
	failure := errors.New("store unavailable")
	cases := map[string]struct {
		providers measureProviders
		members   measureMembers
		complete  bool
	}{
		"every read succeeds":       {complete: true},
		"the providers are unread":  {providers: measureProviders{err: failure}},
		"the members are uncounted": {members: measureMembers{err: failure}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s := NewPersonalSubscriptionUsage(c.providers, c.members, nil, nil, nil)
			if _, complete := s.Measure(context.Background(), "org-a", "user-1"); complete != c.complete {
				t.Fatalf("complete = %v, want %v", complete, c.complete)
			}
		})
	}
}
