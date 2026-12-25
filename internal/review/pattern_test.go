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

func TestPattern(t *testing.T) {
	for _, tc := range []struct {
		pattern string
		depth   int
		match   []string
		not     []string
	}{
		{".env*", 0, []string{".env", ".env.local", "web/.ENV"}, []string{"env", ".environment/x", "a.env"}},
		{"/.env*", 1, []string{".env", ".env.local"}, []string{"web/.env"}},
		{"config/*.pem", 2, []string{"config/a.pem"}, []string{"a.pem", "config/sub/a.pem", "web/config/a.pem"}},
		{"/**/*.pem", 0, []string{"a.pem", "config/sub/a.pem"}, []string{"a.pem.txt"}},
		{"key[0-9]", 0, []string{"key1", "a/key2"}, []string{"key", "key[0-9]"}},
		{"secret?/", 0, nil, []string{"secrets"}},
	} {
		p, err := ParsePattern(tc.pattern)
		if err != nil {
			t.Fatalf("%s: %v", tc.pattern, err)
		}
		if got := p.Depth(); got != tc.depth {
			t.Errorf("%s: depth %d, want %d", tc.pattern, got, tc.depth)
		}
		for _, s := range tc.match {
			if !p.Match(s, false) {
				t.Errorf("%s does not match %s", tc.pattern, s)
			}
		}
		for _, s := range tc.not {
			if p.Match(s, false) {
				t.Errorf("%s matches %s", tc.pattern, s)
			}
		}
	}
	if p, _ := ParsePattern("secret?/"); !p.Match("a/secrets", true) {
		t.Error("the pattern does not match a folder")
	}
	for _, s := range []string{"", "!.env*", "# *", "/"} {
		if _, err := ParsePattern(s); err == nil {
			t.Errorf("%q: no error", s)
		}
	}
	if IsPattern("config/key.pem") || !IsPattern(".env*") || !IsPattern("app/[id]") {
		t.Error("IsPattern")
	}
}
