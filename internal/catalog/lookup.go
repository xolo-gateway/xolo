package catalog

import "github.com/xolo-gateway/xolo/internal/core/model"

// Prefill is what the catalog knows about one model, for the model form.
// Prices are per million tokens in Currency; they are zero when no provider
// of the catalog serves the model.
type Prefill struct {
	Model    *Model
	Offering *Offering
	Provider *Provider
	Currency string
}

// Lookup finds what the catalog knows about the model a provider calls
// realModel. It prefers the offering a provider at baseURL reaches, at its
// catalog provider's endpoint or its own, then the
// offering of any provider of type providerType, then any offering, and
// falls back on the model of that ID with no prices. It returns false when
// the catalog knows nothing about it.
func (c *Catalog) Lookup(realModel, baseURL, providerType string) (Prefill, bool) {
	var best Prefill
	score := -1
	for i := range c.Providers {
		p := &c.Providers[i]
		o := p.Offering(realModel)
		if o == nil {
			continue
		}
		s := 0
		if p.ServesAt(o, baseURL) {
			s = 2
		} else if providerType != "" && p.Xolo.Type == providerType {
			s = 1
		}
		if s > score {
			best, score = Prefill{Model: c.Model(o.Model), Offering: o, Provider: p, Currency: p.Currency}, s
		}
	}
	if score >= 0 {
		return best, true
	}
	if m := c.Model(realModel); m != nil {
		return Prefill{Model: m}, true
	}
	return Prefill{}, false
}

// CapabilitiesIndex is the capabilities the catalog declares for each model
// it knows, by model ID and by the ID a provider calls its offering. It exists
// for the callers that resolve many models of one provider at once: looking
// each of them up with Lookup walks the providers and their offerings for
// every call, while building the index reads the catalog once. A model the
// catalog knows without capabilities is absent from the map, as one it does
// not know, so that a single lookup answers both.
type CapabilitiesIndex map[string]model.ModelCapabilities

// CapabilitiesIndex builds the capabilities of every model of the catalog. It
// returns nil when the catalog is nil.
func (c *Catalog) CapabilitiesIndex() CapabilitiesIndex {
	if c == nil {
		return nil
	}
	byModel := make(map[string]model.ModelCapabilities, len(c.Models))
	for i := range c.Models {
		caps := c.Models[i].Capabilities
		if caps == nil || (!caps.Tools && !caps.Vision && !caps.Reasoning && !caps.Audio) {
			continue
		}
		byModel[c.Models[i].ID] = model.ModelCapabilities{Tools: caps.Tools, Vision: caps.Vision, Reasoning: caps.Reasoning, Audio: caps.Audio}
	}
	index := make(CapabilitiesIndex, len(byModel))
	for id, caps := range byModel {
		index[id] = caps
	}
	// A provider calls its offering by its own model ID, which may differ from
	// the catalog's (zai-glm-5-3 for glm-5.3): the index answers to both, as
	// Lookup does.
	for i := range c.Providers {
		for j := range c.Providers[i].Offerings {
			o := &c.Providers[i].Offerings[j]
			if caps, ok := byModel[o.Model]; ok {
				index[o.ModelID] = caps
			}
		}
	}
	return index
}

// Capabilities returns the capabilities the index declares for modelID, or
// the zero value when the catalog does not know it or declares none.
func (i CapabilitiesIndex) Capabilities(modelID string) model.ModelCapabilities {
	return i[modelID]
}
