package model

import (
	"fmt"
	"slices"
)

// NamedGraph is the graph of a pipeline sharing a secret scope with the one
// being written, named for the error that reports a conflict with it.
type NamedGraph struct {
	Name  string
	Graph *PipelineGraph
}

// PluginPlacementConflict reports a plugin node that another pipeline of the
// same secret scope already places: both would share its secrets, and
// removing the node from either would delete them for the other.
type PluginPlacementConflict struct {
	PluginPlacement
	// Pipeline is the name of the pipeline that already places the node.
	Pipeline string
}

func (c *PluginPlacementConflict) Error() string {
	return fmt.Sprintf("plugin node %q of plugin %q is already used by %q", c.Node, c.Plugin, c.Pipeline)
}

// FindPluginPlacementConflict returns the first plugin node of graph that one
// of others already places, nil when there is none. others must leave out the
// pipeline being written.
func FindPluginPlacementConflict(graph *PipelineGraph, others []NamedGraph) *PluginPlacementConflict {
	return findPluginPlacementConflict(PluginPlacements(graph), others)
}

// AddedPluginPlacements lists the placements of graph that previous, the
// graph it replaces, does not hold.
func AddedPluginPlacements(graph, previous *PipelineGraph) []PluginPlacement {
	held := PluginPlacements(previous)
	var added []PluginPlacement
	for _, p := range PluginPlacements(graph) {
		if !slices.Contains(held, p) {
			added = append(added, p)
		}
	}
	return added
}

// FindAddedPluginPlacementConflict is FindPluginPlacementConflict for the
// plugin nodes graph adds to previous, the graph it replaces. A conflict the
// pipeline already had is left to the operator: refusing it would leave the
// pipeline unsavable, and removing the node prunes the secrets the other
// pipeline still uses.
func FindAddedPluginPlacementConflict(graph, previous *PipelineGraph, others []NamedGraph) *PluginPlacementConflict {
	return findPluginPlacementConflict(AddedPluginPlacements(graph, previous), others)
}

func findPluginPlacementConflict(placements []PluginPlacement, others []NamedGraph) *PluginPlacementConflict {
	if len(placements) == 0 {
		return nil
	}
	for _, other := range others {
		for _, p := range PluginPlacements(other.Graph) {
			if slices.Contains(placements, p) {
				return &PluginPlacementConflict{PluginPlacement: p, Pipeline: other.Name}
			}
		}
	}
	return nil
}

// ReassignConflictingPluginNodes returns graph with a new ID, from newID, for
// every plugin node that one of others already places, and its edges rewritten
// to follow. It is how an imported pipeline gets plugin nodes of its own: a
// bundle carries no secret, so a renamed node only loses the link to secrets
// it never had. The graph is returned as is when nothing conflicts, and a copy
// otherwise. newID must not return an ID of the graph.
func ReassignConflictingPluginNodes(graph *PipelineGraph, others []NamedGraph, newID func() string) *PipelineGraph {
	if graph == nil {
		return nil
	}
	taken := map[PluginPlacement]struct{}{}
	for _, other := range others {
		for _, p := range PluginPlacements(other.Graph) {
			taken[p] = struct{}{}
		}
	}
	renamed := map[string]string{}
	for _, p := range PluginPlacements(graph) {
		if _, ok := taken[p]; ok {
			renamed[p.Node] = newID()
		}
	}
	if len(renamed) == 0 {
		return graph
	}
	out := &PipelineGraph{
		Nodes: slices.Clone(graph.Nodes),
		Edges: slices.Clone(graph.Edges),
	}
	for i, n := range out.Nodes {
		if id, ok := renamed[n.ID]; ok && n.Type == NodeTypePlugin {
			out.Nodes[i].ID = id
		}
	}
	for i, e := range out.Edges {
		if id, ok := renamed[e.Source]; ok {
			out.Edges[i].Source = id
		}
		if id, ok := renamed[e.Target]; ok {
			out.Edges[i].Target = id
		}
	}
	return out
}
