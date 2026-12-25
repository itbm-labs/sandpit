package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// names returns the sandboxes of the fake server in one of states.
func (h *harness) names(states ...api.SandboxState) []string {
	h.t.Helper()
	h.mustRun(0, "ls", "-a", "--json")
	var out []string
	for _, sb := range h.jsonSandboxes() {
		if len(states) == 0 || slices.Contains(states, sb.State) {
			out = append(out, sb.Name)
		}
	}
	return out
}

func TestAllFlag(t *testing.T) {
	h := newHarness(t)
	helper := &api.SandboxHelper{Parent: "a", Server: "files"}
	h.srv.AddSandbox(api.Sandbox{Name: "a", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "b", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "c", Agent: "claude", State: api.SandboxStateStopped})
	h.srv.AddSandbox(api.Sandbox{Name: "e", Agent: "claude", State: api.SandboxStateError})
	h.srv.AddSandbox(api.Sandbox{Name: "mcp-files", Agent: "shell", Helper: helper})

	h.mustRun(125, "stop")
	if !strings.Contains(h.errs(), "takes one or more sandbox NAMEs, or --all") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(125, "stop", "--all", "a")
	if !strings.Contains(h.errs(), "not both") {
		t.Errorf("stderr = %q", h.errs())
	}

	h.mustRun(0, "stop", "--all")
	if h.out() != "a\nb\n" {
		t.Errorf("stop --all = %q", h.out())
	}
	h.mustRun(0, "stop", "--all")
	if h.out() != "" || !strings.Contains(h.errs(), "No running sandboxes.") {
		t.Errorf("stop --all again = %q, %q", h.out(), h.errs())
	}
	h.mustRun(0, "stop", "--all", "--json")
	if h.out() != "[]\n" {
		t.Errorf("stop --all --json = %q", h.out())
	}

	h.mustRun(0, "start", "--all")
	if h.out() != "a\nb\nc\ne\n" {
		t.Errorf("start --all = %q", h.out())
	}
	h.mustRun(0, "start", "-a")
	if !strings.Contains(h.errs(), "No stopped sandboxes.") {
		t.Errorf("stderr = %q", h.errs())
	}
}

func TestRmAll(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "run", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "clone", Agent: "claude", Mode: api.Clone, State: api.SandboxStateStopped})
	h.srv.AddSandbox(api.Sandbox{Name: "review", Agent: "claude", Mode: api.Review, State: api.SandboxStateStopped, Review: &api.ReviewInfo{Pending: 2}})

	// With no terminal, it prints the command and removes nothing.
	h.mustRun(125, "rm", "--all")
	if !strings.Contains(h.errs(), "Run: sandpit rm --all -f") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.term.isTerm = true
	h.stdin = strings.NewReader("n\n")
	h.mustRun(1, "rm", "--all")
	want := "Remove all 3 sandboxes and their disks (clone, review, run), and lose 2 changes of review mode that you did not apply (review: 2)?" +
		" The commits of clone mode that you did not fetch are lost (clone). Running now: run. [y/N]"
	if !strings.Contains(h.errs(), want) {
		t.Errorf("stderr = %q, want %q", h.errs(), want)
	}
	if got := h.names(); len(got) != 3 {
		t.Fatalf("sandboxes after no: %q", got)
	}
	// The one answer is for all of them, also the one that runs.
	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "rm", "--all")
	if h.out() != "clone\nreview\nrun\n" || strings.Count(h.errs(), "[y/N]") != 1 {
		t.Errorf("rm --all = %q, %q", h.out(), h.errs())
	}
	h.mustRun(0, "rm", "--all")
	if !strings.Contains(h.errs(), "There are no sandboxes to remove.") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.term.isTerm = false
	h.srv.AddSandbox(api.Sandbox{Name: "x", Agent: "claude"})
	h.mustRun(0, "rm", "-a", "-f")
	if h.out() != "x\n" {
		t.Errorf("rm -a -f = %q", h.out())
	}
}

func TestLsTable(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "ls")
	if h.errs() != "" {
		t.Errorf("no terminal: stderr = %q", h.errs())
	}
	h.term.isTerm = true
	h.mustRun(0, "ls")
	if !strings.Contains(h.errs(), "There are no sandboxes. To make one") {
		t.Errorf("stderr = %q", h.errs())
	}
	ports := []api.Port{
		{HostPort: 9000, GuestPort: 9000}, {HostPort: 8080, GuestPort: 3000},
		{HostPort: 9001, GuestPort: 53}, {HostPort: 9002, GuestPort: 1}, {HostPort: 9003, GuestPort: 2},
	}
	h.srv.AddSandbox(api.Sandbox{Name: "a", Agent: "claude", Ports: &ports})
	h.srv.AddSandbox(api.Sandbox{Name: "b", Agent: "claude", State: api.SandboxStateStopped})
	h.srv.AddSandbox(api.Sandbox{Name: "c", Agent: "claude", State: api.SandboxStateStopped})
	h.mustRun(0, "ps")
	if !strings.Contains(h.out(), "PORTS") || !strings.Contains(h.out(), "127.0.0.1:8080->3000/tcp, 127.0.0.1:9000->9000/tcp, 127.0.0.1:9001->53/tcp, +2 ") {
		t.Errorf("table = %q", h.out())
	}
	if !strings.Contains(h.errs(), "2 stopped sandboxes are not in this list. To show all sandboxes, run: sandpit ls -a\n") {
		t.Errorf("stderr = %q", h.errs())
	}
	for _, args := range [][]string{{"ls", "-a"}, {"ls", "-q"}, {"ls", "--json"}} {
		h.mustRun(0, args...)
		if h.errs() != "" {
			t.Errorf("%q: stderr = %q", args, h.errs())
		}
	}
}

func TestJSONFlag(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "a", Agent: "claude"})
	h.mustRun(0, "ls", "--json")
	short := h.out()
	h.mustRun(0, "ls", "--format", "json")
	if short != h.out() || !strings.HasPrefix(short, "[") {
		t.Errorf("ls --json = %q, --format json = %q", short, h.out())
	}
	h.mustRun(0, "ls", "--json", "--format=json")
	// A command with its own --format flag.
	h.mustRun(0, "policy", "log", "--json")
	if !strings.HasPrefix(h.out(), "[") {
		t.Errorf("policy log --json = %q", h.out())
	}
	h.mustRun(125, "ls", "--json", "--format", "table")
	if !strings.Contains(h.errs(), "--json and --format table do not work together") {
		t.Errorf("stderr = %q", h.errs())
	}
}

func TestCPUsFlag(t *testing.T) {
	h := newHarness(t)
	for val, want := range map[string]string{
		"0.5":                  "a sandbox gets whole CPUs: use a number such as 1 or 2",
		"two":                  "a sandbox gets whole CPUs: use a number such as 1 or 2",
		"-1":                   "--cpus must not be negative",
		"99999999999999999999": "the number is too large",
	} {
		h.mustRun(125, "create", "shell", "--mode", "mountless", "--cpus", val)
		if !strings.Contains(h.errs(), want) || strings.Contains(h.errs(), "strconv") {
			t.Errorf("--cpus %s: stderr = %q", val, h.errs())
		}
	}
}

func TestSuggestions(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"crate"}, "Did you mean: sandpit create? Run 'sandpit --help'."},
		{[]string{"remov"}, "Did you mean: sandpit rm?"},
		{[]string{"claude"}, "Did you mean: sandpit run claude?"},
		{[]string{"pull", "x"}, "Did you mean: sandpit template pull?"},
		{[]string{"ssh", "box"}, "Did you mean: sandpit exec?"},
		{[]string{"policy", "alow"}, "Did you mean: sandpit policy allow? Run 'sandpit policy --help'."},
		{[]string{"kubernetes"}, "Hint: Run 'sandpit --help'."},
	} {
		h.mustRun(125, c.args...)
		if !strings.Contains(h.errs(), c.want) {
			t.Errorf("%q: stderr = %q, want %q", c.args, h.errs(), c.want)
		}
	}
}

// TestOtherWords checks that each suggestion for the word of another tool is
// a command of Sandpit, and that no word is a command itself.
func TestOtherWords(t *testing.T) {
	root := NewRootCommand(Deps{})
	for word, want := range otherWords {
		if c, _, err := root.Find([]string{word}); err == nil && c != root {
			t.Errorf("%s is a command, so it needs no suggestion", word)
		}
		if c, rest, err := root.Find(strings.Fields(want)); err != nil || c == root || len(rest) > 1 {
			t.Errorf("%s: %q is not a command (%v)", word, want, err)
		}
	}
}
