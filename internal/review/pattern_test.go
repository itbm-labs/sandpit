package review

import "testing"

func TestIgnores(t *testing.T) {
	file := []byte("# packages\nnode_modules/\r\n*.log\n!keep.log\n/web/dist\n")
	for _, tc := range []struct {
		rel         string
		dir         bool
		ignored, ok bool
	}{
		{"node_modules", true, true, true},
		{"node_modules", false, false, false},
		{"web/node_modules", true, true, true},
		{"a.log", false, true, true},
		{"sub/keep.log", false, false, true},
		{"web/dist", true, true, true},
		{"dist", true, false, false},
	} {
		if ignored, ok := Ignores(file, tc.rel, tc.dir); ignored != tc.ignored || ok != tc.ok {
			t.Errorf("%s: %v, %v, want %v, %v", tc.rel, ignored, ok, tc.ignored, tc.ok)
		}
	}
}
