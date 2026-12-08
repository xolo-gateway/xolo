package proxy

import (
	"encoding/json"
	"net/http"
	"net/textproto"
	"strings"
)

// PluginHeaderAllowlist selects the incoming request headers pipeline plugins
// may read (RequestContext.headers_json). Every other header, Authorization
// and Cookie included, stays hidden from them. The zero value allows none.
type PluginHeaderAllowlist struct {
	names []string
}

// NewPluginHeaderAllowlist allows the headers named, in any case: names are
// canonicalized as HTTP does. Blank names are ignored.
func NewPluginHeaderAllowlist(names ...string) PluginHeaderAllowlist {
	allowed := make([]string, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		name = textproto.CanonicalMIMEHeaderKey(name)
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		allowed = append(allowed, name)
	}
	return PluginHeaderAllowlist{names: allowed}
}

// Filter returns the allowed headers present in header, keyed by their
// canonical name, the values of a repeated header joined with ", " as an
// HTTP list. It returns nil when none is.
func (l PluginHeaderAllowlist) Filter(header http.Header) map[string]string {
	if len(l.names) == 0 || len(header) == 0 {
		return nil
	}
	var filtered map[string]string
	for _, name := range l.names {
		values := header.Values(name)
		if len(values) == 0 {
			continue
		}
		if filtered == nil {
			filtered = make(map[string]string, len(l.names))
		}
		filtered[name] = strings.Join(values, ", ")
	}
	return filtered
}

// JSON returns Filter as a JSON object, or "" when no allowed header is
// present.
func (l PluginHeaderAllowlist) JSON(header http.Header) string {
	filtered := l.Filter(header)
	if len(filtered) == 0 {
		return ""
	}
	raw, err := json.Marshal(filtered)
	if err != nil {
		return ""
	}
	return string(raw)
}
