package gorm_test

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	gormpkg "gorm.io/gorm"

	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
)

// The application dimension and the request counts of AggregateCostByDimension
// (#269) add up the same whether the period is read from the daily sums or
// from the records.
func TestAggregateCostByApplication(t *testing.T) {
	eachBackendDB(t, func(t *testing.T, db *gormpkg.DB) {
		ctx := context.Background()
		store := newStoreOn(t, db)
		migrateSchema(t, store)

		past := func(days int, app string) {
			id := pastTimedUsage(t, db, localNoon(days), "u1", "org-apps", "", "p1", 0, time.Second, 10)
			require.NoError(t, db.Model(&xologorm.UsageRecord{}).Where("id = ?", id).Update("application_id", app).Error)
		}
		past(4, "app-1")
		past(3, "app-1")
		past(3, "app-2")
		past(2, "")
		require.NoError(t, xologorm.RebuildUsageDaily(db))
		today := model.NewUsageRecord("u1", "app-1", "org-apps", "", "p1", "m-p1", "router", "", 10, 0, 10, 5, "EUR", model.CostSourceComputed, "")
		require.NoError(t, store.RecordUsage(ctx, today))

		orgID := model.OrgID("org-apps")
		since, until := localMidnight(6), time.Now().Add(time.Hour)
		for name, filter := range map[string]port.UsageFilter{
			// Whole days from the daily sums, today from the records.
			"daily sums and today's records": {OrgID: &orgID, Since: &since},
			// An end of period: the daily sums cannot answer it.
			"records alone": {OrgID: &orgID, Since: &since, Until: &until},
		} {
			rows, err := store.AggregateCostByDimension(ctx, filter, port.UsageDimensionApplication)
			require.NoError(t, err, name)
			got := map[string][2]int64{}
			for _, row := range rows {
				v := got[row.Key]
				got[row.Key] = [2]int64{v[0] + row.Requests, v[1] + row.Cost}
			}
			require.Equal(t, map[string][2]int64{"app-1": {3, 15}, "app-2": {1, 5}, "": {1, 5}}, got, name)
		}
	})
}

// The applications page shows each application's 30-day requests and cost
// to the readers of the organization's usage, and the middlewares page the
// requests that ran each middleware and the refusals it raised.
func TestApplicationsAndMiddlewaresStats(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		f := newTeamPagesFixture(t, store)
		ctx := context.Background()

		app := model.NewApplication(f.org.ID(), "crm", "", true)
		require.NoError(t, store.CreateApplication(ctx, app))
		for range 2 {
			// In the organization's currency: the fixture has no exchange rates.
			r := model.NewUsageRecord(f.owner.ID(), app.ID(), f.org.ID(), "", "p1", "m1", "router", "", 10, 0, 10, 2_500_000, model.DefaultCurrency, model.CostSourceProvider, "")
			require.NoError(t, store.RecordUsage(ctx, r))
		}

		mw := model.NewMiddleware(f.org.ID(), "guard", "")
		require.NoError(t, store.CreateMiddleware(ctx, mw))
		mwRef := model.PipelineGraphRef{Kind: model.PipelineGraphMiddleware, ID: string(mw.ID())}
		run := model.NewUsageRecord(f.owner.ID(), "", f.org.ID(), "", "p1", "m1", "router", "", 10, 0, 10, 0, "EUR", model.CostSourceProvider, "")
		run.SetTrace(traceThrough(5*time.Millisecond, false, mwRef))
		require.NoError(t, store.RecordUsage(ctx, run))
		refused := model.NewRequestFailure()
		refused.UserID, refused.OrgID, refused.ErrorClass, refused.ProxyModelName = f.owner.ID(), f.org.ID(), "rejected", "router"
		refused.Trace = traceThrough(time.Millisecond, true, mwRef)
		require.NoError(t, store.RecordRequestFailure(ctx, refused))

		text := func(user model.User, path string) string {
			rr := f.do(t, user, http.MethodGet, path, nil)
			require.Equal(t, http.StatusOK, rr.Code, path)
			return strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(rr.Body.String(), " ")), " ")
		}

		apps := text(f.owner, "/orgs/acme/admin/applications")
		require.Regexp(t, `crm .*? 2 5,00`, apps)

		// A reader of the applications who does not read the organization's
		// usage sees neither the requests nor the cost.
		reader := model.NewUser(testTenantID, "test", "apps", "apps@acme.test", "Apps", true, model.PlatformRoleUser)
		require.NoError(t, store.SaveUser(ctx, reader))
		membership := model.NewMembership(reader.ID(), f.org.ID())
		require.NoError(t, store.AddMember(ctx, membership))
		role := model.NewRole(f.org.ID(), "Apps reader", "")
		role.SetPermissions([]string{string(rbac.PermApplicationsRead)})
		require.NoError(t, store.CreateRole(ctx, role))
		require.NoError(t, store.SetMembershipRoles(ctx, membership.ID(), []model.RoleID{role.ID()}))
		hidden := text(reader, "/orgs/acme/admin/applications")
		require.Contains(t, hidden, "crm")
		require.NotRegexp(t, `crm .*? 2 5,00`, hidden)

		mws := text(f.owner, "/orgs/acme/admin/middlewares")
		require.Contains(t, mws, "2 exécutions · 30 j 1 refus")
	})
}
