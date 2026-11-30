package gorm_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
)

// TestUsagePagePerformance asserts that the usage page shows the performance
// of the requests of its filter (#267): the KPIs and the breakdown by model
// follow the team filter, and a reader of a team's usage only sees that
// team's.
func TestUsagePagePerformance(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		f := newTeamPagesFixture(t, store)
		ctx := context.Background()
		provider := model.NewProvider(f.org.ID(), "Upstream", "openai", "", "k", "EUR")
		require.NoError(t, store.CreateProvider(ctx, provider))
		teamModel := model.NewLLMModel(provider.ID(), f.org.ID(), "team-model", "team-model", "", 0, 0)
		orgModel := model.NewLLMModel(provider.ID(), f.org.ID(), "org-model", "org-model", "", 0, 0)
		require.NoError(t, store.CreateLLMModel(ctx, teamModel))
		require.NoError(t, store.CreateLLMModel(ctx, orgModel))

		record := func(team model.TeamID, llm model.LLMModel, latency time.Duration) {
			r := model.NewUsageRecord(f.owner.ID(), "", f.org.ID(), team, provider.ID(), llm.ID(), llm.ProxyName(), "", 10, 0, 10, 0, "EUR", model.CostSourceProvider, "")
			r.SetTiming(model.UsageTiming{Upstream: &latency})
			require.NoError(t, store.RecordUsage(ctx, r))
		}
		for range 4 {
			record(f.team.ID(), teamModel, 300*time.Millisecond)
		}
		for range 6 {
			record("", orgModel, 3*time.Second)
		}
		failure := model.NewRequestFailure()
		failure.UserID, failure.OrgID, failure.ProviderID, failure.ModelID, failure.ErrorClass, failure.HTTPStatus = f.owner.ID(), f.org.ID(), provider.ID(), orgModel.ID(), "http_502", 502
		require.NoError(t, store.RecordRequestFailure(ctx, failure))

		body := func(user model.User, path string) string {
			rr := f.do(t, user, http.MethodGet, path, nil)
			require.Equal(t, http.StatusOK, rr.Code, path)
			return rr.Body.String()
		}

		// The whole organization: 11 calls, one failed.
		page := body(f.owner, "/orgs/acme/usage?range=7d")
		section := performanceSection(page)
		for _, want := range []string{"Latence p95", "1 appels en échec sur 11", "9,1 %", "team-model", "org-model"} {
			require.Contains(t, section, want)
		}

		// The team: its 4 calls, none failed, and its model only.
		teamPage := body(f.owner, "/orgs/acme/usage?range=7d&team="+string(f.team.ID()))
		require.Contains(t, teamPage, "0 appels en échec sur 4")
		require.Contains(t, performanceSection(teamPage), "team-model")
		require.NotContains(t, performanceSection(teamPage), "org-model")

		// A reader of the team's usage only sees the team's figures, never the
		// organization's.
		reader := model.NewUser(testTenantID, "test", "reader", "reader@acme.test", "Reader", true, model.PlatformRoleUser)
		require.NoError(t, store.SaveUser(ctx, reader))
		readerMembership := model.NewMembership(reader.ID(), f.org.ID())
		require.NoError(t, store.AddMember(ctx, readerMembership))
		require.NoError(t, store.SetMembershipRoles(ctx, readerMembership.ID(), []model.RoleID{f.wideRole.ID()}))
		teamReader := model.NewRole(f.org.ID(), "Team usage reader", "")
		teamReader.SetPermissions([]string{string(rbac.PermUsageRead)})
		require.NoError(t, store.CreateRole(ctx, teamReader))
		require.NoError(t, store.SetTeamMember(ctx, f.team.ID(), readerMembership.ID(), []model.RoleID{teamReader.ID()}))
		readerPage := body(reader, "/orgs/acme/usage?range=7d")
		require.Contains(t, readerPage, "0 appels en échec sur 4")
		require.Contains(t, performanceSection(readerPage), "team-model")
		require.NotContains(t, performanceSection(readerPage), "org-model")
	})
}

// performanceSection returns the part of the usage page from its
// performance section to the records table.
func performanceSection(page string) string {
	start := strings.Index(page, "Latence médiane")
	if start < 0 {
		return ""
	}
	if end := strings.Index(page[start:], "Requêtes récentes"); end >= 0 {
		return page[start : start+end]
	}
	return page[start:]
}
