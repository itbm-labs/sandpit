package cli

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestCompletionOfArguments checks the completion of the names that are not
// sandboxes.
func TestCompletionOfArguments(t *testing.T) {
	h := newHarness(t)
	h.env["ANTHROPIC_API_KEY"] = "x"
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.wd = h.workspace("proj")
	h.writeEnv(t, "version: 1\nsandboxes:\n  web:\n    agent: shell\n  api:\n    agent: claude\n")
	h.srv.Lock()
	h.srv.Secrets = map[string]api.Secret{
		"global/github": {Name: "github", Scope: "global", Kind: api.SecretKindService, Hosts: ptr([]string{"api.github.com"})},
		"global/jira":   {Name: "jira", Scope: "global", Kind: api.SecretKindCustom},
		"box/openai":    {Name: "openai", Scope: "box", Kind: api.SecretKindService},
	}
	h.srv.Rules = []api.PolicyRule{
		{Id: "r-1", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"a.example"}, Source: api.PolicyRuleSourceUser},
		{Id: "r-2", Decision: api.RuleDecisionDeny, Kind: api.Network, Hosts: []string{"b.example\n\x1b[31m"}, Source: api.PolicyRuleSourceUser, Sandbox: ptr("box")},
		{Id: "o-1", Decision: api.RuleDecisionDeny, Kind: api.Network, Hosts: []string{"c.example"}, Source: api.PolicyRuleSourceOrg},
	}
	h.srv.Unlock()
	h.mustRun(0, "mcp", "add", "docs", "https://mcp.example.com/mcp")
	h.mustRun(0, "mcp", "add", "files", "--sandbox", "box", "--", "files-server")
	h.mustRun(0, "token", "create", "ci", "--scope", "read")

	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"secret", "rm", ""}, []string{"github\tservice api.github.com", "jira\tcustom"}},
		{[]string{"secret", "rm", "github", ""}, []string{"jira\tcustom"}},
		{[]string{"secret", "rm", "--sandbox", "box", ""}, []string{"openai\tservice"}},
		{[]string{"secret", "set-custom", ""}, []string{"jira\tcustom"}},
		{[]string{"secret", "import-env", ""}, []string{"ANTHROPIC_API_KEY\tanthropic"}},
		{[]string{"token", "rm", ""}, []string{"ci\tread"}},
		{[]string{"token", "create", "--scope", ""}, []string{"read", "run", "admin"}},
		{[]string{"approve", "--scope", ""}, []string{"once", "sandbox", "always"}},
		{[]string{"mcp", "rm", ""}, []string{"docs\thttp"}},
		{[]string{"mcp", "login", "--sandbox", "box", ""}, nil},
		{[]string{"mcp", "rm", "--sandbox", "box", ""}, []string{"files\tstdio"}},
		{[]string{"mcp", "inspect", "docs", ""}, nil},
		{[]string{"mcp", "add", ""}, nil},
		{[]string{"policy", "rm", ""}, []string{"r-1\tallow network a.example (global)", "r-2\tdeny network b.example\\n\\x1b[31m (box)"}},
		{[]string{"env", "up", ""}, []string{"web", "api"}},
		{[]string{"env", "down", "web", ""}, []string{"api"}},
		{[]string{"doctor", ""}, nil},
		{[]string{"create", "--memory", ""}, nil},
		{[]string{"create", "--name", ""}, nil},
		{[]string{"mcp", "add", "x", "--forward", "sampling,"}, []string{"sampling,elicitation"}},
	} {
		got, dir := h.complete(c.args...)
		if !slices.Equal(got, c.want) || dir != ":4" {
			t.Errorf("complete %q = %q, %s, want %q with no file names", c.args, got, dir, c.want)
		}
	}
	for _, c := range []struct {
		args []string
		dir  string
	}{
		{[]string{"kit", "build", ""}, ":16"},
		{[]string{"kit", "inspect", "./"}, ":16"},
		{[]string{"template", "build", ""}, ":16"},
		{[]string{"secret", "set", "github", "--from-file", ""}, ":0"},
		{[]string{"create", "--mount", ""}, ":0"},
		{[]string{"token", "create", "--root", ""}, ":16"},
	} {
		if got, dir := h.complete(c.args...); len(got) != 0 || dir != c.dir {
			t.Errorf("complete %q = %q, %s, want %s", c.args, got, dir, c.dir)
		}
	}
	for word, want := range map[string]string{"": "sandbox_list", "policy_log,": "policy_log,sandbox_list"} {
		if got, dir := h.complete("mcp", "serve", "--tools", word); !slices.Contains(got, want) || slices.Contains(got, "policy_log,policy_log") || dir != ":4" {
			t.Errorf("complete mcp serve --tools %q = %q, %s", word, got, dir)
		}
	}
}

// TestCompletionOfSavedHosts checks the saved hosts as arguments.
func TestCompletionOfSavedHosts(t *testing.T) {
	rh := newRemoteHarness(t, "cli")
	rh.mustRun(0, "host", "add", "build", rh.fake.sshURL())
	h := rh.harness
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"host", "rm", ""}, []string{"build"}},
		{[]string{"host", "rm", "build", ""}, nil},
		{[]string{"host", "use", ""}, []string{"local", "build"}},
		{[]string{"move", ""}, []string{"box"}},
		{[]string{"move", "box", ""}, []string{"local", "build"}},
		{[]string{"move", "box", "build", ""}, nil},
	} {
		if got, dir := h.complete(c.args...); !slices.Equal(got, c.want) || dir != ":4" {
			t.Errorf("complete %q = %q, %s, want %q", c.args, got, dir, c.want)
		}
	}
}

// TestCompletionTree fails for a command that takes arguments and has no
// completion: a shell then gives file names. Add the completion to
// argCompletions, or add the command to freeArgs with a reason.
func TestCompletionTree(t *testing.T) {
	root := NewRootCommand(Deps{})
	paths := map[string]bool{}
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		paths[commandKey(cmd)] = true
		if cmd.Runnable() && !cmd.HasSubCommands() && cmd.ValidArgsFunction == nil && len(cmd.ValidArgs) == 0 {
			t.Errorf("%s %q takes arguments and has no completion: add it to argCompletions, or to freeArgs with a reason", cmd.CommandPath(), cmd.Use)
		}
		for _, c := range cmd.Commands() {
			walk(c)
		}
	}
	walk(root)
	for p, reason := range freeArgs {
		if !paths[p] || reason == "" {
			t.Errorf("freeArgs has %q (%q), which is no command or has no reason", p, reason)
		}
	}
	for p := range newApp(Deps{}).argCompletions() {
		if !paths[p] || freeArgs[p] != "" {
			t.Errorf("argCompletions has %q, which is no command or is in freeArgs", p)
		}
	}
}

// TestOtherNames checks the hidden commands with the names of Docker
// Sandboxes: they do what the command does, and no list shows them.
func TestOtherNames(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.mustRun(0, "port", "publish", "box", "8080:3000")
	h.mustRun(0, "port", "unpublish", "box", "8080")
	if !strings.Contains(h.out(), "8080") {
		t.Errorf("stdout %q", h.out())
	}
	root := NewRootCommand(Deps{})
	for _, names := range [][2]string{{"diagnose", "doctor"}, {"port unpublish", "port rm"}} {
		other, _, err := root.Find(strings.Fields(names[0]))
		if err != nil || !other.Hidden || commandKey(other) != names[0] {
			t.Fatalf("%s: %v, %v", names[0], other, err)
		}
		cmd, _, err := root.Find(strings.Fields(names[1]))
		if err != nil || slices.Contains(cmd.Aliases, other.Name()) || cmd.Long != other.Long {
			t.Errorf("%s and %s are not the same command: %v", names[0], names[1], err)
		}
		if needsDaemon(cmd) != needsDaemon(other) {
			t.Errorf("%s and %s differ in the start of the daemon", names[0], names[1])
		}
	}
	h.mustRun(0, "--help")
	if strings.Contains(h.out(), "diagnose") {
		t.Error("the help shows diagnose")
	}
	var b strings.Builder
	if err := WriteReference(&b, root); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "sandpit diagnose") || strings.Contains(b.String(), "port unpublish") {
		t.Error("the CLI reference shows a hidden name")
	}
}

// TestNameList checks that a completion refuses names from a daemon that a
// shell can read as more than one name.
func TestNameList(t *testing.T) {
	var l nameList
	for _, n := range []string{"a", "a", "b c", "d\ne", "f\tg", "\x1b[31m", "", "h"} {
		l.add(n, "x\ny "+strings.Repeat("é", 200))
	}
	var names []string
	for _, s := range l {
		names = append(names, completionName(s))
		if strings.Contains(s, "\n") || len([]rune(s)) > maxCompletionDesc+10 {
			t.Errorf("item %q", s)
		}
	}
	if !reflect.DeepEqual(names, []string{"a", "h"}) {
		t.Errorf("names %q", names)
	}
}
