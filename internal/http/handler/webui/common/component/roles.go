package component

import (
	"context"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// BuiltinRoleLabel returns the label of a builtin role kind.
func BuiltinRoleLabel(ctx context.Context, kind string) string {
	switch kind {
	case model.BuiltinKindOwner:
		return i18n.T(ctx, "org.members.builtin_role.owner")
	case model.BuiltinKindAdmin:
		return i18n.T(ctx, "org.members.builtin_role.admin")
	default:
		return i18n.T(ctx, "org.members.builtin_role.user")
	}
}

// EnrollmentRoleNames labels the roles of an organization by the values an
// enrollment rule designates them with: their ID, or the builtin role names.
func EnrollmentRoleNames(ctx context.Context, roles []model.Role) map[string]string {
	names := make(map[string]string, len(roles)+2)
	for _, role := range roles {
		label := role.Name()
		if role.BuiltinKind() != "" {
			label = BuiltinRoleLabel(ctx, role.BuiltinKind())
		}
		names[string(role.ID())] = label
		switch role.BuiltinKind() {
		case model.BuiltinKindMember:
			names[model.RoleMember] = label
		case model.BuiltinKindAdmin:
			names[model.RoleOrgAdmin] = label
		}
	}
	return names
}
