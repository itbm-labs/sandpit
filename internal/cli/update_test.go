package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// jsonBody returns the JSON body of the last request of method to path.
func (h *harness) jsonBody(method, path string) map[string]any {
	h.t.Helper()
	reqs := h.srv.RequestsTo(method, path)
	if len(reqs) == 0 {
		h.t.Fatalf("no %s %s request", method, path)
	}
	var m map[string]any
	if err := json.Unmarshal(reqs[len(reqs)-1].Body, &m); err != nil {
		h.t.Fatal(err)
	}
	return m
}

func TestUpdate(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", State: api.SandboxStateStopped, Mounts: []api.Mount{{Source: "/old", Destination: "/old"}}})
	ws := h.workspace("shared")

	h.mustRun(0, "update", "box", "--cpus", "4", "--memory", "8GiB", "--disk", "64GiB", "--env", "A=1", "--rm-env", "B",
		"--mount", ws+":/shared:ro", "--rm-mount", "/old/", "--shadow", "node_modules", "--rm-shadow", "target",
		"--restart", "unless-stopped", "--idle-timeout", "90m", "--rm=false")
	got := h.jsonBody("PATCH", "/v1/sandboxes/box")
	want := map[string]any{
		"resources":            map[string]any{"cpus": 4.0, "memory_bytes": float64(8 << 30), "disk_bytes": float64(64 << 30)},
		"env":                  map[string]any{"A": "1"},
		"remove_env":           []any{"B"},
		"add_mounts":           []any{map[string]any{"source": ws, "destination": "/shared", "read_only": true}},
		"remove_mounts":        []any{"/old"},
		"add_shadows":          []any{"node_modules"},
		"remove_shadows":       []any{"target"},
		"restart_policy":       "unless-stopped",
		"idle_timeout_seconds": 5400.0,
		"auto_remove":          false,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("body = %#v", got)
	}
}

// TestUpdateEnvOptions checks that update reads the variables as create does,
// and refuses a credential of this computer.
func TestUpdateEnvOptions(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", State: api.SandboxStateStopped})
	h.env["FROM_HOST"], h.env["ANTHROPIC_API_KEY"] = "host value", "sk-real"
	file := filepath.Join(t.TempDir(), "app.env")
	if err := os.WriteFile(file, []byte("MODE=dev\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "update", "box", "--env-file", file, "-e", "FROM_HOST", "-e", "A=1")
	if got, want := h.jsonBody("PATCH", "/v1/sandboxes/box"), map[string]any{"env": map[string]any{"MODE": "dev", "FROM_HOST": "host value", "A": "1"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("body = %#v, want %#v", got, want)
	}
	h.mustRun(125, "update", "box", "-e", "ANTHROPIC_API_KEY")
	if !strings.Contains(h.errs(), "is a variable of the credential service anthropic") || strings.Contains(h.errs(), "sk-real") {
		t.Errorf("stderr = %q", h.errs())
	}
	if n := len(h.srv.RequestsTo("PATCH", "/v1/sandboxes/box")); n != 1 {
		t.Errorf("%d updates", n)
	}
}

func TestUpdateRestartNote(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", State: api.SandboxStateStopped})
	h.srv.AddSandbox(api.Sandbox{Name: "live", Agent: "claude", Resources: api.Resources{Cpus: ptr(2), MemoryBytes: ptr(int64(4 << 30)), DiskBytes: ptr(int64(64 << 30))}})

	// A sandbox that is stopped has the settings at once.
	h.mustRun(0, "update", "box", "--memory", "8GiB")
	if h.out() != "Sandbox box is updated (stopped).\n" || strings.Contains(h.errs(), "restart") {
		t.Errorf("stopped: %q, %q", h.out(), h.errs())
	}
	// A sandbox that runs needs a restart.
	h.mustRun(0, "update", "live", "--memory", "8GiB", "--cpus", "1", "--env", "TOKEN=hunter2")
	if h.out() != "Sandbox live is updated (running).\n" ||
		!strings.Contains(h.errs(), "it gets these settings at its next start: 1 CPU, 8.0 GiB memory, environment variables TOKEN. To apply them now, run: sandpit restart live") ||
		strings.Contains(h.errs(), "hunter2") {
		t.Errorf("running: %q, %q", h.out(), h.errs())
	}
	h.mustRun(0, "inspect", "live")
	if got := inspectRow(h.out(), "After a restart:"); got != "1 CPU, 8.0 GiB memory, environment variables TOKEN (run: sandpit restart live)" {
		t.Errorf("inspect: %q", got)
	}
	// The other limits do not wait.
	h.mustRun(0, "inspect", "live", "--format", "json")
	var sbs []api.Sandbox
	if err := json.Unmarshal([]byte(h.out()), &sbs); err != nil || len(sbs) != 1 {
		t.Fatalf("%v: %q", err, h.out())
	}
	if r := client.AfterStart(sbs[0]).Resources; *r.Cpus != 1 || *r.MemoryBytes != 8<<30 || *r.DiskBytes != 64<<30 {
		t.Errorf("after the start: %+v", r)
	}
	h.mustRun(0, "restart", "live")
	h.mustRun(0, "inspect", "live")
	if got := inspectRow(h.out(), "After a restart:"); got != "" {
		t.Errorf("inspect after the restart: %q", got)
	}
	// These settings apply at once.
	h.mustRun(0, "update", "live", "--idle-timeout", "2h", "--rm")
	if strings.Contains(h.errs(), "restart") {
		t.Errorf("idle timeout: %q", h.errs())
	}
	h.mustRun(0, "inspect", "live")
	if inspectRow(h.out(), "Idle timeout:") != "2h" || inspectRow(h.out(), "Automatic removal:") == "" {
		t.Errorf("inspect:\n%s", h.out())
	}
	h.mustRun(0, "update", "live", "--idle-timeout", "off", "--rm=false", "--restart", "unless-stopped")
	h.mustRun(0, "inspect", "live")
	if inspectRow(h.out(), "Idle timeout:") != "" || inspectRow(h.out(), "Restart policy:") != "unless-stopped" {
		t.Errorf("inspect:\n%s", h.out())
	}

	// JSON is a list, as for inspect. A sandbox that does not exist gives
	// an error for its name only.
	h.mustRun(125, "update", "box", "none", "--cpus", "2", "--json")
	if l := h.jsonSandboxes(); len(l) != 1 || l[0].Name != "box" || !strings.Contains(h.errs(), "none") {
		t.Errorf("json: %q, %q", h.out(), h.errs())
	}
}

func TestUpdateUsage(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"box"}, "needs a setting to change, for example --memory 8GiB"},
		{[]string{"--cpus", "2"}, "takes one or more sandbox NAMEs"},
		{[]string{"box", "--cpus", "0.5"}, "whole CPUs"},
		{[]string{"box", "--memory", "lots"}, "use a size such as 4GiB"},
		{[]string{"box", "--env", "=A"}, "use K=V"},
		{[]string{"box", "--restart", "always"}, `unknown --restart "always": use no or unless-stopped`},
		{[]string{"box", "--idle-timeout", "soon"}, "use a time such as 30m or 2h, or off"},
		{[]string{"box", "--idle-timeout", "10s"}, "the shortest time is 1m"},
		{[]string{"box", "--idle-timeout", "-5m"}, "the shortest time is 1m"},
		{[]string{"box", "--idle-timeout", "9999h"}, "the longest time is 365d"},
		{[]string{"box", "--idle-timeout", "400d"}, "the longest time is 365d"},
		{[]string{"box", "--rm", "--restart", "unless-stopped"}, "--rm does not work with --restart unless-stopped"},
		{[]string{"box", "--rm-mount", ""}, "bad --rm-mount"},
		{[]string{"box", "--mount", "a:b:c:d"}, "use SRC:DST[:ro]"},
	} {
		if code := h.run(append([]string{"update"}, tc.args...)...); code != exitSandpit || !strings.Contains(h.errs(), tc.want) {
			t.Errorf("%q: exit %d, %q", tc.args, code, h.errs())
		}
	}
	if n := len(h.srv.RequestsTo("PATCH", "/v1/sandboxes/box")); n != 0 {
		t.Errorf("%d updates", n)
	}
}

func TestIdleTime(t *testing.T) {
	for in, want := range map[string]string{"30m": "30m", "2h": "2h", "90m": "90m", "1d": "24h", "90s": "90s", "off": "off", "0": "off", "0s": "off", " 5m ": "5m"} {
		var d idleTime
		if err := d.Set(in); err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if got := idleText(int64(time.Duration(d) / time.Second)); got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
	for _, in := range []string{"", "1", "x", "d", "-1d", "999999999999d", "30s"} {
		var d idleTime
		if err := d.Set(in); err == nil {
			t.Errorf("%q: no error, %v", in, time.Duration(d))
		}
	}
}

// TestOldDaemonCreate checks the options of create and run that an older
// daemon does not have.
func TestOldDaemonCreate(t *testing.T) {
	h := newHarness(t)
	h.srv.NoUpdate = true
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"create", "claude", "--mode", "mountless", "--rm"}, "--rm"},
		{[]string{"create", "claude", "--mode", "mountless", "--idle-timeout", "2h"}, "--idle-timeout"},
		{[]string{"run", "claude", "--mode", "mountless", "--restart", "unless-stopped"}, "--restart"},
	} {
		code := h.run(tc.args...)
		if code != exitSandpit || !strings.Contains(h.errs(), "Error: the daemon is older than this CLI and cannot use "+tc.want+"\n") ||
			!strings.Contains(h.errs(), "sandpit daemon restart") || strings.Contains(h.errs(), "JSON") {
			t.Errorf("%q: exit %d, %q", tc.args, code, h.errs())
		}
	}
	h.mustRun(0, "create", "claude", "--mode", "mountless")
	if got := createOption("accounts"); got != "--account" {
		t.Errorf("option %q", got)
	}
	if got := createOption("new\x1b[31m"); !strings.HasPrefix(got, `the setting "new`) || strings.Contains(got, "\x1b") {
		t.Errorf("option %q", got)
	}
}

// TestOldDaemonLifecycle checks update and restart with a daemon that does
// not have these calls.
func TestOldDaemonLifecycle(t *testing.T) {
	h := newHarness(t)
	h.srv.NoUpdate = true
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "off", Agent: "claude", State: api.SandboxStateStopped})
	if code := h.run("update", "box", "--cpus", "2"); code != exitSandpit || !strings.Contains(h.errs(), "the daemon is older than this CLI") ||
		!strings.Contains(h.errs(), "sandpit daemon restart") {
		t.Errorf("update: exit %d, %q", code, h.errs())
	}
	h.mustRun(0, "restart", "box", "off", "-t", "3")
	if h.out() != "box\noff\n" {
		t.Errorf("restart = %q, %q", h.out(), h.errs())
	}
	stops := h.srv.RequestsTo("POST", "/v1/sandboxes/box/stop")
	if len(stops) != 1 || !strings.Contains(stops[0].Query, "timeout=3") || len(h.srv.RequestsTo("POST", "/v1/sandboxes/box/start")) != 1 {
		t.Errorf("stops = %+v", stops)
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/off/stop")); n != 0 {
		t.Errorf("%d stops of a stopped sandbox", n)
	}
}

func TestRestart(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "a", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "b", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "off", Agent: "claude", State: api.SandboxStateStopped})
	h.mustRun(125, "restart")
	h.mustRun(125, "restart", "a", "--timeout", "-1")
	h.mustRun(0, "restart", "--all")
	if h.out() != "a\nb\n" {
		t.Errorf("restart --all = %q", h.out())
	}
	h.mustRun(0, "restart", "off", "-t", "0")
	if q := h.srv.RequestsTo("POST", "/v1/sandboxes/off/restart"); h.out() != "off\n" || len(q) != 1 || !strings.Contains(q[0].Query, "timeout=0") {
		t.Errorf("restart off = %q, %+v", h.out(), q)
	}
	h.mustRun(0, "stop", "--all")
	h.mustRun(0, "restart", "--all")
	if h.out() != "" || !strings.Contains(h.errs(), "No running sandboxes.") {
		t.Errorf("restart --all with none = %q, %q", h.out(), h.errs())
	}
}

func TestCreateLifecycleFlags(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "create", "claude", "--mode", "mountless", "--name", "x", "--restart", "unless-stopped", "--idle-timeout", "1h")
	b := h.jsonBody("POST", "/v1/sandboxes")
	if b["restart_policy"] != "unless-stopped" || b["idle_timeout_seconds"] != 3600.0 || b["auto_remove"] != nil {
		t.Errorf("body = %v", b)
	}
	h.mustRun(0, "create", "claude", "--mode", "mountless", "--name", "y", "--rm")
	if b := h.jsonBody("POST", "/v1/sandboxes"); b["auto_remove"] != true || b["restart_policy"] != nil || b["idle_timeout_seconds"] != nil {
		t.Errorf("body = %v", b)
	}
	// The daemon removes the sandbox at a stop.
	h.mustRun(0, "stop", "y")
	if h.out() != "y\n" || !strings.Contains(h.errs(), "Removed sandbox y and its disk, because it has --rm.") {
		t.Errorf("stop = %q, %q", h.out(), h.errs())
	}
	if got := h.names(); !reflect.DeepEqual(got, []string{"x"}) {
		t.Errorf("sandboxes = %q", got)
	}
	// Stop --all names only the sandboxes that are gone.
	h.srv.AddSandbox(api.Sandbox{Name: "keep", Agent: "shell", State: api.SandboxStateRunning})
	h.srv.AddSandbox(api.Sandbox{Name: "tmp", Agent: "shell", State: api.SandboxStateRunning, AutoRemove: ptr(true)})
	h.mustRun(0, "stop", "--all")
	if !strings.Contains(h.errs(), "Removed sandbox tmp and its disk") || strings.Contains(h.errs(), "Removed sandbox keep") {
		t.Errorf("stop --all = %q, %q", h.out(), h.errs())
	}
	// A sandbox that does not run stays.
	h.srv.AddSandbox(api.Sandbox{Name: "limit", Agent: "shell", State: api.SandboxStateStopped, AutoRemove: ptr(true)})
	h.mustRun(0, "stop", "limit")
	if !strings.Contains(h.errs(), "Warning: The daemon did not remove sandbox limit") {
		t.Errorf("stop = %q", h.errs())
	}
	if got := h.names(); !slices.Contains(got, "limit") {
		t.Errorf("sandboxes = %q", got)
	}
	// Changes of review mode keep it.
	h.srv.AddSandbox(api.Sandbox{Name: "r", Agent: "claude", Mode: api.Review, AutoRemove: ptr(true), Review: &api.ReviewInfo{Pending: 2}})
	h.mustRun(0, "stop", "r")
	if h.out() != "r\n" || !strings.Contains(h.errs(), "Warning: The daemon did not remove sandbox r") {
		t.Errorf("stop = %q, %q", h.out(), h.errs())
	}
	ws := h.workspace("app")
	h.srv.OnCreate = func(_ api.SandboxCreate, sb *api.Sandbox) {
		sb.Clone = &api.CloneInfo{Source: ws, Remote: "sandpit-app", Path: ws}
	}
	h.mustRun(0, "create", "claude", ws, "--mode", "clone", "--rm")
	// The daemon keeps a sandbox with work that is not on the host.
	if !strings.Contains(h.errs(), "To get the commits of the sandbox, run: git -C ") || strings.Contains(h.errs(), "lost") {
		t.Errorf("clone: %q", h.errs())
	}
}

// TestRunRm checks that run removes the sandbox of --rm when the agent
// ends, and keeps the exit code of the agent.
func TestRunRm(t *testing.T) {
	h := newHarness(t)
	h.srv.ExecFunc = func(*clienttest.ExecIO) int { return 3 }
	if code := h.run("run", "claude", "--mode", "mountless", "--name", "tmp", "--rm"); code != 3 {
		t.Fatalf("exit %d, %q", code, h.errs())
	}
	if !strings.Contains(h.errs(), "Removing sandbox tmp") || len(h.names()) != 0 {
		t.Errorf("sandboxes = %q, %q", h.names(), h.errs())
	}
	// With --detach, the daemon removes it later.
	h.mustRun(0, "run", "claude", "--mode", "mountless", "--name", "tmp", "--rm", "-d")
	if got := h.names(); len(got) != 1 {
		t.Errorf("sandboxes = %q", got)
	}
}

func TestCreateExisting(t *testing.T) {
	h := newHarness(t)
	ws, shared := h.workspace("app"), h.workspace("shared")
	add := func() {
		h.srv.AddSandbox(api.Sandbox{Name: "claude-app", Agent: "claude", Workspace: &ws, Workdir: &ws, State: api.SandboxStateStopped, Backend: "gvisor",
			Template:  api.TemplateRef{Ref: "docker.io/library/alpine:3.22"},
			Resources: api.Resources{Cpus: ptr(2), MemoryBytes: ptr(int64(4 << 30))},
			Mounts:    []api.Mount{{Source: ws, Destination: ws}, {Source: shared, Destination: "/shared", ReadOnly: ptr(true)}},
			Shadows:   &[]string{ws + "/node_modules"}})
	}
	add()

	// The same options use the sandbox.
	h.mustRun(0, "create", "claude", ws, "--cpus", "2", "--memory", "4GiB", "--mount", shared+":/shared:ro", "--shadow", "./node_modules/",
		"--template", "alpine:3.22", "--backend", "gvisor", "--restart", "no", "--idle-timeout", "off")
	if h.out() != "Sandbox claude-app is ready (running).\n" || !strings.Contains(h.errs(), "Sandbox claude-app exists already, so create uses it.") {
		t.Errorf("same options: %q, %q", h.out(), h.errs())
	}
	n := len(h.srv.RequestsTo("POST", "/v1/sandboxes"))

	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"--memory", "8GiB", "--cpus", "2"}, []string{
			"sandbox claude-app exists with other options: --memory 8GiB (it has 4.0 GiB)",
			"To change the sandbox, run: sandpit update claude-app --memory 8GiB"}},
		{[]string{"--mount", shared + ":/shared", "--shadow", "target", "--rm", "--idle-timeout", "2h"}, []string{
			"sandpit update claude-app --mount " + quoteArgs([]string{shared + ":/shared"}) + " --shadow target --idle-timeout 2h --rm"}},
		{[]string{"--template", "debian:12", "--backend", "microvm", "--disk", "1GiB"}, []string{
			"--template debian:12 (it has docker.io/library/alpine:3.22), --backend microvm (it has gvisor), --disk 1GiB",
			"Only a new sandbox can have --template debian:12, --backend microvm: give it another --name"}},
		{[]string{"--display"}, []string{"--display 1280x800 (it has no display)", "Only a new sandbox can have these options"}},
		{[]string{"--ssh-agent", "--ssh-key", testFP1}, []string{"--ssh-agent"}},
	} {
		code := h.run(append([]string{"create", "claude", ws}, tc.args...)...)
		for _, w := range tc.want {
			if code != exitFailed || !strings.Contains(h.errs(), w) {
				t.Errorf("%q: exit %d, %q, want %q", tc.args, code, h.errs(), w)
			}
		}
	}
	if code := h.run("create", "claude", shared, "--name", "claude-app"); code != exitFailed || !strings.Contains(h.errs(), "the PATH "+shared) {
		t.Errorf("other folder: exit %d, %q", code, h.errs())
	}
	if code := h.run("create", "codex", ws, "--name", "claude-app"); code != exitFailed || !strings.Contains(h.errs(), "exists for the agent claude, not codex") {
		t.Errorf("other agent: exit %d, %q", code, h.errs())
	}
	if m := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); m != n {
		t.Errorf("%d creates with other options", m-n)
	}

	// The daemon does not show the environment, so it is only a warning.
	h.mustRun(0, "create", "claude", ws, "--env", "TOKEN=hunter2")
	if !strings.Contains(h.errs(), "these options have no effect: --env. To change the sandbox, run: sandpit update claude-app --env NAME=VALUE") || strings.Contains(h.errs(), "hunter2") {
		t.Errorf("env: %q", h.errs())
	}
	// Another mode is another sandbox.
	h.mustRun(0, "create", "claude", ws, "--name", "review-app", "--mode", "review", "--memory", "8GiB")

	// An update that waits for a restart counts.
	h.mustRun(0, "update", "claude-app", "--memory", "8GiB")
	h.mustRun(0, "create", "claude", ws, "--memory", "8GiB")
}

// TestCreateExistingShadowFiles checks the shadow files and the patterns of
// --shadow for a sandbox that exists.
func TestCreateExistingShadowFiles(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	for _, name := range []string{".env", ".env.local"} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte("A=1"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	guest, err := guestPath(ws)
	if err != nil {
		t.Fatal(err)
	}
	files := []string{guest + "/.env", guest + "/.env.local"}
	sb := h.srv.AddSandbox(api.Sandbox{Name: "claude-app", Agent: "claude", Workspace: &ws, Workdir: &guest, State: api.SandboxStateStopped,
		Shadows: &files, ShadowFiles: ptr([]string{files[0]})})
	h.mustRun(0, "create", "claude", ws, "--shadow", ".env:file", "--shadow", ".env.local", "--shadow", ".env*")
	if code := h.run("create", "claude", ws, "--shadow", ".env.local:file"); code != exitFailed || !strings.Contains(h.errs(), "run: sandpit update claude-app --shadow .env.local:file") {
		t.Errorf("another type: exit %d, %q", code, h.errs())
	}
	// A new file that the pattern matches has no shadow.
	if err := os.WriteFile(filepath.Join(ws, ".env.test"), []byte("A=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := h.run("create", "claude", ws, "--shadow", ".env*"); code != exitFailed || !strings.Contains(h.errs(), "run: sandpit update claude-app --shadow '.env*'") {
		t.Errorf("new file: exit %d, %q", code, h.errs())
	}

	sb.Pending = &api.SandboxPending{Shadows: &files, ShadowFiles: ptr([]string{files[0]})}
	if got := pendingText(sb); !strings.Contains(got, files[0]+" (file) "+files[1]) {
		t.Errorf("pending = %q", got)
	}
}

// TestRunExistingOptions checks that run warns only about the options that
// the sandbox does not have.
func TestRunExistingOptions(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	h.srv.AddSandbox(api.Sandbox{Name: "claude-app", Agent: "claude", Workspace: &ws, Resources: api.Resources{Cpus: ptr(2)}})
	h.mustRun(0, "run", "claude", ws, "-d", "--cpus", "2")
	if strings.Contains(h.errs(), "Warning") {
		t.Errorf("same options: %q", h.errs())
	}
	h.mustRun(0, "run", "claude", ws, "-d", "--cpus", "4", "--", "--verbose")
	if !strings.Contains(h.errs(), "these options have no effect: --cpus 4 (it has 2), the agent arguments. To change the sandbox, run: sandpit update claude-app --cpus 4. Only a new sandbox can have the agent arguments:") {
		t.Errorf("other options: %q", h.errs())
	}
}

func TestIdleStopReason(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", State: api.SandboxStateStopped, StopReason: ptr("idle-timeout"), IdleTimeoutSeconds: ptr(int64(1800)),
		LastUsedAt: ptr(time.Now().Add(-3 * time.Hour))})
	h.mustRun(0, "ls", "-a")
	if !strings.Contains(h.out(), "stopped (idle timeout)") || !strings.Contains(h.out(), "3 hours ago") || !strings.Contains(h.out(), "LAST USED") {
		t.Errorf("ls: %q", h.out())
	}
	h.srv.ExecFunc = func(*clienttest.ExecIO) int { return 0 }
	h.mustRun(0, "exec", "box", "true")
	if !strings.Contains(h.errs(), "Sandbox box stopped before, because nobody used it for its idle timeout of 30m.") {
		t.Errorf("exec: %q", h.errs())
	}
}
