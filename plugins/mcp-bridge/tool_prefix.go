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

// maxToolNameLength is the longest tool name OpenAI, among other providers,
// accepts: a longer one fails the whole completion request.
const maxToolNameLength = 64

// maxToolPrefixLength bounds the prefix so that, with its separator, it leaves
// half of a tool name to the server's own name.
const maxToolPrefixLength = maxToolNameLength/2 - len(toolPrefixSeparator)

// validateToolPrefix reports a prefix the providers would refuse, or one too
// long to leave room for the server's tool names. An empty prefix is valid:
// the tools keep their server names.
func validateToolPrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	if !toolPrefixPattern.MatchString(prefix) {
		return errors.Errorf("mcp-bridge: invalid tool prefix %q: only letters, digits, '_' and '-' are allowed", prefix)
	}
	if len(prefix) > maxToolPrefixLength {
		return errors.Errorf("mcp-bridge: invalid tool prefix %q: at most %d characters are allowed", prefix, maxToolPrefixLength)
	}
	return nil
}

// exposableToolName reports whether the name the model would see for a server
// tool fits the providers' limit. Only the prefix is checked against it: a
// server name already too long is the server's, and is left to the provider.
func exposableToolName(prefix, serverName string) bool {
	return prefix == "" || len(serverName) > maxToolNameLength || len(exposedToolName(prefix, serverName)) <= maxToolNameLength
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
