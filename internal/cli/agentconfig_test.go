package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// configHarness is a harness whose home folder has a configuration for
// Claude Code, with a terminal.
func configHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.setSecret("anthropic", nil)
	h.term.isTerm = true
	for _, rel := range []string{".claude/CLAUDE.md", ".claude/skills/review/SKILL.md"} {
		p := filepath.Join(h.wd, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func (h *harness) settingsChanges() int { return len(h.srv.RequestsTo("PUT", "/v1/system/settings")) }

const configQuestion = "Give your sandboxes a copy? [y/N]"

// TestAgentConfigOffer checks the question at the first new sandbox: it names
// the files, the answer goes to the settings, and it comes one time.
func TestAgentConfigOffer(t *testing.T) {
	for _, tt := range []struct{ answer, want string }{{"y\n", "share"}, {"\n", "off"}} {
		h := configHarness(t)
		h.stdin = strings.NewReader(tt.answer)
		h.mustRun(0, "create", "claude", h.workspace("one"))
		for _, want := range []string{"the agent claude: ~/.claude/CLAUDE.md, 1 item in ~/.claude/skills.", "never copies logins", configQuestion, "Saved agent_config: " + tt.want + " in "} {
			if !strings.Contains(h.errs(), want) {
				t.Errorf("answer %q: stderr has no %q: %s", tt.answer, want, h.errs())
			}
		}
		var u api.DaemonSettingsUpdate
		h.body("PUT", "/v1/system/settings", &u)
		if u.AgentConfig == nil || string(*u.AgentConfig) != tt.want {
			t.Errorf("answer %q: %+v", tt.answer, u)
		}
		h.stdin = strings.NewReader("")
		h.mustRun(0, "create", "claude", h.workspace("two"))
		if strings.Contains(h.errs(), configQuestion) || h.settingsChanges() != 1 {
			t.Errorf("answer %q: a second question: %s", tt.answer, h.errs())
		}
		h.mustRun(0, "inspect", "claude-two")
		if got := strings.Contains(h.out(), "Agent config:"); got != (tt.want == "share") {
			t.Errorf("answer %q: inspect: %s", tt.answer, h.out())
		}
	}
}

// TestAgentConfigNoOffer checks the creates that ask nothing.
func TestAgentConfigNoOffer(t *testing.T) {
	quiet := func(name string, h *harness, args ...string) {
		t.Helper()
		h.stdin = strings.NewReader("")
		h.mustRun(0, append([]string{"create"}, args...)...)
		if strings.Contains(h.errs(), "[y/N]") || h.settingsChanges() != 0 {
			t.Errorf("%s: %s", name, h.errs())
		}
	}
	h := configHarness(t)
	quiet("no input", h, "claude", h.workspace("a"), "--no-input")
	quiet("the flag", h, "claude", h.workspace("b"), "--agent-config")
	quiet("the shell", h, "shell", h.workspace("c"))
	h.term.isTerm = false
	quiet("no terminal", h, "claude", h.workspace("d"))
	h.term.isTerm = true

	h.srv.Settings.AgentConfig = ptr("off")
	quiet("the setting is off", h, "claude", h.workspace("e"))

	h = configHarness(t)
	h.srv.Info.Features = &[]string{api.FeatureAgentRun}
	quiet("an old daemon", h, "claude", h.workspace("f"))

	h = newHarness(t)
	h.setSecret("anthropic", nil)
	h.term.isTerm = true
	quiet("no configuration", h, "claude", h.workspace("g"))

	// No answer stops nothing, and saves nothing.
	h = configHarness(t)
	h.stdin = strings.NewReader("")
	h.mustRun(0, "create", "claude", h.workspace("h"))
	if !strings.Contains(h.errs(), configQuestion) || h.settingsChanges() != 0 {
		t.Errorf("no answer: %s", h.errs())
	}

	// A settings file that the daemon cannot change stops nothing either, and
	// the question does not come again.
	h.srv.FailSettings = &api.Error{Code: "conflict", Message: "the settings file has an error"}
	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "create", "claude", h.workspace("i"))
	if !strings.Contains(h.errs(), "cannot save your answer") || !strings.Contains(h.errs(), "add agent_config: share to the settings file") {
		t.Errorf("stderr = %s", h.errs())
	}
	h.stdin = strings.NewReader("")
	h.mustRun(0, "create", "claude", h.workspace("j"))
	if strings.Contains(h.errs(), configQuestion) {
		t.Errorf("a second question: %s", h.errs())
	}
}

func TestAgentConfigFlag(t *testing.T) {
	h := configHarness(t)
	for arg, want := range map[string]bool{"--agent-config": true, "--agent-config=false": false} {
		h.mustRun(0, "create", "claude", h.workspace("w"), "--name", "c-"+map[bool]string{true: "on", false: "off"}[want], arg)
		var req api.SandboxCreate
		h.body("POST", "/v1/sandboxes", &req)
		if req.AgentConfig == nil || *req.AgentConfig != want {
			t.Errorf("%s: agent_config %v", arg, req.AgentConfig)
		}
	}

	// A daemon of an earlier version.
	h.srv.Info.Features = &[]string{api.FeatureAgentRun}
	h.mustRun(125, "create", "claude", h.workspace("x"), "--name", "x-1", "--agent-config")
	if !strings.Contains(h.errs(), "older than this CLI and cannot share your configuration") {
		t.Errorf("stderr = %s", h.errs())
	}
	h.mustRun(0, "create", "claude", h.workspace("x"), "--name", "x-2", "--agent-config=false")
}

// TestAgentConfigWarnings checks that a warning about the files of the user
// shows one time, and stays in inspect.
func TestAgentConfigWarnings(t *testing.T) {
	h := configHarness(t)
	w := agentConfigWarning + "these items are links to another folder."
	h.srv.CreateWarnings = []string{w, "another warning"}
	h.mustRun(0, "create", "claude", h.workspace("a"), "--no-input")
	if !strings.Contains(h.errs(), w) || !strings.Contains(h.errs(), "another warning") {
		t.Errorf("stderr = %s", h.errs())
	}
	h.mustRun(0, "create", "claude", h.workspace("b"), "--no-input")
	if strings.Contains(h.errs(), w) || !strings.Contains(h.errs(), "another warning") {
		t.Errorf("stderr = %s", h.errs())
	}
	h.mustRun(0, "inspect", "claude-b")
	if !strings.Contains(h.out(), w) {
		t.Errorf("inspect: %s", h.out())
	}
	// A start examines the files again.
	h.srv.AddSandbox(api.Sandbox{Name: "old", Agent: "claude", State: api.SandboxStateStopped, Warnings: &[]string{agentConfigWarning + "too many files."}})
	h.mustRun(0, "start", "old")
	if !strings.Contains(h.errs(), agentConfigWarning+"too many files.") {
		t.Errorf("start: %s", h.errs())
	}
}

func TestMountHomeFlag(t *testing.T) {
	h := newHarness(t)
	src := h.workspace("data")
	h.mustRun(0, "create", "shell", h.workspace("w"), "--mount", src+":~/data:ro")
	var req api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &req)
	if req.Mounts == nil || (*req.Mounts)[0].Destination != "~/data" {
		t.Errorf("mounts %+v", req.Mounts)
	}
	for _, dst := range []string{"~", "~sam/data", "data"} {
		h.mustRun(125, "create", "shell", h.workspace("w"), "--mount", src+":"+dst)
	}
}
