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

// CapabilitiesIndex is the capabilities the catalog declares for the models
// a provider calls, resolved for that provider with Lookup's precedence. It
// exists for the callers that resolve many models of one provider at once:
// looking each of them up with Lookup walks the providers and their offerings
// for every call, while building the index reads the catalog once. A model
// the catalog does not know, or declares without capabilities, is absent from
// the map, so that a single lookup answers both.
type CapabilitiesIndex map[string]model.ModelCapabilities

// CapabilitiesIndex builds the capabilities the catalog declares for the
// models a provider at baseURL and of type providerType calls, preferring as
// Lookup does the offering that provider reaches, then one of a provider of
// its type, then any offering, and falling back on the model of that ID when
// no offering matches. It returns an empty index when the catalog is nil.
func (c *Catalog) CapabilitiesIndex(baseURL, providerType string) CapabilitiesIndex {
	index := make(CapabilitiesIndex)
	if c == nil {
		return index
	}
	byModel := make(map[string]model.ModelCapabilities, len(c.Models))
	for i := range c.Models {
		if caps := capabilitiesOf(c.Models[i].Capabilities); caps != (model.ModelCapabilities{}) {
			byModel[c.Models[i].ID] = caps
		}
	}

	// An offering shadows the model of the same ID, as in Lookup: once a
	// provider serves the ID, the model of that ID is not what is served.
	scored := make(map[string]int)
	for i := range c.Providers {
		p := &c.Providers[i]
		seen := make(map[string]bool, len(p.Offerings))
		for j := range p.Offerings {
			o := &p.Offerings[j]
			// As Lookup, a provider answers with its first offering of the ID.
			if seen[o.ModelID] {
				continue
			}
			seen[o.ModelID] = true
			score := 0
			if p.ServesAt(o, baseURL) {
				score = 2
			} else if providerType != "" && p.Xolo.Type == providerType {
				score = 1
			}
			// A higher score replaces the previous offering; an equal one
			// keeps it, as Lookup keeps the first provider that scored it.
			if best, ok := scored[o.ModelID]; ok && score <= best {
				continue
			}
			scored[o.ModelID] = score
			if caps, ok := byModel[o.Model]; ok {
				index[o.ModelID] = caps
			} else {
				delete(index, o.ModelID)
			}
		}
	}
	for id, caps := range byModel {
		if _, ok := scored[id]; !ok {
			index[id] = caps
		}
	}
	return index
}

// Capabilities returns the capabilities the index declares for modelID, or
// the zero value when the catalog does not know it or declares none.
func (i CapabilitiesIndex) Capabilities(modelID string) model.ModelCapabilities {
	return i[modelID]
}

// capabilitiesOf converts the capabilities of a catalog model, leaving the
// zero value for a model that declares none.
func capabilitiesOf(caps *Capabilities) model.ModelCapabilities {
	if caps == nil {
		return model.ModelCapabilities{}
	}
	return model.ModelCapabilities{Tools: caps.Tools, Vision: caps.Vision, Reasoning: caps.Reasoning, Audio: caps.Audio}
}
