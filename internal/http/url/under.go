package url

import (
	"net/url"
	"strings"
)

// MutateUnder is Mutate for a URL the browser follows to reach the server:
// the path WithPath sets goes under the path of base instead of replacing it.
// A reverse proxy may serve Xolo under that path and strip it before Xolo sees
// the request (XOLO_HTTP_BASE_URL), so every link must carry it.
func MutateUnder(base *url.URL, funcs ...MutationFunc) *url.URL {
	mutated := clone(base)
	mutated.Path, mutated.RawPath = "", ""
	applyURLMutations(mutated, funcs)
	putUnder(mutated, base)
	return mutated
}

// PathUnder returns a copy of u with its path put under the path of base. u
// keeps its own scheme and host, or their absence: the URL of the current
// request stays relative.
func PathUnder(base *url.URL, u *url.URL) *url.URL {
	moved := clone(u)
	putUnder(moved, base)
	return moved
}

// Local is the URL the browser follows for ref, a path the server handles
// with an optional query and fragment, such as "/orgs/acme/usage?view=all".
// Anything else, an absolute URL, "//host" or a relative path, is returned
// unchanged: it is not a path of this server.
func Local(base *url.URL, ref string) string {
	if !strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, "//") || strings.HasPrefix(ref, `/\`) {
		return ref
	}
	parsed, err := url.Parse(ref)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" {
		return ref
	}
	return MutateUnder(base, func(u *url.URL) {
		u.Path, u.RawPath = parsed.Path, parsed.RawPath
		u.RawQuery = parsed.RawQuery
		u.Fragment, u.RawFragment = parsed.Fragment, parsed.RawFragment
	}).String()
}

// putUnder prefixes the path of u with the path of base. An empty path is the
// path of base itself.
func putUnder(u *url.URL, base *url.URL) {
	if u.Path == "" {
		u.Path, u.RawPath = base.Path, base.RawPath
		return
	}
	if !strings.HasPrefix(u.Path, "/") {
		u.Path = "/" + u.Path
		if u.RawPath != "" {
			u.RawPath = "/" + u.RawPath
		}
	}
	if u.RawPath != "" {
		u.RawPath = strings.TrimSuffix(base.EscapedPath(), "/") + u.RawPath
	}
	u.Path = strings.TrimSuffix(base.Path, "/") + u.Path
}
