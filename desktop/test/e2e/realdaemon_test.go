//go:build desktope2e && linux

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The variables of the real daemon test. They are the same as in the
// end-to-end tests of the daemon (test/e2e).
const (
	runscEnv      = "SANDPIT_E2E_RUNSC"
	upstreamCAEnv = "SANDPIT_E2E_UPSTREAM_CA"
	templateEnv   = "SANDPIT_E2E_TEMPLATE"
	daemonBinEnv  = "SANDPIT_E2E_BIN"
	// rootEnv lets TestDesktopRealDaemon and TestDesktopRealDisplay run as
	// root.
	rootEnv = "SANDPIT_DESKTOP_E2E_ROOT"
)

// defaultTemplate is the template of the test sandbox: a small image with
// a shell, wget and nslookup.
const defaultTemplate = "alpine:3.22"

// daemonBins builds the programs of the daemon once for each run.
var daemonBins struct {
	once sync.Once
	dir  string
	err  error
}

// realDaemon is a sandpitd with the gVisor backend in temporary folders.
type realDaemon struct {
	bin    string
	paths  paths.Paths
	home   string
	log    string
	cmd    *exec.Cmd
	exited chan struct{}
	client *client.Client
}

// daemonProgramNames are the programs of the daemon that the test needs.
// The gVisor backend also checks for sandpit-vmm.
var daemonProgramNames = []string{"sandpit", "sandpitd", "sandpit-init", "sandpit-vmm"}

// daemonPrograms returns the folder with the programs of the daemon:
// SANDPIT_E2E_BIN, or a folder with a new build.
func daemonPrograms(t testing.TB) string {
	t.Helper()
	if dir := os.Getenv(daemonBinEnv); dir != "" {
		for _, b := range daemonProgramNames {
			if _, err := os.Stat(filepath.Join(dir, b)); err != nil {
				t.Fatalf("%s (%s) has no %s: run \"make build\", or set %s to the folder with the binaries", daemonBinEnv, dir, b, daemonBinEnv)
			}
		}
		return dir
	}
	daemonBins.once.Do(func() {
		dir, err := os.MkdirTemp("", "sandpit-desktop-e2e-daemon-")
		if err != nil {
			daemonBins.err = err
			return
		}
		build.mu.Lock()
		build.extra = append(build.extra, dir)
		build.mu.Unlock()
		daemonBins.dir = dir
		// The same builds as make build: sandpit-vmm is the only cgo
		// program.
		for _, b := range []struct {
			cgo  string
			pkgs []string
		}{
			{"0", []string{"./cmd/sandpit", "./cmd/sandpitd", "./cmd/sandpit-init"}},
			{"1", []string{"./cmd/sandpit-vmm"}},
		} {
			args := append([]string{"build", "-trimpath", "-o", dir + string(filepath.Separator)}, b.pkgs...)
			cmd := exec.Command(goTool(), args...)
			cmd.Dir = repoDir()
			cmd.Env = append(os.Environ(), "CGO_ENABLED="+b.cgo)
			if out, err := cmd.CombinedOutput(); err != nil {
				daemonBins.err = fmt.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, out)
				return
			}
		}
	})
	if daemonBins.err != nil {
		t.Fatalf("build the daemon: %v", daemonBins.err)
	}
	return daemonBins.dir
}

// findRunsc returns the path of runsc: SANDPIT_E2E_RUNSC, or runsc in
// PATH.
func findRunsc(t testing.TB) string {
	t.Helper()
	if p := os.Getenv(runscEnv); p != "" {
		if fi, err := os.Stat(p); err != nil || fi.IsDir() {
			t.Fatalf("%s is %q, which is not a file", runscEnv, p)
		}
		return p
	}
	p, err := exec.LookPath("runsc")
	if err != nil {
		missing(t, "TestDesktopRealDaemon needs gVisor: set %s, or put runsc in PATH", runscEnv)
	}
	return p
}

// startRealDaemon starts sandpitd with the gVisor backend, and pulls the
// template of the test. At the end of the test, it removes the sandboxes
// and the templates, and stops the daemon.
func startRealDaemon(t testing.TB, template string) *realDaemon {
	t.Helper()
	settings := map[string]any{
		"backend": "gvisor",
		"runsc":   map[string]any{"path": findRunsc(t)},
		// The shell agent uses the template of the test.
		"agents": map[string]any{"shell": template},
	}
	if ca := os.Getenv(upstreamCAEnv); ca != "" {
		settings["network"] = map[string]any{"upstream_ca_file": ca}
	}
	d := startSandpitd(t, settings)
	var last string
	for attempt := 1; attempt <= 3; attempt++ {
		out, err := d.cli(5*time.Minute, "template", "pull", template)
		if err == nil {
			return d
		}
		last = fmt.Sprintf("%v\n%s", err, out)
		time.Sleep(time.Duration(attempt) * 3 * time.Second)
	}
	t.Fatalf("pull the template %s: %s", template, last)
	return nil
}

// startSandpitd starts sandpitd with settings in new folders. At the end of
// the test, it removes the sandboxes and the templates, and stops the
// daemon.
func startSandpitd(t testing.TB, settings map[string]any) *realDaemon {
	t.Helper()
	bin := daemonPrograms(t)
	base, err := os.MkdirTemp("", "sandpit-desktop-e2e-d-")
	if err != nil {
		t.Fatal(err)
	}
	// The runtime folder holds the sockets of each sandbox, so it needs a
	// short path.
	rt, err := os.MkdirTemp("/tmp", "spr")
	if err != nil {
		t.Fatal(err)
	}
	d := &realDaemon{
		bin: bin,
		paths: paths.Paths{
			ConfigDir:  filepath.Join(base, "config"),
			DataDir:    filepath.Join(base, "data"),
			StateDir:   filepath.Join(base, "state"),
			RuntimeDir: rt,
		},
		home:   filepath.Join(base, "home"),
		log:    filepath.Join(base, "sandpitd.log"),
		exited: make(chan struct{}),
	}
	for _, dir := range []string{d.paths.ConfigDir, d.paths.DataDir, d.paths.StateDir, d.home, rt} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// JSON is also YAML.
	b, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.paths.SettingsFile(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	d.client, err = client.New("unix://"+d.paths.Socket(), client.WithUserAgent("sandpit-desktop-e2e"))
	if err != nil {
		t.Fatal(err)
	}

	logf, err := os.Create(d.log)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(bin, "sandpitd"), "--log-stderr", "--log-level", "debug")
	cmd.Env = d.env()
	cmd.Dir = d.home
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		logf.Close()
		t.Fatalf("start sandpitd: %v", err)
	}
	logf.Close()
	d.cmd = cmd
	go func() {
		_ = cmd.Wait()
		close(d.exited)
	}()
	t.Cleanup(func() {
		d.shutdown(t)
		if t.Failed() {
			t.Logf("log of sandpitd:\n%s", d.Log())
		}
		for _, dir := range []string{base, rt} {
			if err := os.RemoveAll(dir); err != nil {
				t.Logf("cannot remove %s: %v", dir, err)
			}
		}
	})
	poll(t, time.Minute, "sandpitd answers", func() error {
		select {
		case <-d.exited:
			t.Fatalf("sandpitd stopped at its start:\n%s", d.Log())
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, err := d.client.Health(ctx)
		return err
	})
	return d
}

// env returns the environment of sandpitd and sandpit: the folders of the
// daemon, and no variable of the user's Sandpit or session.
func (d *realDaemon) env() []string {
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(k, "SANDPIT_"), strings.HasPrefix(k, "XDG_"),
			k == "DBUS_SESSION_BUS_ADDRESS", k == "HOME", k == "DISPLAY":
			continue
		}
		out = append(out, kv)
	}
	return append(out,
		"HOME="+d.home,
		"SANDPIT_CONFIG_DIR="+d.paths.ConfigDir,
		"SANDPIT_DATA_DIR="+d.paths.DataDir,
		"SANDPIT_STATE_DIR="+d.paths.StateDir,
		"SANDPIT_RUNTIME_DIR="+d.paths.RuntimeDir,
	)
}

// cli runs the sandpit command of the daemon.
func (d *realDaemon) cli(timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(d.bin, "sandpit"), args...)
	cmd.Env = d.env()
	cmd.Dir = d.home
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Log returns the end of the log of the daemon.
func (d *realDaemon) Log() string {
	b, err := os.ReadFile(d.log)
	if err != nil {
		return err.Error()
	}
	if len(b) > 64<<10 {
		b = append([]byte("[…]\n"), b[len(b)-64<<10:]...)
	}
	return string(b)
}

// shutdown removes the sandboxes and the templates, and stops the daemon.
// A rootless daemon unpacks the templates with subordinate IDs, so only
// the daemon can remove them.
func (d *realDaemon) shutdown(t testing.TB) {
	select {
	case <-d.exited:
		return
	default:
	}
	if out, err := d.cli(2*time.Minute, "ls", "-a", "-q"); err == nil {
		if names := strings.Fields(out); len(names) > 0 {
			if out, err := d.cli(2*time.Minute, append([]string{"rm", "-f"}, names...)...); err != nil {
				t.Errorf("remove the sandboxes: %v\n%s", err, out)
			}
		}
	} else {
		t.Errorf("list the sandboxes: %v\n%s", err, out)
	}
	if out, err := d.cli(time.Minute, "--format", "json", "template", "ls"); err == nil {
		var list []api.Template
		if err := json.Unmarshal([]byte(out), &list); err == nil && len(list) > 0 {
			args := []string{"template", "rm"}
			for _, tpl := range list {
				args = append(args, tpl.Id)
			}
			if out, err := d.cli(2*time.Minute, args...); err != nil {
				t.Errorf("remove the templates: %v\n%s", err, out)
			}
		}
	}
	_ = d.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-d.exited:
	case <-time.After(30 * time.Second):
		_ = syscall.Kill(-d.cmd.Process.Pid, syscall.SIGKILL)
		<-d.exited
		t.Errorf("sandpitd did not stop in 30 s")
	}
}

// sandbox returns the sandbox with a name, or nil.
func (d *realDaemon) sandbox(t testing.TB, name string) *api.Sandbox {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	list, err := d.client.ListSandboxes(ctx, nil)
	if err != nil {
		t.Fatalf("list the sandboxes: %v", err)
	}
	for i := range list {
		if list[i].Name == name {
			return &list[i]
		}
	}
	return nil
}

// waitState waits until the sandbox with a name has a state.
func (d *realDaemon) waitState(t testing.TB, name string, want api.SandboxState, timeout time.Duration) *api.Sandbox {
	t.Helper()
	var sb *api.Sandbox
	poll(t, timeout, fmt.Sprintf("the sandbox %s is %s", name, want), func() error {
		sb = d.sandbox(t, name)
		if sb == nil {
			return errors.New("no sandbox")
		}
		if sb.State == api.SandboxStateError {
			t.Fatalf("the sandbox %s has an error: %+v\n%s", name, sb, d.Log())
		}
		if sb.State != want {
			return fmt.Errorf("the state is %s", sb.State)
		}
		return nil
	})
	return sb
}

// TestDesktopRealDaemon runs the app against a real sandpitd with the
// gVisor backend. In the app, the test creates a sandbox in review mode,
// runs commands in its terminal, allows a denied network row, applies a
// change of the review, stops the sandbox and removes it.
//
// The app never runs as root, so the test runs as a user that is not root,
// with a rootless daemon. Set SANDPIT_DESKTOP_E2E_ROOT=1 to run it as root
// with a daemon that runs as root.
func TestDesktopRealDaemon(t *testing.T) {
	if os.Geteuid() == 0 && os.Getenv(rootEnv) != "1" {
		t.Skipf("the app never runs as root: run this test as a user that is not root, or set %s=1", rootEnv)
	}
	template := os.Getenv(templateEnv)
	if template == "" {
		template = defaultTemplate
	}
	d := startRealDaemon(t, template)

	ws, err := os.MkdirTemp("", "sandpit-desktop-e2e-ws-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(ws) })
	if err := os.WriteFile(filepath.Join(ws, "README.md"), []byte("A workspace of the desktop end-to-end test.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("desktop-e2e-%d", time.Now().UnixNano()%100000)

	a := StartApp(t, AppOptions{Host: "unix://" + d.paths.Socket()})
	a.Go(t, "/sandboxes", "screen-sandboxes")

	// 1. Create a sandbox in review mode with the New sandbox dialog.
	cfg, _ := json.Marshal(map[string]string{"workspace": ws, "name": name})
	a.EvalWait(t, "main", `const cfg = `+string(cfg)+`;
await waitFor(() => { const b = byText("button", "New sandbox"); return b && !b.disabled; }, 15000, "the New sandbox button");
click(byText("button", "New sandbox"));
await waitFor(() => $('[data-testid="new-sandbox"]'), 5000, "the dialog");
click(await waitFor(() => $('[data-testid="new-sandbox"] [data-testid="agent-shell"] input'), 5000, "the agent shell"));
await sleep(100);
setValue($("#ns-mode"), "review");
setValue($("#ns-workspace"), cfg.workspace);
setValue($("#ns-name"), cfg.name);
await sleep(200);
click(byText("button", "Create", $('[data-testid="new-sandbox"]')));
await waitFor(() => {
  const err = $('[data-testid="new-sandbox"] [data-testid="error-note"]');
  if (err) fail("the dialog shows an error: " + norm(err.textContent));
  return !$('[data-testid="new-sandbox"]');
}, 120000, "the dialog closes");
return true;`, 3*time.Minute)
	sb := d.waitState(t, name, api.SandboxStateRunning, 5*time.Minute)
	t.Logf("the app created the sandbox %s (%s)", name, sb.Id)
	if sb.Mode != api.Review {
		t.Errorf("the sandbox has the mode %s, want review", sb.Mode)
	}

	// 2. The app opens the terminal of the new sandbox by itself. Run
	// commands there. The second command looks up a host that no rule
	// allows, then asks the proxy for a page of that host. The daemon
	// denies the lookup and the connection. The third command writes a
	// file in the review copy of the workspace.
	a.EvalWait(t, "main", `await waitFor(() => location.hash === "#/sandboxes/`+sb.Id+`/terminal", 30000, "the app opens the terminal of the new sandbox");
await waitFor(() => norm(($('[data-testid="screen-sandbox"]') || {}).textContent).includes("Connected"), 30000, "the terminal connects"); return true;`, 90*time.Second)
	typeTerminal(t, a, "echo desktop-e2e-$((6*7))\n")
	waitTerminal(t, a, "desktop-e2e-42")
	typeTerminal(t, a, "nslookup example.com; wget -q -T 10 -O /dev/null http://example.com/; echo lookup-done\n")
	waitTerminal(t, a, "lookup-done")
	target := filepath.Join(ws, "desktop-e2e.txt")
	typeTerminal(t, a, "echo hello from the sandbox > "+target+" && echo write-done\n")
	waitTerminal(t, a, "write-done")
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("in review mode, the file is on the host before the apply (%v)", err)
	}
	t.Log("the terminal ran the commands")

	// 3. The Network tab shows the denied lookup and the denied
	// connection. A network rule does not change a DNS query, so Allow on
	// the row of the lookup shows an error. Allow on the row of the
	// connection makes a rule for the sandbox.
	a.Go(t, "/sandboxes/"+sb.Id+"/network", "screen-sandbox")
	a.Eval(t, "main", `const denied = (dns) => $$('[data-testid="network-row"][data-decision="deny"]').find((r) => norm(r.textContent).includes("example.com") && (norm(r.cells[3].textContent) === "dns") === dns);
const lookup = await waitFor(() => denied(true), 30000, "a denied lookup of example.com");
click($$("button", lookup).find((b) => norm(b.textContent) === "Allow"));
await waitFor(() => norm($('[data-testid="network-tab"]').textContent).includes("Cannot add the rule"), 10000, "the error of a rule for a lookup");
if ($('[data-testid="rule-made"]')) throw new Error("a rule for a lookup was made");
const conn = await waitFor(() => denied(false), 30000, "a denied connection to example.com");
click($$("button", conn).find((b) => norm(b.textContent) === "Allow"));
await waitFor(() => $('[data-testid="rule-made"]'), 10000, "the note of the new rule");
return true;`)
	poll(t, 10*time.Second, "the rule for example.com", func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		rules, err := d.client.ListPolicyRules(ctx, nil)
		if err != nil {
			return err
		}
		for _, r := range rules {
			if r.Decision == api.RuleDecisionAllow && r.Sandbox != nil && *r.Sandbox == name &&
				slices.ContainsFunc(r.Hosts, func(h string) bool { return strings.HasPrefix(h, "example.com") }) {
				return nil
			}
		}
		return fmt.Errorf("no allow rule for example.com in %d rules", len(rules))
	})
	t.Log("the Network tab made an allow rule for example.com")

	// 4. The Changes tab shows the new file. Apply copies it to the host.
	a.Go(t, "/sandboxes/"+sb.Id+"/diff", "screen-sandbox")
	a.Eval(t, "main", `const row = () => $$('[data-testid="change-row"]').find((r) => norm(r.textContent).includes("desktop-e2e.txt"));
await waitFor(async () => {
  if (row()) return true;
  const refresh = byText("button", "Refresh", $('[data-testid="diff-tab"]'));
  if (refresh && !refresh.disabled) click(refresh);
  await sleep(1000);
  return row();
}, 60000, "the change of desktop-e2e.txt");
click($('input[type="checkbox"]', row()));
await sleep(100);
click(byText("button", "Show the patch of the selection"));
await waitFor(() => norm(($('[data-testid="patch"]') || {}).textContent).includes("+hello from the sandbox"), 15000, "the patch");
click(byText("button", "Apply selected"));
const dialog = await waitFor(() => $$("[role=dialog], dialog[open]").find((d) => byText("button", "Apply", d)), 5000, "the dialog of the apply");
click(byText("button", "Apply", dialog));
await waitFor(() => $('[data-testid="apply-result"]'), 30000, "the result of the apply");
return true;`)
	poll(t, 30*time.Second, "the apply writes the file on the host", func() error {
		b, err := os.ReadFile(target)
		if err != nil {
			return err
		}
		if string(b) != "hello from the sandbox\n" {
			return fmt.Errorf("the file has %q", b)
		}
		return nil
	})
	t.Log("the Changes tab applied the new file to the host")

	// 5. Stop the sandbox with the button of the sandbox screen.
	a.Eval(t, "main", `click(await waitFor(() => { const b = byText("button", "Stop", $(".page-actions") || document); return b && !b.disabled && b; }, 10000, "the Stop button")); return true;`)
	d.waitState(t, name, api.SandboxStateStopped, 2*time.Minute)
	t.Log("the app stopped the sandbox")

	// 6. Remove the sandbox with the menu of the sandbox list.
	a.Go(t, "/sandboxes", "screen-sandboxes")
	label, _ := json.Marshal("More actions for " + name)
	a.Eval(t, "main", `const more = await waitFor(() => $$("button").find((b) => b.getAttribute("aria-label") === `+string(label)+` && !b.disabled), 15000, "the More button");
click(more);
click(await waitFor(() => $$("[role=menuitem]").find((m) => norm(m.textContent) === "Remove…" && !m.disabled), 5000, "the Remove item"));
const dialog = await waitFor(() => $$("[role=dialog], dialog[open]").find((d) => byText("button", "Remove", d)), 5000, "the dialog of the removal");
click(byText("button", "Remove", dialog));
return true;`)
	poll(t, 2*time.Minute, "the sandbox is removed", func() error {
		if d.sandbox(t, name) != nil {
			return errors.New("the sandbox is there")
		}
		return nil
	})
	t.Log("the app removed the sandbox")
	if !a.Running() {
		t.Fatalf("the app stopped:\n%s", a.Log())
	}
}
