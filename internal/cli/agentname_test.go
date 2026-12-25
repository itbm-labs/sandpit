package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The CLI refuses an unknown agent before it asks for a login, and before it
// tells that it makes a sandbox.
func TestUnknownAgent(t *testing.T) {
	for _, tc := range []struct{ args, hint string }{
		{"run cluade", "Did you mean claude? The agents are: antigravity, claude, codex,"},
		{"create cluade", "Did you mean claude? The agents are: antigravity, claude, codex,"},
		{"run open-code", "Did you mean opencode?"},
		{"run Clau", "Did you mean claude?"},
		{"run kubernetes", "Hint: The agents are: antigravity, claude,"},
		{"run src", "To use the folder src, name the agent first: sandpit run claude src. The agents are:"},
	} {
		h := newHarness(t)
		h.term.isTerm = true
		h.srv.Info.Version = version.Version
		if err := os.Mkdir(filepath.Join(h.wd, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		h.mustRun(125, strings.Fields(tc.args)...)
		word := strings.Fields(tc.args)[1]
		if !strings.Contains(h.errs(), `unknown agent "`+word+`"`) || !strings.Contains(h.errs(), tc.hint) {
			t.Errorf("%s: %s", tc.args, h.errs())
		}
		if strings.Contains(h.errs(), "Creating") || strings.Contains(h.errs(), "credential") || len(h.srv.RequestsTo("POST", "/v1/sandboxes")) != 0 {
			t.Errorf("%s: the CLI went on: %s", tc.args, h.errs())
		}
	}
}

// A daemon of another version can have more agents.
func TestUnknownAgentOtherDaemon(t *testing.T) {
	h := newHarness(t)
	h.srv.Info.Version = "9.9.9"
	h.run("create", "newagent", "--mode", "mountless")
	if len(h.srv.RequestsTo("POST", "/v1/sandboxes")) != 1 {
		t.Errorf("the daemon did not get the create: %s", h.errs())
	}
}

// Capital letters in the name of an agent do not matter.
func TestAgentNameCase(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "create", "Shell", "--mode", "mountless")
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if req.Agent != "shell" {
		t.Errorf("agent %q", req.Agent)
	}
}

// A flag that run does not have is often a flag of the agent.
func TestAgentFlagHint(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string // "" for no hint about the agent
	}{
		{[]string{"run", "claude", "--effort", "high"}, "If --effort is a flag of the agent, put it after --: sandpit run claude -- --effort high. Run 'sandpit run --help'."},
		{[]string{"run", "claude", "--effort=high", "--name", "x"}, "put it after --: sandpit run claude -- --effort=high."},
		{[]string{"--no-input", "run", "--verbose", "--name", "x"}, "put it after --: sandpit run -- --verbose."},
		{[]string{"create", "Codex", "-m", "o 3"}, "If -m is a flag of the agent, put it after --: sandpit create codex -- -m " + shellQuoted("o 3") + "."},
		// The other words of the command line, and a value that can be a
		// secret, do not go to the log.
		{[]string{"run", "claude", "-e", "A=hush1", "--api-key", "hush2"}, "sandpit run claude -- --api-key ...."},
		{[]string{"run", "claude", "--api-key=hush2"}, "sandpit run claude -- --api-key ...."},
		{[]string{"ls", "--model", "fast"}, ""},
		// A typing error in a flag of the command.
		{[]string{"run", "claude", "--cpu", "2"}, "Hint: Did you mean --cpus? If --cpu is a flag of the agent, put it after --: sandpit run claude -- --cpu 2. Run 'sandpit run --help'."},
	} {
		h := newHarness(t)
		h.mustRun(125, tc.args...)
		if !strings.Contains(h.errs(), "Error: unknown ") || !strings.Contains(h.errs(), tc.want) || tc.want == "" && strings.Contains(h.errs(), "agent") || strings.Contains(h.errs(), "hush") {
			t.Errorf("%q: %s", tc.args, h.errs())
		}
	}
}

// The warning about the limits of a backend shows one time, and again when
// the list changes.
func TestLimitedWarningOnce(t *testing.T) {
	h := newHarness(t)
	warn := func(limited ...string) bool {
		t.Helper()
		a := newApp(h.deps())
		*h.stderr = lockedBuffer{}
		a.showWarnings(&api.Sandbox{Name: "box", Backend: "gvisor", Limited: &limited})
		return strings.Contains(h.errs(), "work only partly on the gvisor backend: "+strings.Join(limited, ", ")+". See https://")
	}
	if !warn("docker", "file-ownership") {
		t.Errorf("no warning at the first create: %s", h.errs())
	}
	if warn("docker", "file-ownership") || h.errs() != "" {
		t.Errorf("a warning at the second create: %s", h.errs())
	}
	if !warn("docker") {
		t.Error("no warning for another list")
	}
	// A file that is not valid does not stop the warning.
	if err := os.WriteFile(h.paths.CLIShownFile(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !warn("docker") {
		t.Error("no warning with a bad file")
	}
	if warn("docker") {
		t.Error("the bad file stays")
	}
}
