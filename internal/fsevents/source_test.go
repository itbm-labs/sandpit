package fsevents

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// absPath makes the slash path p absolute on this OS: C:\w for /w on Windows.
func absPath(p string) string {
	if runtime.GOOS == "windows" {
		return "C:" + filepath.FromSlash(p)
	}
	return p
}

func TestCheckOptions(t *testing.T) {
	w := absPath("/w")
	bad := []Options{
		{},
		{Roots: []Root{{Path: "rel/path"}}},
		{Roots: []Root{{Path: w, Exclude: []string{""}}}},
		{Roots: []Root{{Path: w, Exclude: []string{"."}}}},
		{Roots: []Root{{Path: w, Exclude: []string{"../x"}}}},
		{Roots: []Root{{Path: w, Exclude: []string{"/abs"}}}},
		{Roots: []Root{{Path: w, Exclude: []string{"a/../.."}}}},
		{Roots: []Root{{Path: w}}, MaxWatches: -1},
		{Roots: make([]Root, MaxRoots+1)},
	}
	for i, o := range bad {
		if _, _, err := checkOptions(o, 0); err == nil {
			t.Errorf("options %d: no error", i)
		}
	}

	roots, limit, err := checkOptions(Options{Roots: []Root{
		{Path: absPath("/w/"), Exclude: []string{"node_modules", "a/./b/", `x\y`}},
		{Path: absPath("/src/app/.git")},
	}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if limit != DefaultMaxWatches {
		t.Errorf("limit %d, want %d", limit, DefaultMaxWatches)
	}
	if roots[0].path != w || !roots[0].exclude["node_modules"] || !roots[0].exclude["a/b"] || roots[0].gitDir {
		t.Errorf("root 0: %+v", roots[0])
	}
	if !roots[1].gitDir {
		t.Errorf("root 1 is a Git directory: %+v", roots[1])
	}

	for _, c := range []struct{ max, host, want int }{
		{0, 0, DefaultMaxWatches},
		{100, 0, 100},
		{100, 1000, 100},
		{100, 200, 50},
		{0, 128412, 32103},
		{10, 3, 1},
	} {
		_, got, err := checkOptions(Options{Roots: []Root{{Path: w}}, MaxWatches: c.max}, c.host)
		if err != nil || got != c.want {
			t.Errorf("max %d, host %d: limit %d (%v), want %d", c.max, c.host, got, err, c.want)
		}
	}
}

func TestSkipDir(t *testing.T) {
	r := rootSpec{exclude: map[string]bool{"node_modules": true, "a/b": true}}
	for p, want := range map[string]bool{
		"":                       false,
		"node_modules":           true,
		"node_modules/x":         true,
		"node_modules2":          false,
		"a":                      false,
		"a/b":                    true,
		"a/b/c":                  true,
		"a/bc":                   false,
		".git":                   false,
		".git/objects":           true,
		".git/modules/m/objects": true,
		".git/objects2":          false,
		"src/objects":            false,
		"objects":                false,
		"sub/.git/objects":       true,
	} {
		if got := r.skipDir(p); got != want {
			t.Errorf("skipDir(%q) = %v, want %v", p, got, want)
		}
	}
	g := rootSpec{gitDir: true}
	if !g.skipDir("objects") || g.skipDir("refs") {
		t.Error("the objects folder of a Git directory root")
	}
}

func TestChildPath(t *testing.T) {
	for _, c := range []struct {
		rel, name, want string
		ok              bool
	}{
		{"", "a", "a", true},
		{"a/b", "c.go", "a/b/c.go", true},
		{"a", "\xff", "", false},
		{"a", "x/y", "", false},
		{"a", "x\x00", "", false},
		{"a", "..", "", false},
		{"", "", "", false},
		{"", strings.Repeat("n", guestproto.MaxFSPath), strings.Repeat("n", guestproto.MaxFSPath), true},
		{"a", strings.Repeat("n", guestproto.MaxFSPath-1), "", false},
	} {
		got, ok := childPath(c.rel, c.name)
		if got != c.want || ok != c.ok {
			t.Errorf("childPath(%q, %.10q) = %.10q, %v", c.rel, c.name, got, ok)
		}
	}
	if e := parentEvent(2, ""); e != (guestproto.FSEvent{Root: 2, Path: ".", Kind: guestproto.FSWrite, Dir: true}) {
		t.Errorf("parentEvent of the root: %v", e)
	}
}
