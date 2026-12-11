package component

import (
	"github.com/xolo-gateway/xolo/internal/core/model"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
)

type PersonalModelsPageVModel struct {
	common.AppLayoutVModel
	VirtualModels []model.PersonalVirtualModel
	// SharedPluginNodes are the plugin nodes several of the member's
	// personal virtual models place (#303).
	SharedPluginNodes []model.SharedPluginPlacement
	// Selected is the model whose pipeline the right pane previews. It is the
	// first of the list unless `?vm=` names another, exactly as on the
	// organisation screen.
	Selected model.PersonalVirtualModel
	// SelectedStats is what the selected model's pipeline did over 30 days,
	// across the organizations of its author.
	SelectedStats common.PipelineStats
	BaseURL       string
	Success       string
	Error         string
}

type PersonalModelFormVModel struct {
	common.AppLayoutVModel
	VirtualModel model.PersonalVirtualModel
	IsNew        bool
	Name         string
	Description  string
	Error        string
	// Teams are the user's teams; TeamID the one the model charges.
	Teams  []TeamOption
	TeamID model.TeamID
}

type PersonalModelEditorVModel struct {
	common.AppLayoutVModel
	VM      model.PersonalVirtualModel
	APIBase string
	// Overlay is the JSON of a request laid over the graph, read-only (see
	// common.PipelineOverlay), empty for the editor itself; OverlayBack is
	// where its banner leads back to.
	Overlay     string
	OverlayBack string
}

// TeamOption is a team the user belongs to, offered when binding a token or a
// personal virtual model to a team.
type TeamOption struct {
	OrgID    model.OrgID
	OrgName  string
	TeamID   model.TeamID
	TeamName string
	Slug     string
}

// Label names the option with its organization.
func (o TeamOption) Label() string {
	return o.OrgName + " · " + o.TeamName
}
