package port

import (
	"context"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// ResponseCountStore keeps the hourly counts of the statuses the proxy API
// answered (#274).
type ResponseCountStore interface {
	// AddResponseCounts adds counts to their hours. The counts of a tenant
	// being deleted are dropped.
	AddResponseCounts(ctx context.Context, counts []model.ResponseCount) error
	// QueryResponseCounts sums the counts of a tenant by status since the
	// hour holding since.
	QueryResponseCounts(ctx context.Context, tenantID model.TenantID, since time.Time) (map[int]int64, error)
	// PurgeResponseCounts deletes the hours before before.
	PurgeResponseCounts(ctx context.Context, before time.Time) error
}
