package model

import (
	"strings"
	"time"

	"github.com/rs/xid"
)

type QuotaID string

func NewQuotaID() QuotaID {
	return QuotaID(xid.New().String())
}

type QuotaScope string

const (
	QuotaScopeOrg QuotaScope = "org"
	// QuotaScopeUser caps the whole spend of a member inside one organization,
	// in or out of its teams. Its scope id is OrgMemberScopeID(org, user); its
	// counter, keyed by organization already, is scoped by the user id alone.
	QuotaScopeUser QuotaScope = "user"
	// QuotaScopeOrgMember caps the spend of a member made outside any team of
	// the organization. Its scope id, for the budget and the counter, is
	// OrgMemberScopeID(org, user). Under a split organization cascade it takes
	// a share of the organization budget, like a team envelope (issue #299).
	QuotaScopeOrgMember QuotaScope = "org_member"
	// QuotaScopeOrgUnteamed is the counter of the spend of an organization
	// made outside any team, members and applications together. It carries no
	// budget of its own: under a split cascade it is checked against what the
	// team envelopes leave of the organization budget. Its scope id is the
	// OrgID.
	QuotaScopeOrgUnteamed QuotaScope = "org_unteamed"
	// QuotaScopeApplication caps the spend attributed to a single application
	// principal (an M2M token). The proxy enforces it in XoloQuotaEnforcer
	// against a running counter populated per usage record: a row that
	// references ApplicationID feeds the application counter and the org
	// counter, never the shadow user's user counter (issue #64). The
	// migration timeline that populates the counter lives next to the
	// gormigrate entry in internal/adapter/gorm/database.go.
	QuotaScopeApplication QuotaScope = "application"
	// QuotaScopeTeam caps the spend attributed to a team, every member
	// included. Its scope id is the TeamID.
	QuotaScopeTeam QuotaScope = "team"
	// QuotaScopeTeamMember caps the spend of one member inside one team. Its
	// scope id is TeamMemberScopeID(team, user).
	QuotaScopeTeamMember QuotaScope = "team_member"
)

// QuotaCascade constrains the budgets of the children of a level when they are
// saved: the teams of an organization, the members of a team. Every level on a
// request's path is checked at run time whatever the cascade; the cascade only
// keeps the configuration consistent.
type QuotaCascade string

const (
	// QuotaCascadeFree checks nothing: only the run-time limits apply.
	QuotaCascadeFree QuotaCascade = "free"
	// QuotaCascadeCapped requires each child budget to be at most the parent
	// one, period by period. The children may overcommit the parent together.
	QuotaCascadeCapped QuotaCascade = "capped"
	// QuotaCascadeSplit requires the children budgets to add up to at most the
	// parent one, period by period: the envelope is really shared.
	//
	// On an organization it also reserves the team envelopes (issue #299): the
	// children are the teams, the out-of-team budgets of the members and the
	// budgets of the applications bound to no team; a member budget must stay
	// within the organization one; and the spend made outside any team is
	// refused once it reaches what the team envelopes leave of the budget.
	QuotaCascadeSplit QuotaCascade = "split"
)

// Valid reports whether c is a known cascade. The empty value is free.
func (c QuotaCascade) Valid() bool {
	switch c {
	case "", QuotaCascadeFree, QuotaCascadeCapped, QuotaCascadeSplit:
		return true
	}
	return false
}

// Normalize returns the cascade with the empty value read as free.
func (c QuotaCascade) Normalize() QuotaCascade {
	if c == "" {
		return QuotaCascadeFree
	}
	return c
}

// DefaultOrgCascade is the cascade offered for an organization budget set for
// the first time: the team envelopes are reserved.
const DefaultOrgCascade = QuotaCascadeSplit

// Settable reports whether a budget can be set on the scope: every scope but
// the counters without budget.
func (s QuotaScope) Settable() bool {
	switch s {
	case QuotaScopeOrg, QuotaScopeUser, QuotaScopeOrgMember, QuotaScopeApplication, QuotaScopeTeam, QuotaScopeTeamMember:
		return true
	}
	return false
}

// OrgMemberScopeID is the quota scope id of a member's budget inside an
// organization, for the user and org_member scopes.
func OrgMemberScopeID(orgID OrgID, userID UserID) string {
	return string(orgID) + ":" + string(userID)
}

// ParseOrgMemberScopeID splits an organization member quota scope id.
func ParseOrgMemberScopeID(scopeID string) (OrgID, UserID, bool) {
	org, user, ok := strings.Cut(scopeID, ":")
	if !ok || org == "" || user == "" || strings.Contains(user, ":") {
		return "", "", false
	}
	return OrgID(org), UserID(user), true
}

// HasChildren reports whether budgets of the scope can constrain children
// budgets: an organization over its teams, a team over its members.
func (s QuotaScope) HasChildren() bool {
	return s == QuotaScopeOrg || s == QuotaScopeTeam
}

// StartOfDay, StartOfMonth and StartOfYear return the start of the budget
// window containing t, in t's own location. Budget windows are calendar
// windows in the server's timezone, and enforcement, reporting and the running
// counters have to agree on where they begin — hence a single definition.
func StartOfDay(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

func StartOfMonth(t time.Time) time.Time {
	y, m, _ := t.Date()
	return time.Date(y, m, 1, 0, 0, 0, 0, t.Location())
}

func StartOfYear(t time.Time) time.Time {
	return time.Date(t.Year(), 1, 1, 0, 0, 0, 0, t.Location())
}

// Quota defines a monetary budget constraint for an org or user.
// All values are in microcents (1 microcent = $0.000001). nil = unlimited.
// Currency specifies which currency the budget amounts are expressed in.
type Quota interface {
	WithID[QuotaID]

	Scope() QuotaScope
	ScopeID() string // OrgID or UserID as string
	Currency() string
	DailyBudget() *int64
	MonthlyBudget() *int64
	YearlyBudget() *int64
	// Cascade constrains the budgets of the children of the scope, see
	// QuotaCascade. Only meaningful on the org and team scopes.
	Cascade() QuotaCascade
	CreatedAt() time.Time
	UpdatedAt() time.Time
}

type BaseQuota struct {
	id            QuotaID
	scope         QuotaScope
	scopeID       string
	currency      string
	dailyBudget   *int64
	monthlyBudget *int64
	yearlyBudget  *int64
	cascade       QuotaCascade
	createdAt     time.Time
	updatedAt     time.Time
}

func (q *BaseQuota) ID() QuotaID           { return q.id }
func (q *BaseQuota) Scope() QuotaScope     { return q.scope }
func (q *BaseQuota) ScopeID() string       { return q.scopeID }
func (q *BaseQuota) Currency() string      { return q.currency }
func (q *BaseQuota) DailyBudget() *int64   { return q.dailyBudget }
func (q *BaseQuota) MonthlyBudget() *int64 { return q.monthlyBudget }
func (q *BaseQuota) YearlyBudget() *int64  { return q.yearlyBudget }
func (q *BaseQuota) Cascade() QuotaCascade { return q.cascade.Normalize() }
func (q *BaseQuota) CreatedAt() time.Time  { return q.createdAt }
func (q *BaseQuota) UpdatedAt() time.Time  { return q.updatedAt }

// SetID gives the quota an identifier chosen by the provisioning client.
func (q *BaseQuota) SetID(id QuotaID) { q.id = id }

// SetCascade sets the constraint on the children budgets of the scope.
func (q *BaseQuota) SetCascade(c QuotaCascade) { q.cascade = c.Normalize() }

var _ Quota = &BaseQuota{}

func NewQuota(scope QuotaScope, scopeID string, currency string, daily, monthly, yearly *int64) *BaseQuota {
	if currency == "" {
		currency = DefaultCurrency
	}
	return &BaseQuota{
		id:            NewQuotaID(),
		scope:         scope,
		scopeID:       scopeID,
		currency:      currency,
		dailyBudget:   daily,
		monthlyBudget: monthly,
		yearlyBudget:  yearly,
		createdAt:     time.Now(),
		updatedAt:     time.Now(),
	}
}

// EffectiveQuota holds the resolved budget constraints after merging all levels.
// nil at each period means unlimited at that granularity.
// Currency specifies which currency the budgets are expressed in.
type EffectiveQuota struct {
	Currency      string
	DailyBudget   *int64
	MonthlyBudget *int64
	YearlyBudget  *int64
}

// Budgets holds one budget per period, nil when unset.
type Budgets struct {
	Daily, Monthly, Yearly *int64
}

// OutOfTeamRemainder returns what the team envelopes leave of the organization
// budget, period by period: the budget the spend made outside any team is
// checked against under a split cascade (issue #299). A period without
// organization budget has no remainder; a period without envelope leaves the
// whole budget. A remainder is never negative: envelopes above the budget, a
// configuration the cascade flags, leave nothing.
func OutOfTeamRemainder(org Quota, envelopes Budgets) *EffectiveQuota {
	remainder := func(budget, envelope *int64) *int64 {
		if budget == nil {
			return nil
		}
		r := *budget
		if envelope != nil {
			r = max(r-*envelope, 0)
		}
		return &r
	}
	return &EffectiveQuota{
		Currency:      org.Currency(),
		DailyBudget:   remainder(org.DailyBudget(), envelopes.Daily),
		MonthlyBudget: remainder(org.MonthlyBudget(), envelopes.Monthly),
		YearlyBudget:  remainder(org.YearlyBudget(), envelopes.Yearly),
	}
}

// UserQuotaSource tells where the budget of a user inside one organization
// comes from.
type UserQuotaSource string

const (
	// UserQuotaPersonal is a quota set on the user.
	UserQuotaPersonal UserQuotaSource = "personal"
	// UserQuotaShared is the user's equal share of the organization budget.
	UserQuotaShared UserQuotaSource = "shared"
	// UserQuotaNone means no budget applies to the user alone: only the
	// organization, team and member levels may limit the user.
	UserQuotaNone UserQuotaSource = "none"
)

// UserQuota is the budget of the user level of a request, before it is merged
// with the organization budget. Budgets are nil when unlimited.
type UserQuota struct {
	Source        UserQuotaSource
	Currency      string
	DailyBudget   *int64
	MonthlyBudget *int64
	YearlyBudget  *int64
}
