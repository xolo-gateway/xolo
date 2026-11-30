package model

import "time"

// ResponseCount is how many requests of the proxy API a tenant's gateway
// answered with one HTTP status over one hour (#274), whatever refused them:
// authentication, rate limit, quota, a pipeline, a provider — or none, the
// request succeeded.
type ResponseCount struct {
	TenantID TenantID
	// Hour is the start of the hour, in UTC.
	Hour   time.Time
	Status int
	Count  int64
}
