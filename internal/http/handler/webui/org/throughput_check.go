package org

import (
	"context"
	"log/slog"

	"github.com/bornholm/go-x/slogx"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/org/component"
)

// throughputCheckSet returns the models of the organization whose throughput
// the operator is asked to check. Only a member who can save the models is
// asked: a reader gets none. A failed read shows none: the request is a
// reminder, the pages work without it.
func (h *Handler) throughputCheckSet(ctx context.Context, orgID model.OrgID) map[model.LLMModelID]bool {
	if h.throughputChecks == nil || !common.HasPermission(ctx, orgID, rbac.PermProvidersWrite) {
		return nil
	}
	ids, err := h.throughputChecks.ListThroughputChecks(ctx, orgID)
	if err != nil {
		slog.WarnContext(ctx, "could not list the models whose throughput is to check", slogx.Error(err))
		return nil
	}
	checks := make(map[model.LLMModelID]bool, len(ids))
	for _, id := range ids {
		checks[id] = true
	}
	return checks
}

// withThroughputCheck asks, on the form of a model saved with a single
// throughput before its meaning changed, to check it.
func (h *Handler) withThroughputCheck(ctx context.Context, vmodel *component.ModelFormVModel) {
	if vmodel.Model == nil || vmodel.IsNew {
		return
	}
	vmodel.ThroughputCheck = h.throughputCheckSet(ctx, vmodel.Model.OrgID())[vmodel.Model.ID()]
}

// clearThroughputCheck records that the operator saved the model's form, and
// so confirmed its throughputs. A failure leaves the request in place.
func (h *Handler) clearThroughputCheck(ctx context.Context, id model.LLMModelID) {
	if h.throughputChecks == nil {
		return
	}
	if err := h.throughputChecks.ClearThroughputCheck(ctx, id); err != nil {
		slog.WarnContext(ctx, "could not clear the throughput check of a model", slogx.Error(err))
	}
}
