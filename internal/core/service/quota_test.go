package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
)

// ── Fakes ─────────────────────────────────────────────────────────────────────

type fakeQuotaStore struct {
	userQuota      model.Quota
	orgQuota       model.Quota
	appQuota       model.Quota
	orgMemberQuota model.Quota
	teamBudgets    model.Budgets
	// keys records the scope ids read, by scope.
	keys map[model.QuotaScope]string
}

func (f *fakeQuotaStore) SumTeamBudgets(context.Context, model.OrgID) (model.Budgets, error) {
	return f.teamBudgets, nil
}

func (f *fakeQuotaStore) SetQuota(_ context.Context, _ model.Quota) error { return nil }

func (f *fakeQuotaStore) ListQuotas(context.Context, model.QuotaScope, []string) ([]model.Quota, error) {
	return nil, nil
}

func (f *fakeQuotaStore) GetQuota(_ context.Context, scope model.QuotaScope, scopeID string) (model.Quota, error) {
	if f.keys == nil {
		f.keys = map[model.QuotaScope]string{}
	}
	f.keys[scope] = scopeID
	switch scope {
	case model.QuotaScopeOrgMember:
		if f.orgMemberQuota == nil {
			return nil, port.ErrNotFound
		}
		return f.orgMemberQuota, nil
	case model.QuotaScopeUser:
		if f.userQuota == nil {
			return nil, port.ErrNotFound
		}
		return f.userQuota, nil
	case model.QuotaScopeOrg:
		if f.orgQuota == nil {
			return nil, port.ErrNotFound
		}
		return f.orgQuota, nil
	case model.QuotaScopeApplication:
		if f.appQuota == nil {
			return nil, port.ErrNotFound
		}
		return f.appQuota, nil
	}
	return nil, port.ErrNotFound
}

// fakeOrgProvider satisfies service.OrgProvider (narrow interface used by QuotaService).
type fakeOrgProvider struct {
	org     model.Organization
	members []model.Membership
	listErr error
}

func (f *fakeOrgProvider) GetOrgByID(_ context.Context, _ model.OrgID) (model.Organization, error) {
	return f.org, nil
}
func (f *fakeOrgProvider) ListOrgMembers(_ context.Context, _ model.OrgID, _ port.ListOrgMembersOptions) ([]model.Membership, int64, error) {
	return f.members, int64(len(f.members)), f.listErr
}

// fakeMembership satisfies model.Membership minimally.
type fakeMembership struct{}

func (m *fakeMembership) ID() model.MembershipID  { return "" }
func (m *fakeMembership) OrgID() model.OrgID      { return "" }
func (m *fakeMembership) Status() model.Status    { return model.StatusActive }
func (m *fakeMembership) UserID() model.UserID    { return "" }
func (m *fakeMembership) CreatedAt() time.Time    { return time.Time{} }
func (m *fakeMembership) User() model.User        { return nil }
func (m *fakeMembership) Org() model.Organization { return nil }
func (m *fakeMembership) Roles() []model.Role     { return nil }

// ptr is a convenience helper.
func ptr[T any](v T) *T { return &v }

// fakeOrg implements model.Organization with ShareQuotaEqually support.
type fakeOrg struct {
	shareQuotaEqually bool
}

func (o *fakeOrg) ID() model.OrgID          { return "org1" }
func (o *fakeOrg) TenantID() model.TenantID { return "tenant1" }
func (o *fakeOrg) Slug() string             { return "org1" }
func (o *fakeOrg) Name() string             { return "Org1" }
func (o *fakeOrg) Description() string      { return "" }
func (o *fakeOrg) Active() bool             { return true }
func (o *fakeOrg) Currency() string         { return "EUR" }
func (o *fakeOrg) CreatedAt() time.Time     { return time.Time{} }
func (o *fakeOrg) UpdatedAt() time.Time     { return time.Time{} }
func (o *fakeOrg) ShareQuotaEqually() bool  { return o.shareQuotaEqually }

// fakeQuota satisfies model.Quota.
type fakeQuota struct {
	daily, monthly, yearly *int64
	currency               string
	scope                  model.QuotaScope
	scopeID                string
}

func (q *fakeQuota) ID() model.QuotaID           { return "" }
func (q *fakeQuota) Scope() model.QuotaScope     { return q.scope }
func (q *fakeQuota) ScopeID() string             { return q.scopeID }
func (q *fakeQuota) Currency() string            { return q.currency }
func (q *fakeQuota) DailyBudget() *int64         { return q.daily }
func (q *fakeQuota) MonthlyBudget() *int64       { return q.monthly }
func (q *fakeQuota) YearlyBudget() *int64        { return q.yearly }
func (q *fakeQuota) Cascade() model.QuotaCascade { return model.QuotaCascadeFree }
func (q *fakeQuota) CreatedAt() time.Time        { return time.Time{} }
func (q *fakeQuota) UpdatedAt() time.Time        { return time.Time{} }

// ── Tests ─────────────────────────────────────────────────────────────────────

// TestQuotaService_ResolveEffectiveQuota_NoSharing: flag désactivé → min-merge préservé.
func TestQuotaService_ResolveEffectiveQuota_NoSharing(t *testing.T) {
	orgQuota := &fakeQuota{daily: ptr[int64](6_000_000), currency: "EUR", scope: model.QuotaScopeOrg, scopeID: "org1"}
	userQuota := &fakeQuota{daily: ptr[int64](2_000_000), currency: "EUR", scope: model.QuotaScopeUser, scopeID: "user1"}

	svc := service.NewQuotaService(
		&fakeQuotaStore{orgQuota: orgQuota, userQuota: userQuota},
		&fakeOrgProvider{org: &fakeOrg{shareQuotaEqually: false}},
	)

	got, _, err := svc.ResolveEffectiveQuota(context.Background(), "user1", "org1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.DailyBudget == nil || *got.DailyBudget != 2_000_000 {
		t.Errorf("expected min daily budget 2_000_000, got %v", got.DailyBudget)
	}
}

// TestQuotaService_ResolveEffectiveQuota_SharingEnabled_NoUserQuota: quota distribué = orgBudget/N.
func TestQuotaService_ResolveEffectiveQuota_SharingEnabled_NoUserQuota(t *testing.T) {
	orgQuota := &fakeQuota{daily: ptr[int64](6_000_000), monthly: ptr[int64](60_000_000), currency: "EUR", scope: model.QuotaScopeOrg, scopeID: "org1"}
	members := []model.Membership{&fakeMembership{}, &fakeMembership{}, &fakeMembership{}} // 3 members

	svc := service.NewQuotaService(
		&fakeQuotaStore{orgQuota: orgQuota},
		&fakeOrgProvider{org: &fakeOrg{shareQuotaEqually: true}, members: members},
	)

	got, returnedOrgQuota, err := svc.ResolveEffectiveQuota(context.Background(), "user1", "org1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.DailyBudget == nil || *got.DailyBudget != 2_000_000 {
		t.Errorf("expected daily 2_000_000 (6M/3), got %v", got.DailyBudget)
	}
	if got.MonthlyBudget == nil || *got.MonthlyBudget != 20_000_000 {
		t.Errorf("expected monthly 20_000_000 (60M/3), got %v", got.MonthlyBudget)
	}
	if got.YearlyBudget != nil {
		t.Errorf("expected nil yearly budget, got %v", got.YearlyBudget)
	}
	// Issue #82: the sharing branch synthesises the per-user budget from the
	// raw org quota (org/N), but the second return value MUST still be the
	// raw org quota — the org-wide block in the enforcer depends on it. A
	// regression where the sharing branch returns nil here would silently
	// turn the org cap off for every user in a sharing-enabled organisation,
	// and that bug class is exactly what this PR is meant to close.
	if returnedOrgQuota != orgQuota {
		t.Errorf("expected the second return value to be the raw orgQuota, got %+v", returnedOrgQuota)
	}
}

// TestQuotaService_ResolveEffectiveQuota_SharingEnabled_WithUserQuota: quota perso → sharing ignoré.
func TestQuotaService_ResolveEffectiveQuota_SharingEnabled_WithUserQuota(t *testing.T) {
	orgQuota := &fakeQuota{daily: ptr[int64](6_000_000), currency: "EUR", scope: model.QuotaScopeOrg, scopeID: "org1"}
	userQuota := &fakeQuota{daily: ptr[int64](1_000_000), currency: "EUR", scope: model.QuotaScopeUser, scopeID: "user1"}
	members := []model.Membership{&fakeMembership{}, &fakeMembership{}, &fakeMembership{}}

	svc := service.NewQuotaService(
		&fakeQuotaStore{orgQuota: orgQuota, userQuota: userQuota},
		&fakeOrgProvider{org: &fakeOrg{shareQuotaEqually: true}, members: members},
	)

	got, _, err := svc.ResolveEffectiveQuota(context.Background(), "user1", "org1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// With userQuota set, sharing is ignored → min-merge: min(1M, 6M) = 1M
	if got.DailyBudget == nil || *got.DailyBudget != 1_000_000 {
		t.Errorf("expected daily 1_000_000 (min-merge), got %v", got.DailyBudget)
	}
}

// TestQuotaService_ResolveEffectiveQuota_SharingEnabled_ZeroMembers: n=0 → unlimited.
func TestQuotaService_ResolveEffectiveQuota_SharingEnabled_ZeroMembers(t *testing.T) {
	orgQuota := &fakeQuota{daily: ptr[int64](6_000_000), currency: "EUR", scope: model.QuotaScopeOrg, scopeID: "org1"}

	svc := service.NewQuotaService(
		&fakeQuotaStore{orgQuota: orgQuota},
		&fakeOrgProvider{org: &fakeOrg{shareQuotaEqually: true}, members: nil},
	)

	got, returnedOrgQuota, err := svc.ResolveEffectiveQuota(context.Background(), "user1", "org1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.DailyBudget != nil {
		t.Errorf("expected nil daily budget (unlimited), got %v", got.DailyBudget)
	}
	// Issue #82: the n==0 sharing branch must still surface the raw org
	// quota so the enforcer's org-wide block keeps enforcing the cap on this
	// path. Without this assertion a future refactor could drop the second
	// return on the n==0 path without any test noticing.
	if returnedOrgQuota != orgQuota {
		t.Errorf("expected the second return value to be the raw orgQuota, got %+v", returnedOrgQuota)
	}
}

// TestQuotaService_ResolveEffectiveQuota_ListMembersError: erreur propagée.
func TestQuotaService_ResolveEffectiveQuota_ListMembersError(t *testing.T) {
	orgQuota := &fakeQuota{daily: ptr[int64](6_000_000), currency: "EUR", scope: model.QuotaScopeOrg, scopeID: "org1"}
	listErr := errors.New("db error")

	svc := service.NewQuotaService(
		&fakeQuotaStore{orgQuota: orgQuota},
		&fakeOrgProvider{org: &fakeOrg{shareQuotaEqually: true}, listErr: listErr},
	)

	_, _, err := svc.ResolveEffectiveQuota(context.Background(), "user1", "org1")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestQuotaService_ResolveEffectiveQuotaForApplication_MinMerge: le quota effectif
// d'une application est le min du quota application et du quota d'org, sur
// chaque période. Le partage de l'org par membre ne s'applique pas : un token
// d'application n'est pas un membre et l'opérateur qui pose un budget sur
// l'application veut que ce budget s'applique tel quel.
func TestQuotaService_ResolveEffectiveQuotaForApplication_MinMerge(t *testing.T) {
	orgQuota := &fakeQuota{daily: ptr[int64](6_000_000), monthly: ptr[int64](60_000_000), currency: "EUR", scope: model.QuotaScopeOrg, scopeID: "org1"}
	appQuota := &fakeQuota{daily: ptr[int64](60_000), monthly: ptr[int64](1_500_000), yearly: ptr[int64](20_000_000), currency: "EUR", scope: model.QuotaScopeApplication, scopeID: "app-1"}

	svc := service.NewQuotaService(
		&fakeQuotaStore{orgQuota: orgQuota, appQuota: appQuota},
		&fakeOrgProvider{org: &fakeOrg{shareQuotaEqually: true}, members: []model.Membership{&fakeMembership{}, &fakeMembership{}, &fakeMembership{}}},
	)

	got, _, err := svc.ResolveEffectiveQuotaForApplication(context.Background(), "app-1", "org1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.DailyBudget == nil || *got.DailyBudget != 60_000 {
		t.Errorf("daily = %v, want 60_000 (the application budget, stricter than the org)", got.DailyBudget)
	}
	if got.MonthlyBudget == nil || *got.MonthlyBudget != 1_500_000 {
		t.Errorf("monthly = %v, want 1_500_000", got.MonthlyBudget)
	}
	if got.YearlyBudget == nil || *got.YearlyBudget != 20_000_000 {
		t.Errorf("yearly = %v, want 20_000_000 (only set on the application)", got.YearlyBudget)
	}
}

// TestQuotaService_ResolveEffectiveQuotaForApplication_OrgOnly: sans budget
// application, le quota effectif retombe sur le quota d'org, comme pour un
// utilisateur qui n'a pas de quota personnel.
func TestQuotaService_ResolveEffectiveQuotaForApplication_OrgOnly(t *testing.T) {
	orgQuota := &fakeQuota{daily: ptr[int64](6_000_000), currency: "EUR", scope: model.QuotaScopeOrg, scopeID: "org1"}

	svc := service.NewQuotaService(
		&fakeQuotaStore{orgQuota: orgQuota},
		&fakeOrgProvider{org: &fakeOrg{shareQuotaEqually: true}, members: []model.Membership{&fakeMembership{}, &fakeMembership{}}},
	)

	got, _, err := svc.ResolveEffectiveQuotaForApplication(context.Background(), "app-1", "org1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.DailyBudget == nil || *got.DailyBudget != 6_000_000 {
		t.Errorf("daily = %v, want 6_000_000 (org only)", got.DailyBudget)
	}
}

// TestQuotaService_ResolveEffectiveQuotaForApplication_NothingSet: sans budget
// nulle part, le résultat est un EffectiveQuota vide (tout nil, devise par
// défaut) — un tel quota ne déclenche aucun plafond.
func TestQuotaService_ResolveEffectiveQuotaForApplication_NothingSet(t *testing.T) {
	svc := service.NewQuotaService(
		&fakeQuotaStore{},
		&fakeOrgProvider{org: &fakeOrg{}},
	)

	got, _, err := svc.ResolveEffectiveQuotaForApplication(context.Background(), "app-1", "org1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.DailyBudget != nil || got.MonthlyBudget != nil || got.YearlyBudget != nil {
		t.Errorf("expected all-nil budget, got %+v", got)
	}
	if got.Currency != model.DefaultCurrency {
		t.Errorf("currency = %q, want default %q", got.Currency, model.DefaultCurrency)
	}
}

// TestQuotaService_ResolveEffectiveQuotaForApplication_OrgTakesPrecedenceOnCurrency:
// quand un quota d'org existe, sa devise est retenue même si l'application en
// a une autre : les budgets posés sur l'application sont en devise d'org dans
// tous les cas, pour éviter de mélanger les unités au moment du min-merge.
func TestQuotaService_ResolveEffectiveQuotaForApplication_OrgTakesPrecedenceOnCurrency(t *testing.T) {
	orgQuota := &fakeQuota{daily: ptr[int64](6_000_000), currency: "EUR", scope: model.QuotaScopeOrg, scopeID: "org1"}
	appQuota := &fakeQuota{daily: ptr[int64](60_000), currency: "USD", scope: model.QuotaScopeApplication, scopeID: "app-1"}

	svc := service.NewQuotaService(
		&fakeQuotaStore{orgQuota: orgQuota, appQuota: appQuota},
		&fakeOrgProvider{org: &fakeOrg{}},
	)

	got, _, err := svc.ResolveEffectiveQuotaForApplication(context.Background(), "app-1", "org1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Currency != "EUR" {
		t.Errorf("currency = %q, want EUR (org takes precedence)", got.Currency)
	}
}

// Issue #82: both resolutions return the org quota they loaded, nil when none
// is on file, so that the enforcer's org-wide check needs no second read.
func TestQuotaService_ResolveEffectiveQuota_CarriesOrgQuota(t *testing.T) {
	ctx := context.Background()
	store := &fakeQuotaStore{}
	svc := service.NewQuotaService(store, &fakeOrgProvider{org: &fakeOrg{}})

	if _, orgQuota, err := svc.ResolveEffectiveQuota(ctx, "user1", "org1"); err != nil || orgQuota != nil {
		t.Fatalf("user path without org quota: org quota %v, err %v, want nil", orgQuota, err)
	}
	if _, orgQuota, err := svc.ResolveEffectiveQuotaForApplication(ctx, "app1", "org1"); err != nil || orgQuota != nil {
		t.Fatalf("application path without org quota: org quota %v, err %v, want nil", orgQuota, err)
	}

	store.orgQuota = &fakeQuota{daily: ptr[int64](1_000), currency: "EUR", scope: model.QuotaScopeOrg, scopeID: "org1"}
	store.appQuota = &fakeQuota{daily: ptr[int64](800), currency: "EUR", scope: model.QuotaScopeApplication, scopeID: "app1"}
	if _, orgQuota, err := svc.ResolveEffectiveQuota(ctx, "user1", "org1"); err != nil || orgQuota != store.orgQuota {
		t.Fatalf("user path: org quota %v, err %v, want the stored one", orgQuota, err)
	}
	effective, orgQuota, err := svc.ResolveEffectiveQuotaForApplication(ctx, "app1", "org1")
	if err != nil || orgQuota != store.orgQuota {
		t.Fatalf("application path: org quota %v, err %v, want the stored one", orgQuota, err)
	}
	if effective.DailyBudget == nil || *effective.DailyBudget != 800 {
		t.Errorf("application daily budget = %v, want min(800, 1000) = 800", effective.DailyBudget)
	}
}

// ── Out-of-team budgets (issue #299) ─────────────────────────────────────────

func splitOrgQuota(monthly int64) model.Quota {
	q := model.NewQuota(model.QuotaScopeOrg, "org-1", "EUR", nil, &monthly, nil)
	q.SetCascade(model.QuotaCascadeSplit)
	return q
}

func TestResolveOutOfTeamQuotasRemainder(t *testing.T) {
	envelopes := int64(800)
	store := &fakeQuotaStore{teamBudgets: model.Budgets{Monthly: &envelopes}}
	svc := service.NewQuotaService(store, &fakeOrgProvider{org: &fakeOrg{}})

	remainder, member, err := svc.ResolveOutOfTeamQuotas(context.Background(), splitOrgQuota(1000), "org-1", "u1")
	if err != nil {
		t.Fatal(err)
	}
	if remainder == nil || remainder.MonthlyBudget == nil || *remainder.MonthlyBudget != 200 {
		t.Fatalf("remainder = %+v, want 200 monthly", remainder)
	}
	if remainder.DailyBudget != nil {
		t.Fatalf("daily remainder = %d, want none", *remainder.DailyBudget)
	}
	if member != nil {
		t.Fatalf("member = %+v, want none without own budget nor sharing", member)
	}

	// Envelopes above the budget leave nothing, never a negative remainder.
	over := int64(1200)
	store.teamBudgets = model.Budgets{Monthly: &over}
	remainder, _, _ = svc.ResolveOutOfTeamQuotas(context.Background(), splitOrgQuota(1000), "org-1", "u1")
	if *remainder.MonthlyBudget != 0 {
		t.Fatalf("remainder = %d, want 0", *remainder.MonthlyBudget)
	}

	// Without a split cascade, the envelopes are not reserved.
	free := model.NewQuota(model.QuotaScopeOrg, "org-1", "EUR", nil, ptr[int64](1000), nil)
	remainder, _, _ = svc.ResolveOutOfTeamQuotas(context.Background(), free, "org-1", "u1")
	if remainder != nil {
		t.Fatalf("remainder = %+v, want none under a free cascade", remainder)
	}
}

func TestResolveOutOfTeamQuotasMember(t *testing.T) {
	envelopes := int64(400)
	store := &fakeQuotaStore{teamBudgets: model.Budgets{Monthly: &envelopes}}
	members := []model.Membership{&fakeMembership{}, &fakeMembership{}, &fakeMembership{}, &fakeMembership{}}
	svc := service.NewQuotaService(store, &fakeOrgProvider{org: &fakeOrg{shareQuotaEqually: true}, members: members})

	// Shared equally: the member gets its share of the remainder, not of the
	// whole budget, and its personal budget no longer carries a share.
	_, member, err := svc.ResolveOutOfTeamQuotas(context.Background(), splitOrgQuota(1000), "org-1", "u1")
	if err != nil {
		t.Fatal(err)
	}
	if member == nil || *member.MonthlyBudget != 150 {
		t.Fatalf("member = %+v, want 600 / 4 = 150", member)
	}
	store.orgQuota = splitOrgQuota(1000)
	effective, _, err := svc.ResolveEffectiveQuota(context.Background(), "u1", "org-1")
	if err != nil {
		t.Fatal(err)
	}
	if *effective.MonthlyBudget != 1000 {
		t.Fatalf("personal budget = %d, want the organization one, the share moved out of teams", *effective.MonthlyBudget)
	}
	if store.keys[model.QuotaScopeUser] != "org-1:u1" {
		t.Fatalf("personal budget read at %q, want it scoped by organization", store.keys[model.QuotaScopeUser])
	}

	// An own out-of-team budget wins over the share.
	store.orgMemberQuota = model.NewQuota(model.QuotaScopeOrgMember, "org-1:u1", "EUR", nil, ptr[int64](50), nil)
	_, member, _ = svc.ResolveOutOfTeamQuotas(context.Background(), splitOrgQuota(1000), "org-1", "u1")
	if *member.MonthlyBudget != 50 {
		t.Fatalf("member = %d, want its own 50", *member.MonthlyBudget)
	}

	// An application has no member budget.
	_, member, _ = svc.ResolveOutOfTeamQuotas(context.Background(), splitOrgQuota(1000), "org-1", "")
	if member != nil {
		t.Fatalf("application member budget = %+v, want none", member)
	}
}
