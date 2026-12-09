package main

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/pkg/errors"
	"github.com/xolo-gateway/xolo/pkg/pluginsdk"
	proto "github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
	"golang.org/x/text/unicode/norm"
)

// errNotApplicable reports a request for which the endpoint has a variable with
// no value: the node then offers nothing and never contacts a server, since
// there is no destination to send the request to.
var errNotApplicable = errors.New("mcp-bridge: the endpoint has no value for this request")

// endpointPlaceholder matches a "{{variable|filter}}" placeholder of the
// endpoint, spaces allowed inside the braces.
var endpointPlaceholder = regexp.MustCompile(`\{\{([^{}]*)\}\}`)

// headerNamePattern is an HTTP header name (an RFC 9110 token), without "|",
// which separates the filters.
var headerNamePattern = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`~-]+$")

const headerVariablePrefix = "header:"

// endpointPart is one piece of a parsed endpoint: literal text, or a variable
// with the filters applied to its value.
type endpointPart struct {
	literal  string
	variable string
	header   string
	filters  []string
}

// endpointTemplate is a configured endpoint, its placeholders parsed once.
type endpointTemplate struct {
	parts []endpointPart
}

// parseEndpointTemplate parses the endpoint of the node. An unknown variable or
// filter, or a brace left unpaired, is a configuration error: guessing what the
// administrator meant would send requests to a server nobody configured.
func parseEndpointTemplate(raw string) (*endpointTemplate, error) {
	tpl := &endpointTemplate{}
	last := 0
	for _, loc := range endpointPlaceholder.FindAllStringSubmatchIndex(raw, -1) {
		if err := tpl.addLiteral(raw[last:loc[0]]); err != nil {
			return nil, err
		}
		part, err := parsePlaceholder(raw[loc[2]:loc[3]])
		if err != nil {
			return nil, err
		}
		tpl.parts = append(tpl.parts, part)
		last = loc[1]
	}
	if err := tpl.addLiteral(raw[last:]); err != nil {
		return nil, err
	}
	if err := checkFixedAuthority(raw); err != nil {
		return nil, err
	}
	return tpl, nil
}

// checkFixedAuthority refuses a variable placed before the path of the
// endpoint. The scheme, host and port are the server the administrator chose:
// a value of the request, a header sent by the client above all, must never
// pick another one, which would receive the node's credentials or start an
// OAuth discovery. A variable may only choose a path (or query) on that server;
// whether the caller may reach it is then the MCP server's decision.
func checkFixedAuthority(raw string) error {
	loc := endpointPlaceholder.FindStringIndex(raw)
	if loc == nil {
		return nil
	}
	fixed := raw[:loc[0]]
	_, rest, found := strings.Cut(fixed, "://")
	end := strings.IndexAny(rest, "/?")
	if !found || end < 0 {
		return errors.New("mcp-bridge: endpoint variables are only allowed after the server address, in the path or the query (e.g. https://mcp.example.com/{{org_id}}): the scheme, host and port must be written in full")
	}
	u, err := url.Parse(fixed[:len(fixed)-len(rest)+end])
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.Errorf("mcp-bridge: endpoint %q does not start with an http(s) server address", fixed)
	}
	return nil
}

func (t *endpointTemplate) addLiteral(s string) error {
	// Any brace left outside a placeholder is a typo: a URL has no use for an
	// unencoded one, and "{{user_id}}}" would otherwise resolve to ".../user-1}".
	if strings.ContainsAny(s, "{}") {
		return errors.Errorf("mcp-bridge: unpaired brace in endpoint near %q", s)
	}
	if s != "" {
		t.parts = append(t.parts, endpointPart{literal: s})
	}
	return nil
}

func parsePlaceholder(inner string) (endpointPart, error) {
	fields := strings.Split(inner, "|")
	part := endpointPart{variable: strings.TrimSpace(fields[0])}
	switch {
	case part.variable == "user_id", part.variable == "org_id", part.variable == "team_slug", part.variable == "session_id":
	case strings.HasPrefix(part.variable, headerVariablePrefix):
		part.header = strings.TrimSpace(strings.TrimPrefix(part.variable, headerVariablePrefix))
		if !headerNamePattern.MatchString(part.header) {
			return endpointPart{}, errors.Errorf("mcp-bridge: invalid header name in endpoint variable %q", part.variable)
		}
	default:
		return endpointPart{}, errors.Errorf("mcp-bridge: unknown endpoint variable %q", part.variable)
	}
	for _, f := range fields[1:] {
		f = strings.TrimSpace(f)
		if f != "slug" {
			return endpointPart{}, errors.Errorf("mcp-bridge: unknown endpoint filter %q", f)
		}
		part.filters = append(part.filters, f)
	}
	return part, nil
}

// resolve builds the endpoint of one request. When a variable has no value for
// it, a header the client did not send or the instance does not expose to
// plugins included, endpoint is empty and missing names that variable, as
// written in the template: the node is then not applicable.
//
// Each value is escaped by escapeValue, so a value cannot add a path segment, a
// query parameter or a fragment of its own, wherever the administrator placed
// the variable: "a/b" stays one segment, "a&admin=1" one parameter value.
func (t *endpointTemplate) resolve(reqCtx *proto.RequestContext) (endpoint, missing string) {
	var b strings.Builder
	for _, part := range t.parts {
		if part.variable == "" {
			b.WriteString(part.literal)
			continue
		}
		value := variableValue(reqCtx, part)
		for range part.filters {
			value = slugify(value)
		}
		if value == "" {
			return "", part.placeholder()
		}
		b.WriteString(escapeValue(value))
	}
	return b.String(), ""
}

// placeholder writes the variable back the way the template names it, filters
// included, so a log points at the exact placeholder that had no value.
func (p endpointPart) placeholder() string {
	return "{{" + strings.Join(append([]string{p.variable}, p.filters...), "|") + "}}"
}

// escapeValue percent-encodes every byte but the RFC 3986 unreserved characters
// (letters, digits, "-", ".", "_", "~").
//
// url.PathEscape is not enough: it leaves "&", "=", "+", ":" and "@" alone, which
// are harmless in a path segment but let a client-supplied value add query
// parameters when the variable sits in the query string
// ("?project={{header:X-Xolo-Project}}" with "a&admin=1"). What is left is
// literal data in a path and in a query alike.
func escapeValue(value string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0F])
	}
	return b.String()
}

// checkResolvedEndpoint refuses an endpoint that is no HTTP URL once resolved:
// a Streamable HTTP server is always reached over HTTP(S).
func checkResolvedEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil {
		return errors.Wrap(err, "mcp-bridge: invalid endpoint")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.Errorf("mcp-bridge: endpoint %q is not an http(s) URL", endpoint)
	}
	return nil
}

func variableValue(reqCtx *proto.RequestContext, part endpointPart) string {
	switch part.variable {
	case "user_id":
		return reqCtx.GetUserId()
	case "org_id":
		return reqCtx.GetOrgId()
	case "team_slug":
		return reqCtx.GetTeamSlug()
	case "session_id":
		return reqCtx.GetSessionId()
	}
	value, _ := pluginsdk.RequestHeader(reqCtx, part.header)
	return strings.TrimSpace(value)
}

// slugify lowers a value to letters, digits and single dashes, accents
// dropped: "Mon-Orga/Mon-Projet" becomes "mon-orga-mon-projet".
//
// model.Slugify is not reused: it truncates to a DNS label, and two long values
// sharing their first 63 characters would then select the same destination.
func slugify(value string) string {
	var b strings.Builder
	dash := false
	for _, r := range norm.NFKD.String(strings.ToLower(value)) {
		switch {
		case unicode.Is(unicode.Mn, r):
			continue
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		default:
			dash = true
		}
	}
	return b.String()
}
