package service

import (
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/pipelinecheck"
)

// ValidatePipelineGraph checks what every saved graph holds, drafts included
// (see pipelinecheck.ValidateStructure). The web UI and the provisioning API
// both go through it.
func ValidatePipelineGraph(graph *model.PipelineGraph) error {
	return pipelinecheck.ValidateStructure(graph)
}

// ValidatePipelineNode checks the type and configuration of one node.
func ValidatePipelineNode(node model.PipelineNode) error {
	return pipelinecheck.ValidateNode(node)
}
