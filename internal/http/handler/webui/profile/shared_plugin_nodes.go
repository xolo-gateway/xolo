package profile

import "github.com/xolo-gateway/xolo/internal/core/model"

// sharedPersonalPluginNodes reports the plugin nodes several of the member's
// personal virtual models place, their secrets being stored per member
// (#303).
func sharedPersonalPluginNodes(vms []model.PersonalVirtualModel) []model.SharedPluginPlacement {
	graphs := make([]model.NamedGraph, 0, len(vms))
	for _, vm := range vms {
		graphs = append(graphs, model.NamedGraph{Name: vm.Name(), Graph: vm.Graph()})
	}
	return model.SharedPluginPlacements(graphs)
}
