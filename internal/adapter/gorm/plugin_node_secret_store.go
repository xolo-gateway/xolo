package gorm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/pkg/errors"
	"github.com/rs/xid"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GetSecret implements port.SecretStore.
func (s *Store) GetSecret(ctx context.Context, scopeID, pluginName, nodeID, key string) (string, bool, error) {
	if err := port.ValidateSecretKey(scopeID, pluginName, nodeID, key); err != nil {
		return "", false, err
	}
	var secret PluginNodeSecret
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		if err := db.Where("org_id = ? AND plugin_name = ? AND node_id = ? AND key = ?", scopeID, pluginName, nodeID, key).First(&secret).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return errors.WithStack(err)
		}
		return nil
	})
	if err != nil {
		return "", false, err
	}
	if secret.ID == "" {
		return "", false, nil
	}
	return secret.ValueEncrypted, true, nil
}

// SetSecret implements port.SecretStore.
func (s *Store) SetSecret(ctx context.Context, scopeID, pluginName, nodeID, key, value string) error {
	if err := port.ValidateSecretKey(scopeID, pluginName, nodeID, key); err != nil {
		return err
	}
	return s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		secret := &PluginNodeSecret{
			ID:             xid.New().String(),
			OrgID:          scopeID,
			PluginName:     pluginName,
			NodeID:         nodeID,
			Key:            key,
			ValueEncrypted: value,
		}
		return errors.WithStack(db.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "org_id"}, {Name: "plugin_name"}, {Name: "node_id"}, {Name: "key"}},
			DoUpdates: clause.AssignmentColumns([]string{"value_encrypted", "updated_at"}),
		}).Create(secret).Error)
	})
}

// DeleteSecret implements port.SecretStore.
func (s *Store) DeleteSecret(ctx context.Context, scopeID, pluginName, nodeID, key string) error {
	if err := port.ValidateSecretKey(scopeID, pluginName, nodeID, key); err != nil {
		return err
	}
	return s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Where("org_id = ? AND plugin_name = ? AND node_id = ? AND key = ?", scopeID, pluginName, nodeID, key).Delete(&PluginNodeSecret{}).Error)
	})
}

// DeleteAllForNode implements port.SecretStore.
func (s *Store) DeleteAllForNode(ctx context.Context, scopeID, pluginName, nodeID string) error {
	if err := port.ValidateSecretScope(scopeID, pluginName, nodeID); err != nil {
		return err
	}
	return s.withRetry(ctx, true, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Where("org_id = ? AND plugin_name = ? AND node_id = ?", scopeID, pluginName, nodeID).Delete(&PluginNodeSecret{}).Error)
	})
}

// ListSecretKeys returns the keys of the secrets set on a node, sorted,
// never their values.
func (s *Store) ListSecretKeys(ctx context.Context, scopeID, pluginName, nodeID string) ([]string, error) {
	if err := port.ValidateSecretScope(scopeID, pluginName, nodeID); err != nil {
		return nil, err
	}
	keys := []string{}
	err := s.read(ctx, func(ctx context.Context, db *gorm.DB) error {
		return errors.WithStack(db.Model(&PluginNodeSecret{}).Where("org_id = ? AND plugin_name = ? AND node_id = ?", scopeID, pluginName, nodeID).
			Order("key").Pluck("key", &keys).Error)
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}

var _ port.SecretStore = &Store{}

// unplacedNodeSecretResource is the audit resource of a secret written for a
// plugin node no pipeline places, keyed by "<plugin>/<node>/<key>".
const unplacedNodeSecretResource = "plugin_node_secret"

// AuditUnplacedNodeSecret implements port.ProvisioningTx. The secret of a
// node a pipeline places is audited on that pipeline, by the fingerprint of
// its secrets; this one belongs to no pipeline yet, so it gets a row of its
// own.
func (tx *provisioningTx) AuditUnplacedNodeSecret(ctx context.Context, scopeID, pluginName, nodeID, key string, write func(context.Context) error) error {
	if err := port.ValidateSecretKey(scopeID, pluginName, nodeID, key); err != nil {
		return err
	}
	snapshot := func() (string, error) {
		var secrets []PluginNodeSecret
		if err := tx.db.Select("value_encrypted").Where("org_id = ? AND plugin_name = ? AND node_id = ? AND key = ?", scopeID, pluginName, nodeID, key).
			Limit(1).Find(&secrets).Error; err != nil {
			return "", errors.WithStack(err)
		}
		if len(secrets) == 0 {
			return "null", nil
		}
		sum := sha256.Sum256([]byte(secrets[0].ValueEncrypted))
		encoded, err := json.Marshal(map[string]string{
			"org_id": scopeID, "plugin": pluginName, "node": nodeID, "key": key,
			"secret_fingerprint": hex.EncodeToString(sum[:8]),
		})
		return string(encoded), errors.WithStack(err)
	}
	before, err := snapshot()
	if err != nil {
		return err
	}
	if err := write(ctx); err != nil {
		return err
	}
	after, err := snapshot()
	if err != nil || after == before {
		return err
	}
	var tenants []string
	if err := tx.db.Model(&Organization{}).Where("id = ?", scopeID).Limit(1).Pluck("tenant_id", &tenants).Error; err != nil {
		return errors.WithStack(err)
	}
	// The row is filed under the tenant of the organization: without one it
	// would be lost to the audit of every tenant, so the write is undone.
	if len(tenants) != 1 || tenants[0] == "" {
		return errors.Wrapf(port.ErrNotFound, "organization %s", scopeID)
	}
	tenantID := tenants[0]
	actor := model.ActorFromContext(ctx)
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return errors.WithStack(err)
	}
	audit := MutationAudit{ID: uuid.NewString(), Actor: string(actorJSON), RequestID: actor.RequestID, TenantID: tenantID, OrgID: scopeID,
		Resource: unplacedNodeSecretResource, ResourceID: pluginName + "/" + nodeID + "/" + key, Before: before, After: after}
	return errors.WithStack(tx.db.Create(&audit).Error)
}
