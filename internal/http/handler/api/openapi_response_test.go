package api_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pb33f/libopenapi"
	validator "github.com/pb33f/libopenapi-validator"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/service"
	"github.com/xolo-gateway/xolo/internal/http/handler/apidocs"
)

// assertDocumentedResponse fails when the response the handler wrote to req
// does not match the OpenAPI description of the route.
func assertDocumentedResponse(t *testing.T, req *http.Request, rec *httptest.ResponseRecorder) {
	t.Helper()
	doc, err := libopenapi.NewDocument(apidocs.SpecYAML())
	if err != nil {
		t.Fatal(err)
	}
	v, errs := validator.NewValidator(doc)
	if len(errs) > 0 {
		t.Fatalf("could not build the validator: %v", errs)
	}
	valid, verrs := v.ValidateHttpResponse(req, rec.Result())
	for _, e := range verrs {
		t.Errorf("%s: %s", e.Message, e.Reason)
		for _, se := range e.SchemaValidationErrors {
			t.Errorf("  %s: %s", se.FieldPath, se.Reason)
		}
	}
	if !valid {
		t.Fatalf("the response of %s %s does not match its description: %s", req.Method, req.URL, rec.Body.String())
	}
}

// documentedUsageFixture answers every part of a quota response: user,
// out-of-team, team and subscription budgets.
func documentedUsageFixture() (quotaTestCase, *fakeUserQuotas) {
	now := time.Now()
	legal := model.NewTeam("org-a", "legal", "Legal", "")
	teams := newFakeQuotaTeams(legal)
	p := model.NewProvider("org-a", "OpenCode", "openai", "https://example.com/v1", "key", "USD")
	tokens, value, maxConcurrent := int64(1000), int64(5_000_000), 2
	usage := &fakeSubscriptionUsage{usage: map[model.OrgID][]service.PersonalProviderUsage{"org-a": {{
		Provider: p,
		Plan:     model.SubscriptionPlan{Label: "Go"},
		Constraints: []model.SubscriptionConstraintUsage{
			{
				Constraint: model.PlanConstraint{Kind: model.ConstraintRollingWindow, Label: "5h", Duration: model.PlanDuration(5 * time.Hour), TokenBudget: &tokens, ValueBudget: &value},
				TokensUsed: 10, ValueUsed: 20, WindowStart: now.Add(-time.Hour), OldestUsage: now.Add(-time.Hour),
				TokenMode: model.FairShareModeShared, TokenShare: 500, ActiveUsers: 2, MemberCount: 4,
			},
			{
				Constraint:    model.PlanConstraint{Kind: model.ConstraintRollingWindow, Label: "week", Duration: model.PlanDuration(168 * time.Hour), TokenBudget: &tokens},
				UpstreamModel: "glm", Anchored: true, ResetAt: now.Add(time.Hour), Exhausted: true, ExhaustedUntil: now.Add(time.Minute),
			},
			{
				Constraint: model.PlanConstraint{Kind: model.ConstraintConcurrency, Label: "parallel", MaxConcurrent: &maxConcurrent},
				InFlight:   1,
			},
		},
	}}}}
	quotas := &fakeUserQuotas{
		quota:     &model.UserQuota{Source: model.UserQuotaPersonal, Currency: "EUR", DailyBudget: ptr[int64](100)},
		outOfTeam: &model.UserQuota{Source: model.UserQuotaShared, Currency: "EUR", MonthlyBudget: ptr[int64](1000)},
		teams:     map[model.TeamID]model.Quota{legal.ID(): model.NewQuota(model.QuotaScopeTeam, string(legal.ID()), "EUR", nil, ptr[int64](400), nil)},
		members:   map[model.TeamID]*model.UserQuota{legal.ID(): {Source: model.UserQuotaShared, Currency: "EUR", MonthlyBudget: ptr[int64](100)}},
	}
	return quotaTestCase{user: quotaUser(), memberships: []model.OrgID{"org-a", "org-b"}, teams: teams, subscriptions: usage}, quotas
}

func TestTheQuotaResponsesMatchTheOpenAPIDescription(t *testing.T) {
	for _, path := range []string{"/api/v1/quota?organization=org-a", "/api/v1/me/usage"} {
		t.Run(path, func(t *testing.T) {
			tc, quotas := documentedUsageFixture()
			tc.path = path
			rec := serveQuota(t, tc, quotas, &fakeQuotaSpend{}, time.Now())
			if rec.Code != http.StatusOK {
				t.Fatalf("%d: %s", rec.Code, rec.Body.String())
			}
			assertDocumentedResponse(t, httptest.NewRequest(http.MethodGet, path, nil), rec)
		})
	}
	t.Run("error", func(t *testing.T) {
		tc, quotas := documentedUsageFixture()
		tc.query = "?organization=org-z"
		rec := serveQuota(t, tc, quotas, &fakeQuotaSpend{}, time.Now())
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%d: %s", rec.Code, rec.Body.String())
		}
		assertDocumentedResponse(t, httptest.NewRequest(http.MethodGet, "/api/v1/quota?organization=org-z", nil), rec)
	})
}
