package port

import (
	"context"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// ThroughputCheckStore keeps the LLM models whose throughput the operator is
// asked to check: the models saved with a single throughput before its
// meaning changed (#336), which the schema migration marked once. A model
// leaves the list when the operator saves it, or when its throughputs change.
type ThroughputCheckStore interface {
	// ListThroughputChecks lists the models of the organization the operator
	// is asked to check.
	ListThroughputChecks(ctx context.Context, orgID model.OrgID) ([]model.LLMModelID, error)
	// ClearThroughputCheck takes the model id off the list. It does nothing
	// when the model is not on it, or does not exist.
	ClearThroughputCheck(ctx context.Context, id model.LLMModelID) error
}
