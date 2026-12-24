package url

import (
	"net/url"
	"testing"
)

func mustParse(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u
}

func TestMutateUnderPutsThePathUnderTheBasePath(t *testing.T) {
	for _, tc := range []struct {
		base  string
		funcs []MutationFunc
		want  string
	}{
		{"https://host/xolo", []MutationFunc{WithPath("/assets/favicon.png")}, "https://host/xolo/assets/favicon.png"},
		{"https://host/xolo/", []MutationFunc{WithPath("/orgs/", "acme", "/usage")}, "https://host/xolo/orgs/acme/usage"},
		{"https://host/xolo", []MutationFunc{WithPath("/admin/")}, "https://host/xolo/admin/"},
		{"https://host/xolo", []MutationFunc{WithPath("admin")}, "https://host/xolo/admin"},
		{"https://host/xolo", nil, "https://host/xolo"},
		{"https://host/xolo", []MutationFunc{WithValues("view", "all")}, "https://host/xolo?view=all"},
		{"https://host", []MutationFunc{WithPath("/usage")}, "https://host/usage"},
		{"/", []MutationFunc{WithPath("/usage")}, "/usage"},
		{"/xolo", []MutationFunc{WithPath("/usage"), WithValues("a", "b")}, "/xolo/usage?a=b"},
	} {
		if got := MutateUnder(mustParse(t, tc.base), tc.funcs...).String(); got != tc.want {
			t.Errorf("MutateUnder(%q) = %q, want %q", tc.base, got, tc.want)
		}
	}
}

func TestMutateUnderLeavesTheBaseUntouched(t *testing.T) {
	base := mustParse(t, "https://host/xolo")
	MutateUnder(base, WithPath("/usage"))
	if base.String() != "https://host/xolo" {
		t.Errorf("base = %q, want it unchanged", base.String())
	}
}

func TestPathUnderKeepsARelativeURLRelative(t *testing.T) {
	got := PathUnder(mustParse(t, "https://host/xolo"), mustParse(t, "/orgs/acme/models?sort=name")).String()
	if want := "/xolo/orgs/acme/models?sort=name"; got != want {
		t.Errorf("PathUnder = %q, want %q", got, want)
	}
}

func TestLocal(t *testing.T) {
	for _, tc := range []struct {
		base, ref, want string
	}{
		{"https://host/xolo", "/orgs/acme/admin/invites?success=created&new_url=x", "https://host/xolo/orgs/acme/admin/invites?success=created&new_url=x"},
		{"https://host/xolo", "/usage#top", "https://host/xolo/usage#top"},
		{"https://host/xolo", "/", "https://host/xolo/"},
		{"https://host", "/usage", "https://host/usage"},
		{"/", "/usage", "/usage"},
		{"/xolo", "/usage", "/xolo/usage"},
		{"https://host/xolo", "/orgs/a%2Fb/usage", "https://host/xolo/orgs/a%2Fb/usage"},
		// Not a path of this server: left as is.
		{"https://host/xolo", "https://provider/logout", "https://provider/logout"},
		{"https://host/xolo", "//evil.example/x", "//evil.example/x"},
		{"https://host/xolo", `/\evil.example`, `/\evil.example`},
		{"https://host/xolo", "usage", "usage"},
		{"https://host/xolo", "", ""},
	} {
		if got := Local(mustParse(t, tc.base), tc.ref); got != tc.want {
			t.Errorf("Local(%q, %q) = %q, want %q", tc.base, tc.ref, got, tc.want)
		}
	}
}
