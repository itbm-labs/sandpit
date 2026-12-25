//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests of the agent files of the user (sandpit agent).

// userAgentFile is an agent with install lines. The first argument is the
// base image, and the second one a value of the environment.
const userAgentFile = `version: 1
name: mine
description: The agent of the e2e tests
build:
  base: %s
  install:
    - |
      cat > /usr/local/bin/mine <<'EOF'
      #!/bin/sh
      echo "args: $*"
      echo "MINE=$MINE"
      [ "$2" = -p ] && { echo "answer to: $3"; exit 0; }
      exec sh -i
      EOF
      chmod 755 /usr/local/bin/mine
    # The programs of the build are in the PATH of the agent user.
    - {run: test -x "$(command -v mine)", user: agent}
command: [mine]
permission_flags: [--no-questions]
prompt: [mine, "{permission_flags}", -p, "{prompt}"]
env: {MINE: %q}
hosts: ["example.com:443"]
files:
  - path: ~/.mine/settings.json
    text: '{"theme": "dark"}'
workspace_trust:
  path: ~/.mine/trust.json
  text: '{"trusted": ["{workspace}"]}'
`

// addAgent gives the daemon an agent file with sandpit agent add.
func (d *Daemon) addAgent(t *testing.T, text string, args ...string) Result {
	t.Helper()
	file := filepath.Join(t.TempDir(), "agent.yaml")
	writeFile(t, file, text)
	return d.MustRun(t, append([]string{"agent", "add", file}, args...)...)
}

// createUserAgent makes a sandbox with the template of the agent.
func (d *Daemon) createUserAgent(t *testing.T, agent, name, ws string) api.Sandbox {
	t.Helper()
	r := d.MustRun(t, "--format", "json", "create", agent, ws, "--name", name)
	var sb api.Sandbox
	if err := json.Unmarshal([]byte(r.Stdout), &sb); err != nil || sb.Id == "" {
		t.Fatalf("read the output of create: %v\n%s", err, r)
	}
	d.CleanupSandbox(t, sb.Id)
	return sb
}

// agentTemplates returns the templates that the daemon made for the agent
// file of the agent name.
func (d *Daemon) agentTemplates(t *testing.T, name string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	list, err := d.Client().ListTemplates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, tpl := range list {
		if n, ok := agentdef.IsBuildRef(tpl.Ref); ok && n == name {
			out = append(out, tpl.Ref)
		}
	}
	return out
}

func (d *Daemon) agent(t *testing.T, name string) *api.AgentInfo {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ag, err := d.Client().Agent(ctx, name)
	if err != nil {
		t.Fatalf("get the agent %s: %v", name, err)
	}
	return ag
}

// TestUserAgent adds an agent with one file, and uses it: the daemon builds
// its template one time, the sandbox gets the commands, the environment, the
// rules and the files, and a change or a removal of the file does not change
// a sandbox that exists.
func TestUserAgent(t *testing.T) {
	d := NewDaemon(t)
	d.PullTemplate(t)
	d.addAgent(t, fmt.Sprintf(userAgentFile, Template(), "one"))
	if ag := d.agent(t, "mine"); ag.Source != api.AgentSourceUser || ag.TemplateReady || ag.Error != nil {
		t.Fatalf("agent %+v", ag)
	}
	if r := d.MustRun(t, "agent", "ls"); !regexp.MustCompile(`(?m)^mine +agent file `).MatchString(r.Stdout) || !strings.Contains(r.Stdout, "claude") {
		t.Errorf("agent ls: %s", r)
	}

	ws := NewWorkspace(t)
	name := UniqueName("mine")
	d.createUserAgent(t, "mine", name, ws)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	refs := d.agentTemplates(t, "mine")
	if len(refs) != 1 || !d.agent(t, "mine").TemplateReady {
		t.Fatalf("templates %q", refs)
	}
	if r := d.MustRun(t, "ls", "-a"); strings.Contains(r.Stdout, "agent build") {
		t.Errorf("the builder is still there: %s", r)
	}

	// The files, with the paths of the sandbox.
	if out := d.Sh(t, name, "cat ~/.mine/settings.json"); out != `{"theme": "dark"}` {
		t.Errorf("settings %q", out)
	}
	var trust struct{ Trusted []string }
	if out := d.Sh(t, name, "cat ~/.mine/trust.json"); json.Unmarshal([]byte(out), &trust) != nil || !slices.Equal(trust.Trusted, []string{GuestPath(t, ws)}) {
		t.Errorf("trust %q", out)
	}
	// The rules.
	if r := d.MustRun(t, "policy", "ls"); !strings.Contains(r.Stdout, "example.com:443") {
		t.Errorf("no rule of the agent file: %s", r)
	}
	// The start command.
	tm := d.StartTerm(t, "attach", name)
	tm.Send("\r")
	tm.Expect("args: --no-questions", termTimeout)
	tm.Expect("MINE=one", termTimeout)
	tm.Send("\x10\x11")
	tm.Wait(termTimeout)

	// The command for one task, through the MCP tool.
	cs, _ := d.serveStdio(t)
	var run struct {
		Stdout string `json:"stdout"`
	}
	callServe(t, cs, "agent_run", map[string]any{"name": name, "prompt": "say $HOME", "background": false}, &run)
	if !strings.Contains(run.Stdout, "args: --no-questions -p say $HOME") || !strings.Contains(run.Stdout, "answer to: say $HOME") {
		t.Errorf("agent_run: %+v", run)
	}

	// The second sandbox uses the same template.
	second := UniqueName("mine")
	d.createUserAgent(t, "mine", second, NewWorkspace(t))
	if got := d.agentTemplates(t, "mine"); !slices.Equal(got, refs) {
		t.Errorf("templates %q, want %q", got, refs)
	}
	d.MustRun(t, "rm", "-f", second)

	// A change of the file does not change the sandbox, and run tells it.
	d.addAgent(t, fmt.Sprintf(userAgentFile, Template(), "two"), "--replace")
	if r := d.MustRun(t, "run", "mine", ws, "--name", name, "-d"); !strings.Contains(r.Stderr, "the agent file of mine changed") {
		t.Errorf("run does not tell the change: %s", r)
	}

	// Without the file, the sandbox works as before.
	d.MustRun(t, "agent", "rm", "mine")
	d.MustRun(t, "stop", name)
	d.MustRun(t, "start", name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	if out := d.Sh(t, name, "mine --no-questions -p again"); !strings.Contains(out, "MINE=one") || !strings.Contains(out, "answer to: again") {
		t.Errorf("after the removal of the file: %q", out)
	}
	if r := d.Run(t, "create", "mine", NewWorkspace(t)); r.Code == 0 || !strings.Contains(r.Stderr, `unknown agent "mine"`) {
		t.Errorf("create after the removal: %s", r)
	}

	// The template goes with its last sandbox.
	d.MustRun(t, "rm", "-f", name)
	Poll(t, time.Minute, "the template of the agent file is gone", func() error {
		if got := d.agentTemplates(t, "mine"); len(got) > 0 {
			return fmt.Errorf("templates %q", got)
		}
		return nil
	})
}

// TestUserAgentBuildError checks an install line that fails: the error, the
// log file, and that no sandbox stays.
func TestUserAgentBuildError(t *testing.T) {
	d := NewDaemon(t)
	d.PullTemplate(t)
	d.addAgent(t, fmt.Sprintf(`version: 1
name: broken
build:
  base: %s
  install:
    - echo one
    - "echo no such package; false; echo not here"
command: [sh]
`, Template()))
	r := d.Run(t, "create", "broken", NewWorkspace(t))
	log := d.Paths.AgentBuildLog("broken")
	if r.Code == 0 || !strings.Contains(r.Stderr, "the install line 2 of the agent broken failed with exit code 1") || !strings.Contains(r.Stderr, log) {
		t.Fatalf("create: %s", r)
	}
	if b, err := os.ReadFile(log); err != nil || !strings.Contains(string(b), "no such package\n") || strings.Contains(string(b), "\nnot here") {
		t.Errorf("log %q, %v", b, err)
	}
	if r := d.MustRun(t, "ls", "-a", "-q"); strings.TrimSpace(r.Stdout) != "" {
		t.Errorf("sandboxes stay: %s", r)
	}
	if got := d.agentTemplates(t, "broken"); len(got) != 0 {
		t.Errorf("templates %q", got)
	}
}

// TestUserAgentOverride changes a built-in agent with a file: another
// template, other permission flags, one more variable and one more host.
func TestUserAgentOverride(t *testing.T) {
	d := NewDaemon(t)
	d.PullTemplate(t)
	d.addAgent(t, fmt.Sprintf(`version: 1
name: claude
image: %s
command: [sh, -c, 'echo "flags: $*"; exec sh -i', claude]
permission_flags: [--ask-first]
env: {FROM_FILE: "1"}
hosts: ["{builtin}", "example.com:443"]
`, Template()))
	r := d.MustRun(t, "agent", "ls")
	if i := strings.Index(r.Stdout, "\nclaude "); i < 0 || !strings.Contains(strings.SplitN(r.Stdout[i+1:], "\n", 2)[0], "changed") {
		t.Errorf("agent ls: %s", r)
	}
	name := UniqueName("claude")
	d.createUserAgent(t, "claude", name, NewWorkspace(t))
	if out := d.Sh(t, name, `echo "$FROM_FILE $DISABLE_AUTOUPDATER"`); !strings.HasPrefix(out, "1 1") {
		t.Errorf("the environment has not the values of the file and of the built-in agent: %q", out)
	}
	rules := d.MustRun(t, "policy", "ls").Stdout
	if !strings.Contains(rules, "example.com:443") || !strings.Contains(rules, "api.anthropic.com:443") {
		t.Errorf("rules: %s", rules)
	}
	tm := d.StartTerm(t, "attach", name)
	tm.Send("\r")
	tm.Expect("flags: --ask-first", termTimeout)
	tm.Send("\x10\x11")
	tm.Wait(termTimeout)
	d.MustRun(t, "agent", "rm", "claude")
	if ag := d.agent(t, "claude"); ag.Source != api.AgentSourceBuiltin {
		t.Errorf("the built-in agent is not back: %+v", ag)
	}
}

// TestUserAgentKit makes an agent from a kit. The grant of sandpit agent add
// covers the permissions, so the create waits for no approval.
func TestUserAgentKit(t *testing.T) {
	d := NewDaemon(t)
	ref, _ := newE2EKit(t, d, e2eKit{})
	d.MustRun(t, "agent", "add", ref, "--name", "kitty", "--yes")
	if ag := d.agent(t, "kitty"); ag.Kits == nil || len(*ag.Kits) != 1 || (*ag.Kits)[0].Ref != ref {
		t.Fatalf("agent %+v", ag)
	}
	name := UniqueName("kitty")
	sb := d.createUserAgent(t, "kitty", name, NewWorkspace(t))
	if sb.Agent != "kitty" || sb.Kit == nil || !slices.Equal(sb.Kit.Refs, []string{ref}) {
		t.Errorf("sandbox %+v, kit %+v", sb, sb.Kit)
	}
	d.Sh(t, name, "test -f /etc/os-release")
}
