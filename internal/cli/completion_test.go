package cli

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// complete returns the completions of args and the directive.
func (h *harness) complete(args ...string) ([]string, string) {
	h.t.Helper()
	h.mustRun(0, append([]string{"__complete"}, args...)...)
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	return lines[:len(lines)-1], lines[len(lines)-1]
}

func TestCompletion(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "run-a", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "run-b", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "stopped", Agent: "claude", State: api.SandboxStateStopped})
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"stop", ""}, []string{"run-a", "run-b"}},
		{[]string{"stop", "run-a", ""}, []string{"run-b"}},
		{[]string{"start", ""}, []string{"stopped"}},
		{[]string{"rm", ""}, []string{"run-a", "run-b", "stopped"}},
		{[]string{"exec", ""}, []string{"run-a", "run-b", "stopped"}},
		{[]string{"exec", "run-a", ""}, nil},
		{[]string{"cp", ""}, []string{"run-a:", "run-b:", "stopped:"}},
		{[]string{"policy", "log", "--sandbox", ""}, []string{"run-a", "run-b", "stopped"}},
		{[]string{"create", "--mode", ""}, []string{"direct", "mountless", "clone", "review"}},
		{[]string{"ls", "--format", ""}, []string{"table", "json"}},
		{[]string{"--host", ""}, []string{"local"}},
		{[]string{"logs", ""}, []string{"run-a", "run-b", "stopped"}},
		{[]string{"logs", "run-a", ""}, nil},
		{[]string{"logs", "run-a", "--source", ""}, []string{"agent", "helper"}},
		{[]string{"stats", "run-a", ""}, []string{"run-b", "stopped"}},
		{[]string{"restart", ""}, []string{"run-a", "run-b", "stopped"}},
		{[]string{"update", "stopped", ""}, []string{"run-a", "run-b"}},
		{[]string{"update", "run-a", "--restart", ""}, []string{"no", "unless-stopped"}},
		{[]string{"create", "--restart", ""}, []string{"no", "unless-stopped"}},
		{[]string{"prune", "--filter", ""}, []string{"until=", "label="}},
		{[]string{"prune", ""}, nil},
		{[]string{"uninstall", ""}, nil},
		// --all takes no names.
		{[]string{"stop", "--all", ""}, nil},
		{[]string{"rm", "-a", ""}, nil},
	} {
		got, _ := h.complete(c.args...)
		if !slices.Equal(got, c.want) {
			t.Errorf("complete %q = %q, want %q", c.args, got, c.want)
		}
	}
	// The completion of a shell shows each new command.
	names, _ := h.complete("")
	for i := range names {
		names[i], _, _ = strings.Cut(names[i], "\t")
	}
	for _, name := range []string{"logs", "stats", "update", "restart", "prune", "uninstall"} {
		if !slices.Contains(names, name) {
			t.Errorf("no command %s in %q", name, names)
		}
	}
	got, _ := h.complete("run", "")
	if !slices.Contains(got, "claude") || !slices.Contains(got, "shell") {
		t.Errorf("complete run = %q", got)
	}
	// After the agent comes a folder.
	if got, dir := h.complete("run", "claude", ""); len(got) != 0 || dir != ":16" {
		t.Errorf("complete run claude = %q, %q", got, dir)
	}
	h.srv.Lock()
	h.srv.Templates = []api.Template{{Id: "0fc1a1000000", Ref: "docker.io/library/alpine:3.22"}}
	h.srv.Unlock()
	if got, _ := h.complete("template", "rm", ""); len(got) == 0 {
		t.Error("no completion of the templates")
	}
	writeSkill(t, filepath.Join(h.wd, "pdf"), "pdf", "x")
	h.mustRun(0, "skill", "add", "./pdf")
	if got, _ := h.complete("skill", "rm", ""); !slices.Equal(got, []string{"pdf"}) {
		t.Errorf("complete skill rm = %q", got)
	}
}

// TestCompletionOfSandboxArgs checks that each command that takes the name
// of a sandbox completes it.
func TestCompletionOfSandboxArgs(t *testing.T) {
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		if strings.Contains(cmd.Long, "sandbox") && cmd.Runnable() && !cmd.HasSubCommands() && cmd.ValidArgsFunction == nil {
			rest := strings.Fields(cmd.Use)[1:]
			if len(rest) > 0 && strings.HasPrefix(rest[0], "NAME") && !notSandboxNames[cmd.CommandPath()] {
				t.Errorf("%s %q has no completion", cmd.CommandPath(), cmd.Use)
			}
		}
		for _, c := range cmd.Commands() {
			walk(c)
		}
	}
	walk(NewRootCommand(Deps{}))
}

// notSandboxNames are the commands with an argument NAME that is not the
// name of a sandbox.
var notSandboxNames = map[string]bool{
	"sandpit host add":          true,
	"sandpit mcp add":           true,
	"sandpit mcp disable":       true,
	"sandpit mcp enable":        true,
	"sandpit mcp login":         true,
	"sandpit mcp rm":            true,
	"sandpit secret set-custom": true,
}
