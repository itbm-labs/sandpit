package cli

import (
	"slices"
	"testing"
)

func TestSplitMount(t *testing.T) {
	for _, tc := range []struct {
		goos, in string
		parts    []string
		ro       bool
	}{
		{"linux", "/src:/dst:ro", []string{"/src", "/dst"}, true},
		{"linux", "/src", []string{"/src"}, false},
		{"linux", "", []string{""}, false},
		// Only Windows has drives.
		{"linux", `C:/src:/dst`, []string{"C", "/src", "/dst"}, false},
		{"windows", `C:\src:/dst:ro`, []string{`C:\src`, "/dst"}, true},
		{"windows", `c:/src:/dst:rw`, []string{"c:/src", "/dst"}, false},
		{"windows", `C:\src`, []string{`C:\src`}, false},
		{"windows", `C:\src:ro`, []string{`C:\src`}, true},
		{"windows", `..\src:/dst`, []string{`..\src`, "/dst"}, false},
		{"windows", `C:\a:b:/dst`, []string{`C:\a`, "b", "/dst"}, false},
		{"windows", "1:/dst", []string{"1", "/dst"}, false},
		{"windows", "", []string{""}, false},
	} {
		parts, ro := splitMount(tc.goos, tc.in)
		if !slices.Equal(parts, tc.parts) || ro != tc.ro {
			t.Errorf("%s %q: %q %v, want %q %v", tc.goos, tc.in, parts, ro, tc.parts, tc.ro)
		}
	}
}
