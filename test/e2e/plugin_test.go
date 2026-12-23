//go:build e2e && linux

package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// pluginName is the backend name of the test plug-in in the settings.
const pluginName = "gvplug"

// The test plug-in that gvisorplugProgram built in this run.
var gvisorplug struct {
	once sync.Once
	path string
	err  error
}

// gvisorplugProgram returns the path of the test plug-in gvisorplug
// (internal/backend/plugin/internal/gvisorplug). SANDPIT_E2E_GVISORPLUG
// gives a built copy. Else the function builds it with the go command, one
// time for each run, and skips the test when there is no go command.
func gvisorplugProgram(t testing.TB) string {
	t.Helper()
	requireSuite(t)
	env := programEnv("gvisorplug")
	if bin := os.Getenv(env); bin != "" {
		abs, err := filepath.Abs(bin)
		if err != nil {
			t.Fatalf("%s (%s): %v", env, bin, err)
		}
		if fi, err := os.Stat(abs); err != nil || !fi.Mode().IsRegular() {
			t.Fatalf("%s (%s) is not a file", env, bin)
		}
		return abs
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("the test builds the test plug-in gvisorplug and needs the go command (or set %s)", env)
	}
	gvisorplug.once.Do(func() {
		dir := filepath.Join(suite.tmp, "programs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			gvisorplug.err = err
			return
		}
		bin := filepath.Join(dir, "gvisorplug")
		build := exec.Command(goTool, "build", "-trimpath", "-o", bin, "./internal/backend/plugin/internal/gvisorplug")
		build.Dir = filepath.Join(packageDir(), "..", "..")
		if out, err := build.CombinedOutput(); err != nil {
			gvisorplug.err = fmt.Errorf("build the test plug-in gvisorplug: %v\n%s", err, out)
			return
		}
		// The daemon refuses a program that the group or other users
		// can change. The umask can give them write access.
		for _, p := range []string{dir, bin} {
			if err := os.Chmod(p, 0o755); err != nil {
				gvisorplug.err = err
				return
			}
		}
		gvisorplug.path = bin
	})
	if gvisorplug.err != nil {
		t.Fatal(gvisorplug.err)
	}
	return gvisorplug.path
}

// fileSHA256 returns the SHA-256 digest of a file as hex digits.
func fileSHA256(t testing.TB, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// withPlugin returns the settings of a daemon with the test plug-in, with
// the digest sum.
func withPlugin(bin, sum string) DaemonOption {
	args := []string{
		"-vmm", filepath.Join(suite.binDir, programFile("sandpit-vmm")),
		"-init", filepath.Join(suite.binDir, "sandpit-init"),
	}
	if suite.runsc != "" {
		args = append(args, "-runsc", suite.runsc)
	}
	return WithSettings(map[string]any{"drivers": map[string]any{"plugins": []any{
		map[string]any{"name": pluginName, "path": bin, "sha256": sum, "args": args},
	}}})
}

// requirePluginHost skips a plug-in test on a host where the test plug-in
// cannot run a sandbox.
func requirePluginHost(t testing.TB) {
	t.Helper()
	requireBackend(t, backendGVisor)
	if suite.runsc == "" {
		t.Skip("the test plug-in needs runsc (SANDPIT_E2E_RUNSC)")
	}
	// The daemon connects to the sockets that the plug-in gives. A
	// rootless gVisor guest has its agent socket in a user namespace, so
	// only the daemon itself can connect to it (sandpit-vmm connect).
	if !suite.root {
		t.Skip("the gVisor test plug-in needs a daemon that runs as root")
	}
}

// pluginList returns the driver plug-ins of "sandpit system plugins".
func pluginList(t testing.TB, d *Daemon) []api.DriverPlugin {
	t.Helper()
	r := d.MustRun(t, "--format", "json", "system", "plugins")
	var list api.DriverPluginList
	if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil {
		t.Fatalf("read the plug-in list: %v\n%s", err, r)
	}
	return list.Items
}

// pluginPIDs returns the process IDs of the plug-in program bin.
func pluginPIDs(bin string) []int {
	var out []int
	for _, p := range processesWith(bin) {
		out = append(out, p.pid)
	}
	slices.Sort(out)
	return out
}

// waitPluginRunning waits until the plug-in runs in exactly one process,
// and returns its process ID. A pid other than 0 is an old process: the
// function waits for a new one.
func waitPluginRunning(t testing.TB, d *Daemon, bin string, old int) int {
	t.Helper()
	var pid int
	Poll(t, 2*time.Minute, "the plug-in runs", func() error {
		pids := pluginPIDs(bin)
		if len(pids) != 1 || pids[0] == old {
			return fmt.Errorf("the plug-in processes are %v (the old process is %d)", pids, old)
		}
		list := pluginList(t, d)
		if len(list) != 1 || list[0].State != api.DriverPluginStateRunning {
			return fmt.Errorf("the plug-in list is %+v", list)
		}
		pid = pids[0]
		return nil
	})
	return pid
}

// TestDriverPlugin runs real sandboxes through the test plug-in, which
// serves the gVisor backend over the plug-in protocol: the daemon starts
// the plug-in, a sandbox on it runs, the sandbox keeps running over a
// restart of the daemon, and a plug-in that stops starts again with the
// state of the sandbox kept.
func TestDriverPlugin(t *testing.T) {
	requirePluginHost(t)
	bin := gvisorplugProgram(t)
	d := NewDaemon(t, withPlugin(bin, fileSHA256(t, bin)))

	// The plug-in runs, and its backend has the kind plugin.
	pid := waitPluginRunning(t, d, bin, 0)
	list := pluginList(t, d)
	if p := list[0]; p.Name != pluginName || p.Path != bin || p.Kind == nil || *p.Kind != "container" || p.Error != nil {
		t.Errorf("plug-in %+v", p)
	}
	info, err := d.Client().SystemInfo(Context(t))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(info.Backends, func(b api.BackendInfo) bool { return b.Name == pluginName })
	if i < 0 {
		t.Fatalf("the system information has no backend %s: %+v", pluginName, info.Backends)
	}
	if b := info.Backends[i]; b.Kind == nil || *b.Kind != api.BackendInfoKindPlugin || !b.Available {
		t.Errorf("backend %+v, reason %q", b, str(b.Reason))
	}

	// A sandbox on the plug-in.
	ws := NewWorkspace(t)
	sb := d.CreateShell(t, ws, "--backend", pluginName)
	if sb.Backend != pluginName {
		t.Fatalf("the sandbox has the backend %s", sb.Backend)
	}
	d.WaitState(t, sb.Name, api.SandboxStateRunning, stateTimeout)
	if out := d.Sh(t, sb.Name, "echo before > /tmp/marker && cat /tmp/marker"); out != "before\n" {
		t.Fatalf("exec: %q", out)
	}
	helpers := pids(d, sb.Id)
	if len(helpers) == 0 {
		t.Fatal("the sandbox has no host processes")
	}

	// The sandbox keeps running over a restart of the daemon, and the new
	// daemon finds it again through a new plug-in process.
	d.Restart(t)
	pid = waitPluginRunning(t, d, bin, pid)
	got := d.WaitState(t, sb.Name, api.SandboxStateRunning, stateTimeout)
	if got.Id != sb.Id || got.Backend != pluginName {
		t.Errorf("after the restart: ID %s, backend %s", got.Id, got.Backend)
	}
	if now := pids(d, sb.Id); !slices.Equal(now, helpers) {
		t.Errorf("the processes of the sandbox changed over the restart: %v, then %v", helpers, now)
	}
	if out := d.Sh(t, sb.Name, "cat /tmp/marker && echo restart > /tmp/marker2"); out != "before\n" {
		t.Errorf("exec after the restart: %q", out)
	}

	// A plug-in that stops starts again. The sandbox keeps running, with
	// its files.
	killPID(pid)
	pid = waitPluginRunning(t, d, bin, pid)
	if now := pids(d, sb.Id); !slices.Equal(now, helpers) {
		t.Errorf("the processes of the sandbox changed when the plug-in stopped: %v, then %v", helpers, now)
	}
	if s := d.Inspect(t, sb.Name); s.State != api.SandboxStateRunning {
		t.Errorf("the sandbox is %s after the plug-in restart", s.State)
	}
	Poll(t, time.Minute, "exec after the plug-in restart", func() error {
		r := d.Exec(t, sb.Name, "cat", "/tmp/marker", "/tmp/marker2")
		if r.Code != 0 || r.Stdout != "before\nrestart\n" {
			return errors.New(r.String())
		}
		return nil
	})
	if _, err := os.Stat(filepath.Join(d.Paths.PluginsDir(), pluginName+".log")); err != nil {
		t.Errorf("the plug-in log: %v", err)
	}

	// A stop and a start through the plug-in.
	d.MustRun(t, "stop", "-t", "1", sb.Name)
	d.WaitState(t, sb.Name, api.SandboxStateStopped, stateTimeout)
	if left := waitNoProcesses(d.Paths.SandboxRuntimeDir(sb.Id)+"/", processTimeout); len(left) > 0 {
		t.Errorf("processes are left after a stop:\n%s", formatProcs(left))
	}
	d.MustRun(t, "start", sb.Name)
	if out := d.Sh(t, sb.Name, "cat /tmp/marker2"); out != "restart\n" {
		t.Errorf("exec after a stop and a start: %q", out)
	}
	if pids := pluginPIDs(bin); len(pids) != 1 || pids[0] != pid {
		t.Errorf("the plug-in processes are %v, want %d", pids, pid)
	}
}

// TestDriverPluginBadHash checks that the daemon does not start a plug-in
// whose program does not have the sha256 of the settings.
func TestDriverPluginBadHash(t *testing.T) {
	requirePluginHost(t)
	bin := gvisorplugProgram(t)
	sum := fileSHA256(t, bin)
	bad := strings.Repeat("0", 64)
	if bad == sum {
		t.Fatal("the wrong digest is the digest of the program")
	}
	d := NewDaemon(t, withPlugin(bin, bad))

	list := pluginList(t, d)
	if len(list) != 1 {
		t.Fatalf("the plug-in list is %+v", list)
	}
	p := list[0]
	if p.Name != pluginName || p.State != api.DriverPluginStateFailed || p.Error == nil || !strings.Contains(*p.Error, "SHA-256") || p.Sha256 != bad {
		t.Errorf("plug-in %+v, error %q", p, str(p.Error))
	}
	if strings.Contains(str(p.Error), sum) {
		t.Error("the error has the digest of the program")
	}
	if pids := pluginPIDs(bin); len(pids) != 0 {
		t.Errorf("the plug-in runs: %v", pids)
	}

	// The backend is not available, and a create on it fails.
	info, err := d.Client().SystemInfo(Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(info.Backends, func(b api.BackendInfo) bool { return b.Name == pluginName }); i < 0 || info.Backends[i].Available {
		t.Errorf("the backends are %+v", info.Backends)
	}
	r := d.Run(t, "create", "shell", "--template", suite.template, "--mode", "mountless", "--name", UniqueName("bad"), "--backend", pluginName)
	if r.Code == 0 {
		t.Fatalf("a create on the plug-in that did not start: %s", r)
	}
	if !strings.Contains(r.Stderr, pluginName) {
		t.Errorf("the error of the create does not name the backend: %s", r)
	}
}
