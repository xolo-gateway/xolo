package model

// TenantSettings holds the options a platform administrator sets for a
// tenant. The zero value is the default of every option.
type TenantSettings struct {
	// VirtualModelsOnly takes every LLM model of the tenant off the API,
	// whatever its own publication: only virtual models are listed and
	// callable by their name. Virtual models and middlewares keep using the
	// LLM models.
	VirtualModelsOnly bool
}

// LLMModelPublished reports whether m is on the API under these settings.
func (s TenantSettings) LLMModelPublished(m LLMModel) bool {
	return m.Published() && !s.VirtualModelsOnly
}
