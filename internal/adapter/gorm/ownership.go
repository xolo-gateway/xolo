package gorm

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"strings"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"gorm.io/gorm"
)

// OwnershipPolicy returns the write authority of each family, nil when the
// store checks none.
func (s *Store) OwnershipPolicy() model.OwnershipPolicy {
	return s.ownership
}

// checkOwnership refuses a write to family when the policy reserves it to
// another authority than the one of ctx. Writers whose effect has no
// projection (invitations, webhook subscriptions) call it themselves; every
// other identity write is checked when its projections are published.
func (s *Store) checkOwnership(ctx context.Context, family string) error {
	if !s.ownership.Allows(family, model.WriteAuthority(ctx)) {
		return errors.Wrapf(port.ErrOwnershipDenied, "%s", family)
	}
	return nil
}

// authorizeProjections checks the write authority of every projection a
// transaction changes, cascades included: the transaction rolls back as a
// whole when one of them belongs to another authority. Only the public
// representation is governed, so the fields outside the common contract
// (platform roles, organization settings, custom roles) stay local.
//
// A sign-in may write the very account it resolves, so that a member owned
// by the control plane can still link its proven identity. A member choosing
// their language may change the locale of their own representation, and
// nothing else of it: localeOnly reports whether the transaction changed
// nothing of the member row but its locale, columns the representation does
// not carry included.
func authorizeProjections(ctx context.Context, ownership model.OwnershipPolicy, changes []projectionChange, localeOnly func(model.UserID) (bool, error)) error {
	if ownership == nil {
		return nil
	}
	authority := model.WriteAuthority(ctx)
	signIn, signingIn := model.SignInAccount(ctx)
	localeOf, choosingLocale := model.LocaleChange(ctx)
	for _, change := range changes {
		family := change.id.family
		// The settings of a team come and go with it: their creation and
		// their removal are the team's.
		if family == model.FamilyTeamSettings && (change.stored == nil || change.want == nil) {
			family = model.FamilyTeam
		}
		// A member added to, suspended in or removed from a team carries
		// their roles on it: when nothing of the settings changes but the
		// roles of members whose membership of the team changes too, the
		// change is the members' authority's.
		if family == model.FamilyTeamSettings && differsOnlyIn(change, "member_roles") && rolesFollowMemberships(change, changes) {
			family = model.FamilyTeamMembership
		}
		if ownership.Allows(family, authority) {
			continue
		}
		if authority == model.OwnerLocal && family == model.FamilyMember {
			if signingIn && change.id.key == string(signIn) {
				continue
			}
			if choosingLocale && change.id.key == string(localeOf) && differsOnlyByLocale(change) {
				only, err := localeOnly(localeOf)
				if err != nil {
					return err
				}
				if only {
					continue
				}
			}
		}
		return errors.Wrapf(port.ErrOwnershipDenied, "%s", family)
	}
	return nil
}

// differsOnlyIn reports whether a change keeps every field of a
// representation but field.
func differsOnlyIn(change projectionChange, field string) bool {
	if change.stored == nil || change.want == nil {
		return false
	}
	var stored, want map[string]json.RawMessage
	if json.Unmarshal([]byte(change.stored.Representation), &stored) != nil || json.Unmarshal([]byte(change.want.Representation), &want) != nil {
		return false
	}
	delete(stored, field)
	delete(want, field)
	return maps.EqualFunc(stored, want, func(x, y json.RawMessage) bool { return bytes.Equal(x, y) })
}

// rolesFollowMemberships reports whether every member whose team roles a
// change of team settings changes has their membership of that team changed
// in the same transaction.
func rolesFollowMemberships(settings projectionChange, changes []projectionChange) bool {
	stored, ok := memberRoles(settings.stored)
	if !ok {
		return false
	}
	want, ok := memberRoles(settings.want)
	if !ok {
		return false
	}
	moved := map[string]bool{}
	for _, change := range changes {
		if change.id.family == model.FamilyTeamMembership && change.id.tenantID == settings.id.tenantID {
			if user, found := strings.CutPrefix(change.id.key, settings.id.key+":"); found {
				moved[user] = true
			}
		}
	}
	changed := 0
	for user := range unionKeys(stored, want) {
		if bytes.Equal(stored[user], want[user]) {
			continue
		}
		if !moved[user] {
			return false
		}
		changed++
	}
	return changed > 0
}

// memberRoles returns the team roles of each member of a team settings
// representation, by user.
func memberRoles(p *ProvisioningProjection) (map[string]json.RawMessage, bool) {
	if p == nil {
		return nil, false
	}
	var rep struct {
		MemberRoles []struct {
			UserID  string          `json:"user_id"`
			RoleIDs json.RawMessage `json:"role_ids"`
		} `json:"member_roles"`
	}
	if json.Unmarshal([]byte(p.Representation), &rep) != nil {
		return nil, false
	}
	roles := make(map[string]json.RawMessage, len(rep.MemberRoles))
	for _, m := range rep.MemberRoles {
		roles[m.UserID] = m.RoleIDs
	}
	return roles, true
}

func unionKeys(a, b map[string]json.RawMessage) map[string]bool {
	keys := make(map[string]bool, len(a)+len(b))
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	return keys
}

// differsOnlyByLocale reports whether a change keeps a member and every
// field of its representation but locale.
func differsOnlyByLocale(change projectionChange) bool {
	if change.stored == nil || change.want == nil {
		return false
	}
	var stored, want map[string]json.RawMessage
	if json.Unmarshal([]byte(change.stored.Representation), &stored) != nil || json.Unmarshal([]byte(change.want.Representation), &want) != nil {
		return false
	}
	return equalButLocale(stored, want)
}

// snapshotDiffersOnlyByLocale reports whether the user row of id, as its
// mutation snapshot records it, kept every column but locale since before.
func snapshotDiffersOnlyByLocale(db *gorm.DB, before map[mutationKey][]byte, id model.UserID) (bool, error) {
	key := mutationKey{kind: "user", id: string(id)}
	old, tracked := before[key]
	if !tracked {
		return false, nil
	}
	current, err := mutationSnapshot(db, key)
	if err != nil {
		return false, err
	}
	var stored, want map[string]json.RawMessage
	if json.Unmarshal(old, &stored) != nil || json.Unmarshal(current, &want) != nil || stored == nil || want == nil {
		return false, nil
	}
	return equalButLocale(stored, want), nil
}

// assertOnlyLocalePreference refuses, for a locale change, a preferences row
// that differs from the stored one by anything but its locale. The mutation
// snapshot carries only the locale of the preferences, so the other columns
// are checked here, where the row is written.
func assertOnlyLocalePreference(db *gorm.DB, want *UserPreferences) error {
	var rows []UserPreferences
	if err := db.Where("user_id = ?", want.UserID).Limit(1).Find(&rows).Error; err != nil {
		return errors.WithStack(err)
	}
	stored := UserPreferences{UserID: want.UserID}
	if len(rows) != 0 {
		stored = rows[0]
	}
	changed := *want
	stored.ID, changed.ID = 0, 0
	stored.Locale, changed.Locale = "", ""
	if !reflect.DeepEqual(stored, changed) {
		return errors.Wrapf(port.ErrOwnershipDenied, "%s", model.FamilyMember)
	}
	return nil
}

func equalButLocale(a, b map[string]json.RawMessage) bool {
	delete(a, "locale")
	delete(b, "locale")
	return maps.EqualFunc(a, b, func(x, y json.RawMessage) bool { return bytes.Equal(x, y) })
}

// secretFingerprints lists, per resource kind, the family it belongs to and
// the snapshot fields holding a fingerprint of secrets its representation
// leaves out. Personal virtual models are left out: their family is outside
// the ownership policy.
var secretFingerprints = map[string]struct {
	family string
	fields []string
}{
	"provider":      {model.FamilyProvider, []string{"api_key_fingerprint", "api_keys_fingerprint"}},
	"virtual_model": {model.FamilyVirtualModel, []string{"secrets_fingerprint"}},
	"middleware":    {model.FamilyMiddleware, []string{"secrets_fingerprint"}},
}

// authorizeSecrets checks the write authority of the resources whose secrets
// a transaction changes. A change of secret alone, such as the rotation of a
// provider key, changes no projection, so authorizeProjections never sees
// it; it is a write to the family all the same (#170). A resource created or
// removed changes its projection, and is checked there. Only a write the
// policy would refuse reads the resource again.
func authorizeSecrets(ctx context.Context, db *gorm.DB, ownership model.OwnershipPolicy, before map[mutationKey][]byte, keys []mutationKey) error {
	if ownership == nil {
		return nil
	}
	authority := model.WriteAuthority(ctx)
	for _, key := range keys {
		secrets, ok := secretFingerprints[key.kind]
		if !ok || ownership.Allows(secrets.family, authority) {
			continue
		}
		old, err := decodeSnapshot(before[key])
		if err != nil {
			return err
		}
		if old == nil {
			continue
		}
		raw, err := mutationSnapshot(db, key)
		if err != nil {
			return err
		}
		current, err := decodeSnapshot(raw)
		if err != nil {
			return err
		}
		if current == nil {
			continue
		}
		for _, field := range secrets.fields {
			if old.str(field) != current.str(field) {
				return errors.Wrapf(port.ErrOwnershipDenied, "%s", secrets.family)
			}
		}
	}
	return nil
}
