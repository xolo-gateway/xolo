package port

import (
	"context"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

type ProvisioningTransaction interface {
	WithProvisioningTransaction(context.Context, func(ProvisioningTx) error) error
}

// ProvisioningTenantStore exposes only provisioning operations; all calls share the transaction.
type ProvisioningTenantStore interface {
	CreateTenant(ctx context.Context, tenant model.Tenant) error
	GetTenantByID(ctx context.Context, id model.TenantID) (model.Tenant, error)
	GetTenantBySlug(ctx context.Context, slug string) (model.Tenant, error)
	ListTenants(ctx context.Context, opts ListTenantsOptions) ([]model.Tenant, int64, error)
	SaveTenant(ctx context.Context, tenant model.Tenant) error
	DeleteTenant(ctx context.Context, id model.TenantID) error
}

// ProvisioningOrgStore exposes only provisioning operations; all calls share the transaction.
type ProvisioningOrgStore interface {
	CreateOrg(ctx context.Context, org model.Organization) error
	GetOrgByID(ctx context.Context, id model.OrgID) (model.Organization, error)
	GetOrgBySlug(ctx context.Context, tenantID model.TenantID, slug string) (model.Organization, error)
	ListOrgs(ctx context.Context, opts ListOrgsOptions) ([]model.Organization, int64, error)
	SaveOrg(ctx context.Context, org model.Organization) error
	DeleteOrg(ctx context.Context, id model.OrgID) error
	AddMember(ctx context.Context, membership model.Membership) error
	RemoveMember(ctx context.Context, id model.MembershipID) error
	GetMembership(ctx context.Context, id model.MembershipID) (model.Membership, error)
	GetUserOrgMembership(ctx context.Context, userID model.UserID, orgID model.OrgID) (model.Membership, error)
	ListOrgMembers(ctx context.Context, orgID model.OrgID, opts ListOrgMembersOptions) ([]model.Membership, int64, error)
	SetMembershipStatus(ctx context.Context, id model.MembershipID, status model.Status) error
}

// ProvisioningUserStore exposes only provisioning operations; all calls share the transaction.
type ProvisioningUserStore interface {
	FindOrCreateUser(ctx context.Context, tenantID model.TenantID, provider, subject string) (model.User, error)
	GetUserByID(ctx context.Context, userID model.UserID) (model.User, error)
	GetUserByIdentity(ctx context.Context, tenantID model.TenantID, provider, subject string) (model.User, error)
	GetUserByDeclaredIdentity(ctx context.Context, tenantID model.TenantID, identity model.Identity) (model.User, error)
	FindUsersByEmail(ctx context.Context, tenantID model.TenantID, email string, limit int) ([]model.User, error)
	QueryUsers(ctx context.Context, opts QueryUsersOptions) ([]model.User, error)
	CountUsers(ctx context.Context, opts QueryUsersOptions) (int64, error)
	SaveUser(ctx context.Context, user model.User) error
}

// ProvisioningRoleStore exposes only provisioning operations; all calls share the transaction.
type ProvisioningRoleStore interface {
	CreateRole(ctx context.Context, role model.Role) error
	GetRoleByID(ctx context.Context, id model.RoleID) (model.Role, error)
	ListOrgRoles(ctx context.Context, orgID model.OrgID) ([]model.Role, error)
	SaveRole(ctx context.Context, role model.Role) error
	DeleteRole(ctx context.Context, id model.RoleID) error
	SetMembershipRoles(ctx context.Context, membershipID model.MembershipID, roleIDs []model.RoleID) error
	EnsureBuiltinRoles(ctx context.Context, orgID model.OrgID) error
}

// ProvisioningBusinessStore exposes the business resources to provisioning;
// all calls share the transaction.
type ProvisioningBusinessStore interface {
	SetApplicationRoles(ctx context.Context, appID model.ApplicationID, roleIDs []model.RoleID) error
	CreateApplication(ctx context.Context, app model.Application) error
	UpdateApplication(ctx context.Context, app model.Application) error
	GetApplication(ctx context.Context, appID model.ApplicationID) (model.Application, error)
	QueryApplications(ctx context.Context, orgID model.OrgID) ([]model.Application, error)
	SetQuota(ctx context.Context, quota model.Quota) error
	GetQuotaByID(ctx context.Context, id model.QuotaID) (model.Quota, error)
	GetQuota(ctx context.Context, scope model.QuotaScope, scopeID string) (model.Quota, error)
	ListQuotas(ctx context.Context, scope model.QuotaScope, scopeIDs []string) ([]model.Quota, error)
	CreateAlert(ctx context.Context, alert model.Alert) error
	UpdateAlert(ctx context.Context, alert model.Alert) error
	GetAlertByID(ctx context.Context, id model.AlertID) (model.Alert, error)
	CreateEnrollmentRule(ctx context.Context, rule model.EnrollmentRule) error
	UpdateEnrollmentRule(ctx context.Context, rule model.EnrollmentRule) error
	DeleteEnrollmentRule(ctx context.Context, id model.EnrollmentRuleID) error
	GetEnrollmentRuleByID(ctx context.Context, id model.EnrollmentRuleID) (model.EnrollmentRule, error)
	RecordEnrollmentApplication(ctx context.Context, rule model.EnrollmentRule, userID model.UserID) (bool, error)
	CountEnrollmentApplications(ctx context.Context, orgID model.OrgID, userID model.UserID) (int64, error)
	AttachEnrollmentMembership(ctx context.Context, ruleID model.EnrollmentRuleID, userID model.UserID, membershipID model.MembershipID) error
	GetEnrolledMembership(ctx context.Context, orgID model.OrgID, userID model.UserID) (model.MembershipID, error)
	ClearEnrollmentActivationPending(ctx context.Context, userID model.UserID) error
	CreateProvider(ctx context.Context, p model.Provider) error
	SaveProvider(ctx context.Context, p model.Provider) error
	GetProviderByID(ctx context.Context, id model.ProviderID) (model.Provider, error)
	GetLLMModelByID(ctx context.Context, id model.LLMModelID) (model.LLMModel, error)
	GetVirtualModelByID(ctx context.Context, id model.VirtualModelID) (model.VirtualModel, error)
	ListVirtualModels(ctx context.Context, orgID model.OrgID) ([]model.VirtualModel, error)
	CreateVirtualModel(ctx context.Context, vm model.VirtualModel) error
	SaveVirtualModel(ctx context.Context, vm model.VirtualModel) error
	DeleteVirtualModel(ctx context.Context, id model.VirtualModelID) error
	GetMiddlewareByID(ctx context.Context, id model.MiddlewareID) (model.Middleware, error)
	ListMiddlewares(ctx context.Context, orgID model.OrgID) ([]model.Middleware, error)
	CreateMiddleware(ctx context.Context, mw model.Middleware) error
	SaveMiddleware(ctx context.Context, mw model.Middleware) error
	DeleteMiddleware(ctx context.Context, id model.MiddlewareID) error
	// The secrets of the plugin nodes of the pipelines above, encrypted by
	// the caller. ListSecretKeys never returns a value.
	SecretStore
	ListSecretKeys(ctx context.Context, scopeID, pluginName, nodeID string) ([]string, error)
	CreateTeam(ctx context.Context, team model.Team) error
	SaveTeam(ctx context.Context, team model.Team) error
	GetTeamByID(ctx context.Context, id model.TeamID) (model.Team, error)
	GetTeamBySlug(ctx context.Context, orgID model.OrgID, slug string) (model.Team, error)
	ListOrgTeams(ctx context.Context, orgID model.OrgID) ([]model.Team, error)
	ListTeamMembers(ctx context.Context, id model.TeamID) ([]model.TeamMember, error)
	SetTeamMember(ctx context.Context, id model.TeamID, membershipID model.MembershipID, roleIDs []model.RoleID) error
	SetTeamMemberStatus(ctx context.Context, id model.TeamID, membershipID model.MembershipID, status model.Status) error
	// AddTeamMember places the membership in the team with the given status
	// and no team role, in one write.
	AddTeamMember(ctx context.Context, id model.TeamID, membershipID model.MembershipID, status model.Status) error
	RemoveTeamMember(ctx context.Context, id model.TeamID, membershipID model.MembershipID) error
	ModelNamePrefixTaken(ctx context.Context, orgID model.OrgID, slug string) (bool, error)
	DeleteTeam(ctx context.Context, id model.TeamID) error
	DeleteApplication(ctx context.Context, appID model.ApplicationID) error
	DeleteQuota(ctx context.Context, id model.QuotaID) error
	DeleteAlert(ctx context.Context, id model.AlertID) error
	DeleteProvider(ctx context.Context, id model.ProviderID) error
}

// ProvisioningTx must not escape the callback or perform external effects.
type ProvisioningTx interface {
	ProvisioningTenantStore
	ProvisioningOrgStore
	ProvisioningUserStore
	ProvisioningRoleStore
	ProvisioningBusinessStore
	DomainStore
	// ReadProjection publishes the changes made so far in the transaction,
	// then reads the projection of one resource within it. A missing resource
	// or parent is ErrNotFound.
	ReadProjection(ctx context.Context, scope model.CommonScope, key string) (model.CommonItem, error)
}
