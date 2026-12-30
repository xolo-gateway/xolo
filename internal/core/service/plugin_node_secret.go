package service

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
)

// SetPluginNodeSecret brings one secret of a plugin node of orgID to value,
// nil to delete it, for the member who wrote it in the UI of the plugin.
//
// It is a local write to the pipeline that places the node, like an edit of
// that pipeline in the web UI: the write authority of its family is checked
// (XOLO_OWNERSHIP), and the audit records the change of the fingerprint of
// its secrets, with the member as actor. The key and the value are bounded
// like those of a node of the Provisionning API, and a node holds at most
// maxNodeSecrets secrets. A value equal to the stored one writes nothing
// and audits nothing, but still obeys the write authority.
//
// The UI of a plugin opens on a node before its graph is saved, so the node
// may be placed by no pipeline yet. Its secret is then accepted as long as
// the local authority may write one of the pipeline families, the only ones
// that could come to place it, and audited by a row of its own (resource
// plugin_node_secret, a fingerprint, the member as actor), since no pipeline
// carries it to the audit.
// A PUT of the Provisionning API adding the node at the same time cannot
// keep that secret: the two transactions conflict, and the one replayed
// finds the node placed, or the secret to drop.
//
// families are the pipeline families the member may edit, those whose write
// permission they hold in orgID: the UI of a plugin opens with either, and
// does not know which pipeline it serves. A node placed by a pipeline of
// another family is refused (port.ErrPermissionDenied), and a node no pipeline
// places yet needs a family the member may edit and the local authority may
// write. The member's permission is checked before the write authority:
// a member who may not edit the pipeline is not told who owns it.
//
// orgID and families are trusted: the caller resolved the organization and
// the member's permissions, as the host service does from the capability it
// issued for the UI request.
//
// The secrets a plugin writes while it serves a pipeline call do not come
// here: they are runtime state, outside the ownership policy and the audit.
func (s *ProvisioningService) SetPluginNodeSecret(ctx context.Context, orgID model.OrgID, userID model.UserID, families []string, pluginName, nodeID, key string, value *string) error {
	if err := port.ValidateSecretKey(string(orgID), pluginName, nodeID, key); err != nil {
		return errors.WithStack(err)
	}
	if err := checkNodeSecret(key, value); err != nil {
		return err
	}
	ctx = model.WithActor(ctx, model.Actor{UserID: userID, RequestID: model.NewRequestID()})
	placement := model.PluginPlacement{Plugin: pluginName, Node: nodeID}
	return s.transaction(ctx, func(tx *ProvisioningService) error {
		// The member's permission, then the authority, are checked before
		// the value is compared, as for a node PUT: a value equal to the
		// stored one would otherwise be told apart from another by its
		// answer, on a pipeline the member may not write.
		holders, err := tx.pluginNodeHolders(ctx, orgID, placement)
		if err != nil {
			return err
		}
		if err := tx.checkNodeSecretAuthority(ctx, families, holders); err != nil {
			return err
		}
		writes, err := tx.nodeSecretWrites(ctx, string(orgID), []model.PluginPlacement{placement}, map[string]*string{key: value})
		if err != nil || len(writes) == 0 {
			return err
		}
		if value != nil {
			// A node PUT bounds the secrets of one request; the UI sends
			// one at a time, so the bound is on what the node comes to hold.
			keys, err := tx.tx.ListSecretKeys(ctx, string(orgID), pluginName, nodeID)
			if err != nil {
				return errors.WithStack(err)
			}
			if len(keys) >= maxNodeSecrets && !slices.Contains(keys, key) {
				return errors.Wrapf(port.ErrInvalid, "a node holds at most %d secrets", maxNodeSecrets)
			}
		}
		// Saved though nothing of it changes: the write designates the
		// pipeline to the audit, which then records the fingerprint of its
		// secrets, as a node edit of the Provisionning API does. The save
		// cannot revert an edit committed since the read: the transaction is
		// serializable on PostgreSQL, where such an edit fails it and has it
		// replayed, and SQLite has a single connection.
		for _, holder := range holders {
			entity, err := tx.pipelineEntity(ctx, holder.family, holder.key)
			if err != nil {
				return errors.WithStack(err)
			}
			entity.SetUpdatedAt(time.Now())
			if err := tx.savePipelineEntity(ctx, holder.family, entity); err != nil {
				return errors.WithStack(err)
			}
		}
		write := func(ctx context.Context) error {
			for _, write := range writes {
				if err := write(ctx); err != nil {
					return errors.WithStack(err)
				}
			}
			return nil
		}
		if len(holders) == 0 {
			// No pipeline carries the write to the audit: it gets a row
			// of its own.
			return errors.WithStack(tx.tx.AuditUnplacedNodeSecret(ctx, string(orgID), pluginName, nodeID, key, write))
		}
		return write(ctx)
	})
}

// AuthorizePluginNodeSecretRead refuses (port.ErrPermissionDenied) to show the
// secrets of a plugin node of orgID, in the UI of the plugin, to a member who
// may not edit the pipeline that places the node. families are those of
// SetPluginNodeSecret, and are held the same way: a node no pipeline places
// yet needs one family the member may edit.
//
// The write authority (XOLO_OWNERSHIP) is not part of it: it says who writes,
// and the UI still tells which secrets are set on a pipeline the control plane
// owns. A read is not audited: the UI makes one each time it opens.
func (s *ProvisioningService) AuthorizePluginNodeSecretRead(ctx context.Context, orgID model.OrgID, families []string, pluginName, nodeID string) error {
	return s.transaction(ctx, func(tx *ProvisioningService) error {
		holders, err := tx.pluginNodeHolders(ctx, orgID, model.PluginPlacement{Plugin: pluginName, Node: nodeID})
		if err != nil {
			return err
		}
		return checkNodeSecretPermission(families, holders)
	})
}

// checkNodeSecretPermission refuses the secrets of a node the holders place
// unless the member may edit the family of each of them; for a node no
// pipeline places, one of those that could come to place it.
func checkNodeSecretPermission(families []string, holders []pluginNodeHolder) error {
	if len(holders) == 0 && len(editablePipelineFamilies(families)) == 0 {
		return errors.Wrap(port.ErrPermissionDenied, "the member may edit no pipeline family")
	}
	for _, holder := range holders {
		if !slices.Contains(families, holder.family) {
			return errors.Wrapf(port.ErrPermissionDenied, "the member may not edit the %s that places the node", holder.family)
		}
	}
	return nil
}

// editablePipelineFamilies keeps the families whose pipelines may place a
// plugin node of an organization.
func editablePipelineFamilies(families []string) []string {
	return slices.DeleteFunc([]string{model.FamilyVirtualModel, model.FamilyMiddleware}, func(family string) bool {
		return !slices.Contains(families, family)
	})
}

// checkNodeSecretAuthority refuses a secret write to a node the holders place
// unless the member may edit, and the local authority may write, the family
// of each of them; for a node no pipeline places, one family that both
// allow, among those that could come to place it.
func (tx *ProvisioningService) checkNodeSecretAuthority(ctx context.Context, families []string, holders []pluginNodeHolder) error {
	if err := checkNodeSecretPermission(families, holders); err != nil {
		return err
	}
	policy, authority := tx.OwnershipPolicy(), model.WriteAuthority(ctx)
	if len(holders) == 0 {
		editable := editablePipelineFamilies(families)
		for _, family := range editable {
			if policy.Allows(family, authority) {
				return nil
			}
		}
		return errors.Wrapf(port.ErrOwnershipDenied, "%s", strings.Join(editable, ", "))
	}
	for _, holder := range holders {
		if !policy.Allows(holder.family, authority) {
			return errors.Wrapf(port.ErrOwnershipDenied, "%s", holder.family)
		}
	}
	return nil
}

// pluginNodeHolder designates a pipeline by its family and key.
type pluginNodeHolder struct{ family, key string }

// pluginNodeHolders lists the pipelines of orgID that place the plugin node:
// one at most, but for the placements two pipelines shared before the
// conflict was refused.
func (tx *ProvisioningService) pluginNodeHolders(ctx context.Context, orgID model.OrgID, placement model.PluginPlacement) ([]pluginNodeHolder, error) {
	var holders []pluginNodeHolder
	vms, err := tx.tx.ListVirtualModels(ctx, orgID)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	for _, vm := range vms {
		if slices.Contains(model.PluginPlacements(vm.Graph()), placement) {
			holders = append(holders, pluginNodeHolder{model.FamilyVirtualModel, string(vm.ID())})
		}
	}
	mws, err := tx.tx.ListMiddlewares(ctx, orgID)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	for _, mw := range mws {
		if slices.Contains(model.PluginPlacements(mw.Graph()), placement) {
			holders = append(holders, pluginNodeHolder{model.FamilyMiddleware, string(mw.ID())})
		}
	}
	return holders, nil
}

// forgetAddedNodeSecrets removes what the secret store already holds for the
// plugin nodes graph adds to previous, the graph it replaces: a node the
// Provisionning API adds starts without secrets. Such secrets belong to no
// pipeline, checkPipeline having refused a node another one places: they
// were left behind by a removal, or written from the UI of the plugin before
// any pipeline placed the node, which no write authority could check.
func (tx *ProvisioningService) forgetAddedNodeSecrets(ctx context.Context, orgID model.OrgID, graph, previous *model.PipelineGraph) error {
	for _, added := range model.AddedPluginPlacements(graph, previous) {
		if err := tx.tx.DeleteAllForNode(ctx, string(orgID), added.Plugin, added.Node); err != nil {
			return errors.WithStack(err)
		}
	}
	return nil
}
