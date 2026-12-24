package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/api"
	"github.com/xolo-gateway/xolo/internal/http/middleware/authn"
)

type fakeUserQuotas struct {
	quota     *model.UserQuota
	outOfTeam *model.UserQuota
	// teams are the team budgets, members the user's budgets inside them.
	teams   map[model.TeamID]model.Quota
	members map[model.TeamID]*model.UserQuota
	err     error
	gotOrg  model.OrgID
}

func (f *fakeUserQuotas) ResolveTeamUserQuotas(_ context.Context, teamID model.TeamID, _ model.UserID) (model.Quota, *model.UserQuota, error) {
	member := f.members[teamID]
	if member == nil {
		member = &model.UserQuota{Source: model.UserQuotaNone}
	}
	return f.teams[teamID], member, f.err
}

// stubOrg is an organization of a given ID.
type stubOrg struct {
	model.Organization
	id model.OrgID
}

func (o stubOrg) ID() model.OrgID { return o.id }
func (o stubOrg) Slug() string    { return "slug-" + string(o.id) }
func (o stubOrg) Name() string    { return "Name " + string(o.id) }

func (f *fakeUserQuotas) ResolveMemberOutOfTeamQuota(context.Context, model.UserID, model.OrgID) (*model.UserQuota, error) {
	if f.outOfTeam == nil {
		return &model.UserQuota{Source: model.UserQuotaNone}, f.err
	}
	return f.outOfTeam, f.err
}

func (f *fakeUserQuotas) ResolveUserQuota(_ context.Context, _ model.UserID, orgID model.OrgID) (*model.UserQuota, error) {
	f.gotOrg = orgID
	return f.quota, f.err
}

type quotaSpendCall struct {
	scope   model.QuotaScope
	scopeID string
	orgID   model.OrgID
	since   time.Time
}

type fakeQuotaSpend struct {
	spent map[time.Time]int64
	err   error
	calls []quotaSpendCall
}

func (f *fakeQuotaSpend) SumQuotaCostSince(_ context.Context, scope model.QuotaScope, scopeID string, orgID model.OrgID, since time.Time) (int64, error) {
	f.calls = append(f.calls, quotaSpendCall{scope, scopeID, orgID, since})
	return f.spent[since], f.err
}

type quotaTestCase struct {
	user        model.User
	tokenOrgID  string
	tokenTeamID string
	memberships []model.OrgID
	// contextMemberships, when set, are stored in the request context as the
	// memberships middleware does.
	contextMemberships []model.OrgID
	query              string
	// path defaults to /api/v1/quota.
	path string
	// session authenticates the user by a web session: no API identity.
	session bool
	// teams and subscriptions, when set, are given to the handler.
	teams         *fakeQuotaTeams
	subscriptions *fakeSubscriptionUsage
}

func serveQuota(t *testing.T, tc quotaTestCase, quotas *fakeUserQuotas, spend *fakeQuotaSpend, now time.Time) *httptest.ResponseRecorder {
	t.Helper()
	return serveQuotaHandler(t, tc, quotas, spend, now)()
}

// serveQuotaHandler returns a function serving the request of tc, on the
// same handler each time.
func serveQuotaHandler(t *testing.T, tc quotaTestCase, quotas *fakeUserQuotas, spend *fakeQuotaSpend, now time.Time) func() *httptest.ResponseRecorder {
	t.Helper()
	memberships := map[string][]model.Membership{}
	newMembership := func(orgID model.OrgID) model.Membership {
		m := model.NewMembership(tc.user.ID(), orgID)
		if tc.teams != nil {
			tc.teams.membershipOrgs[m.ID()] = orgID
		}
		return m
	}
	if tc.user != nil {
		for _, orgID := range tc.memberships {
			memberships[string(tc.user.ID())] = append(memberships[string(tc.user.ID())], newMembership(orgID))
		}
	}
	orgs := map[string]model.Organization{}
	for _, ids := range [][]model.OrgID{tc.memberships, tc.contextMemberships, {model.OrgID(tc.tokenOrgID)}} {
		for _, id := range ids {
			orgs[string(id)] = stubOrg{id: id}
		}
	}
	orgStore := &fakeOrgStoreForModels{orgsByID: orgs, memberships: memberships}
	h := api.NewHandler(nil, orgStore, nil, nil, nil, nil, nil, nil).
		WithUserQuota(quotas, spend, func() time.Time { return now })
	if tc.teams != nil {
		h = h.WithTeams(tc.teams)
	}
	if tc.subscriptions != nil {
		h = h.WithSubscriptionUsage(tc.subscriptions)
	}

	path := tc.path
	if path == "" {
		path = "/api/v1/quota"
	}
	req := httptest.NewRequest(http.MethodGet, path+tc.query, nil)
	if tc.user != nil {
		ctx := req.Context()
		if !tc.session {
			ctx = authn.SetContextUser(ctx, &authn.User{
				Provider: tc.user.Provider(),
				Subject:  tc.user.Subject(),
				OrgID:    tc.tokenOrgID,
				TeamID:   tc.tokenTeamID,
				TenantID: string(testTenantID),
			})
		}
		ctx = httpCtx.SetUser(ctx, tc.user)
		if tc.contextMemberships != nil {
			fromContext := []model.Membership{}
			for _, orgID := range tc.contextMemberships {
				fromContext = append(fromContext, newMembership(orgID))
			}
			ctx = httpCtx.SetMemberships(ctx, fromContext)
		}
		req = req.WithContext(ctx)
	}
	return func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
}

func quotaUser() model.User {
	return model.NewUser(testTenantID, "oidc", "human-1", "alice@example.com", "Alice", true, "user")
}

func TestHandleQuota_ReportsUserLevel(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 13, 15, 4, 0, 0, paris)
	day := time.Date(2026, 10, 13, 0, 0, 0, 0, paris)
	month := time.Date(2026, 10, 1, 0, 0, 0, 0, paris)
	year := time.Date(2026, 1, 1, 0, 0, 0, 0, paris)

	user := quotaUser()
	quotas := &fakeUserQuotas{quota: &model.UserQuota{
		Source:        model.UserQuotaPersonal,
		Currency:      "EUR",
		DailyBudget:   ptr[int64](1_000_000),
		MonthlyBudget: ptr[int64](20_000_000),
	}}
	spend := &fakeQuotaSpend{spent: map[time.Time]int64{day: 1_500_000, month: 4_000_000, year: 9_000_000}}

	rec := serveQuota(t, quotaTestCase{user: user, memberships: []model.OrgID{"org-a", "org-b"}, query: "?organization=org-b"}, quotas, spend, now)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if quotas.gotOrg != "org-b" {
		t.Errorf("resolved quota of %q, want org-b", quotas.gotOrg)
	}
	// The user level reads the user counter, the out-of-team level the
	// member's out-of-team counter (issue #299), both in the organization.
	for _, call := range spend.calls {
		userLevel := call.scope == model.QuotaScopeUser && call.scopeID == string(user.ID())
		outOfTeam := call.scope == model.QuotaScopeOrgMember && call.scopeID == model.OrgMemberScopeID("org-b", user.ID())
		if !(userLevel || outOfTeam) || call.orgID != "org-b" {
			t.Errorf("unexpected spend lookup %+v", call)
		}
	}

	var body struct {
		OrganizationID string `json:"organization_id"`
		Source         string `json:"source"`
		Currency       string `json:"currency"`
		Periods        map[string]struct {
			Budget    *int64    `json:"budget"`
			Spent     int64     `json:"spent"`
			Remaining *int64    `json:"remaining"`
			ResetsAt  time.Time `json:"resets_at"`
		} `json:"periods"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.OrganizationID != "org-b" || body.Source != "personal" || body.Currency != "EUR" {
		t.Errorf("unexpected header fields %+v", body)
	}

	daily := body.Periods["daily"]
	if *daily.Budget != 1_000_000 || daily.Spent != 1_500_000 || *daily.Remaining != 0 || !daily.ResetsAt.Equal(day.AddDate(0, 0, 1)) {
		t.Errorf("daily: budget %v spent %d remaining %v resets %v", *daily.Budget, daily.Spent, *daily.Remaining, daily.ResetsAt)
	}
	monthly := body.Periods["monthly"]
	if *monthly.Budget != 20_000_000 || monthly.Spent != 4_000_000 || *monthly.Remaining != 16_000_000 || !monthly.ResetsAt.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, paris)) {
		t.Errorf("monthly: budget %v spent %d remaining %v resets %v", *monthly.Budget, monthly.Spent, *monthly.Remaining, monthly.ResetsAt)
	}
	yearly := body.Periods["yearly"]
	if yearly.Budget != nil || yearly.Remaining != nil || yearly.Spent != 9_000_000 || !yearly.ResetsAt.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, paris)) {
		t.Errorf("yearly: budget %v spent %d remaining %v resets %v", yearly.Budget, yearly.Spent, yearly.Remaining, yearly.ResetsAt)
	}
}

func TestHandleQuota_ResolvesOrganization(t *testing.T) {
	user := quotaUser()
	app := model.NewUser(testTenantID, model.ApplicationProvider, "app-1", "", "CI", true, "user")

	cases := []struct {
		name       string
		tc         quotaTestCase
		wantStatus int
		wantOrg    model.OrgID
	}{
		{"only membership", quotaTestCase{user: user, memberships: []model.OrgID{"org-a"}, contextMemberships: []model.OrgID{"org-a"}}, http.StatusOK, "org-a"},
		// The proxy charges the first, oldest, membership: the budget
		// reported is the one it spends.
		{"several memberships without parameter", quotaTestCase{user: user, memberships: []model.OrgID{"org-b", "org-a"}, contextMemberships: []model.OrgID{"org-b", "org-a"}}, http.StatusOK, "org-b"},
		// The memberships middleware could not load them: the proxy charges
		// no organization, so none is reported for it.
		{"memberships the proxy could not read", quotaTestCase{user: user, memberships: []model.OrgID{"org-a"}}, http.StatusBadRequest, ""},
		{"memberships the proxy could not read, with a parameter", quotaTestCase{user: user, memberships: []model.OrgID{"org-a"}, query: "?organization=org-a"}, http.StatusOK, "org-a"},
		{"several memberships with a parameter", quotaTestCase{user: user, memberships: []model.OrgID{"org-b", "org-a"}, query: "?organization=org-a"}, http.StatusOK, "org-a"},
		{"no membership", quotaTestCase{user: user}, http.StatusBadRequest, ""},
		{"not a member", quotaTestCase{user: user, memberships: []model.OrgID{"org-a"}, query: "?organization=org-b"}, http.StatusNotFound, ""},
		{"token organization", quotaTestCase{user: user, tokenOrgID: "org-b", memberships: []model.OrgID{"org-a", "org-b"}}, http.StatusOK, "org-b"},
		{"token bound to another organization", quotaTestCase{user: user, tokenOrgID: "org-b", memberships: []model.OrgID{"org-a", "org-b"}, query: "?organization=org-a"}, http.StatusNotFound, ""},
		{"token organization no longer a membership", quotaTestCase{user: user, tokenOrgID: "org-b", memberships: []model.OrgID{"org-a"}}, http.StatusNotFound, ""},
		// The store disagrees with the context: the context must win.
		{"memberships from the context", quotaTestCase{user: user, memberships: []model.OrgID{"org-a"}, contextMemberships: []model.OrgID{"org-b"}}, http.StatusOK, "org-b"},
		{"application", quotaTestCase{user: app, tokenOrgID: "org-a"}, http.StatusForbidden, ""},
		{"unauthenticated", quotaTestCase{}, http.StatusUnauthorized, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			quotas := &fakeUserQuotas{quota: &model.UserQuota{Source: model.UserQuotaNone, Currency: "EUR"}}
			rec := serveQuota(t, c.tc, quotas, &fakeQuotaSpend{}, time.Now())
			if rec.Code != c.wantStatus {
				t.Fatalf("expected %d, got %d: %s", c.wantStatus, rec.Code, rec.Body.String())
			}
			if quotas.gotOrg != c.wantOrg {
				t.Errorf("resolved quota of %q, want %q", quotas.gotOrg, c.wantOrg)
			}
		})
	}
}

// The two 400s tell apart a caller who must name an organization from one who
// has none to name.
func TestHandleQuota_BadRequestMessages(t *testing.T) {
	user := quotaUser()
	cases := map[string]struct {
		tc   quotaTestCase
		want string
	}{
		"memberships the proxy could not read": {quotaTestCase{user: user, memberships: []model.OrgID{"org-a"}}, "missing organization parameter"},
		"no membership":                        {quotaTestCase{user: user}, "no active organization membership"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			quotas := &fakeUserQuotas{quota: &model.UserQuota{Source: model.UserQuotaNone, Currency: "EUR"}}
			rec := serveQuota(t, c.tc, quotas, &fakeQuotaSpend{}, time.Now())
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.want) {
				t.Fatalf("got %d %s, want 400 %q", rec.Code, rec.Body.String(), c.want)
			}
		})
	}
}

func TestHandleQuota_StoreFailures(t *testing.T) {
	tc := quotaTestCase{user: quotaUser(), memberships: []model.OrgID{"org-a"}, contextMemberships: []model.OrgID{"org-a"}}
	cases := map[string]struct {
		quotas *fakeUserQuotas
		spend  *fakeQuotaSpend
	}{
		"quota": {&fakeUserQuotas{err: errors.New("boom")}, &fakeQuotaSpend{}},
		"spend": {&fakeUserQuotas{quota: &model.UserQuota{Source: model.UserQuotaNone}}, &fakeQuotaSpend{err: errors.New("boom")}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			rec := serveQuota(t, tc, c.quotas, c.spend, time.Now())
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }
