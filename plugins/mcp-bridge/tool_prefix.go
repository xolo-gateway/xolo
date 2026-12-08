package main

import (
	"regexp"
	"strings"

	"github.com/pkg/errors"
)

// toolPrefixSeparator joins the prefix to the server's tool name: a prefix of
// "projet" presents the server tool "recall" as "projet_recall".
const toolPrefixSeparator = "_"

// toolPrefixPattern is what a prefix may hold. Providers only accept tool names
// made of letters, digits, "_" and "-": a prefix outside of it would get every
// tool of the node refused by the model's provider, not by Xolo.
var toolPrefixPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// validateToolPrefix reports a prefix the providers would refuse. An empty
// prefix is valid: the tools keep their server names.
func validateToolPrefix(prefix string) error {
	if prefix == "" || toolPrefixPattern.MatchString(prefix) {
		return nil
	}
	return errors.Errorf("mcp-bridge: invalid tool prefix %q: only letters, digits, '_' and '-' are allowed", prefix)
}

// exposedToolName is the name the model sees for a server tool.
func exposedToolName(prefix, serverName string) string {
	if prefix == "" {
		return serverName
	}
	return prefix + toolPrefixSeparator + serverName
}

// serverToolName is the inverse of exposedToolName: the name of the tool on the
// MCP server, for a name the model called. ok is false when a prefix is
// configured and the name does not carry it, or carries nothing after it: such a
// call names no tool this node exposed, and forwarding it would let the model
// reach a server tool under a name the host never routed to this node.
func serverToolName(prefix, exposedName string) (name string, ok bool) {
	if prefix == "" {
		return exposedName, true
	}
	name, found := strings.CutPrefix(exposedName, prefix+toolPrefixSeparator)
	if !found || name == "" {
		return "", false
	}
	return name, true
}
