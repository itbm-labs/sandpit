package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// setAgent changes an agent of the fake daemon.
func (h *harness) setAgent(name string, change func(*api.AgentInfo)) {
	h.t.Helper()
	h.srv.Lock()
	defer h.srv.Unlock()
	i := slices.IndexFunc(h.srv.Agents, func(a api.AgentInfo) bool { return a.Name == name })
	if i < 0 {
		h.t.Fatalf("no agent %s", name)
	}
	change(&h.srv.Agents[i])
}

// updates returns the agent updates that the fake daemon accepted.
func (h *harness) updates() []clienttest.AgentUpdate {
	h.srv.Lock()
	defer h.srv.Unlock()
	return slices.Clone(h.srv.AgentUpdates)
}

// hasTexts checks that got has each text.
func hasTexts(t *testing.T, what, got string, texts ...string) {
	t.Helper()
	for _, s := range texts {
		if !strings.Contains(got, s) {
			t.Errorf("%s has no %q:\n%s", what, s, got)
		}
	}
}

// agentRows returns the rows of a table of agents, by the name of the agent.
// One space is between the words.
func agentRows(out string) map[string]string {
	rows := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) > 0 {
			rows[f[0]] = strings.Join(f[1:], " ")
		}
	}
	return rows
}

func TestAgentLs(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "agent", "ls")
	rows := agentRows(h.out())
	for name, want := range map[string]string{
		"AGENT":  "SOURCE VERSION SETTING NEWEST CHECKED TEMPLATE",
		"claude": "built-in 2.1.0 pinned - - build at first use",
		"codex":  "built-in 0.100.0 pinned - - build at first use",
		"shell":  "built-in - - - - pull at first use",
	} {
		if rows[name] != want {
			t.Errorf("%s: %q, want %q", name, rows[name], want)
		}
	}
	if len(rows) != len(agents.Builtin())+1 {
		t.Errorf("%d rows:\n%s", len(rows), h.out())
	}
	if h.errs() != "To look for newer versions, run: sandpit agent update --check\n" {
		t.Errorf("stderr = %q", h.errs())
	}
	for _, r := range h.srv.RequestsTo("GET", "/v1/agents") {
		if r.Query != "" {
			t.Errorf("ls asks for a check: %q", r.Query)
		}
	}

	h.setAgent("claude", func(a *api.AgentInfo) {
		a.LatestVersion, a.CheckedAt, a.TemplateReady = ptr("2.2.0"), ptr(time.Now().Add(-3*time.Hour)), true
	})
	h.setAgent("codex", func(a *api.AgentInfo) {
		// A template of the settings. Its version can be newer than the one
		// of the vendor, and Sandpit cannot update it.
		a.CustomTemplate, a.VersionSetting, a.Version, a.Template = true, nil, ptr("0.1.0"), ptr("docker.io/acme/codex:1")
		a.LatestVersion, a.CheckedAt = ptr("0.101.0"), ptr(time.Now())
	})
	h.mustRun(0, "agent", "ls")
	rows = agentRows(h.out())
	if a, b := rows["claude"], rows["codex"]; a != "built-in 2.1.0 pinned 2.2.0 3 hours ago ready" || b != "built-in 0.1.0 custom template 0.101.0 just now pull at first use" {
		t.Errorf("claude %q, codex %q", a, b)
	}
	if h.errs() != "Newer versions: claude 2.2.0. To use the newest version in new sandboxes, run: sandpit agent update claude\n" {
		t.Errorf("stderr = %q", h.errs())
	}

	// The setting latest before the first check.
	h.setAgent("claude", func(a *api.AgentInfo) {
		a.VersionSetting, a.Version, a.LatestVersion, a.CheckedAt, a.Template = ptr("latest"), nil, nil, nil, nil
	})
	h.mustRun(0, "agents", "list")
	if got := agentRows(h.out())["claude"]; !strings.HasPrefix(got, "built-in unknown latest ") {
		t.Errorf("claude %q", got)
	}

	h.mustRun(0, "-q", "agent", "ls")
	var names []string
	for _, ag := range agents.Builtin() {
		names = append(names, ag.Name)
	}
	slices.Sort(names)
	if h.out() != strings.Join(names, "\n")+"\n" || h.errs() != "" {
		t.Errorf("quiet: %q, %q", h.out(), h.errs())
	}
	h.mustRun(0, "--format", "json", "agent", "ls")
	var list []api.AgentInfo
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list) != len(names) || list[1].Name != "claude" {
		t.Errorf("json: %v, %s", err, h.out())
	}
	h.mustRun(125, "agent", "ls", "claude")
}

func TestAgentUpdateCheck(t *testing.T) {
	h := newHarness(t)
	h.srv.AgentNewest = map[string]string{"claude": "2.2.0", "codex": "0.100.0"}
	h.mustRun(0, "agent", "update", "--check")
	rows := agentRows(h.out())
	if a, b := rows["claude"], rows["codex"]; !strings.HasPrefix(a, "built-in 2.1.0 pinned 2.2.0 ") || !strings.HasPrefix(b, "built-in 0.100.0 pinned 0.100.0 ") {
		t.Errorf("claude %q, codex %q", a, b)
	}
	hasTexts(t, "stderr", h.errs(), "Newer versions: claude 2.2.0. To use the newest version in new sandboxes, run: sandpit agent update AGENT\n")

	// The command names only the agents that the user has.
	h.srv.Lock()
	h.srv.AgentNewest["codex"] = "0.101.0"
	h.srv.Unlock()
	h.setAgent("codex", func(a *api.AgentInfo) { a.TemplateReady = true })
	h.mustRun(0, "agent", "update", "--check")
	hasTexts(t, "stderr", h.errs(), "Newer versions: claude 2.2.0, codex 0.101.0. ", "run: sandpit agent update codex\n")
	h.srv.Lock()
	h.srv.AgentNewest["codex"] = "0.100.0"
	h.srv.Unlock()

	// One agent, with no newer version.
	h.mustRun(0, "agent", "update", "--check", "codex", "codex")
	if strings.Contains(h.out(), "claude") || strings.Count(h.out(), "codex") != 1 {
		t.Errorf("stdout = %q", h.out())
	}
	hasTexts(t, "stderr", h.errs(), "There are no newer versions.\n")

	// The vendor of one agent does not answer.
	h.srv.Lock()
	h.srv.AgentCheckErrors = map[string]string{"codex": "cannot get the newest version of codex:\nno route"}
	h.srv.Unlock()
	h.mustRun(0, "agent", "update", "--check")
	hasTexts(t, "stderr", h.errs(), "Warning: cannot get the newest version of codex:\\nno route\n", "Newer versions: claude 2.2.0.")
	h.mustRun(125, "agent", "update", "--check", "codex")
	hasTexts(t, "stderr", h.errs(), "Error: Sandpit could not get the newest versions\n", "Hint: Check the network")

	h.mustRun(125, "agent", "update", "--check", "nope")
	hasTexts(t, "stderr", h.errs(), `Error: unknown agent "nope"`, "Use one of these names: antigravity, claude, codex, ")
	if got := h.updates(); len(got) != 0 {
		t.Errorf("a check starts updates: %+v", got)
	}
}

func TestAgentUpdate(t *testing.T) {
	h := newHarness(t)
	h.srv.AgentNewest = map[string]string{"claude": "2.2.0", "codex": "0.101.0"}
	old := officialtemplates.Registry + "/claude-code:0123456789ab"
	unused := officialtemplates.Registry + "/claude-code:ba9876543210"
	h.srv.Templates = append(h.srv.Templates,
		api.Template{Id: "t-old", Ref: old, Agent: ptr("claude"), AgentVersion: ptr("2.1.0"), InUse: true},
		api.Template{Id: "t-unused", Ref: unused, Agent: ptr("claude"), AgentVersion: ptr("2.0.0")},
		api.Template{Id: "t-mine", Ref: "docker.io/library/mine:1", Agent: ptr("claude")})
	h.srv.AddSandbox(api.Sandbox{Name: "claude-app", Agent: "claude", Template: api.TemplateRef{Ref: old}})
	h.srv.AddSandbox(api.Sandbox{Name: "claude-mine", Agent: "claude", Template: api.TemplateRef{Ref: "docker.io/library/mine:1"}})

	h.mustRun(0, "agent", "update", "claude")
	if h.out() != "New sandboxes get claude 2.2.0 (before: 2.1.0).\n" {
		t.Errorf("stdout = %q", h.out())
	}
	hasTexts(t, "stderr", h.errs(),
		"The Sandpit project did not test claude 2.2.0. To use the tested version again, run: sandpit agent update claude --version pinned\n",
		"The sandbox claude-app (claude 2.1.0) keeps the version that it has.",
		"sandpit rm claude-app, then sandpit run claude in the same folder.",
		"No sandbox uses these templates of other versions. To free disk space, run: sandpit template rm "+unused+"\n")
	if strings.Contains(h.errs(), "claude-mine") || strings.Contains(h.errs(), "mine:1") {
		t.Errorf("the hints have a custom template: %s", h.errs())
	}
	if got, want := h.updates(), []clienttest.AgentUpdate{{Name: "claude"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("updates = %+v", got)
	}

	// The same version again.
	h.mustRun(0, "agent", "update", "claude")
	if h.out() != "New sandboxes get claude 2.2.0, as before.\n" {
		t.Errorf("stdout = %q", h.out())
	}

	// More than one agent, and more than one old sandbox.
	h.srv.AddSandbox(api.Sandbox{Name: "claude-web", Agent: "claude", Template: api.TemplateRef{Ref: officialtemplates.Registry + "/claude-code:aaaaaaaaaaaa"}})
	h.mustRun(0, "agent", "update", "claude", "codex", "--version", "latest")
	hasTexts(t, "stdout", h.out(),
		"New sandboxes get claude 2.2.0, as before. Sandpit looks for a newer version each day, when you make a sandbox.\n",
		"New sandboxes get codex 0.101.0 (before: 0.100.0). Sandpit looks")
	hasTexts(t, "stderr", h.errs(),
		"did not test claude 2.2.0, codex 0.101.0. To use the tested version again, run: sandpit agent update claude codex --version pinned\n",
		"These sandboxes keep the version that they have: claude-app (claude 2.1.0), claude-web (claude of an older template).",
		"sandpit rm NAME, then sandpit run claude in the same folder.")

	// Back to the version that the project tested.
	h.mustRun(0, "agent", "update", "codex", "--version", "pinned")
	if h.out() != "New sandboxes get codex 0.100.0 (before: 0.101.0).\n" || strings.Contains(h.errs(), "did not test") {
		t.Errorf("stdout = %q, stderr = %q", h.out(), h.errs())
	}

	h.mustRun(0, "-q", "agent", "update", "claude", "codex")
	if h.out() != "claude\ncodex\n" || h.errs() != "" {
		t.Errorf("quiet: %q, %q", h.out(), h.errs())
	}
	h.mustRun(0, "--format", "json", "agent", "update", "codex", "--version", "0.99.0")
	var list []api.AgentInfo
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list) != 1 || str(list[0].Version) != "0.99.0" || str(list[0].VersionSetting) != "0.99.0" {
		t.Errorf("json: %v, %s", err, h.out())
	}
}

// With no AGENT, update changes only the agents that the user has.
func TestAgentUpdateAll(t *testing.T) {
	h := newHarness(t)
	h.srv.AgentNewest = map[string]string{"claude": "2.2.0", "codex": "0.101.0"}
	h.mustRun(125, "agent", "update")
	hasTexts(t, "stderr", h.errs(), "Error: no agent has a template on the host", "Hint: Name the agent, for example: sandpit agent update claude\n")

	h.setAgent("claude", func(a *api.AgentInfo) { a.TemplateReady = true })
	h.srv.Lock()
	h.srv.Templates = append(h.srv.Templates, api.Template{Id: "t-base", Ref: officialtemplates.DefaultBaseImage()})
	h.srv.Unlock()
	h.mustRun(0, "agent", "update")
	if got, want := h.updates(), []clienttest.AgentUpdate{{Name: "claude"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("updates = %+v", got)
	}

	h.setAgent("claude", func(a *api.AgentInfo) { a.CustomTemplate = true })
	h.setAgent("codex", func(a *api.AgentInfo) { a.VersionSetting = ptr("latest") })
	h.mustRun(0, "agent", "update")
	hasTexts(t, "stderr", h.errs(), "Skipped claude: the settings have a template for this agent.\n")
	if got := h.updates(); len(got) != 2 || got[1].Name != "codex" {
		t.Errorf("updates = %+v", got)
	}
}

func TestAgentUpdateErrors(t *testing.T) {
	h := newHarness(t)
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"claude", "--version", " "}, "--version is empty"},
		{[]string{"claude", "--version", "latest", "--check"}, "it does not work with --version"},
		{[]string{"--version", "latest"}, "--version needs an AGENT"},
		{[]string{"claude", "codex", "--version", "1.2.3"}, "a version number is for one AGENT"},
		{[]string{""}, "the name of an AGENT is empty"},
	} {
		h.mustRun(125, append([]string{"agent", "update"}, tt.args...)...)
		hasTexts(t, "stderr", h.errs(), tt.want)
	}
	h.mustRun(125, "agent", "update", "claude", "nope")
	hasTexts(t, "stderr", h.errs(), `Error: unknown agent "nope"`)
	h.mustRun(125, "agent", "update", "shell")
	hasTexts(t, "stderr", h.errs(), "Error: the agent shell has no version")
	if got := h.updates(); len(got) != 0 {
		t.Errorf("updates = %+v", got)
	}

	// One update fails, and the next one continues.
	h.setAgent("claude", func(a *api.AgentInfo) { a.CustomTemplate = true })
	h.srv.Lock()
	h.srv.AgentNewest = map[string]string{"codex": "0.101.0"}
	h.srv.Unlock()
	h.mustRun(125, "agent", "update", "claude", "codex")
	hasTexts(t, "stderr", h.errs(), "Error: claude: the settings have a template for the agent claude")
	hasTexts(t, "stdout", h.out(), "New sandboxes get codex 0.101.0")

	h.srv.Lock()
	h.srv.FailUpdate = &api.Error{Code: "not_found", Message: "codex has no version 9.9.9", Hint: ptr("Check the version number.")}
	h.srv.Unlock()
	h.mustRun(125, "agent", "update", "codex", "--version", "9.9.9")
	hasTexts(t, "stderr", h.errs(), "Error: codex has no version 9.9.9\n", "Hint: Check the version number.\n")
	if h.out() != "" {
		t.Errorf("stdout = %q", h.out())
	}
}

// A daemon without the endpoints is older than the CLI.
func TestAgentOldDaemon(t *testing.T) {
	for name, tc := range map[string]struct {
		remote bool
		hint   string
	}{
		"local":  {hint: "sandpit daemon restart"},
		"remote": {remote: true, hint: "Install the Sandpit version of this CLI on the server"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			mustRun := h.mustRun
			if tc.remote {
				mh := newMappedHarness(t)
				h, mustRun = mh.harness, mh.mustRun
			}
			h.srv.Lock()
			h.srv.Info.Features = &[]string{api.FeatureOfficialTemplates}
			h.srv.Unlock()
			for _, args := range [][]string{{"ls"}, {"update"}, {"update", "claude"}, {"update", "--check"}} {
				mustRun(125, append([]string{"agent"}, args...)...)
				hasTexts(t, "stderr", h.errs(), "Error: the daemon does not know the versions of the agents, because it is older than this CLI\n", tc.hint)
			}
		})
	}
}

// Ctrl-C cancels the update on the daemon, and starts no other update.
func TestAgentUpdateCancel(t *testing.T) {
	for _, names := range [][]string{{"claude"}, {"claude", "codex"}} {
		t.Run(fmt.Sprint(len(names)), func(t *testing.T) {
			h := newHarness(t)
			h.srv.OpPolls = 1 << 30
			done := make(chan int, 1)
			go func() { done <- h.run(append([]string{"agent", "update"}, names...)...) }()
			running := func() (id string) {
				h.srv.Lock()
				defer h.srv.Unlock()
				for _, op := range h.srv.Operations {
					if op.Kind == api.OperationKindAgentUpdate && op.State == api.OperationStateRunning {
						id = op.Id
					}
				}
				return id
			}
			waitUntil(t, "the wait for the update", func() bool { return running() != "" })
			id := running()
			waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
			if code := <-done; code != exitInterrupted {
				t.Errorf("exit %d", code)
			}
			hasTexts(t, "stderr", h.errs(), "Error: the agent update was cancelled\n", "sandpit agent ls")
			if n := cancels(h, id); n != 1 {
				t.Errorf("%d cancels", n)
			}
			if got := h.updates(); len(got) != 1 {
				t.Errorf("updates = %+v", got)
			}
		})
	}
}

func TestAgentCompletion(t *testing.T) {
	a := newApp(Deps{})
	names, dir := a.agentUpdateCmd().ValidArgsFunction(nil, []string{"claude"}, "")
	if slices.Contains(names, "claude") || !slices.Contains(names, "codex") || slices.Contains(names, "shell") || dir != cobra.ShellCompDirectiveNoFileComp {
		t.Errorf("completion = %q, %v", names, dir)
	}
}

// template build --official makes the version of the settings.
func TestBuildOfficialVersion(t *testing.T) {
	h := newHarness(t)
	build := []string{"-q", "template", "build", "--official", "claude-code"}
	pinned := mustOfficialRef(t, "claude-code", officialtemplates.DefaultBaseImage())
	want := func(ref string) {
		t.Helper()
		h.mustRun(0, build...)
		h.srv.Lock()
		pulls := slices.Clone(h.srv.Pulls)
		h.srv.Unlock()
		// The daemon knows the version and the base image of the settings.
		if len(pulls) == 0 || pulls[len(pulls)-1] != "claude@" || h.out() != ref+"\n" {
			t.Errorf("pulls %q, stdout %q, want %s", pulls, h.out(), ref)
		}
		if got := h.updates(); len(got) != 0 {
			t.Errorf("updates = %+v", got)
		}
	}
	want(pinned)
	// A version of the settings.
	known := officialtemplates.Registry + "/claude-code:2-0-0"
	h.setAgent("claude", func(a *api.AgentInfo) {
		a.VersionSetting, a.Version, a.Template = ptr("2.0.0"), ptr("2.0.0"), &known
	})
	want(known)
	// A template of the settings does not change the official template.
	h.setAgent("claude", func(a *api.AgentInfo) {
		a.CustomTemplate, a.VersionSetting, a.Template = true, nil, ptr("docker.io/library/mine:1")
	})
	want(pinned)
}
