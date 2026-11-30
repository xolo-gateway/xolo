package component

import "github.com/xolo-gateway/xolo/internal/core/model"

// ApplicationStats are the 30-day requests and cost of the applications of
// an organization (#269). Read reports whether the usage could be read.
type ApplicationStats struct {
	Read     bool
	Currency string
	ByApp    map[model.ApplicationID]ApplicationUsage
}

// ApplicationUsage is what one application did over the period, its cost in
// the organization's currency.
type ApplicationUsage struct {
	Requests int64
	Cost     int64
}
