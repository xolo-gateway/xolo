package model

import (
	"time"

	"github.com/rs/xid"
)

type VirtualModelID string

func NewVirtualModelID() VirtualModelID {
	return VirtualModelID(xid.New().String())
}

type VirtualModel interface {
	WithID[VirtualModelID]

	OrgID() OrgID
	Name() string
	Description() string
	// Graph returns the pipeline graph definition for this virtual model.
	// A nil graph means the virtual model has no pipeline configured and
	// cannot be resolved by the pipeline engine.
	Graph() *PipelineGraph
	// CatalogOverrides returns what the operator declared for the model
	// catalogue, or nil when the card is left to derivation.
	CatalogOverrides() *CatalogOverrides
	// Published reports whether the virtual model is listed by the API and
	// may be called by its name. An unpublished one stays reachable from the
	// organization's other virtual models and middlewares. True unless the
	// operator turned it off.
	Published() bool
	CreatedAt() time.Time
	UpdatedAt() time.Time
}

type BaseVirtualModel struct {
	id          VirtualModelID
	orgID       OrgID
	name        string
	description string
	graph       *PipelineGraph
	overrides   *CatalogOverrides
	// unpublished is false for a published model, the default.
	unpublished bool
	createdAt   time.Time
	updatedAt   time.Time
}

func (m *BaseVirtualModel) ID() VirtualModelID                  { return m.id }
func (m *BaseVirtualModel) EntityID() string                    { return string(m.id) }
func (m *BaseVirtualModel) OrgID() OrgID                        { return m.orgID }
func (m *BaseVirtualModel) Name() string                        { return m.name }
func (m *BaseVirtualModel) Description() string                 { return m.description }
func (m *BaseVirtualModel) Graph() *PipelineGraph               { return m.graph }
func (m *BaseVirtualModel) CatalogOverrides() *CatalogOverrides { return m.overrides }
func (m *BaseVirtualModel) Published() bool                     { return !m.unpublished }
func (m *BaseVirtualModel) CreatedAt() time.Time                { return m.createdAt }
func (m *BaseVirtualModel) UpdatedAt() time.Time                { return m.updatedAt }

// SetID replaces the generated ID by one chosen by a provisioning client.
func (m *BaseVirtualModel) SetID(v VirtualModelID) { m.id = v }

func (m *BaseVirtualModel) SetName(v string)                        { m.name = v }
func (m *BaseVirtualModel) SetDescription(v string)                 { m.description = v }
func (m *BaseVirtualModel) SetGraph(v *PipelineGraph)               { m.graph = v }
func (m *BaseVirtualModel) SetCatalogOverrides(v *CatalogOverrides) { m.overrides = v }
func (m *BaseVirtualModel) SetUpdatedAt(v time.Time)                { m.updatedAt = v }
func (m *BaseVirtualModel) SetPublished(v bool)                     { m.unpublished = !v }

var (
	_ VirtualModel   = &BaseVirtualModel{}
	_ PipelineEntity = &BaseVirtualModel{}
)

func NewVirtualModel(orgID OrgID, name, description string) *BaseVirtualModel {
	now := time.Now()
	return &BaseVirtualModel{
		id:          NewVirtualModelID(),
		orgID:       orgID,
		name:        name,
		description: description,
		createdAt:   now,
		updatedAt:   now,
	}
}
