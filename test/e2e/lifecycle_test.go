//go:build e2e

package e2e

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// stateTimeout is the time for a sandbox to reach a state.
const stateTimeout = 2 * time.Minute

// tableRow finds the row of a table that starts with name, and returns its
// columns.
func tableRow(out, name string) []string {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) > 0 && f[0] == name {
			return f
		}
	}
	return nil
}

// listJSON runs "sandpit ls --format json" with args and returns the
// sandboxes.
func listJSON(t *testing.T, d *Daemon, args ...string) []api.Sandbox {
	t.Helper()
	r := d.MustRun(t, append([]string{"ls", "--format", "json"}, args...)...)
	var list []api.Sandbox
	if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil {
		t.Fatalf("ls JSON: %v\n%s", err, r)
	}
	return list
}

func findSandbox(list []api.Sandbox, name string) *api.Sandbox {
	for i := range list {
		if list[i].Name == name {
			return &list[i]
		}
	}
	return nil
}

func TestLifecycle(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	name := UniqueName("life")

	// Create: the sandbox is ready at once and runs.
	start := time.Now()
	r := d.Run(t, "create", "shell", ws, "--template", Template(), "--name", name)
	if r.Code != 0 {
		t.Fatalf("create: %s", r)
	}
	d.CleanupSandbox(t, name)
	t.Logf("create took %v", time.Since(start).Round(time.Millisecond))
	if !strings.Contains(r.Stdout, "Sandbox "+name+" is ready (running).") {
		t.Errorf("create output: %s", r)
	}

	// ls shows the running sandbox in the table, with -q and in JSON.
	r = d.MustRun(t, "ls")
	// The column ACTIVITY is there only when the daemon knows the state of
	// an agent, for example "starting (0s)".
	if !regexp.MustCompile(`(?m)^NAME\s+AGENT\s+STATE(\s+ACTIVITY)?\s+MODE\s+WORKSPACE\s+BACKEND\s+PORTS\s+LAST USED\s+CREATED$`).MatchString(r.Stdout) {
		t.Errorf("ls has no header:\n%s", r.Stdout)
	}
	row := tableRow(r.Stdout, name)
	if i := slices.Index(row, "direct"); i > 3 && strings.Contains(r.Stdout, " ACTIVITY ") {
		row = slices.Delete(row, 3, i)
	}
	if len(row) < 6 || row[1] != "shell" || row[2] != "running" || row[3] != "direct" || row[4] != ws || row[5] != Backend() {
		t.Errorf("ls row of %s: %q\n%s", name, row, r.Stdout)
	}
	if out := d.MustRun(t, "ls", "-q").Stdout; !slices.Contains(strings.Fields(out), name) {
		t.Errorf("ls -q has no %s:\n%s", name, out)
	}
	sb := findSandbox(listJSON(t, d), name)
	if sb == nil {
		t.Fatalf("ls --format json has no %s", name)
	}
	if sb.Agent != "shell" || sb.State != api.SandboxStateRunning || sb.Mode != api.Direct ||
		sb.Workspace == nil || *sb.Workspace != ws || sb.Backend != Backend() || len(sb.Id) != 12 {
		t.Errorf("ls JSON of %s: %+v", name, sb)
	}
	if sb.Workdir == nil || *sb.Workdir != ws {
		t.Errorf("the workdir of a direct sandbox is not the workspace: %v", sb.Workdir)
	}
	if len(sb.Mounts) == 0 || sb.Mounts[0].Source != ws || sb.Mounts[0].Destination != ws {
		t.Errorf("the workspace mount is not at the same path: %+v", sb.Mounts)
	}
	if templateCache.ref != "" && sb.Template.Ref != templateCache.ref {
		t.Errorf("template %q, want %q", sb.Template.Ref, templateCache.ref)
	}
	id := sb.Id
	if procs := d.ProcessesOf(id); len(procs) == 0 {
		t.Errorf("no host process has the runtime folder of sandbox %s", id)
	}

	// inspect, as a table and in JSON, by name and by ID.
	r = d.MustRun(t, "inspect", name)
	for _, want := range []string{"Name:", "ID:", "State:", "Workspace:", "Backend:", "Template:", "Agent session:"} {
		if !strings.Contains(r.Stdout, want) {
			t.Errorf("inspect has no %q:\n%s", want, r.Stdout)
		}
	}
	for _, re := range []string{`(?m)^ID:\s+` + id + `$`, `(?m)^State:\s+running$`, `(?m)^Agent:\s+shell$`, `(?m)^Agent session:\s+running$`} {
		if !regexp.MustCompile(re).MatchString(r.Stdout) {
			t.Errorf("inspect does not match %s:\n%s", re, r.Stdout)
		}
	}
	r = d.MustRun(t, "inspect", "--format", "json", id)
	var insp []api.Sandbox
	if err := json.Unmarshal([]byte(r.Stdout), &insp); err != nil || len(insp) != 1 {
		t.Fatalf("inspect JSON: %v\n%s", err, r)
	}
	if insp[0].Name != name || insp[0].AgentSession == nil || !insp[0].AgentSession.Running {
		t.Errorf("inspect JSON: %+v", insp[0])
	}
	if r := d.Run(t, "inspect", "no-such-sandbox"); r.Code != 125 || !strings.Contains(r.Stderr, "no sandbox") {
		t.Errorf("inspect of an unknown sandbox: %s", r)
	}

	// Create again: by name, and by the workspace and the agent. Both
	// give the sandbox that exists.
	for _, args := range [][]string{
		{"--format", "json", "create", "shell", ws, "--template", Template(), "--name", name},
		{"--format", "json", "create", "shell", ws, "--template", Template()},
	} {
		r := d.MustRun(t, args...)
		var again api.Sandbox
		if err := json.Unmarshal([]byte(r.Stdout), &again); err != nil {
			t.Fatalf("create JSON: %v\n%s", err, r)
		}
		if again.Id != id || again.Name != name {
			t.Errorf("create of an existing sandbox gave %s (%s), want %s (%s)", again.Name, again.Id, name, id)
		}
	}
	if n := countNamed(listJSON(t, d, "-a"), ws); n != 1 {
		t.Errorf("%d sandboxes for the workspace, want 1", n)
	}

	// rm of a running sandbox needs -f.
	r = d.Run(t, "rm", name)
	if r.Code != 125 || !strings.Contains(r.Stderr, "sandpit rm -f "+name) {
		t.Errorf("rm of a running sandbox: %s", r)
	}

	// Stop: the disk stays, ls hides it, ls -a shows it.
	r = d.MustRun(t, "stop", "-t", "2", name)
	if strings.TrimSpace(r.Stdout) != name {
		t.Errorf("stop output: %s", r)
	}
	d.WaitState(t, name, api.SandboxStateStopped, stateTimeout)
	if row := tableRow(d.MustRun(t, "ls").Stdout, name); row != nil {
		t.Errorf("ls shows a stopped sandbox: %q", row)
	}
	if row := tableRow(d.MustRun(t, "ls", "-a").Stdout, name); len(row) < 3 || row[2] != "stopped" {
		t.Errorf("ls -a row: %q", row)
	}
	if left := waitNoProcesses(d.Paths.SandboxRuntimeDir(id)+"/", processTimeout); len(left) > 0 {
		t.Errorf("processes of the stopped sandbox are left:\n%s", formatProcs(left))
	}
	r = d.Run(t, "exec", "--no-start", name, "--", "true")
	if r.Code != 125 || !strings.Contains(r.Stderr, "is not running") || !strings.Contains(r.Stderr, "sandpit start "+name) {
		t.Errorf("exec --no-start in a stopped sandbox: %s", r)
	}

	// Start: it runs again, and exec works.
	r = d.MustRun(t, "start", name)
	if !strings.Contains(r.Stdout, name) {
		t.Errorf("start output: %s", r)
	}
	if sb := d.Inspect(t, name); sb.State != api.SandboxStateRunning {
		t.Fatalf("state after start: %s", sb.State)
	}
	if out := d.Sh(t, name, "echo started"); out != "started\n" {
		t.Errorf("exec after start: %q", out)
	}

	// With no --no-start, exec starts the sandbox. It tells so on stderr,
	// so stdout has only the output of the command.
	d.MustRun(t, "stop", "-t", "1", name)
	d.WaitState(t, name, api.SandboxStateStopped, stateTimeout)
	if r := d.Exec(t, name, "echo", "again"); r.Code != 0 || r.Stdout != "again\n" || r.Stderr == "" {
		t.Errorf("exec that starts the sandbox: %s", r)
	}
	if sb := d.Inspect(t, name); sb.State != api.SandboxStateRunning {
		t.Errorf("state after exec: %s", sb.State)
	}

	// rm -f removes a running sandbox, its processes and its disk.
	r = d.MustRun(t, "rm", "-f", name)
	if strings.TrimSpace(r.Stdout) != name {
		t.Errorf("rm output: %s", r)
	}
	if left := waitNoProcesses(d.Paths.SandboxRuntimeDir(id)+"/", processTimeout); len(left) > 0 {
		t.Errorf("processes are left after rm -f:\n%s", formatProcs(left))
	}
	if findSandbox(listJSON(t, d, "-a"), name) != nil {
		t.Errorf("ls -a shows the removed sandbox")
	}
	Poll(t, 30*time.Second, "the sandbox data folder is removed", func() error {
		return mustNotExist(d.Paths.SandboxDataDir(id))
	})
	if r := d.Run(t, "rm", name); r.Code != 125 || !strings.Contains(r.Stderr, "no sandbox") {
		t.Errorf("rm of a removed sandbox: %s", r)
	}
}

func countNamed(list []api.Sandbox, ws string) int {
	n := 0
	for _, sb := range list {
		if sb.Workspace != nil && *sb.Workspace == ws {
			n++
		}
	}
	return n
}

func TestCreateNoStartAndDefaultName(t *testing.T) {
	d := Shared(t)
	parent := NewWorkspace(t)
	ws := filepath.Join(parent, "My_Project")
	mkdir(t, ws)

	// With no --name, the name is <agent>-<folder name>, changed to a
	// valid name.
	sb := d.Create(t, "shell", ws, "--no-start")
	if sb.State != api.SandboxStateStopped {
		t.Errorf("state after create --no-start: %s", sb.State)
	}
	if !regexp.MustCompile(`^shell-my-project(-[0-9a-f]{4})?$`).MatchString(sb.Name) {
		t.Errorf("default name %q, want shell-my-project", sb.Name)
	}
	if procs := d.ProcessesOf(sb.Id); len(procs) > 0 {
		t.Errorf("a sandbox made with --no-start has processes:\n%s", strings.Join(procs, "\n"))
	}
	d.MustRun(t, "start", sb.Name)
	if out := d.Sh(t, sb.Name, "echo ok"); out != "ok\n" {
		t.Errorf("exec: %q", out)
	}
}

func TestSandboxNames(t *testing.T) {
	d := Shared(t)
	for _, bad := range []struct{ name, why string }{
		{"a", "must have 2 to 63 characters"},
		{strings.Repeat("a", 64), "must have 2 to 63 characters"},
		{"default", "is reserved"},
		{"global", "is reserved"},
		{"system", "is reserved"},
		{"-bad", "is not valid"},
		{"bad-", "is not valid"},
		{"x..y", "is not valid"},
		{"has space", "is not valid"},
		{"under_score", "is not valid"},
		{"0123456789ab", "looks like a sandbox ID"},
	} {
		r := d.Run(t, "create", "shell", "--mode", "mountless", "--no-start", "--template", Template(), "--name", bad.name)
		if r.Code != 125 || !strings.Contains(r.Stderr, bad.why) {
			t.Errorf("name %q: want exit code 125 and %q: %s", bad.name, bad.why, r)
		}
		if r.Code == 0 {
			d.CleanupSandbox(t, bad.name)
		}
	}
	for _, good := range []string{"ab", "ok.name-" + UniqueName("x"), "x" + strings.Repeat("1", 62)} {
		sb := d.Create(t, "shell", "--mode", "mountless", "--no-start", "--name", good)
		if sb.Name != good {
			t.Errorf("name %q became %q", good, sb.Name)
		}
	}
	// A name that a sandbox for another workspace has is refused.
	ws := NewWorkspace(t)
	r := d.Run(t, "create", "shell", ws, "--template", Template(), "--name", "ab")
	if r.Code == 0 {
		t.Errorf("create with the name of a sandbox for another workspace worked: %s", r)
	}
}

func TestPrune(t *testing.T) {
	d := NewDaemon(t)
	running := d.CreateShell(t, "")
	stopped1 := d.CreateShell(t, "", "--no-start")
	stopped2 := d.CreateShell(t, NewWorkspace(t))
	d.MustRun(t, "stop", "-t", "1", stopped2.Name)

	// With no terminal, prune needs -f.
	r := d.Run(t, "prune")
	if r.Code != 125 || !strings.Contains(r.Stderr, "sandpit prune -f") {
		t.Errorf("prune with no confirmation: %s", r)
	}
	if n := len(listJSON(t, d, "-a")); n != 3 {
		t.Fatalf("prune with no confirmation removed sandboxes: %d left", n)
	}

	r = d.MustRun(t, "prune", "-f")
	for _, n := range []string{stopped1.Name, stopped2.Name} {
		if !strings.Contains(r.Stdout, n) {
			t.Errorf("prune output has no %s: %s", n, r)
		}
	}
	list := listJSON(t, d, "-a")
	if len(list) != 1 || list[0].Name != running.Name {
		t.Errorf("after prune: %+v", list)
	}
	r = d.MustRun(t, "prune", "-f")
	if !strings.Contains(r.Stderr, "No stopped sandboxes.") {
		t.Errorf("second prune: %s", r)
	}
}
