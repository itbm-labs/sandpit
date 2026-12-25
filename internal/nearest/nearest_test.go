package nearest

import (
	"slices"
	"strings"
	"testing"
)

func TestMatches(t *testing.T) {
	cmds := []string{"run", "create", "ls", "rm", "start", "stop", "stats", "restart", "secret", "inspect"}
	for _, c := range []struct {
		in    string
		names []string
		want  []string
	}{
		{"crate", cmds, []string{"create"}},
		{"lss", cmds, []string{"ls"}},
		{"runn", cmds, []string{"run"}},
		{"sotp", cmds, []string{"stop"}},
		{"insp", cmds, []string{"inspect"}},
		// Two names are equally near.
		{"rn", cmds, []string{"rm", "run"}},
		{"cluade", []string{"claude", "codex", "shell"}, []string{"claude"}},
		{"shel", []string{"claude", "codex", "shell"}, []string{"shell"}},
		{"maxWatches", []string{"max_watches", "enabled"}, []string{"max_watches"}},
		{"kubernetes", cmds, nil},
		{"", cmds, nil},
		{"-", cmds, nil},
		{"x", nil, nil},
		{strings.Repeat("a", 1000), cmds, nil},
	} {
		if got := Matches(c.in, c.names); !slices.Equal(got, c.want) {
			t.Errorf("Matches(%.20q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestDistance(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{{"", "", 0}, {"a", "", 1}, {"abc", "abc", 0}, {"abc", "acb", 1}, {"kitten", "sitting", 3}} {
		if got := Distance(c.a, c.b); got != c.want {
			t.Errorf("Distance(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}
