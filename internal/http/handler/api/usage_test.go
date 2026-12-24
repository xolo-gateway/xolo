package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
)

// fakeQuotaTeams holds teams per organization and the user's team
// memberships, suspended or not.
type fakeQuotaTeams struct {
	port.TeamStore
	teams          map[model.TeamID]*model.BaseTeam
	membershipOrgs map[model.MembershipID]model.OrgID
	suspended      map[model.TeamID]bool
}

func newFakeQuotaTeams(teams ...*model.BaseTeam) *fakeQuotaTeams {
	f := &fakeQuotaTeams{teams: map[model.TeamID]*model.BaseTeam{}, membershipOrgs: map[model.MembershipID]model.OrgID{}, suspended: map[model.TeamID]bool{}}
	for _, t := range teams {
		f.teams[t.ID()] = t
	}
	return f
}

func (f *fakeQuotaTeams) GetTeamByID(_ context.Context, id model.TeamID) (model.Team, error) {
	t, ok := f.teams[id]
	if !ok {
		return nil, port.ErrNotFound
	}
	return t, nil
}

// ListMembershipTeams makes the user a member of every team of the
// membership's organization.
func (f *fakeQuotaTeams) ListMembershipTeams(_ context.Context, membershipID model.MembershipID) ([]model.TeamMember, error) {
	var members []model.TeamMember
	for _, t := range f.teams {
		if t.OrgID() != f.membershipOrgs[membershipID] {
			continue
		}
		var m model.TeamMember = model.NewTeamMember(t.ID(), membershipID, "", nil)
		if f.suspended[t.ID()] {
			m = suspendedTeamMember{m}
		}
		members = append(members, m)
	}
	slices.SortFunc(members, func(a, b model.TeamMember) int { return compare(string(a.TeamID()), string(b.TeamID())) })
	return members, nil
}

func compare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

type suspendedTeamMember struct{ model.TeamMember }

func (suspendedTeamMember) Status() model.Status { return model.StatusSuspended }

// fakeSubscriptionUsage answers gauges per organization and counts the reads.
// A failing measurement answers its gauges as incomplete.
type fakeSubscriptionUsage struct {
	usage   map[model.OrgID][]service.PersonalProviderUsage
	failing bool
	reads   int
	// cancelled records whether a measurement saw its context cancelled.
	cancelled bool
}

func (f *fakeSubscriptionUsage) Measure(ctx context.Context, orgID model.OrgID, _ model.UserID) ([]service.PersonalProviderUsage, bool) {
	f.reads++
	if ctx.Err() != nil {
		f.cancelled = true
	}
	return f.usage[orgID], !f.failing
}

type usageBody struct {
	OrganizationID   string `json:"organization_id"`
	OrganizationSlug string `json:"organization_slug"`
	Teams            []struct {
		TeamID       string `json:"team_id"`
		TeamSlug     string `json:"team_slug"`
		MemberSource string `json:"member_source"`
		Team         struct {
			Monthly struct {
				Budget    *int64 `json:"budget"`
				Spent     int64  `json:"spent"`
				Remaining *int64 `json:"remaining"`
			} `json:"monthly"`
		} `json:"team"`
		Member struct {
			Monthly struct {
				Budget *int64 `json:"budget"`
				Spent  int64  `json:"spent"`
			} `json:"monthly"`
		} `json:"member"`
	} `json:"teams"`
	Subscriptions []struct {
		ProviderName string `json:"provider_name"`
		Plan         string `json:"plan"`
		Currency     string `json:"currency"`
		Constraints  []struct {
			Label         string     `json:"label"`
			Kind          string     `json:"kind"`
			WindowSeconds *int64     `json:"window_seconds"`
			Anchored      bool       `json:"anchored"`
			ResetsAt      *time.Time `json:"resets_at"`
			FreesUpFrom   *time.Time `json:"frees_up_from"`
			Tokens        *struct {
				Used      int64  `json:"used"`
				Budget    int64  `json:"budget"`
				Remaining int64  `json:"remaining"`
				Mode      string `json:"mode"`
				Share     *int64 `json:"share"`
			} `json:"tokens"`
			Value      *json.RawMessage `json:"value"`
			Allocation *struct {
				ActiveUsers int  `json:"active_users"`
				MemberCount int  `json:"member_count"`
				Degraded    bool `json:"degraded"`
			} `json:"allocation"`
			Concurrency *struct {
				InFlight int  `json:"in_flight"`
				Max      *int `json:"max"`
			} `json:"concurrency"`
			Exhausted bool `json:"exhausted"`
		} `json:"constraints"`
	} `json:"subscriptions"`
}

func decode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return v
}

func TestHandleQuota_ReportsTheTeamBudgetsOfTheUsersActiveTeams(t *testing.T) {
	now := time.Date(2026, 10, 13, 15, 4, 0, 0, time.UTC)
	month := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	legal := model.NewTeam("org-a", "legal", "Legal", "")
	rd := model.NewTeam("org-a", "rd", "R&D", "")
	gone := model.NewTeam("org-a", "gone", "Gone", "")
	other := model.NewTeam("org-b", "other", "Other", "")
	teams := newFakeQuotaTeams(legal, rd, gone, other)
	teams.suspended[gone.ID()] = true

	user := quotaUser()
	quotas := &fakeUserQuotas{
		quota: &model.UserQuota{Source: model.UserQuotaNone, Currency: "EUR"},
		teams: map[model.TeamID]model.Quota{
			legal.ID(): model.NewQuota(model.QuotaScopeTeam, string(legal.ID()), "EUR", nil, ptr[int64](400), nil),
		},
		members: map[model.TeamID]*model.UserQuota{
			legal.ID(): {Source: model.UserQuotaShared, Currency: "EUR", MonthlyBudget: ptr[int64](100)},
		},
	}
	spend := &fakeQuotaSpend{spent: map[time.Time]int64{month: 30}}

	rec := serveQuota(t, quotaTestCase{user: user, memberships: []model.OrgID{"org-a", "org-b"}, query: "?organization=org-a", teams: teams}, quotas, spend, now)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := decode[usageBody](t, rec.Body.Bytes())
	var slugs []string
	for _, team := range body.Teams {
		slugs = append(slugs, team.TeamSlug)
	}
	slices.Sort(slugs)
	if !slices.Equal(slugs, []string{"legal", "rd"}) {
		t.Fatalf("teams %v, want the active teams of org-a only", slugs)
	}
	for _, team := range body.Teams {
		switch team.TeamSlug {
		case "legal":
			if *team.Team.Monthly.Budget != 400 || team.Team.Monthly.Spent != 30 || *team.Team.Monthly.Remaining != 370 ||
				team.MemberSource != "shared" || *team.Member.Monthly.Budget != 100 {
				t.Errorf("legal: %+v", team)
			}
		case "rd":
			if team.Team.Monthly.Budget != nil || team.MemberSource != "none" || team.Member.Monthly.Budget != nil {
				t.Errorf("rd: %+v, want no budget", team)
			}
		}
	}
	// Each team level reads its own counter.
	want := map[string]bool{
		string(legal.ID()): false, model.TeamMemberScopeID(legal.ID(), user.ID()): false,
	}
	for _, call := range spend.calls {
		if _, ok := want[call.scopeID]; ok {
			want[call.scopeID] = (call.scope == model.QuotaScopeTeam || call.scope == model.QuotaScopeTeamMember) && call.orgID == "org-a"
		}
	}
	for id, read := range want {
		if !read {
			t.Errorf("counter %s not read on its scope", id)
		}
	}
}

func TestHandleQuota_ReportsOnlyTheTeamTheTokenIsBoundTo(t *testing.T) {
	legal := model.NewTeam("org-a", "legal", "Legal", "")
	rd := model.NewTeam("org-a", "rd", "R&D", "")
	teams := newFakeQuotaTeams(legal, rd)
	quotas := &fakeUserQuotas{quota: &model.UserQuota{Source: model.UserQuotaNone, Currency: "EUR"}}
	rec := serveQuota(t, quotaTestCase{user: quotaUser(), tokenOrgID: "org-a", tokenTeamID: string(rd.ID()), memberships: []model.OrgID{"org-a"}, teams: teams}, quotas, &fakeQuotaSpend{}, time.Now())
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := decode[usageBody](t, rec.Body.Bytes())
	if len(body.Teams) != 1 || body.Teams[0].TeamSlug != "rd" {
		t.Fatalf("teams %+v, want the token's team only", body.Teams)
	}
}

func TestHandleQuota_ReportsTheSubscriptionShares(t *testing.T) {
	now := time.Date(2026, 10, 13, 15, 0, 0, 0, time.UTC)
	p := model.NewProvider("org-a", "OpenCode", "openai", "https://example.com/v1", "key", "USD")
	five := model.PlanDuration(5 * time.Hour)
	tokens, share, maxConcurrent := int64(1000), int64(800), 2
	usage := &fakeSubscriptionUsage{usage: map[model.OrgID][]service.PersonalProviderUsage{"org-a": {{
		Provider: p,
		Plan:     model.SubscriptionPlan{Label: "Go"},
		Constraints: []model.SubscriptionConstraintUsage{
			{
				Constraint:  model.PlanConstraint{Kind: model.ConstraintRollingWindow, Label: "5h", Duration: five, TokenBudget: &tokens},
				TokensUsed:  1200,
				OldestUsage: now.Add(-time.Hour),
				TokenMode:   model.FairShareModeThrottled,
				TokenShare:  share,
				ActiveUsers: 3, MemberCount: 10, ShareDegraded: true,
			},
			{
				Constraint: model.PlanConstraint{Kind: model.ConstraintConcurrency, Label: "parallel", MaxConcurrent: &maxConcurrent},
				InFlight:   1, Exhausted: true,
			},
		},
	}}}}
	quotas := &fakeUserQuotas{quota: &model.UserQuota{Source: model.UserQuotaNone, Currency: "EUR"}}
	tc := quotaTestCase{user: quotaUser(), memberships: []model.OrgID{"org-a"}, query: "?organization=org-a", subscriptions: usage}
	rec := serveQuota(t, tc, quotas, &fakeQuotaSpend{}, now)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := decode[usageBody](t, rec.Body.Bytes())
	if len(body.Subscriptions) != 1 {
		t.Fatalf("subscriptions %+v", body.Subscriptions)
	}
	sub := body.Subscriptions[0]
	if sub.ProviderName != "OpenCode" || sub.Plan != "Go" || sub.Currency != "USD" || len(sub.Constraints) != 2 {
		t.Fatalf("subscription %+v", sub)
	}
	window := sub.Constraints[0]
	if window.Kind != "rolling_window" || *window.WindowSeconds != 18000 || window.Anchored || window.ResetsAt != nil ||
		!window.FreesUpFrom.Equal(now.Add(4*time.Hour)) || window.Value != nil {
		t.Errorf("window %+v", window)
	}
	if a := window.Tokens; a == nil || a.Used != 1200 || a.Budget != 1000 || a.Remaining != 0 || a.Mode != "throttled" || *a.Share != 800 {
		t.Errorf("tokens %+v", window.Tokens)
	}
	if a := window.Allocation; a == nil || a.ActiveUsers != 3 || a.MemberCount != 10 || !a.Degraded {
		t.Errorf("allocation %+v", window.Allocation)
	}
	concurrency := sub.Constraints[1]
	if concurrency.Kind != "concurrency" || concurrency.Concurrency == nil || concurrency.Concurrency.InFlight != 1 ||
		*concurrency.Concurrency.Max != 2 || !concurrency.Exhausted || concurrency.Tokens != nil {
		t.Errorf("concurrency %+v", concurrency)
	}
}

func TestHandleQuota_ReusesTheSubscriptionSharesForAWhile(t *testing.T) {
	usage := &fakeSubscriptionUsage{}
	quotas := &fakeUserQuotas{quota: &model.UserQuota{Source: model.UserQuotaNone, Currency: "EUR"}}
	tc := quotaTestCase{user: quotaUser(), memberships: []model.OrgID{"org-a"}, query: "?organization=org-a", subscriptions: usage}
	h := serveQuotaHandler(t, tc, quotas, &fakeQuotaSpend{}, time.Now())
	for range 3 {
		if rec := h(); rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	}
	if usage.reads != 1 {
		t.Fatalf("%d reads, want the gauges read once", usage.reads)
	}
}

func TestHandleQuota_TellsWhetherTheSubscriptionSharesAreComplete(t *testing.T) {
	for _, failing := range []bool{false, true} {
		usage := &fakeSubscriptionUsage{failing: failing}
		quotas := &fakeUserQuotas{quota: &model.UserQuota{Source: model.UserQuotaNone, Currency: "EUR"}}
		tc := quotaTestCase{user: quotaUser(), memberships: []model.OrgID{"org-a"}, query: "?organization=org-a", subscriptions: usage}
		rec := serveQuota(t, tc, quotas, &fakeQuotaSpend{}, time.Now())
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var body struct {
			Complete *bool `json:"subscriptions_complete"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Complete == nil {
			t.Fatalf("failing %v: no subscriptions_complete", failing)
		}
		if *body.Complete == failing {
			t.Errorf("failing %v: subscriptions_complete %v", failing, *body.Complete)
		}
	}
}

func TestHandleMyUsage_ListsEveryOrganizationOfTheCaller(t *testing.T) {
	user := quotaUser()
	app := model.NewUser(testTenantID, model.ApplicationProvider, "app-1", "", "CI", true, "user")
	cases := []struct {
		name       string
		tc         quotaTestCase
		wantStatus int
		wantOrgs   []string
	}{
		// A bearer token of the identity provider names no organization.
		{"identity provider token", quotaTestCase{user: user, memberships: []model.OrgID{"org-a", "org-b"}}, http.StatusOK, []string{"org-a", "org-b"}},
		{"web session", quotaTestCase{user: user, session: true, memberships: []model.OrgID{"org-a", "org-b"}}, http.StatusOK, []string{"org-a", "org-b"}},
		{"memberships from the context", quotaTestCase{user: user, memberships: []model.OrgID{"org-a"}, contextMemberships: []model.OrgID{"org-b"}}, http.StatusOK, []string{"org-b"}},
		{"token bound to an organization", quotaTestCase{user: user, tokenOrgID: "org-b", memberships: []model.OrgID{"org-a", "org-b"}}, http.StatusOK, []string{"org-b"}},
		{"token organization no longer a membership", quotaTestCase{user: user, tokenOrgID: "org-b", memberships: []model.OrgID{"org-a"}}, http.StatusOK, []string{}},
		{"no membership", quotaTestCase{user: user}, http.StatusOK, []string{}},
		{"application", quotaTestCase{user: app, tokenOrgID: "org-a"}, http.StatusForbidden, nil},
		{"unauthenticated", quotaTestCase{}, http.StatusUnauthorized, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.tc.path = "/api/v1/me/usage"
			quotas := &fakeUserQuotas{quota: &model.UserQuota{Source: model.UserQuotaNone, Currency: "EUR"}}
			rec := serveQuota(t, c.tc, quotas, &fakeQuotaSpend{}, time.Now())
			if rec.Code != c.wantStatus {
				t.Fatalf("expected %d, got %d: %s", c.wantStatus, rec.Code, rec.Body.String())
			}
			if c.wantOrgs == nil {
				return
			}
			body := decode[struct {
				Organizations []usageBody `json:"organizations"`
			}](t, rec.Body.Bytes())
			got := []string{}
			for _, o := range body.Organizations {
				got = append(got, o.OrganizationID)
				if o.OrganizationSlug != "slug-"+o.OrganizationID {
					t.Errorf("organization %s: slug %q", o.OrganizationID, o.OrganizationSlug)
				}
			}
			if !slices.Equal(got, c.wantOrgs) {
				t.Fatalf("organizations %v, want %v", got, c.wantOrgs)
			}
		})
	}
}
