package gorm_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	gormpkg "gorm.io/gorm"

	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/admin"
	"github.com/xolo-gateway/xolo/internal/http/middleware/memberships"
)

// The hourly response counts (#274) add up across flushes, are kept per
// tenant, skip a tenant being deleted and are purged past their retention.
func TestResponseCounts(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := context.Background()
		store := newStoreOn(t, db)
		migrateSchema(t, store)
		now := time.Now().UTC().Truncate(time.Hour)
		add := func(counts ...model.ResponseCount) {
			t.Helper()
			require.NoError(t, store.AddResponseCounts(ctx, counts))
		}
		add(model.ResponseCount{TenantID: "t1", Hour: now, Status: 200, Count: 3}, model.ResponseCount{TenantID: "t1", Hour: now, Status: 401, Count: 2})
		add(model.ResponseCount{TenantID: "t1", Hour: now, Status: 200, Count: 4}, model.ResponseCount{TenantID: "t2", Hour: now, Status: 200, Count: 9})
		add(model.ResponseCount{TenantID: "t1", Hour: now.Add(-48 * time.Hour), Status: 500, Count: 5})

		counts, err := store.QueryResponseCounts(ctx, "t1", now.Add(-24*time.Hour))
		require.NoError(t, err)
		require.Equal(t, map[int]int64{200: 7, 401: 2}, counts)

		// A tenant being deleted counts no more.
		require.NoError(t, db.Create(&xologorm.ResourceDeletion{Family: model.FamilyTenant, ResourceID: "t2", TenantID: "t2", DeletedAt: now, PurgeAfter: now}).Error)
		add(model.ResponseCount{TenantID: "t2", Hour: now, Status: 200, Count: 1}, model.ResponseCount{TenantID: "t1", Hour: now, Status: 200, Count: 1})
		counts, err = store.QueryResponseCounts(ctx, "t2", now.Add(-24*time.Hour))
		require.NoError(t, err)
		require.Equal(t, map[int]int64{200: 9}, counts)

		// A frozen tenant's old hours are left to its deletion.
		add(model.ResponseCount{TenantID: "t3", Hour: now.Add(-48 * time.Hour), Status: 200, Count: 4})
		require.NoError(t, db.Create(&xologorm.ResourceDeletion{Family: model.FamilyTenant, ResourceID: "t3", TenantID: "t3", DeletedAt: now, PurgeAfter: now}).Error)

		require.NoError(t, store.PurgeResponseCounts(ctx, now.Add(-24*time.Hour)))
		counts, err = store.QueryResponseCounts(ctx, "t1", now.Add(-72*time.Hour))
		require.NoError(t, err)
		require.Equal(t, map[int]int64{200: 8, 401: 2}, counts)
		counts, err = store.QueryResponseCounts(ctx, "t3", now.Add(-72*time.Hour))
		require.NoError(t, err)
		require.Equal(t, map[int]int64{200: 4}, counts)
	})
}

// The console's proxy health page (#274) shows its tenant's endpoints,
// response counts and open incidents as aggregates: never an organization's
// nor a provider's name, never another tenant's figures.
func TestProxyHealthPage(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		ctx := context.Background()
		tenant, err := store.GetTenantByID(ctx, testTenantID)
		require.NoError(t, err)
		other := model.NewTenant("elsewhere", "Elsewhere", "")
		require.NoError(t, store.CreateTenant(ctx, other))

		admin1 := model.NewUser(testTenantID, "test", "root", "root@acme.test", "Root", true, model.PlatformRoleAdmin)
		require.NoError(t, store.SaveUser(ctx, admin1))

		newOrg := func(tenantID model.TenantID, slug string) model.Organization {
			org := model.NewOrganization(tenantID, slug, "Org "+slug, "")
			require.NoError(t, store.CreateOrg(ctx, org))
			return org
		}
		alpha, beta := newOrg(testTenantID, "alpha"), newOrg(testTenantID, "beta")
		foreign := newOrg(other.ID(), "foreign")
		newProvider := func(org model.Organization, name, baseURL string) model.Provider {
			p := model.NewProvider(org.ID(), name, "openai", baseURL, "k", model.DefaultCurrency)
			require.NoError(t, store.CreateProvider(ctx, p))
			return p
		}
		pa := newProvider(alpha, "Alpha secret provider", "https://api.example.test/v1")
		pb := newProvider(beta, "Beta secret provider", "https://api.example.test/v2")
		pf := newProvider(foreign, "Foreign provider", "https://foreign.example.test/v1")
		record := func(org model.Organization, p model.Provider, n int) {
			latency := 800 * time.Millisecond
			for range n {
				r := model.NewUsageRecord("u1", "", org.ID(), "", p.ID(), "m1", "m", "", 1, 0, 1, 0, model.DefaultCurrency, model.CostSourceComputed, "")
				r.SetTiming(model.UsageTiming{Upstream: &latency})
				require.NoError(t, store.RecordUsage(ctx, r))
			}
		}
		record(alpha, pa, 6)
		record(beta, pb, 4)
		record(foreign, pf, 50)
		failure := model.NewRequestFailure()
		failure.UserID, failure.OrgID, failure.ProviderID, failure.ErrorClass, failure.HTTPStatus = "u1", alpha.ID(), pa.ID(), "http_502", 502
		require.NoError(t, store.RecordRequestFailure(ctx, failure))

		now := time.Now()
		require.NoError(t, store.AddResponseCounts(ctx, []model.ResponseCount{
			{TenantID: testTenantID, Hour: now, Status: 200, Count: 10},
			{TenantID: testTenantID, Hour: now, Status: 401, Count: 5},
			{TenantID: other.ID(), Hour: now, Status: 429, Count: 99},
		}))

		alert := model.NewAlert(alpha.ID(), admin1.ID(), "spend",
			model.WithAlertQuery(`{type="proxy.request"}`), model.WithAlertWindow(time.Hour), model.WithAlertEnabled(true))
		require.NoError(t, store.CreateAlert(ctx, alert))
		claimed, err := store.ClaimAlertEvaluation(ctx, alert.ID(), now, 0)
		require.NoError(t, err)
		require.True(t, claimed)
		_, err = store.TransitionAlert(ctx, port.AlertTransition{
			AlertID: alert.ID(), ClaimedAt: now, From: model.AlertStateOK, To: model.AlertStateFiring,
			Open: model.NewAlertIncident(alert.ID(), alpha.ID(), 2),
		})
		require.NoError(t, err)

		handler := memberships.Middleware(store, store)(webui.NewHandler(
			nil, store, store, store, store, store, store, store, store, store,
			service.NewInvitationService(store), store, store, service.NewQuotaService(store, store),
			service.NewExchangeRateService(nil, store, 0), store, scopeTestSecretKey,
			nil, nil, nil, store, store, store, store, 100, 100,
		).WithPlatformHealth(admin.HealthSources{
			Providers: store, Incidents: store, Responses: store,
			Thresholds: model.DefaultProviderHealthThresholds(),
		}))
		request := httptest.NewRequest(http.MethodGet, "/admin/health", nil)
		reqCtx := httpCtx.SetTenant(request.Context(), tenant)
		reqCtx = httpCtx.SetUser(reqCtx, admin1)
		reqCtx = httpCtx.SetBaseURL(reqCtx, "http://gateway.example.test")
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, request.WithContext(reqCtx))
		require.Equal(t, http.StatusOK, rr.Code)
		page := strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(rr.Body.String(), " ")), " ")

		// One endpoint for the two providers of the tenant: 11 calls, 1
		// failed, degraded (9 %).
		require.Contains(t, page, "api.example.test openai · 2 fournisseurs · 2 organisations Dégradé 11")
		require.Contains(t, page, "9,1 %")
		// The statuses of the tenant: 15 requests, a third refused.
		require.Contains(t, page, "Requêtes 15")
		require.Contains(t, page, "33,3 %")
		// One open incident, in one organization.
		require.Contains(t, page, "Incidents ouverts 1 dans 1 organisation")
		// Aggregates only, and the tenant's only.
		for _, hidden := range []string{"Alpha secret provider", "Beta secret provider", "Org alpha", "Org beta", "foreign.example.test", "Foreign provider", "429"} {
			require.NotContains(t, page, hidden)
		}

		// Every provider deactivated: no endpoint left, the tenant's latency
		// still read.
		for _, p := range []model.Provider{pa, pb} {
			p.(interface{ SetActive(bool) }).SetActive(false)
			require.NoError(t, store.SaveProvider(ctx, p))
		}
		rr = httptest.NewRecorder()
		handler.ServeHTTP(rr, request.WithContext(reqCtx))
		require.Equal(t, http.StatusOK, rr.Code)
		page = strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(rr.Body.String(), " ")), " ")
		require.Contains(t, page, "Aucun fournisseur actif")
		require.Regexp(t, `Latence p95 [0-9,]+ (ms|s) première réponse`, page)

		// An empty list of organizations reads nothing.
		rows, err := store.QueryPerformance(ctx, port.UsageFilter{OrgIDs: []model.OrgID{}}, port.PerformanceTotal)
		require.NoError(t, err)
		for _, row := range rows {
			require.Zero(t, row.Requests+row.ProviderFailures)
		}
	})
}
