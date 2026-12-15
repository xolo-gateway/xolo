package gorm_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	xologorm "github.com/xolo-gateway/xolo/internal/adapter/gorm"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/service"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui"
	"github.com/xolo-gateway/xolo/internal/http/middleware/memberships"
)

func TestWebUIEnrollmentRules(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		ctx := t.Context()
		f := newEnrollmentFixture(t, store)
		other := newEnrollmentFixture(t, store)
		foreign := other.rule(t, model.EnrollmentKindClaim, "iss", enrollmentIssuer, model.RoleMember)

		roles, err := store.ListOrgRoles(ctx, f.org.ID())
		require.NoError(t, err)
		roleOf := func(kind string) model.Role {
			for _, role := range roles {
				if role.BuiltinKind() == kind {
					return role
				}
			}
			t.Fatalf("no %s role", kind)
			return nil
		}
		user := func(kind string) model.User {
			account := f.user(t, true)
			membership := model.NewMembership(account.ID(), f.org.ID())
			require.NoError(t, store.AddMember(ctx, membership))
			require.NoError(t, store.SetMembershipRoles(ctx, membership.ID(), []model.RoleID{roleOf(kind).ID()}))
			return account
		}
		admin, member := user(model.BuiltinKindAdmin), user(model.BuiltinKindMember)

		handler := memberships.Middleware(store, store)(webui.NewHandler(
			nil, store, store, store, store, store, store, store, store, store, service.NewInvitationService(store), store, store, nil, nil, store, scopeTestSecretKey,
			nil, nil, nil, store, store, store, store, 100, 100,
		).WithEnrollment(f.service))

		do := func(account model.User, method, path string, form url.Values) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, "/orgs/"+f.org.Slug()+"/admin/enrollment-rules"+path, strings.NewReader(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rctx := httpCtx.SetTenant(r.Context(), f.tenant)
			rctx = httpCtx.SetUser(rctx, account)
			rctx = httpCtx.SetBaseURL(rctx, "https://gateway.test")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r.WithContext(rctx))
			return w
		}
		form := func(kind, claim, value string, role model.Role) url.Values {
			return url.Values{"name": {"Staff"}, "kind": {kind}, "claim": {claim}, "value": {value}, "role": {string(role.ID())}, "enabled": {"on"}}
		}

		w := do(admin, http.MethodPost, "", form("claim", "groups", "staff", roleOf(model.BuiltinKindMember)))
		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
		rules, err := f.service.ListRules(ctx, f.org.ID())
		require.NoError(t, err)
		require.Len(t, rules, 1)
		rule := rules[0]
		ruleID := string(rule.ID())

		t.Run("the list and the form show the rule", func(t *testing.T) {
			w := do(admin, http.MethodGet, "", nil)
			require.Equal(t, http.StatusOK, w.Code)
			require.Contains(t, w.Body.String(), "groups")
			require.Contains(t, do(admin, http.MethodGet, "/"+ruleID+"/edit", nil).Body.String(), `value="staff"`)
		})

		t.Run("the owner role is refused and the form stays filled", func(t *testing.T) {
			w := do(admin, http.MethodPost, "", form("claim", "groups", "boss", roleOf(model.BuiltinKindOwner)))
			require.Equal(t, http.StatusBadRequest, w.Code)
			require.Contains(t, w.Body.String(), `value="boss"`)
		})

		t.Run("a domain rule drops a stray claim", func(t *testing.T) {
			w := do(admin, http.MethodPost, "/"+ruleID+"/edit", form("email_domain", "groups", "Example.org", roleOf(model.BuiltinKindMember)))
			require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
			saved, err := f.service.GetRule(ctx, f.org.ID(), rule.ID())
			require.NoError(t, err)
			require.Empty(t, saved.Claim())
			require.Equal(t, "example.org", saved.Value())
		})

		t.Run("a rule of another organization is not found", func(t *testing.T) {
			require.Equal(t, http.StatusNotFound, do(admin, http.MethodGet, "/"+string(foreign.ID())+"/edit", nil).Code)
			require.Equal(t, http.StatusNotFound, do(admin, http.MethodPost, "/"+string(foreign.ID())+"/edit", form("claim", "groups", "x", roleOf(model.BuiltinKindMember))).Code)
			require.Equal(t, http.StatusNotFound, do(admin, http.MethodPost, "/"+string(foreign.ID())+"/delete", nil).Code)
		})

		t.Run("the roles page says why a role granted by a rule stays", func(t *testing.T) {
			reader := model.NewRole(f.org.ID(), "Reader", "")
			require.NoError(t, store.CreateRole(ctx, reader))
			granting := f.rule(t, model.EnrollmentKindClaim, "groups", "readers", string(reader.ID()))
			t.Cleanup(func() {
				require.NoError(t, f.service.DeleteRule(ctx, f.tenant.ID(), f.org.ID(), granting.ID()))
			})

			roles := func(method, query string) *httptest.ResponseRecorder {
				path := "/orgs/" + f.org.Slug() + "/admin/roles"
				if method == http.MethodDelete {
					path += "/" + string(reader.ID())
				}
				r := httptest.NewRequest(method, path+query, nil)
				r.Header.Set("HX-Request", "true")
				rctx := httpCtx.SetTenant(r.Context(), f.tenant)
				rctx = httpCtx.SetUser(rctx, admin)
				rctx = httpCtx.SetBaseURL(rctx, "https://gateway.test")
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r.WithContext(rctx))
				return w
			}

			w := roles(http.MethodDelete, "")
			require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
			require.Equal(t, "/orgs/"+f.org.Slug()+"/admin/roles?error=granted_by_enrollment", w.Header().Get("Location"))
			_, err := store.GetRoleByID(ctx, reader.ID())
			require.NoError(t, err)

			require.Contains(t, roles(http.MethodGet, "?error=granted_by_enrollment").Body.String(), "règle d&#39;inscription")
			require.NotContains(t, roles(http.MethodGet, "?error=Call+0800").Body.String(), "Call 0800")
		})

		t.Run("a plain member can not read the rules", func(t *testing.T) {
			require.Equal(t, http.StatusForbidden, do(member, http.MethodGet, "", nil).Code)
			require.Equal(t, http.StatusForbidden, do(member, http.MethodPost, "/"+ruleID+"/delete", nil).Code)
		})

		w = do(admin, http.MethodPost, "/"+ruleID+"/delete", nil)
		require.Equal(t, http.StatusSeeOther, w.Code)
		rules, err = f.service.ListRules(ctx, f.org.ID())
		require.NoError(t, err)
		require.Empty(t, rules)
	})
}

func TestWebUIEnrollmentApprovalAndNotices(t *testing.T) {
	eachBackend(t, func(t *testing.T, store *xologorm.Store) {
		ctx := t.Context()
		f := newEnrollmentFixture(t, store)
		roles, err := store.ListOrgRoles(ctx, f.org.ID())
		require.NoError(t, err)
		var adminRole, memberRole model.Role
		for _, role := range roles {
			switch role.BuiltinKind() {
			case model.BuiltinKindAdmin:
				adminRole = role
			case model.BuiltinKindMember:
				memberRole = role
			}
		}
		orgAdmin := f.user(t, true)
		membership := model.NewMembership(orgAdmin.ID(), f.org.ID())
		require.NoError(t, store.AddMember(ctx, membership))
		require.NoError(t, store.SetMembershipRoles(ctx, membership.ID(), []model.RoleID{adminRole.ID()}))
		id := string(model.NewUserID())
		platformAdmin := model.NewUser(f.tenant.ID(), "oidc", id, id+"@example.org", "", true, model.PlatformRoleAdmin)
		require.NoError(t, store.SaveUser(ctx, platformAdmin))

		handler := memberships.Middleware(store, store)(webui.NewHandler(
			nil, store, store, store, store, store, store, store, store, store, service.NewInvitationService(store), store, store, nil, nil, store, scopeTestSecretKey,
			nil, nil, nil, store, store, store, store, 100, 100,
		).WithEnrollment(f.service))
		do := func(account model.User, method, path string, form url.Values) *httptest.ResponseRecorder {
			r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rctx := httpCtx.SetTenant(r.Context(), f.tenant)
			rctx = httpCtx.SetUser(rctx, account)
			rctx = httpCtx.SetBaseURL(rctx, "https://gateway.test")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r.WithContext(rctx))
			return w
		}
		rulesPath := "/orgs/" + f.org.Slug() + "/admin/enrollment-rules"

		w := do(orgAdmin, http.MethodPost, rulesPath, url.Values{
			"name": {"Staff"}, "kind": {"claim"}, "claim": {"iss"}, "value": {enrollmentIssuer}, "role": {string(memberRole.ID())}, "enabled": {"on"},
		})
		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
		rules, err := f.service.ListRules(ctx, f.org.ID())
		require.NoError(t, err)
		require.Len(t, rules, 1)
		rule := rules[0]
		require.False(t, rule.Approved(), "an organization administrator does not approve")

		w = do(orgAdmin, http.MethodPost, rulesPath, url.Values{
			"name": {"Gmail"}, "kind": {"email_domain"}, "value": {"gmail.com"}, "role": {string(memberRole.ID())}, "enabled": {"on"},
		})
		require.Equal(t, http.StatusBadRequest, w.Code)

		require.Equal(t, http.StatusForbidden, do(orgAdmin, http.MethodPost, rulesPath+"/"+string(rule.ID())+"/approve", nil).Code)
		require.Equal(t, http.StatusForbidden, do(orgAdmin, http.MethodGet, "/admin/enrollment-rules", nil).Code)

		page := do(platformAdmin, http.MethodGet, "/admin/enrollment-rules", nil)
		require.Equal(t, http.StatusOK, page.Code)
		require.Contains(t, page.Body.String(), "/admin/enrollment-rules/"+string(f.org.ID())+"/"+string(rule.ID())+"/approve")
		require.Regexp(t, `>\s*Utilisateur\s*</td>`, page.Body.String(), "the approval page names the role the rule grants")
		w = do(platformAdmin, http.MethodPost, "/admin/enrollment-rules/"+string(f.org.ID())+"/"+string(rule.ID())+"/approve", nil)
		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
		rule, err = f.service.GetRule(ctx, f.org.ID(), rule.ID())
		require.NoError(t, err)
		require.True(t, rule.Approved())

		w = do(orgAdmin, http.MethodPost, rulesPath+"/"+string(rule.ID())+"/edit", url.Values{
			"name": {"Staff"}, "kind": {"claim"}, "claim": {"iss"}, "value": {"https://other.example.test/"}, "role": {string(memberRole.ID())}, "enabled": {"on"},
		})
		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
		rule, err = f.service.GetRule(ctx, f.org.ID(), rule.ID())
		require.NoError(t, err)
		require.False(t, rule.Approved(), "a new condition needs a new approval")
		require.Contains(t, do(platformAdmin, http.MethodGet, rulesPath, nil).Body.String(), rulesPath+"/"+string(rule.ID())+"/approve")
		w = do(platformAdmin, http.MethodPost, rulesPath+"/"+string(rule.ID())+"/edit", url.Values{
			"name": {"Staff"}, "kind": {"claim"}, "claim": {"iss"}, "value": {enrollmentIssuer}, "role": {string(memberRole.ID())}, "enabled": {"on"},
		})
		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
		rule, err = f.service.GetRule(ctx, f.org.ID(), rule.ID())
		require.NoError(t, err)
		require.True(t, rule.Approved(), "a platform administrator's change is approved")

		enrolled := f.user(t, true)
		_, _, err = f.service.Enroll(ctx, f.tenant.ID(), enrolled, fromIssuer(enrollmentIssuer))
		require.NoError(t, err)
		require.NotNil(t, f.membership(t, enrolled))

		toldAbout := func(w *httptest.ResponseRecorder) bool {
			return strings.HasPrefix(w.Header().Get("Location"), "https://gateway.test/profile/enrollments")
		}
		for _, path := range []string{"/", "/usage", "/orgs/" + f.org.Slug() + "/usage", "/join/some-token?x=1"} {
			w = do(enrolled, http.MethodGet, path, nil)
			require.Equal(t, http.StatusSeeOther, w.Code, path)
			require.Equal(t, "https://gateway.test/profile/enrollments?return_to="+url.QueryEscape(path), w.Header().Get("Location"), path)
		}
		fragment := httptest.NewRequest(http.MethodGet, "/switcher", nil)
		fragment.Header.Set("HX-Request", "true")
		rctx := httpCtx.SetTenant(fragment.Context(), f.tenant)
		rctx = httpCtx.SetUser(rctx, enrolled)
		rctx = httpCtx.SetBaseURL(rctx, "https://gateway.test")
		w = httptest.NewRecorder()
		handler.ServeHTTP(w, fragment.WithContext(rctx))
		require.False(t, toldAbout(w), "a fragment is not redirected")
		page = do(enrolled, http.MethodGet, "/profile/enrollments?return_to="+url.QueryEscape("/join/some-token"), nil)
		require.Equal(t, http.StatusOK, page.Code)
		require.Contains(t, page.Body.String(), f.org.Name())
		require.Contains(t, page.Body.String(), "/profile/enrollments/"+string(f.org.ID())+"/leave")
		require.Contains(t, page.Body.String(), `name="return_to" value="/join/some-token"`)

		for returnTo, location := range map[string]string{
			"":                   "/usage",
			"/join/some-token":   "/join/some-token",
			"https://evil.test/": "/",
			"//evil.test/":       "/",
		} {
			w = do(enrolled, http.MethodPost, "/profile/enrollments/acknowledge", url.Values{"return_to": {returnTo}})
			require.Equal(t, http.StatusSeeOther, w.Code, returnTo)
			require.Equal(t, location, w.Header().Get("Location"), returnTo)
		}
		w = do(enrolled, http.MethodGet, "/", nil)
		require.False(t, toldAbout(w))

		require.Equal(t, http.StatusNotFound, do(orgAdmin, http.MethodPost, "/profile/enrollments/"+string(f.org.ID())+"/leave", nil).Code)
		require.Equal(t, http.StatusSeeOther, do(enrolled, http.MethodPost, "/profile/enrollments/"+string(f.org.ID())+"/leave", nil).Code)
		require.Nil(t, f.membership(t, enrolled))

		dormant := f.user(t, false)
		_, _, err = f.service.Enroll(ctx, f.tenant.ID(), dormant, fromIssuer(enrollmentIssuer))
		require.NoError(t, err)
		require.NotNil(t, f.membership(t, dormant), "a rule enrolls an account that stays inactive")
		unacknowledged, err := f.service.HasUnacknowledgedNotice(ctx, dormant.ID())
		require.NoError(t, err)
		require.True(t, unacknowledged)
		w = do(dormant, http.MethodGet, "/", nil)
		require.False(t, toldAbout(w), "an inactive account is not redirected")
	})
}
