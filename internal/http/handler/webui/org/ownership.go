package org

import "github.com/xolo-gateway/xolo/internal/core/model"

// SetOwnership gives the handler the write authority of each family
// (XOLO_OWNERSHIP): a form leaves the fields of a family reserved to the
// control plane read-only, and does not write them.
func (h *Handler) SetOwnership(policy model.OwnershipPolicy) {
	h.ownership = policy
}

// writesLocally reports whether the web UI may write family.
func (h *Handler) writesLocally(family string) bool {
	return h.ownership.Allows(family, model.OwnerLocal)
}
