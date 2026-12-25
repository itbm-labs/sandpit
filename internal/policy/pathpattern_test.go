package policy

import (
	"context"
	"strings"
	"testing"
)

func TestPathPattern(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"/", "/"},
		{"/repos/a/b", "/repos/a/b"},
		{"/repos/a/b/", "/repos/a/b"},
		{"/a/../b", "/b"},
		{"/@scope/pkg", "/@scope/pkg"},
		{"/a%20b/c", "/*/c"},
		{"/@scope%2fpkg", "/**"},
		{"/a'b/$(id)/c", "/*/*/c"},
		{"/a\\b", "/**"},
		{"/" + strings.Repeat("x", 500), "/**"},
		{"*", ""},
		{"", "/"},
		{"/x?token=1", "/x"},
	} {
		if got := PathPattern(tc.path); got != tc.want {
			t.Errorf("PathPattern(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}

// FuzzPathPattern checks that a rule with the pattern allows the path, and
// that the pattern is safe in a shell command with single quotes.
func FuzzPathPattern(f *testing.F) {
	for _, s := range []string{"/", "/a/b", "/a%2fb", "/a\\b", "/%", "/a//b", "/..", "/a/*/b", "/\x00", "/a%5cb%2f..", "//x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, path string) {
		p := PathPattern(path)
		if p == "" {
			return
		}
		if strings.Trim(p, plainPathChars+"/*") != "" || len(p) > maxPathPattern {
			t.Fatalf("PathPattern(%q) = %q", path, p)
		}
		e := newTestEngine(t, "default: deny-all\nrules:\n  - allow: network\n    hosts: [\"x.example\"]\n  - allow: http\n    hosts: [\"x.example\"]\n    paths: [\""+p+"\"]\n", Options{})
		d := e.Decide(context.Background(), Request{Host: "x.example", Port: 443, Method: "GET", Path: path, Phase: PhaseHTTP})
		if d.Action != Allow {
			t.Fatalf("the pattern %q does not allow the path %q: %+v", p, path, d)
		}
	})
}
