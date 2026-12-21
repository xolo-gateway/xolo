package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
)

// sourceTeamStore serves the teams of a source test and counts its reads.
type sourceTeamStore struct {
	port.TeamStore
	teams []model.Team
	err   error
	// listed counts the ListOrgTeams calls per organization.
	listed map[model.OrgID]int
}

func (s *sourceTeamStore) ListOrgTeams(_ context.Context, orgID model.OrgID) ([]model.Team, error) {
	if s.listed == nil {
		s.listed = map[model.OrgID]int{}
	}
	s.listed[orgID]++
	if s.err != nil {
		return nil, s.err
	}
	var out []model.Team
	for _, t := range s.teams {
		if t.OrgID() == orgID {
			out = append(out, t)
		}
	}
	return out, nil
}

// teamAccess grants the models to team.
func teamAccess(team model.Team, kind string, modelIDs ...string) rbac.TeamAccess {
	access := rbac.TeamAccess{TeamID: string(team.ID()), Slug: team.Slug()}
	for _, id := range modelIDs {
		access.Grants = append(access.Grants, rbac.ModelGrant{ModelID: id, Kind: kind})
	}
	return access
}

func samePerms(perms rbac.PermissionSet) func(model.OrgID) rbac.PermissionSet {
	return func(model.OrgID) rbac.PermissionSet { return perms }
}

// rawCards decodes the cards of a listing as generic JSON, keyed by id, to
// tell an absent key from an empty one.
func rawCards(t *testing.T, body []byte) map[string]map[string]any {
	t.Helper()
	var resp struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &resp))
	out := map[string]map[string]any{}
	for _, card := range resp.Data {
		out[card["id"].(string)] = card
	}
	return out
}

func rawSource(t *testing.T, card map[string]any) map[string]any {
	t.Helper()
	require.NotNil(t, card, "card listed")
	xolo, ok := card["xolo"].(map[string]any)
	require.True(t, ok, "xolo object")
	source, ok := xolo["source"].(map[string]any)
	require.True(t, ok, "source object")
	return source
}

// requireIDFromSource checks that every card's id is the one its source
// designates, so that a client never needs to parse the id.
func requireIDFromSource(t *testing.T, cards map[string]cardEntry) {
	t.Helper()
	for id, card := range cards {
		src := card.Xolo.Source
		require.NotNil(t, src, "card %q has a source", id)
		var want string
		switch src.Scope {
		case "personal":
			want = "~/" + src.Model
		case "org":
			want = src.Org.Slug + "/" + src.Model
		case "team":
			want = src.Org.Slug + "/" + src.Team.Slug + "/" + src.Model
		default:
			t.Fatalf("card %q: unknown scope %q", id, src.Scope)
		}
		assert.Equal(t, want, id, "id of card %q rebuilt from its source", id)
	}
}

func TestModelSource_OrgWide(t *testing.T) {
	org := model.NewOrganization(testTenantID, "acme", "Acme", "")
	gpt := realModel(org, "gpt-4o", 128_000, model.ModelCapabilities{}, 1, 1)
	sc := cardScenario{
		orgs:     []model.Organization{org},
		models:   map[model.OrgID][]model.LLMModel{org.ID(): {gpt}},
		tokenOrg: org.ID(),
	}

	cards := sc.call(t)
	require.Equal(t, &cardSource{Scope: "org", Org: &cardLabel{Slug: "acme", Name: "Acme"}, Model: "gpt-4o"},
		cards["acme/gpt-4o"].Xolo.Source)
	_, hasTeam := rawSource(t, rawCards(t, sc.serve(t))["acme/gpt-4o"])["team"]
	assert.False(t, hasTeam, "an organization-wide name has no team key")
	requireIDFromSource(t, cards)
}

func TestModelSource_TeamAndOrgNamesOfOneModel(t *testing.T) {
	org := model.NewOrganization(testTenantID, "acme", "Acme", "")
	legal := model.NewTeam(org.ID(), "juridique", "Juridique", "")
	gpt := realModel(org, "gpt-4o", 128_000, model.ModelCapabilities{}, 1, 1)
	auto := vmWithGraph(org, "auto", modelNodeGraph(t, "gpt-4o"))
	perms := rbac.NewPermissionSet([]string{string(rbac.PermModelUseOrg)}, []rbac.TeamAccess{{
		TeamID: string(legal.ID()), Slug: legal.Slug(),
		Grants: []rbac.ModelGrant{
			{ModelID: string(gpt.ID()), Kind: rbac.ModelKindLLM},
			{ModelID: string(auto.ID()), Kind: rbac.ModelKindVirtual},
		},
	}})
	store := &sourceTeamStore{teams: []model.Team{legal}}

	cards := cardScenario{
		orgs:     []model.Organization{org},
		models:   map[model.OrgID][]model.LLMModel{org.ID(): {gpt}},
		vms:      []model.VirtualModel{auto},
		tokenOrg: org.ID(),
		teams:    store,
		perms:    samePerms(perms),
	}.call(t)

	require.Equal(t, &cardSource{Scope: "org", Org: &cardLabel{Slug: "acme", Name: "Acme"}, Model: "gpt-4o"},
		cards["acme/gpt-4o"].Xolo.Source)
	require.Equal(t, &cardSource{
		Scope: "team",
		Org:   &cardLabel{Slug: "acme", Name: "Acme"},
		Team:  &cardLabel{Slug: "juridique", Name: "Juridique"},
		Model: "gpt-4o",
	}, cards["acme/juridique/gpt-4o"].Xolo.Source)
	require.Equal(t, "team", cards["acme/juridique/auto"].Xolo.Source.Scope, "a virtual model reached through a team")
	assert.Equal(t, 1, store.listed[org.ID()], "the teams of an organization are read once per listing")
	requireIDFromSource(t, cards)
}

func TestModelSource_LocalNameWithASlash(t *testing.T) {
	org := model.NewOrganization(testTenantID, "acme", "Acme", "")
	// A team named like the first segment of the local name: the id
	// acme/meta/llama reads like a model of that team, but is not one.
	meta := model.NewTeam(org.ID(), "legal", "Legal", "")
	llama := realModel(org, "meta/llama", 128_000, model.ModelCapabilities{}, 1, 1)
	perms := rbac.NewPermissionSet([]string{string(rbac.PermModelUseOrg)}, []rbac.TeamAccess{
		teamAccess(meta, rbac.ModelKindLLM, string(llama.ID())),
	})

	cards := cardScenario{
		orgs:     []model.Organization{org},
		models:   map[model.OrgID][]model.LLMModel{org.ID(): {llama}},
		tokenOrg: org.ID(),
		teams:    &sourceTeamStore{teams: []model.Team{meta}},
		perms:    samePerms(perms),
	}.call(t)

	require.Equal(t, &cardSource{Scope: "org", Org: &cardLabel{Slug: "acme", Name: "Acme"}, Model: "meta/llama"},
		cards["acme/meta/llama"].Xolo.Source)
	require.Equal(t, &cardSource{
		Scope: "team",
		Org:   &cardLabel{Slug: "acme", Name: "Acme"},
		Team:  &cardLabel{Slug: "legal", Name: "Legal"},
		Model: "meta/llama",
	}, cards["acme/legal/meta/llama"].Xolo.Source)
	requireIDFromSource(t, cards)
}

func TestModelSource_BoundToken(t *testing.T) {
	org := model.NewOrganization(testTenantID, "acme", "Acme", "")
	legal := model.NewTeam(org.ID(), "juridique", "Juridique", "")
	gpt := realModel(org, "gpt-4o", 128_000, model.ModelCapabilities{}, 1, 1)
	perms := rbac.NewPermissionSet([]string{string(rbac.PermModelUseOrg)}, []rbac.TeamAccess{
		teamAccess(legal, rbac.ModelKindLLM, string(gpt.ID())),
	})

	cards := cardScenario{
		orgs:      []model.Organization{org},
		models:    map[model.OrgID][]model.LLMModel{org.ID(): {gpt}},
		tokenOrg:  org.ID(),
		boundTeam: legal.ID(),
		teams:     &sourceTeamStore{teams: []model.Team{legal}},
		perms:     samePerms(perms),
	}.call(t)

	require.Len(t, cards, 1, "a bound token sees its team's name only")
	require.Equal(t, &cardSource{
		Scope: "team",
		Org:   &cardLabel{Slug: "acme", Name: "Acme"},
		Team:  &cardLabel{Slug: "juridique", Name: "Juridique"},
		Model: "gpt-4o",
	}, cards["acme/juridique/gpt-4o"].Xolo.Source)
}

// A token bound to a team charges it every personal virtual model, whatever
// team the model configures (TeamScopeHook.personalTeam): the personal card
// names that team.
func TestModelSource_PersonalUnderBoundToken(t *testing.T) {
	org := model.NewOrganization(testTenantID, "acme", "Acme", "")
	legal := model.NewTeam(org.ID(), "juridique", "Juridique", "")
	sales := model.NewTeam(org.ID(), "ventes", "Ventes", "")

	plain := model.NewPersonalVirtualModel(cardUser.ID(), "plain", "")
	configured := model.NewPersonalVirtualModel(cardUser.ID(), "resume-reunions", "")
	configured.SetTeamID(sales.ID())
	pvms := []model.PersonalVirtualModel{plain, configured}

	member := rbac.NewPermissionSet([]string{string(rbac.PermPersonalVMCreate)}, []rbac.TeamAccess{
		{TeamID: string(legal.ID()), Slug: legal.Slug()},
		{TeamID: string(sales.ID()), Slug: sales.Slug()},
	})
	charged := &cardSource{
		Scope: "personal",
		Org:   &cardLabel{Slug: "acme", Name: "Acme"},
		Team:  &cardLabel{Slug: "juridique", Name: "Juridique"},
	}

	t.Run("names the bound team", func(t *testing.T) {
		cards := cardScenario{
			orgs:      []model.Organization{org},
			pvms:      pvms,
			tokenOrg:  org.ID(),
			boundTeam: legal.ID(),
			teams:     &sourceTeamStore{teams: []model.Team{legal, sales}},
			perms:     samePerms(member),
		}.call(t)

		for _, name := range []string{"plain", "resume-reunions"} {
			want := *charged
			want.Model = name
			require.Equal(t, &want, cards["~/"+name].Xolo.Source, "~/%s is charged to the bound team", name)
		}
		requireIDFromSource(t, cards)
	})

	t.Run("keeps the slug when the teams cannot be read", func(t *testing.T) {
		cards := cardScenario{
			orgs:      []model.Organization{org},
			pvms:      pvms,
			tokenOrg:  org.ID(),
			boundTeam: legal.ID(),
			teams:     &sourceTeamStore{err: errors.New("boom")},
			perms:     samePerms(member),
		}.call(t)

		require.Equal(t, &cardSource{
			Scope: "personal",
			Org:   &cardLabel{Slug: "acme", Name: "Acme"},
			Team:  &cardLabel{Slug: "juridique"},
			Model: "resume-reunions",
		}, cards["~/resume-reunions"].Xolo.Source)
	})

	t.Run("names no team once the principal left it", func(t *testing.T) {
		// The proxy refuses every request of the token: no team is charged,
		// and the configured one is not either.
		outsider := rbac.NewPermissionSet([]string{string(rbac.PermPersonalVMCreate)}, []rbac.TeamAccess{
			{TeamID: string(sales.ID()), Slug: sales.Slug()},
		})
		sc := cardScenario{
			orgs:      []model.Organization{org},
			pvms:      pvms,
			tokenOrg:  org.ID(),
			boundTeam: legal.ID(),
			teams:     &sourceTeamStore{teams: []model.Team{legal, sales}},
			perms:     samePerms(outsider),
		}
		raw := rawCards(t, sc.serve(t))
		for _, id := range []string{"~/plain", "~/resume-reunions"} {
			source := rawSource(t, raw[id])
			_, hasOrg := source["org"]
			_, hasTeam := source["team"]
			assert.False(t, hasOrg || hasTeam, "%s names no organization nor team", id)
		}
	})
}

// A personal card names the team TeamScopeHook.personalTeam charges, for a
// token that is bound to no team.
func TestModelSource_Personal(t *testing.T) {
	org := model.NewOrganization(testTenantID, "acme", "Acme", "")
	other := model.NewOrganization(testTenantID, "globex", "Globex", "")
	legal := model.NewTeam(org.ID(), "juridique", "Juridique", "")
	sales := model.NewTeam(org.ID(), "ventes", "Ventes", "")
	support := model.NewTeam(org.ID(), "support", "Support", "")
	foreign := model.NewTeam(other.ID(), "sales", "Sales", "")
	store := &sourceTeamStore{teams: []model.Team{legal, sales, support, foreign}}

	plain := model.NewPersonalVirtualModel(cardUser.ID(), "plain", "")
	billed := model.NewPersonalVirtualModel(cardUser.ID(), "resume-reunions", "")
	billed.SetTeamID(legal.ID())
	left := model.NewPersonalVirtualModel(cardUser.ID(), "left", "")
	left.SetTeamID(sales.ID())
	gone := model.NewPersonalVirtualModel(cardUser.ID(), "gone", "")
	gone.SetTeamID(model.NewTeamID())
	elsewhere := model.NewPersonalVirtualModel(cardUser.ID(), "elsewhere", "")
	elsewhere.SetTeamID(foreign.ID())
	pvms := []model.PersonalVirtualModel{plain, billed, left, gone, elsewhere}

	member := func(orgWide bool, teams ...model.Team) func(model.OrgID) rbac.PermissionSet {
		perms := []string{string(rbac.PermPersonalVMCreate)}
		if orgWide {
			perms = append(perms, string(rbac.PermModelUseOrg))
		}
		var access []rbac.TeamAccess
		for _, team := range teams {
			access = append(access, rbac.TeamAccess{TeamID: string(team.ID()), Slug: team.Slug()})
		}
		return samePerms(rbac.NewPermissionSet(perms, access))
	}
	legalSource := func(name string) *cardSource {
		return &cardSource{
			Scope: "personal",
			Org:   &cardLabel{Slug: "acme", Name: "Acme"},
			Team:  &cardLabel{Slug: "juridique", Name: "Juridique"},
			Model: name,
		}
	}

	for _, tc := range []struct {
		name     string
		perms    func(model.OrgID) rbac.PermissionSet
		tokenOrg model.OrgID
		// charged lists the cards naming the legal team; every other card
		// names no team.
		charged []string
	}{
		{
			// The configured team when the member is in it; a team it left, a
			// deleted team or a team of another organization is refused.
			// Without one, the organization-wide access charges the
			// organization alone.
			name:     "organization-wide member of the configured team",
			perms:    member(true, legal),
			tokenOrg: org.ID(),
			charged:  []string{"resume-reunions"},
		},
		{
			name:     "single team, no organization-wide access",
			perms:    member(false, legal),
			tokenOrg: org.ID(),
			charged:  []string{"plain", "resume-reunions"},
		},
		{
			// A model with no team is refused: the member must pick one.
			name:     "several teams, no organization-wide access",
			perms:    member(false, legal, support),
			tokenOrg: org.ID(),
			charged:  []string{"resume-reunions"},
		},
		{
			name:     "no team, no organization-wide access",
			perms:    member(false),
			tokenOrg: org.ID(),
		},
		{
			// A session is charged in its first membership's organization,
			// acme here, like a token of acme.
			name:    "session",
			perms:   member(true, legal),
			charged: []string{"resume-reunions"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sc := cardScenario{
				orgs:     []model.Organization{org, other},
				pvms:     pvms,
				tokenOrg: tc.tokenOrg,
				teams:    store,
				perms:    tc.perms,
			}
			cards := sc.call(t)
			raw := rawCards(t, sc.serve(t))
			for _, pvm := range pvms {
				id := "~/" + pvm.Name()
				if slices.Contains(tc.charged, pvm.Name()) {
					require.Equal(t, legalSource(pvm.Name()), cards[id].Xolo.Source, id)
					continue
				}
				source := rawSource(t, raw[id])
				assert.Equal(t, "personal", source["scope"], id)
				_, hasOrg := source["org"]
				_, hasTeam := source["team"]
				assert.False(t, hasOrg || hasTeam, "%s names no organization nor team", id)
			}
			requireIDFromSource(t, cards)
		})
	}
}

// A caller with no token organization, a session or an identity provider's
// bearer token, is charged in its first membership's organization, as the
// proxy attributes its requests (service.RequestOrgID): the personal card
// reads the permissions of that organization only.
func TestModelSource_PersonalForASession(t *testing.T) {
	acme := model.NewOrganization(testTenantID, "acme", "Acme", "")
	globex := model.NewOrganization(testTenantID, "globex", "Globex", "")
	legal := model.NewTeam(acme.ID(), "juridique", "Juridique", "")
	ops := model.NewTeam(globex.ID(), "ops", "Ops", "")
	store := &sourceTeamStore{teams: []model.Team{legal, ops}}

	plain := model.NewPersonalVirtualModel(cardUser.ID(), "plain", "")
	billed := model.NewPersonalVirtualModel(cardUser.ID(), "resume-reunions", "")
	billed.SetTeamID(legal.ID())
	pvms := []model.PersonalVirtualModel{plain, billed}

	// In acme, the member is in legal alone, with no organization-wide
	// access; in globex, in ops alone.
	perms := func(personalInAcme bool) func(model.OrgID) rbac.PermissionSet {
		return func(orgID model.OrgID) rbac.PermissionSet {
			if orgID == acme.ID() {
				var codes []string
				if personalInAcme {
					codes = []string{string(rbac.PermPersonalVMCreate)}
				}
				return rbac.NewPermissionSet(codes, []rbac.TeamAccess{{TeamID: string(legal.ID()), Slug: legal.Slug()}})
			}
			return rbac.NewPermissionSet([]string{string(rbac.PermPersonalVMCreate)}, []rbac.TeamAccess{{TeamID: string(ops.ID()), Slug: ops.Slug()}})
		}
	}
	source := func(org model.Organization, team model.Team, name string) *cardSource {
		return &cardSource{
			Scope: "personal",
			Org:   &cardLabel{Slug: org.Slug(), Name: org.Name()},
			Team:  &cardLabel{Slug: team.Slug(), Name: team.Name()},
			Model: name,
		}
	}

	t.Run("charged in the first membership's organization", func(t *testing.T) {
		cards := cardScenario{
			orgs:  []model.Organization{acme, globex},
			pvms:  pvms,
			teams: store,
			perms: perms(true),
		}.call(t)

		require.Equal(t, source(acme, legal, "plain"), cards["~/plain"].Xolo.Source, "the single team of acme")
		require.Equal(t, source(acme, legal, "resume-reunions"), cards["~/resume-reunions"].Xolo.Source, "the configured team")
		requireIDFromSource(t, cards)
	})

	t.Run("other memberships are not read", func(t *testing.T) {
		cards := cardScenario{
			orgs:  []model.Organization{globex, acme},
			pvms:  pvms,
			teams: store,
			perms: perms(true),
		}.call(t)

		// globex comes first: the configured team, of acme, is refused there.
		require.Equal(t, source(globex, ops, "plain"), cards["~/plain"].Xolo.Source, "the single team of globex")
		require.Equal(t, &cardSource{Scope: "personal", Model: "resume-reunions"}, cards["~/resume-reunions"].Xolo.Source)
	})

	t.Run("no attribution where personal models are refused", func(t *testing.T) {
		// Listed for globex's permission, refused by the proxy in acme.
		cards := cardScenario{
			orgs:  []model.Organization{acme, globex},
			pvms:  pvms,
			teams: store,
			perms: perms(false),
		}.call(t)

		for _, pvm := range pvms {
			require.Equal(t, &cardSource{Scope: "personal", Model: pvm.Name()}, cards["~/"+pvm.Name()].Xolo.Source, pvm.Name())
		}
	})
}

func TestModelSource_TeamsUnreadable(t *testing.T) {
	org := model.NewOrganization(testTenantID, "acme", "Acme", "")
	legal := model.NewTeam(org.ID(), "juridique", "Juridique", "")
	gpt := realModel(org, "gpt-4o", 128_000, model.ModelCapabilities{}, 1, 1)
	billed := model.NewPersonalVirtualModel(cardUser.ID(), "resume-reunions", "")
	billed.SetTeamID(legal.ID())
	perms := rbac.NewPermissionSet([]string{string(rbac.PermPersonalVMCreate)}, []rbac.TeamAccess{
		teamAccess(legal, rbac.ModelKindLLM, string(gpt.ID())),
	})

	for name, store := range map[string]port.TeamStore{
		"no team store": nil,
		"failing store": &sourceTeamStore{teams: []model.Team{legal}, err: errors.New("boom")},
	} {
		t.Run(name, func(t *testing.T) {
			cards := cardScenario{
				orgs:     []model.Organization{org},
				models:   map[model.OrgID][]model.LLMModel{org.ID(): {gpt}},
				pvms:     []model.PersonalVirtualModel{billed},
				tokenOrg: org.ID(),
				teams:    store,
				perms:    samePerms(perms),
			}.call(t)

			require.Equal(t, &cardSource{
				Scope: "team",
				Org:   &cardLabel{Slug: "acme", Name: "Acme"},
				Team:  &cardLabel{Slug: "juridique"},
				Model: "gpt-4o",
			}, cards["acme/juridique/gpt-4o"].Xolo.Source, "the slug stays, the name is unknown")
			require.Equal(t, &cardSource{
				Scope: "personal",
				Org:   &cardLabel{Slug: "acme", Name: "Acme"},
				Team:  &cardLabel{Slug: "juridique"},
				Model: "resume-reunions",
			}, cards["~/resume-reunions"].Xolo.Source, "the slug stays, the name is unknown")
		})
	}
}

func TestModelSource_SameTeamSlugInTwoOrganizations(t *testing.T) {
	acme := model.NewOrganization(testTenantID, "acme", "Acme", "")
	globex := model.NewOrganization(testTenantID, "globex", "Globex", "")
	acmeLegal := model.NewTeam(acme.ID(), "legal", "Acme Legal", "")
	globexLegal := model.NewTeam(globex.ID(), "legal", "Globex Legal", "")
	acmeGPT := realModel(acme, "gpt", 128_000, model.ModelCapabilities{}, 1, 1)
	globexGPT := realModel(globex, "gpt", 128_000, model.ModelCapabilities{}, 1, 1)
	store := &sourceTeamStore{teams: []model.Team{acmeLegal, globexLegal}}

	cards := cardScenario{
		orgs: []model.Organization{acme, globex},
		models: map[model.OrgID][]model.LLMModel{
			acme.ID():   {acmeGPT},
			globex.ID(): {globexGPT},
		},
		teams: store,
		perms: func(orgID model.OrgID) rbac.PermissionSet {
			if orgID == acme.ID() {
				return rbac.NewPermissionSet(nil, []rbac.TeamAccess{teamAccess(acmeLegal, rbac.ModelKindLLM, string(acmeGPT.ID()))})
			}
			return rbac.NewPermissionSet(nil, []rbac.TeamAccess{teamAccess(globexLegal, rbac.ModelKindLLM, string(globexGPT.ID()))})
		},
	}.call(t)

	assert.Equal(t, "Acme Legal", cards["acme/legal/gpt"].Xolo.Source.Team.Name)
	assert.Equal(t, "Globex Legal", cards["globex/legal/gpt"].Xolo.Source.Team.Name)
	assert.Equal(t, map[model.OrgID]int{acme.ID(): 1, globex.ID(): 1}, store.listed)
	requireIDFromSource(t, cards)
}
