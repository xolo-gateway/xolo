package model

// CatalogOrigin is the entry of the open model catalog a model was imported
// from, and the values that entry gave it: following the catalog compares
// them with a newer release and with the model, so that a value the catalog
// changes is taken while a value the operator changed is kept.
type CatalogOrigin struct {
	// Provider is the catalog provider, Model the provider model ID of its
	// offering.
	Provider string `json:"provider"`
	Model    string `json:"model"`
	// Version is the catalog release Catalog and Applied come from.
	Version string `json:"version"`
	// Currency is the currency of Catalog's prices, the catalog provider's.
	Currency string `json:"currency"`
	// Catalog is the offering as the release gave it, adjusted to the
	// provider's endpoint, before any currency conversion: it tells whether
	// a newer release changed a value.
	Catalog ProviderBundleModel `json:"catalog"`
	// Applied is the catalog's value of each field in the provider's
	// currency, as it was last offered to the model: a model that still
	// holds it was not changed by the operator.
	Applied ProviderBundleModel `json:"applied"`
	// Estimated names the model form fields whose catalog value is an
	// estimate rather than a published or measured figure.
	Estimated []string `json:"estimated,omitempty"`
	// Held are the throughput bounds following the catalog held back, as
	// taking them would have crossed the other bound, which the operator
	// changed: each with the value the model held then. A model that still
	// holds it was not changed by the operator, and the catalog's value,
	// in Applied, is tried again on the next release.
	Held map[string]float64 `json:"held,omitempty"`
	// Gone, when set, records that the releases since Gone.Since no longer
	// list the offering while they still have the provider.
	Gone *CatalogOfferingGone `json:"gone,omitempty"`
}

// CatalogOfferingGone is the absence of a model's offering from the catalog
// releases, as following the catalog counts it: the model is disabled at the
// first release without it, and removed once enough consecutive releases
// confirm it is gone.
type CatalogOfferingGone struct {
	// Since is the first release without the offering, Last the last one
	// counted: following the same release again counts nothing more.
	Since string `json:"since"`
	Last  string `json:"last"`
	// Releases counts the consecutive releases without the offering.
	Releases int `json:"releases"`
	// Disabled is set when following the catalog disabled the model: only
	// then does the offering's return enable it again.
	Disabled bool `json:"disabled,omitempty"`
	// Referenced lists what still referenced the model when it was due for
	// removal, which keeps it.
	Referenced []string `json:"referenced,omitempty"`
}

// CatalogTrackedModel is a model with a catalog origin, as following the
// catalog lists them across organizations.
type CatalogTrackedModel struct {
	ModelID    LLMModelID
	OrgID      OrgID
	ProviderID ProviderID
	Origin     CatalogOrigin
}
