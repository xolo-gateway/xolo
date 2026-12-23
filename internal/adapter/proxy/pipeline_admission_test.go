package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/bornholm/genai/llm"
	genaiProxy "github.com/bornholm/genai/proxy"
	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	"github.com/xolo-gateway/xolo/internal/pipeline"
)

// candidateProviderStore serves providers and models by ID and by qualified
// proxy name, as the real store does for the admission checks.
type candidateProviderStore struct {
	port.ProviderStore
	providers []model.Provider
	models    []model.LLMModel
}

func (s *candidateProviderStore) GetProviderByID(_ context.Context, id model.ProviderID) (model.Provider, error) {
	for _, p := range s.providers {
		if p.ID() == id {
			return p, nil
		}
	}
	return nil, port.ErrNotFound
}

func (s *candidateProviderStore) GetLLMModelByID(_ context.Context, id model.LLMModelID) (model.LLMModel, error) {
	for _, m := range s.models {
		if m.ID() == id {
			return m, nil
		}
	}
	return nil, port.ErrNotFound
}

func (s *candidateProviderStore) GetLLMModelByProxyName(_ context.Context, orgID model.OrgID, name string) (model.LLMModel, error) {
	for _, m := range s.models {
		if m.OrgID() == orgID && m.ProxyName() == name {
			return m, nil
		}
	}
	return nil, port.ErrNotFound
}

// candidateRequest must describe the request as if the client had asked for
// another model: same body, same identity, the model name replaced and the
// metadata the pipeline set for the requested model cleared, since the
// enforcers resolve the candidate from them.
func TestCandidateRequest_ReplacesModelAndClearsPipelineMetadata(t *testing.T) {
	req := &genaiProxy.ProxyRequest{
		Model:  "acme/primary",
		UserID: "user-1",
		Stream: true,
		Body:   []byte(`{"model":"acme/primary","messages":[]}`),
		Metadata: map[string]any{
			MetaOrgID:         "org-1",
			MetaModelID:       "llm-primary",
			MetaResolvedModel: "real-primary",
			MetaOriginalModel: "acme/primary",
			MetaTeamID:        "team-1",
		},
	}

	c := candidateRequest(req, "acme/backup")

	require.Equal(t, "acme/backup", c.Model)
	require.Equal(t, "user-1", c.UserID)
	require.True(t, c.Stream)
	require.Equal(t, req.Body, c.Body)
	require.Equal(t, "org-1", c.Metadata[MetaOrgID])
	require.Equal(t, "team-1", c.Metadata[MetaTeamID])
	for _, key := range []string{MetaModelID, MetaResolvedModel, MetaOriginalModel} {
		_, present := c.Metadata[key]
		require.False(t, present, "%s must be cleared on the candidate", key)
	}
	// The request itself is left as the client sent it.
	require.Equal(t, "acme/primary", req.Model)
	require.Equal(t, "llm-primary", req.Metadata[MetaModelID])
}

// exhaustedBudgetUsage reports the whole daily budget as spent.
type exhaustedBudgetUsage struct {
	port.UsageStore
	spent map[time.Time]int64
}

func (u *exhaustedBudgetUsage) SumQuotaCostSince(_ context.Context, _ model.QuotaScope, _ string, _ model.OrgID, since time.Time) (int64, error) {
	return u.spent[since], nil
}

// candidateModelStore resolves a candidate name as the router does: a
// qualified name whose organization the user belongs to is looked up in that
// organization, a bare name or an unknown segment in the requesting one; a
// qualified name of a foreign organization the user does not belong to
// resolves to no model, as OrgModelRouter.resolveModelName does.
type candidateModelStore struct {
	store   *candidateProviderStore
	orgs    map[string]model.OrgID // org slug → org ID
	members map[model.OrgID]bool   // orgs the requesting user belongs to; nil means all
}

func (r candidateModelStore) ResolveNamedModel(_ context.Context, orgID model.OrgID, proxyName string) (model.LLMModel, error) {
	name, ok := model.ParseModelName(proxyName, nil)
	if !ok || name.Personal() {
		return nil, port.ErrNotFound
	}
	if name.Qualified() {
		if id, found := r.orgs[name.Org]; found {
			if r.members != nil && id != orgID && !r.members[id] {
				return nil, fmt.Errorf("model %q not available in your organizations: %w", proxyName, model.ErrModelNotAvailable)
			}
			orgID = id
			proxyName = name.Local
		}
	}
	m, err := r.store.GetLLMModelByProxyName(context.Background(), orgID, proxyName)
	if errors.Is(err, port.ErrNotFound) && name.Qualified() && proxyName != name.Local {
		m, err = r.store.GetLLMModelByProxyName(context.Background(), orgID, name.Local)
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}

// A model_fallback chain that mixes a PAYG primary (budget spent) and a
// subscription-billed backup: the PAYG candidate is refused, the backup is
// admitted, and the first admitted candidate is the one the chain elects (#61).
func TestAdmission_RecourseToSubscriptionModelWhenBudgetIsSpent(t *testing.T) {
	orgID := model.OrgID("org-1")
	paygProvider := model.NewProvider(orgID, "payg", "openai", "https://payg", "key", "EUR")
	planProvider := model.NewProvider(orgID, "plan", "openai", "https://plan", "key", "EUR")
	planProvider.SetBillingMode(model.BillingModeSubscription)
	planProvider.SetSubscriptionPlan(&model.SubscriptionPlan{
		Label:       "Go",
		Constraints: []model.PlanConstraint{tokenConstraint(1_000_000)},
	})
	paygModel := model.NewLLMModel(paygProvider.ID(), orgID, "gpt", "gpt", "", 1000, 1000)
	planModel := model.NewLLMModel(planProvider.ID(), orgID, "qwen", "qwen", "", 1000, 2000)

	store := &candidateProviderStore{
		providers: []model.Provider{paygProvider, planProvider},
		models:    []model.LLMModel{paygModel, planModel},
	}
	usage := &exhaustedBudgetUsage{spent: map[time.Time]int64{
		model.StartOfDay(time.Now()): 1_000_000,
	}}
	quota := NewXoloQuotaEnforcer(fakeQuotaResolver{quota: &model.EffectiveQuota{
		DailyBudget: i64(1_000),
		Currency:    "EUR",
	}}, usage, store)

	state := NewSubscriptionState()
	subUsage := &scopedUsageStore{value: map[model.LLMModelID]int64{}}
	sub := NewXoloSubscriptionEnforcer(store, subUsage, service.NewFairShareService(subUsage), state, &enforcerOrgStore{})

	adm := &requestAdmission{
		req: &genaiProxy.ProxyRequest{
			UserID:   "user-1",
			Model:    "acme/support-agent",
			Metadata: map[string]any{MetaOrgID: "org-1"},
		},
		quota:        quota,
		subscription: sub,
		models:       candidateModelStore{store: store, orgs: map[string]model.OrgID{"acme": orgID}},
	}

	// The PAYG primary has spent the daily budget: the quota enforcer refuses it.
	refusal := adm.Admit(context.Background(), "acme/gpt")
	require.NotNil(t, refusal)
	require.Equal(t, http.StatusTooManyRequests, refusal.StatusCode)

	// The subscription-billed backup skips the budget check: admitted.
	require.Nil(t, adm.Admit(context.Background(), "acme/qwen"))

	// An organization pipeline stores bare proxy names ("gpt", "qwen"): they
	// resolve the same way, so the plan-billed backup is still admitted.
	require.NotNil(t, adm.Admit(context.Background(), "gpt"))
	require.Nil(t, adm.Admit(context.Background(), "qwen"))
}

// A subscription plan in cooldown after an upstream 429 refuses its models
// until the cooldown expires; a PAYG model stays admitted (no cooldown).
func TestAdmission_SubscriptionCooldownRefusesWithoutReservation(t *testing.T) {
	orgID := model.OrgID("org-1")
	planProvider := model.NewProvider(orgID, "plan", "openai", "https://plan", "key", "EUR")
	planProvider.SetBillingMode(model.BillingModeSubscription)
	planProvider.SetSubscriptionPlan(&model.SubscriptionPlan{
		Label:       "Go",
		Constraints: []model.PlanConstraint{perModelConstraint("5h", 3_000_000, nil)},
	})
	kimi := model.NewLLMModel(planProvider.ID(), orgID, "kimi", "kimi-k3", "", 0, 0)
	glm := model.NewLLMModel(planProvider.ID(), orgID, "glm", "glm-5.3-flash", "", 0, 0)

	store := &candidateProviderStore{
		providers: []model.Provider{planProvider},
		models:    []model.LLMModel{kimi, glm},
	}
	state := NewSubscriptionState()
	subUsage := &scopedUsageStore{value: map[model.LLMModelID]int64{}}
	sub := NewXoloSubscriptionEnforcer(store, subUsage, service.NewFairShareService(subUsage), state, &enforcerOrgStore{})

	// The upstream reported the plan exhausted for kimi-k3: the cooldown is set.
	upstream := &llm.HTTPError{StatusCode: http.StatusTooManyRequests}
	req := &genaiProxy.ProxyRequest{
		UserID: "user-1",
		Model:  "acme/kimi",
		Metadata: map[string]any{
			MetaOrgID:   "org-1",
			MetaModelID: string(kimi.ID()),
		},
	}
	if _, err := sub.OnError(context.Background(), req, upstream); err != nil {
		t.Fatalf("OnError: %v", err)
	}

	adm := &requestAdmission{
		req: &genaiProxy.ProxyRequest{
			UserID:   "user-1",
			Model:    "acme/support-agent",
			Metadata: map[string]any{MetaOrgID: "org-1"},
		},
		quota:        nil,
		subscription: sub,
		models:       candidateModelStore{store: store, orgs: map[string]model.OrgID{"acme": orgID}},
	}

	// The exhausted model is refused by the read-only admission.
	refusal := adm.Admit(context.Background(), "acme/kimi")
	require.NotNil(t, refusal)
	require.Equal(t, http.StatusTooManyRequests, refusal.StatusCode)

	// The other model of the same provider is still admitted.
	require.Nil(t, adm.Admit(context.Background(), "acme/glm"))

	// An organization pipeline stores bare proxy names: the admission resolves
	// them the same way, so the cooldown holds for them too.
	require.NotNil(t, adm.Admit(context.Background(), "kimi"))
	require.Nil(t, adm.Admit(context.Background(), "glm"))

	// The admission reserves nothing: no plan reservation is left behind.
	require.Nil(t, req.Metadata[metaPlanReservations])
	require.Nil(t, adm.req.Metadata[metaPlanReservations])
}

func TestAdmission_QualifiedCandidateResolvesInItsOwnOrg(t *testing.T) {
	orgID := model.OrgID("org-1")
	otherOrgID := model.OrgID("org-2")
	primaryProvider := model.NewProvider(orgID, "payg", "openai", "https://payg", "key", "EUR")
	otherProvider := model.NewProvider(otherOrgID, "plan", "openai", "https://plan", "key", "EUR")
	otherProvider.SetBillingMode(model.BillingModeSubscription)
	otherProvider.SetSubscriptionPlan(&model.SubscriptionPlan{
		Label:       "Go",
		Constraints: []model.PlanConstraint{tokenConstraint(1_000_000)},
	})
	primary := model.NewLLMModel(primaryProvider.ID(), orgID, "gpt", "gpt", "", 1000, 1000)
	// The requesting org has a same-named PAYG model: a qualified candidate
	// naming the other org must not be read as that one.
	localSame := model.NewLLMModel(primaryProvider.ID(), orgID, "qwen", "qwen", "", 1000, 1000)
	otherPlan := model.NewLLMModel(otherProvider.ID(), otherOrgID, "qwen", "qwen", "", 1000, 2000)

	store := &candidateProviderStore{
		providers: []model.Provider{primaryProvider, otherProvider},
		models:    []model.LLMModel{primary, localSame, otherPlan},
	}
	usage := &exhaustedBudgetUsage{spent: map[time.Time]int64{
		model.StartOfDay(time.Now()): 1_000_000,
	}}
	quota := NewXoloQuotaEnforcer(fakeQuotaResolver{quota: &model.EffectiveQuota{
		DailyBudget: i64(1_000),
		Currency:    "EUR",
	}}, usage, store)
	adm := &requestAdmission{
		req: &genaiProxy.ProxyRequest{
			UserID:   "user-1",
			Model:    "acme/support-agent",
			Metadata: map[string]any{MetaOrgID: "org-1"},
		},
		quota:  quota,
		models: candidateModelStore{store: store, orgs: map[string]model.OrgID{"acme": orgID, "other": otherOrgID}, members: map[model.OrgID]bool{orgID: true, otherOrgID: true}},
	}

	// The requester's own PAYG model is refused on the exhausted budget.
	require.NotNil(t, adm.Admit(context.Background(), "acme/qwen"))
	// The other org's plan-billed model is read as such: admitted.
	require.Nil(t, adm.Admit(context.Background(), "other/qwen"))

	// A qualified candidate of an org the user does not belong to resolves to
	// no model; the admission lets it through untouched instead of judging it
	// on the requester's same-named PAYG model.
	adm.models = candidateModelStore{store: store, orgs: map[string]model.OrgID{"acme": orgID, "other": otherOrgID}, members: map[model.OrgID]bool{orgID: true}}
	require.Nil(t, adm.Admit(context.Background(), "other/qwen"))
}

// finishForwardExecution hands the ModelRefusalError back as the refusal of
// the first candidate: the very 429 body the plain model node would answer,
// recorded like any other pipeline rejection with that status.
func TestFinishForwardExecution_CarriesTheFallbackRefusal(t *testing.T) {
	body := map[string]any{
		"error": map[string]any{
			"message": "Monthly budget exceeded: 11.76€ / 11.76€",
			"type":    "rate_limit_error",
			"code":    "quota_exceeded",
		},
	}
	refusal := &genaiProxy.ProxyResponse{StatusCode: http.StatusTooManyRequests, Body: body}
	req := &genaiProxy.ProxyRequest{Model: "acme/vm", Metadata: map[string]any{}}
	recorder := &recordedRejections{}

	result := (&PipelineHookAdapter{}).WithRejectionRecorder(recorder).finishForwardExecution(context.Background(), req, pipeline.ExecutionContext{},
		nil, &pipeline.ModelRefusalError{NodeID: "fb", Response: refusal})

	require.NotNil(t, result)
	require.NotNil(t, result.Response)
	require.Equal(t, http.StatusTooManyRequests, result.Response.StatusCode)
	require.Equal(t, body, result.Response.Body)
	require.Len(t, recorder.requests, 1, "the refusal is recorded for the request logs")
	require.Same(t, req, recorder.requests[0])
	require.Equal(t, http.StatusTooManyRequests, recorder.statuses[0], "the record keeps the 429 the client received")
}

// A refusal carrying no response falls back to the plain rejection answer,
// recorded with no status like any other pipeline rejection.
func TestFinishForwardExecution_RefusalWithoutResponseIsA403Rejection(t *testing.T) {
	req := &genaiProxy.ProxyRequest{Model: "acme/vm", Metadata: map[string]any{}}
	recorder := &recordedRejections{}
	result := (&PipelineHookAdapter{}).WithRejectionRecorder(recorder).finishForwardExecution(context.Background(), req, pipeline.ExecutionContext{},
		nil, &pipeline.ModelRefusalError{NodeID: "fb"})
	require.NotNil(t, result)
	require.Equal(t, http.StatusForbidden, result.Response.StatusCode)
	require.Len(t, recorder.requests, 1)
	require.Equal(t, 0, recorder.statuses[0], "a plain rejection is recorded with no HTTP status")
}
