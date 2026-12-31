package webui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	_ "github.com/ncruces/go-sqlite3/embed"
	"github.com/ncruces/go-sqlite3/gormlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

// The personal pages, on a real store: every error carries the #content the
// shell swaps.
func TestPersonalPagesErrorsCarryTheContent(t *testing.T) {
	ctx := context.Background()
	db, err := gorm.Open(gormlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	store := xologorm.NewStore(db)

	tenant := model.NewTenant("tenant", "Tenant", "")
	require.NoError(t, store.CreateTenant(ctx, tenant))
	created, err := store.FindOrCreateUser(ctx, tenant.ID(), "test", "user")
	require.NoError(t, err)
	other, err := store.FindOrCreateUser(ctx, tenant.ID(), "test", "other")
	require.NoError(t, err)
	user := model.CopyUser(created)
	user.SetActive(true)
	user.SetEmail("user@xolo.test")
	user.SetRoles(model.PlatformRoleUser)
	org := model.NewOrganization(tenant.ID(), "acme", "Acme", "")
	require.NoError(t, store.CreateOrg(ctx, org))
	require.NoError(t, store.EnsureBuiltinRoles(ctx, org.ID()))
	membership := model.NewMembership(user.ID(), org.ID())
	require.NoError(t, store.AddMember(ctx, membership))
	mine := model.NewPersonalVirtualModel(user.ID(), "mine", "")
	require.NoError(t, store.CreatePersonalVirtualModel(ctx, mine))
	foreign := model.NewPersonalVirtualModel(other.ID(), "foreign", "")
	require.NoError(t, store.CreatePersonalVirtualModel(ctx, foreign))

	memberships := []model.Membership{membership}
	broken := false
	var membershipsErr error
	fail := func(tx *gorm.DB) {
		if broken {
			_ = tx.AddError(errors.New("store down"))
		}
	}
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:broken", fail))
	require.NoError(t, db.Callback().Row().Before("gorm:row").Register("test:broken", fail))

	handler := NewHandler(nil, store, store, store, store, store, store, store, store, store,
		service.NewInvitationService(store), store, store, nil, nil, store, "", nil, nil, nil,
		store, store, store, store, 0, 0)

	do := func(method, target, body string, headers ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		reqCtx := httpCtx.SetBaseURL(httpCtx.SetTenant(req.Context(), tenant), "http://xolo.test")
		reqCtx = httpCtx.SetMemberships(httpCtx.SetUser(reqCtx, user), memberships)
		if membershipsErr != nil {
			reqCtx = httpCtx.SetMembershipsError(httpCtx.SetUser(reqCtx, user), membershipsErr)
			reqCtx = httpCtx.SetMemberships(reqCtx, nil)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req.WithContext(reqCtx))
		return rec
	}
	requirePage := func(t *testing.T, rec *httptest.ResponseRecorder, status int, message string) {
		t.Helper()
		require.Equal(t, status, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), `id="content"`)
		require.Contains(t, rec.Body.String(), message)
	}
	const (
		notFound = "Cette page ou cette ressource n&#39;existe pas"
		internal = "Une erreur interne est survenue"
		invalid  = "Le formulaire n&#39;a pas pu être lu"
	)
	model := func(id string) string { return "/profile/personal-models/" + id }

	for _, r := range [][2]string{
		{"GET", "/usage/requests/unknown"}, {"GET", "/usage/failures/unknown"},
		{"GET", "/usage/requests/unknown/graph"}, {"GET", "/usage/failures/unknown/graph"},
		{"DELETE", "/profile/tokens/unknown"}, {"GET", "/profile/plugins/unknown/ui/"},
		{"GET", model("unknown") + "/edit"}, {"GET", model(string(foreign.ID())) + "/edit"},
		{"POST", model("unknown") + "/edit"}, {"POST", model(string(foreign.ID())) + "/edit"},
		{"DELETE", model("unknown")}, {"DELETE", model(string(foreign.ID()))},
		{"GET", model("unknown") + "/pipeline"}, {"GET", model(string(foreign.ID())) + "/pipeline"},
	} {
		t.Run("missing "+r[0]+" "+r[1], func(t *testing.T) {
			requirePage(t, do(r[0], r[1], "name=x"), http.StatusNotFound, notFound)
		})
	}
	for _, path := range []string{"/profile/personal-models", model(string(mine.ID())) + "/edit"} {
		t.Run("unreadable form "+path, func(t *testing.T) {
			requirePage(t, do("POST", path, "name=%zz"), http.StatusBadRequest, invalid)
		})
		for reason, form := range map[string]url.Values{
			"name_required":  {"name": {"  "}},
			"team_not_found": {"name": {"mine too"}, "team_id": {"unknown"}},
		} {
			t.Run(reason+" "+path, func(t *testing.T) {
				rec := do("POST", path, form.Encode())
				require.Equal(t, http.StatusSeeOther, rec.Code)
				location, err := url.Parse(rec.Header().Get("Location"))
				require.NoError(t, err)
				require.Equal(t, path, location.Path)
				require.Equal(t, reason, location.Query().Get("error"))
			})
		}
	}
	page := do("GET", "/profile/personal-models?error=team_not_found", "")
	require.Equal(t, http.StatusOK, page.Code)
	require.Contains(t, page.Body.String(), "ne fait plus partie de vos équipes")

	// The store answers again, but the memberships could not be read: the user
	// is not taken for someone without an organization.
	membershipsErr = errors.New("store down")
	for _, path := range []string{"/", "/usage", "/events", "/models", "/no-org", "/switcher", "/profile/tokens", "/orgs/acme/", "/admin/users"} {
		t.Run("memberships unread GET "+path, func(t *testing.T) {
			requirePage(t, do("GET", path, ""), http.StatusInternalServerError, internal)
		})
	}
	t.Run("memberships unread on the invitation page", func(t *testing.T) {
		require.Equal(t, http.StatusNotFound, do("GET", "/join/unknown", "").Code)
	})
	t.Run("memberships unread for an inactive user", func(t *testing.T) {
		user.SetActive(false)
		defer user.SetActive(true)
		require.NotEqual(t, http.StatusInternalServerError, do("GET", "/models", "").Code)
	})
	membershipsErr = nil

	broken = true
	for _, r := range [][2]string{
		{"GET", "/usage?format=csv"}, {"GET", "/events"}, {"GET", "/models"},
		{"GET", "/usage/requests/x"}, {"GET", "/usage/failures/x"}, {"GET", "/usage/requests/x/graph"}, {"GET", "/usage/failures/x/graph"},
		{"GET", "/profile/tokens"}, {"DELETE", "/profile/tokens/x"}, {"GET", "/profile/invitations"},
		{"GET", "/profile/personal-models"}, {"GET", model("x") + "/edit"}, {"POST", model("x") + "/edit"}, {"DELETE", model("x")}, {"GET", model("x") + "/pipeline"},
	} {
		t.Run("store down "+r[0]+" "+r[1], func(t *testing.T) {
			requirePage(t, do(r[0], r[1], ""), http.StatusInternalServerError, internal)
		})
	}
	t.Run("store down without an organization", func(t *testing.T) {
		memberships = nil
		requirePage(t, do("GET", "/no-org", ""), http.StatusInternalServerError, internal)
	})
	t.Run("in the details drawer", func(t *testing.T) {
		rec := do("GET", "/usage/requests/x", "", "HX-Request", "true", "HX-Target", "request-details-body")
		require.Equal(t, http.StatusInternalServerError, rec.Code)
		require.Contains(t, rec.Body.String(), internal)
		require.NotContains(t, rec.Body.String(), `id="content"`)
	})
}
