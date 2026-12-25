package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/internal/sshagent"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// noSocket points the CLI at a socket that does not exist, in a short
// folder, and returns the socket path. The folder is the runtime folder, so
// the socket is the one of the local daemon.
func noSocket(t *testing.T, h *harness) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h.paths.RuntimeDir = dir
	sock := h.paths.Socket()
	h.env["SANDPIT_HOST"] = socketHost(sock)
	return sock
}

// socketHost returns the --host value of a socket of paths.Socket. On
// Windows, the socket is a named pipe.
func socketHost(sock string) string {
	if name, ok := strings.CutPrefix(sock, `\\.\pipe\`); ok {
		return "npipe:////./pipe/" + name
	}
	return "unix://" + sock
}

// fakeHost is a host for doctor and daemon start, with all checks good.
type fakeHost struct {
	mu    sync.Mutex
	files map[string]string
	stats map[string]bool
	cmds  []string
	run   func(name string, args ...string) (string, error)
}

// exeInfo is an executable file. The files of a Windows host have no execute
// bits.
type exeInfo struct{ fs.FileInfo }

func (exeInfo) Mode() fs.FileMode { return 0o755 }

func newFakeHost(t *testing.T) *fakeHost {
	return &fakeHost{
		files: map[string]string{
			"/etc/subuid":                        "user:100000:65536\n",
			"/etc/subgid":                        "other:1:5\n1000:100000:65536\n",
			"/proc/sys/user/max_user_namespaces": "15000\n",
			"/proc/sys/kernel/apparmor_restrict_unprivileged_userns": "1\n",
			"/sys/kernel/security/apparmor/profiles":                 "sandpit-vmm (enforce)\n",
		},
		stats: map[string]bool{"/usr/bin/newuidmap": true, "/usr/bin/newgidmap": true, "/dev/kvm": true, tunDevice: true,
			"/usr/bin/runsc": true, "/usr/bin/gvisor-bin": true},
	}
}

func (f *fakeHost) probes(t *testing.T) *probes {
	fi, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// runsc, sandpitd and scripts are executable files, the other paths are
	// folders.
	exe := filepath.Join(t.TempDir(), "runsc")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	exeFi, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	return &probes{
		lookPath: func(name string) (string, error) {
			switch name {
			case "runsc", "newuidmap", "newgidmap":
				return "/usr/bin/" + name, nil
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.stats["/usr/bin/"+name] {
				return "/usr/bin/" + name, nil
			}
			return "", exec.ErrNotFound
		},
		readFile: func(p string) ([]byte, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if s, ok := f.files[p]; ok {
				return []byte(s), nil
			}
			return nil, fs.ErrNotExist
		},
		stat: func(p string) (fs.FileInfo, error) {
			p = filepath.ToSlash(p)
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.stats[p] {
				if b := filepath.Base(p); b == "runsc" || b == "sandpitd" || b == daemonExe() || filepath.Ext(b) == ".sh" {
					return exeInfo{exeFi}, nil
				}
				return fi, nil
			}
			return nil, fs.ErrNotExist
		},
		// The host has no links. On Windows, an absolute path has a drive and
		// backslashes: the fake host is a Linux host there too.
		evalSymlinks: func(p string) (string, error) {
			return filepath.ToSlash(strings.TrimPrefix(p, filepath.VolumeName(p))), nil
		},
		executable: func() (string, error) { return "", errors.New("no executable") },
		run: func(name string, args ...string) (string, error) {
			f.mu.Lock()
			f.cmds = append(f.cmds, strings.Join(append([]string{name}, args...), " "))
			run := f.run
			f.mu.Unlock()
			if filepath.Base(name) == "runsc" {
				return "runsc version release-20261101.0\nspec: 1.1.0\n", nil
			}
			if run != nil {
				return run(name, args...)
			}
			return "", errors.New("exit status 1")
		},
		start:       func(*exec.Cmd) error { return errors.New("no start in tests") },
		uid:         func() int { return 1000 },
		gid:         func() int { return 1000 },
		username:    func() string { return "user" },
		hasFileCaps: func(string) bool { return true },
		openRW:      func(string) error { return nil },
		// No SSH agent on the fake host.
		sshProbe: func(context.Context, string) sshagent.Info {
			return sshagent.Info{Error: "found no SSH agent socket; set ssh_agent.socket in settings.yaml"}
		},
		sshDiscover: func(string) (sshagent.Socket, error) { return sshagent.Socket{}, &sshagent.DiscoverError{} },
	}
}

func (f *fakeHost) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.cmds...)
}

func TestDoctor(t *testing.T) {
	h := newHarness(t)
	host := newFakeHost(t)
	h.probes = host.probes(t)
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"ok    runsc            /usr/bin/runsc (runsc version release-20261101.0)",
		"ok    newuidmap        /usr/bin/newuidmap (file capabilities)",
		"ok    subuid           65536 IDs for user",
		"ok    subgid           65536 IDs for user",
		"ok    user namespaces  unprivileged user namespaces are allowed",
		"ok    apparmor userns  restricted, and the Sandpit AppArmor profile is loaded",
		"info  /dev/kvm         present and usable",
		"ok    daemon           version 0.1.0-fake",
		"ok    backend gvisor   available",
		"warn  secret store     a mode-0600 file that is not encrypted",
		"or install systemd 256 or later for systemd-creds --user.",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}

	// Limits that apply give an ok line.
	h.srv.Lock()
	h.srv.Info.Backends = []api.BackendInfo{{Name: "gvisor", Available: true,
		Details: &map[string]string{"resource_limits": "enforced with cgroup v2"}}}
	h.srv.Unlock()
	h.mustRun(0, "doctor")
	if !strings.Contains(h.out(), "ok    resource limits  enforced with cgroup v2") {
		t.Errorf("doctor output has no enforced limits:\n%s", h.out())
	}

	host.mu.Lock()
	host.files["/etc/subuid"] = "other:100000:65536\n"
	host.files["/proc/sys/user/max_user_namespaces"] = "0\n"
	host.files["/sys/kernel/security/apparmor/profiles"] = "docker-default (enforce)\n"
	host.mu.Unlock()
	h.probes = host.probes(t)
	if code := h.run("doctor"); code != 1 || !strings.Contains(h.errs(), "Error: 3 checks failed") {
		t.Errorf("exit %d, stderr %q", code, h.errs())
	}
	for _, want := range []string{
		"fail  subuid           /etc/subuid has no subordinate IDs for user",
		// The first range that no other user has.
		"Hint: Run: sudo usermod --add-subuids 165536-231071 --add-subgids 165536-231071 user",
		"fail  user namespaces  user.max_user_namespaces is 0",
		"fail  apparmor userns",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}

	if code := h.run("--format", "json", "doctor"); code != 1 || h.errs() != "" {
		t.Errorf("json: exit %d, stderr %q", code, h.errs())
	}
	var checks []check
	if err := json.Unmarshal([]byte(h.out()), &checks); err != nil || len(checks) < 10 {
		t.Fatalf("json = %q (%v)", h.out(), err)
	}

	// No daemon: a warning with the start hint, not a failure.
	host.mu.Lock()
	host.files["/etc/subuid"] = "user:100000:65536\n"
	host.files["/proc/sys/user/max_user_namespaces"] = "15000\n"
	delete(host.files, "/proc/sys/kernel/apparmor_restrict_unprivileged_userns")
	host.mu.Unlock()
	noSocket(t, h)
	h.mustRun(0, "doctor")
	if !strings.Contains(h.out(), "warn  daemon") || !strings.Contains(h.out(), "Hint: Start the daemon with: sandpit daemon start") || strings.Contains(h.out(), "apparmor") {
		t.Errorf("no daemon:\n%s", h.out())
	}
}

func TestDoctorDiskSpace(t *testing.T) {
	const gib = 1 << 30
	for _, tc := range []struct {
		name string
		goos string
		// free has the free space of the folders; the others have 1 TiB.
		free      map[string]int64
		code      int
		want, not []string
	}{
		{name: "enough", want: []string{"ok    disk space", "1 TiB free for the data folder"}},
		{name: "macOS", goos: "darwin", want: []string{"ok    disk space"}},
		{name: "Windows", goos: "windows", want: []string{"ok    disk space"}},
		{name: "low", free: map[string]int64{"data": 10*gib - 1}, want: []string{"warn  disk space", "10.0 GiB free", "sandpit df"}},
		{name: "full", free: map[string]int64{"data": 0, "state": 0}, code: 1,
			want: []string{"fail  disk space", "the disk of the host is full: 0 B free for the data folder", "sandpit rm NAME"},
			not:  []string{"for the folder"}},
		{name: "full state folder", free: map[string]int64{"state": 4096}, code: 1,
			want: []string{"ok    disk space", "fail  disk space", "the disk of the host is full: 4 KiB free for the folder"}},
		{name: "a small runtime folder", free: map[string]int64{"run": 8 << 20}, want: []string{"ok    disk space"}, not: []string{"for the folder"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.probes = newFakeHost(t).probes(t)
			if tc.goos != "" {
				h.probes.goos = tc.goos
			}
			h.probes.diskFree = func(dir string) (int64, error) {
				// The folders do not exist yet in a new install.
				if dir == h.paths.DataDir && tc.free == nil {
					return 0, &fs.PathError{Op: "statfs", Path: dir, Err: syscall.ENOENT}
				}
				if n, ok := tc.free[filepath.Base(dir)]; ok {
					return n, nil
				}
				return 1 << 40, nil
			}
			if tc.goos == "" {
				h.mustRun(tc.code, "doctor")
			} else {
				// The fake host is a Linux host, so other checks can fail.
				h.run("doctor")
			}
			for _, w := range tc.want {
				if !strings.Contains(h.out(), w) {
					t.Errorf("doctor output has no %q:\n%s", w, h.out())
				}
			}
			for _, w := range tc.not {
				if strings.Contains(h.out(), w) {
					t.Errorf("doctor output has %q:\n%s", w, h.out())
				}
			}
		})
	}
}

// TestDoctorSubIDs checks that doctor uses the rule of the daemon for the
// subordinate IDs: one range of at least 65536 IDs that does not hold the
// ID of the user itself.
func TestDoctorSubIDs(t *testing.T) {
	h := newHarness(t)
	noSocket(t, h)
	host := newFakeHost(t)
	// With no KVM, new sandboxes need gVisor.
	delete(host.stats, "/dev/kvm")
	for _, c := range []struct{ subuid, subgid, want string }{
		{"user:100000:32768\nuser:200000:32768\n", "", "fail  subuid           /etc/subuid has no range of at least 65536 IDs for user"},
		{"user:0:65536\n", "", "fail  subuid           /etc/subuid: the range 0:65536 of user contains the ID 1000 of the user itself"},
		{"user:100000:10000\n", "", "fail  subuid           /etc/subuid has no range of at least 65536 IDs for user"},
		{"", "user:900:65536\n", "fail  subgid           /etc/subgid: the range 900:65536 of user contains the ID 1000 of the user itself"},
		{"user:1:5\nuser:100000:65536\n", "", "ok    subuid           65536 IDs for user"},
	} {
		host.mu.Lock()
		host.files["/etc/subuid"], host.files["/etc/subgid"] = "user:100000:65536\n", "user:100000:65536\n"
		if c.subuid != "" {
			host.files["/etc/subuid"] = c.subuid
		}
		if c.subgid != "" {
			host.files["/etc/subgid"] = c.subgid
		}
		host.mu.Unlock()
		h.probes = host.probes(t)
		code := h.run("doctor")
		if !strings.Contains(h.out(), c.want) {
			t.Errorf("doctor output has no %q:\n%s", c.want, h.out())
		}
		if failed := strings.HasPrefix(c.want, "fail"); failed != (code == 1) {
			t.Errorf("%q: exit %d", c.want, code)
		}
		if strings.HasPrefix(c.want, "fail") && !strings.Contains(h.out(), "Hint: Run: sudo usermod --add-subuids") {
			t.Errorf("%q: no usermod hint:\n%s", c.want, h.out())
		}
	}
}

// TestDoctorRunscSearch checks that doctor reports the runsc that the
// gVisor backend picks: the first one with the gvisor-bin folder next to
// it.
func TestDoctorRunscSearch(t *testing.T) {
	h := newHarness(t)
	noSocket(t, h)
	host := newFakeHost(t)
	host.mu.Lock()
	// With no KVM, new sandboxes need gVisor.
	delete(host.stats, "/dev/kvm")
	delete(host.stats, "/usr/bin/gvisor-bin")
	host.stats["/usr/lib/sandpit/runsc"] = true
	host.stats["/usr/lib/sandpit/gvisor-bin"] = true
	host.mu.Unlock()
	h.probes = host.probes(t)
	h.mustRun(0, "doctor")
	if !strings.Contains(h.out(), "ok    runsc            /usr/lib/sandpit/runsc (runsc version release-20261101.0)\n") {
		t.Errorf("a PATH runsc with no gvisor-bin hides the package runsc:\n%s", h.out())
	}

	host.mu.Lock()
	delete(host.stats, "/usr/lib/sandpit/gvisor-bin")
	host.mu.Unlock()
	h.probes = host.probes(t)
	if code := h.run("doctor"); code != 1 {
		t.Errorf("no runsc with gvisor-bin: exit %d", code)
	}
	for _, want := range []string{
		"fail  runsc            runsc at /usr/bin/runsc and at /usr/lib/sandpit/runsc has no gvisor-bin folder next to it",
		"Hint: Install the complete gVisor release (runsc and gvisor-bin) in one folder",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}
}

// TestDoctorRunscTarball checks that doctor finds the runsc of a release
// tarball: it is in lib/sandpit next to sandpitd.
func TestDoctorRunscTarball(t *testing.T) {
	h := newHarness(t)
	noSocket(t, h)
	host := newFakeHost(t)
	host.mu.Lock()
	delete(host.stats, "/dev/kvm")
	delete(host.stats, "/usr/bin/runsc")
	delete(host.stats, "/usr/bin/gvisor-bin")
	const dir = "/home/user/.local/lib/sandpit"
	host.stats[dir+"/"+daemonExe()] = true
	host.stats[dir+"/lib/sandpit/runsc"] = true
	host.stats[dir+"/lib/sandpit/gvisor-bin"] = true
	host.mu.Unlock()
	h.probes = host.probes(t)
	h.probes.executable = func() (string, error) { return dir + "/sandpit", nil }
	h.mustRun(0, "doctor")
	if want := "ok    runsc            " + dir + "/lib/sandpit/runsc (runsc version release-20261101.0)\n"; !strings.Contains(h.out(), want) {
		t.Errorf("doctor output has no %q:\n%s", want, h.out())
	}
}

// TestDoctorResourceLimits checks that doctor tells the user when a
// backend does not apply the CPU, memory and process limits.
func TestDoctorResourceLimits(t *testing.T) {
	h := newHarness(t)
	h.probes = newFakeHost(t).probes(t)
	h.mustRun(0, "doctor")
	if strings.Contains(h.out(), "resource limits") {
		t.Errorf("doctor tells about resource limits that apply:\n%s", h.out())
	}

	for mode, hint := range map[string]string{"rootless": "run the daemon as the systemd user service", "root": "mount /sys/fs/cgroup read-write"} {
		why := "the daemon has no root, so runsc applies no CPU, memory or process limits"
		if mode == "root" {
			why = "runsc cannot write to the cgroup file system at /sys/fs/cgroup"
		}
		h.srv.Lock()
		h.srv.Info.Backends = []api.BackendInfo{{
			Name: "gvisor", Available: true, Limited: &[]string{"docker", "resource-limits"},
			Details: &map[string]string{"mode": mode, "resource_limits": "not enforced: " + why},
		}}
		h.srv.Unlock()
		h.mustRun(0, "doctor")
		for _, want := range []string{
			"warn  backend gvisor   available; these features work only partly: docker, resource-limits",
			"warn  resource limits  not enforced on the gvisor backend: " + why,
			"Hint: A sandbox can use all the CPUs and all the memory of the host. The disk limit still applies.",
			hint,
		} {
			if !strings.Contains(h.out(), want) {
				t.Errorf("%s: doctor output has no %q:\n%s", mode, want, h.out())
			}
		}
	}

	// A backend that is not available has no limits line.
	h.srv.Lock()
	h.srv.Info.Backends = []api.BackendInfo{{Name: "gvisor", Available: false, Reason: ptr("no runsc"), Limited: &[]string{"resource-limits"}}}
	h.srv.Unlock()
	_ = h.run("doctor")
	if strings.Contains(h.out(), "resource limits") {
		t.Errorf("doctor tells about the limits of a backend that is not available:\n%s", h.out())
	}
}

// The service package has the systemd Manager only on Linux.
// TestDaemonStartStopLaunchd checks launchd on each system.
func TestDaemonStartStopSystemd(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux has systemd")
	}
	h := newHarness(t)
	sock := noSocket(t, h)
	host := newFakeHost(t)
	host.stats["/usr/bin/systemctl"] = true
	var srv *clienttest.Server
	host.run = func(name string, args ...string) (string, error) {
		switch strings.Join(args, " ") {
		case "--user show --property=Version", "--user cat sandpitd.service", "--user is-active --quiet sandpitd":
			return "", nil
		case "--user start sandpitd":
			s, err := clienttest.StartAt(sock)
			if err != nil {
				return err.Error(), err
			}
			srv = s
			t.Cleanup(s.Close)
			return "", nil
		case "--user stop sandpitd":
			srv.Close()
			return "", nil
		}
		return "", errors.New("unknown command")
	}
	h.probes = host.probes(t)
	h.mustRun(0, "daemon", "start")
	if !strings.Contains(h.errs(), "Starting sandpitd.service with systemd...") || !strings.Contains(h.errs(), "The daemon runs.") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(0, "daemon", "start")
	if !strings.Contains(h.errs(), "The daemon runs already.") {
		t.Errorf("second start: %q", h.errs())
	}
	h.mustRun(0, "daemon", "status")
	if !strings.HasPrefix(h.out(), "The daemon runs: version 0.1.0-fake, PID -, socket "+sock+".") {
		t.Errorf("status = %q", h.out())
	}
	h.mustRun(0, "daemon", "stop")
	if !strings.Contains(h.errs(), "The daemon is stopped.") {
		t.Errorf("stop: %q", h.errs())
	}
	if code := h.run("daemon", "status"); code != 125 || !strings.Contains(h.errs(), "Hint:") || !strings.Contains(h.errs(), "sandpit daemon start") {
		t.Errorf("status after stop: exit %d, %q", code, h.errs())
	}
	cmds := strings.Join(host.commands(), "\n")
	for _, want := range []string{"systemctl --user start sandpitd", "systemctl --user stop sandpitd"} {
		if !strings.Contains(cmds, want) {
			t.Errorf("no %q in %q", want, cmds)
		}
	}

	// systemctl start works, but the daemon does not answer.
	host.run = func(name string, args ...string) (string, error) { return "", nil }
	h.probes = host.probes(t)
	if code := h.run("daemon", "start", "--timeout", "300ms"); code != 125 || !strings.Contains(h.errs(), "did not answer within 300ms") {
		t.Errorf("timeout: exit %d, %q", code, h.errs())
	}
	host.run = func(name string, args ...string) (string, error) {
		if len(args) > 1 && args[1] == "start" {
			return "Failed to start sandpitd.service\n", errors.New("exit status 1")
		}
		return "", nil
	}
	h.probes = host.probes(t)
	if code := h.run("daemon", "start"); code != 125 || !strings.Contains(h.errs(), "Failed to start sandpitd.service") {
		t.Errorf("systemctl fails: exit %d, %q", code, h.errs())
	}
}

// fakeService is a per-user service for the tests of daemon start and
// stop. Start runs a fake daemon at sock, and Stop closes it. For the kind
// startup, Stop and Status use the Options of the CLI, as the real Manager
// does.
type fakeService struct {
	t         *testing.T
	kind      service.Kind
	installed bool
	running   bool
	sock      string
	srv       *clienttest.Server
	opts      service.Options
	calls     []string
	startErr  error
}

func (f *fakeService) Kind() service.Kind { return f.kind }

func (f *fakeService) Install(context.Context) error {
	f.calls = append(f.calls, "install")
	return nil
}

func (f *fakeService) Uninstall(context.Context) error {
	f.calls = append(f.calls, "uninstall")
	return nil
}

func (f *fakeService) Start(context.Context) error {
	f.calls = append(f.calls, "start")
	if f.startErr != nil {
		return f.startErr
	}
	s, err := clienttest.StartAt(f.sock)
	if err != nil {
		return err
	}
	f.t.Cleanup(s.Close)
	f.srv, f.running = s, true
	return nil
}

func (f *fakeService) Stop(ctx context.Context) error {
	f.calls = append(f.calls, "stop")
	if f.kind == service.KindStartup {
		return f.opts.Stop(ctx)
	}
	f.srv.Close()
	f.running = false
	return nil
}

func (f *fakeService) Status(ctx context.Context) (service.Status, error) {
	running := f.running
	if f.kind == service.KindStartup {
		running = f.opts.Running(ctx)
	}
	return service.Status{Kind: f.kind, Installed: f.installed, Running: running}, nil
}

// useService makes the CLI use f as the per-user service.
func useService(t *testing.T, f *fakeService) {
	t.Helper()
	old := newServiceManager
	newServiceManager = func(o service.Options) (service.Manager, error) {
		f.opts = o
		return f, nil
	}
	t.Cleanup(func() { newServiceManager = old })
}

func TestDaemonStartStopLaunchd(t *testing.T) {
	h := newHarness(t)
	sock := noSocket(t, h)
	h.probes = newFakeHost(t).probes(t)
	f := &fakeService{t: t, kind: service.KindLaunchd, installed: true, sock: sock}
	useService(t, f)

	h.mustRun(0, "daemon", "start")
	if !strings.Contains(h.errs(), "Starting io.github.itbm-labs.sandpit.sandpitd with launchd...") || !strings.Contains(h.errs(), "The daemon runs.") {
		t.Errorf("start: %q", h.errs())
	}
	if f.opts.LogDir != h.paths.StateDir || f.opts.UID != 1000 || f.opts.Run == nil || f.opts.Stop == nil || f.opts.Running == nil {
		t.Errorf("options: %+v", f.opts)
	}
	h.mustRun(0, "daemon", "stop")
	if !strings.Contains(h.errs(), "The daemon is stopped.") || strings.Join(f.calls, ",") != "start,stop" {
		t.Errorf("stop: %q, calls %q", h.errs(), f.calls)
	}

	// The agent cannot load.
	f.startErr = errors.New("launchctl bootstrap gui/1000 /x.plist failed: Bootstrap failed: 5: Input/output error")
	if code := h.run("daemon", "start"); code != 125 || !strings.Contains(h.errs(), "Bootstrap failed: 5") || !strings.Contains(h.errs(), "Hint: Look at the log: sandpit daemon logs --tail 20") {
		t.Errorf("start error: exit %d, %q", code, h.errs())
	}

	// With no agent, start runs sandpitd itself.
	f.installed, f.startErr, f.calls = false, nil, nil
	if code := h.run("daemon", "start"); code != 125 || !strings.Contains(h.errs(), "cannot find sandpitd") || len(f.calls) != 0 {
		t.Errorf("start with no agent: exit %d, %q, calls %q", code, h.errs(), f.calls)
	}
	// An agent that does not run the daemon: stop does not use it.
	f.installed = true
	h.mustRun(0, "daemon", "stop")
	if !strings.Contains(h.errs(), "The daemon does not run.") || len(f.calls) != 0 {
		t.Errorf("stop of an agent that does not run: %q, calls %q", h.errs(), f.calls)
	}
}

// TestDaemonStopStartupEntry checks that stop asks a daemon of the Windows
// start-up entry to stop over the API, one time.
func TestDaemonStopStartupEntry(t *testing.T) {
	h := newHarness(t)
	sock := noSocket(t, h)
	h.probes = newFakeHost(t).probes(t)
	srv, err := clienttest.StartAt(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	f := &fakeService{t: t, kind: service.KindStartup, installed: true, sock: sock}
	useService(t, f)

	h.mustRun(0, "daemon", "start")
	if !strings.Contains(h.errs(), "The daemon runs already.") || len(f.calls) != 0 {
		t.Errorf("start: %q, calls %q", h.errs(), f.calls)
	}
	// The fake daemon answers 202 to the shutdown call and stops, as the
	// daemon does.
	h.mustRun(0, "daemon", "stop")
	if n := len(srv.RequestsTo("POST", "/v1/system/shutdown")); n != 1 || strings.Join(f.calls, ",") != "stop" {
		t.Errorf("%d shutdown calls, service calls %q", n, f.calls)
	}
	if !strings.Contains(h.errs(), "The daemon is stopped.") {
		t.Errorf("stop: %q", h.errs())
	}
	// A second stop finds no daemon and no PID file.
	f.calls = nil
	h.mustRun(0, "daemon", "stop")
	if !strings.Contains(h.errs(), "The daemon does not run.") || len(srv.RequestsTo("POST", "/v1/system/shutdown")) != 1 {
		t.Errorf("second stop: %q", h.errs())
	}
}

// shutdownServer is a daemon that has the shutdown call of the API. It
// answers code to the call; with 202 it then stops answering.
func shutdownServer(t *testing.T, sock string, code int) *atomic.Int32 {
	t.Helper()
	return shutdownServerPID(t, sock, code, 0)
}

// unknownCall answers as a daemon that does not have the call.
func unknownCall(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_, _ = fmt.Fprintf(w, `{"code":"not_found","message":"no API endpoint %s %s"}`, r.Method, r.URL.Path)
}

// shutdownServerPID is shutdownServer for a daemon that gives its process ID
// pid. With 0 it does not have the call.
func shutdownServerPID(t *testing.T, sock string, code, pid int) *atomic.Int32 {
	t.Helper()
	l, err := clienttest.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/system/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	if pid > 0 {
		mux.HandleFunc("GET /v1/system/info", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"version":"0.1.0","pid":%d}`, pid)
		})
	}
	mux.HandleFunc("/", unknownCall)
	mux.HandleFunc("POST /v1/system/shutdown", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if code != http.StatusAccepted {
			unknownCall(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"status":"stopping"}`))
		w.(http.Flusher).Flush()
		// The daemon stops: it closes the listener and all connections.
		go func() {
			time.Sleep(20 * time.Millisecond)
			_ = srv.Close()
		}()
	})
	srv.Handler = mux
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return &calls
}

func TestDaemonStopShutdownAPI(t *testing.T) {
	h := newHarness(t)
	sock := noSocket(t, h)
	h.probes = newFakeHost(t).probes(t)
	calls := shutdownServer(t, sock, http.StatusAccepted)
	h.mustRun(0, "daemon", "stop")
	if !strings.Contains(h.errs(), "The daemon is stopped.") || calls.Load() != 1 {
		t.Errorf("stop: %q, %d shutdown calls", h.errs(), calls.Load())
	}

	// An older daemon answers 404: stop uses the PID file.
	sock = noSocket(t, h)
	calls = shutdownServer(t, sock, http.StatusNotFound)
	h.mustRun(0, "daemon", "stop")
	if !strings.Contains(h.errs(), "The daemon does not run.") || calls.Load() != 1 {
		t.Errorf("stop of an older daemon: %q, %d shutdown calls", h.errs(), calls.Load())
	}
}

// TestDaemonStopWaitsForProcess checks that a stop over the API ends only
// after the process of the daemon ends. A daemon closes the API first, and a
// new daemon can start only after the old process ends. The process ID comes
// from the PID file. A daemon that started with a full disk has an empty PID
// file, so the ID comes from the API.
func TestDaemonStopWaitsForProcess(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep program")
	}
	for _, tc := range []struct {
		name  string
		inAPI bool
	}{{"PID file", false}, {"empty PID file", true}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			sock := noSocket(t, h)
			p := newFakeHost(t).probes(t)
			p.readFile = os.ReadFile
			h.probes = p
			// The process of the "daemon" ends some time after the API stops.
			cmd := exec.Command(sleep, "1")
			if err := cmd.Start(); err != nil {
				t.Skip(err)
			}
			waited := make(chan struct{})
			go func() { _ = cmd.Wait(); close(waited) }()
			t.Cleanup(func() { _ = cmd.Process.Kill(); <-waited })
			pidFile, apiPID := strconv.Itoa(cmd.Process.Pid)+"\n", 0
			if tc.inAPI {
				pidFile, apiPID = "", cmd.Process.Pid
			}
			if err := os.WriteFile(h.paths.PIDFile(), []byte(pidFile), 0o600); err != nil {
				t.Fatal(err)
			}
			calls := shutdownServerPID(t, sock, http.StatusAccepted, apiPID)
			h.mustRun(0, "daemon", "stop")
			if !strings.Contains(h.errs(), "The daemon is stopped.") || calls.Load() != 1 {
				t.Errorf("stop: %q, %d shutdown calls", h.errs(), calls.Load())
			}
			// The CLI checks the process in the same way.
			if processAlive(cmd.Process.Pid) {
				t.Error("stop ended before the process of the daemon ended")
			}
		})
	}
}

func TestDaemonStartBinaryThatExits(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	h := newHarness(t)
	noSocket(t, h)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "sandpitd"), []byte("#!/bin/sh\necho boom >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	host := newFakeHost(t)
	p := host.probes(t)
	p.executable = func() (string, error) { return filepath.Join(bin, "sandpit"), nil }
	p.stat = os.Stat
	p.start = func(c *exec.Cmd) error { return c.Start() }
	h.probes = p
	code := h.run("daemon", "start", "--timeout", "10s")
	if code != 125 || !strings.Contains(h.errs(), "sandpitd stopped at start: exit status 3") || !strings.Contains(h.errs(), "sandpit daemon logs") {
		t.Fatalf("exit %d, stderr %q", code, h.errs())
	}
	log := h.paths.DaemonLog()
	fi, err := os.Stat(log)
	if err != nil || fi.Mode().Perm() != 0o600 || readFile(t, log) != "boom\n" {
		t.Errorf("log %s: %v %v", log, fi, err)
	}

	// The error line of the new process is in the message. The text before
	// the start, and the JSON lines, are not.
	script := "#!/bin/sh\necho '{\"msg\":\"sandpitd: json\"}' >&2\necho 'sandpitd: read the settings: bad size' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "sandpitd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	code = h.run("daemon", "start", "--timeout", "10s")
	if code != 125 || !strings.Contains(h.errs(), "sandpitd stopped at start: read the settings: bad size\n") ||
		!strings.Contains(h.errs(), "Hint: Correct the file with: sandpit settings edit.") {
		t.Errorf("a start with a reason: exit %d, stderr %q", code, h.errs())
	}
	script = "#!/bin/sh\necho 'sandpitd: read the settings: open /x/settings.yaml: permission denied' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "sandpitd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	code = h.run("daemon", "start", "--timeout", "10s")
	if code != 125 || !strings.Contains(h.errs(), "Hint: Your user has no access to the file. ") || strings.Contains(h.errs(), "settings edit") {
		t.Errorf("settings with no access: exit %d, stderr %q", code, h.errs())
	}
	// The user has no access to another file, so the settings are wrong.
	script = "#!/bin/sh\necho 'sandpitd: read network.upstream_ca_file of the settings: open /x/ca.pem: permission denied' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "sandpitd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	code = h.run("daemon", "start", "--timeout", "10s")
	if code != 125 || !strings.Contains(h.errs(), "Hint: Correct the file with: sandpit settings edit.") || strings.Contains(h.errs(), "chown") {
		t.Errorf("a CA file with no access: exit %d, stderr %q", code, h.errs())
	}
	// With a full disk, the log has no new line.
	if err := os.WriteFile(filepath.Join(bin, "sandpitd"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	p.diskFree = func(string) (int64, error) { return 0, nil }
	code = h.run("daemon", "start", "--timeout", "10s")
	if code != 125 || !strings.Contains(h.errs(), "sandpitd stopped at start: exit status 1: the disk of the host is full\n") ||
		!strings.Contains(h.errs(), "Free some disk space in the file system of "+h.paths.StateDir) || strings.Contains(h.errs(), "bad size") {
		t.Errorf("a start with a full disk: exit %d, stderr %q", code, h.errs())
	}

	// No sandpitd anywhere.
	p.executable = func() (string, error) { return "/nonexistent/sandpit", nil }
	if code := h.run("daemon", "start"); code != 125 || !strings.Contains(h.errs(), "cannot find sandpitd") {
		t.Errorf("no binary: exit %d, %q", code, h.errs())
	}
}

// startFakeDaemon starts a process with the name sandpitd that ends at
// SIGTERM. p finds its name. The channel gets the result of its end. The
// fake daemon is this test binary, started through a link named sandpitd
// (see TestMain). A copy of the sleep binary does not work everywhere: a
// multi-call coreutils binary selects the tool by its name.
func startFakeDaemon(t *testing.T, p *probes) (int, <-chan error) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	fake := filepath.Join(t.TempDir(), "sandpitd")
	if err := os.Symlink(self, fake); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(fake)
	cmd.Env = append(os.Environ(), fakeDaemonEnv+"=1")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	p.readFile = os.ReadFile
	if _, err := os.Stat("/proc/self/comm"); err != nil {
		p.readFile = func(name string) ([]byte, error) {
			if strings.HasPrefix(name, "/proc/") {
				return []byte("sandpitd\n"), nil
			}
			return os.ReadFile(name)
		}
	}
	return cmd.Process.Pid, waited
}

func TestDaemonStopPIDFile(t *testing.T) {
	h := newHarness(t)
	noSocket(t, h)
	host := newFakeHost(t)
	p := host.probes(t)
	p.readFile = os.ReadFile
	h.probes = p
	h.mustRun(0, "daemon", "stop")
	if !strings.Contains(h.errs(), "The daemon does not run.") {
		t.Errorf("no PID file: %q", h.errs())
	}
	if err := os.MkdirAll(h.paths.RuntimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	pidFile := h.paths.PIDFile()
	write := func(s string) {
		if err := os.WriteFile(pidFile, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("garbage\n")
	if code := h.run("daemon", "stop"); code != 125 || !strings.Contains(h.errs(), "bad PID file") {
		t.Errorf("bad PID file: exit %d, %q", code, h.errs())
	}
	// The PID of the test: not sandpitd, so stop must not send a signal.
	write(strconv.Itoa(os.Getpid()) + "\n")
	if _, err := os.Stat("/proc/self/comm"); err == nil {
		if code := h.run("daemon", "stop"); code != 125 || !strings.Contains(h.errs(), "is not sandpitd") || !strings.Contains(h.errs(), "Remove the old PID file") {
			t.Errorf("another process: exit %d, %q", code, h.errs())
		}
	}
	// The name of the process is not known: stop must not send a signal.
	p.readFile = func(name string) ([]byte, error) {
		if strings.HasPrefix(name, "/proc/") {
			return nil, fs.ErrNotExist
		}
		return os.ReadFile(name)
	}
	if code := h.run("daemon", "stop"); code != 125 || !strings.Contains(h.errs(), "cannot see if process") {
		t.Errorf("unknown process: exit %d, %q", code, h.errs())
	}

	// A process with the name sandpitd stops at SIGTERM.
	pid, waited := startFakeDaemon(t, p)
	write(strconv.Itoa(pid))
	h.mustRun(0, "daemon", "stop")
	select {
	case err := <-waited:
		if err == nil || !strings.Contains(err.Error(), "terminated") {
			t.Errorf("the process ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the process did not stop")
	}
}

func TestDaemonLogs(t *testing.T) {
	h := newHarness(t)
	if code := h.run("daemon", "logs"); code != 125 || !strings.Contains(h.errs(), "Hint: With systemd, run: journalctl --user -u sandpitd") {
		t.Errorf("no log: exit %d, %q", code, h.errs())
	}
	if err := os.MkdirAll(h.paths.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	log := h.paths.DaemonLog()
	if err := os.WriteFile(log, []byte("one\ntwo\nthree\nfour\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "daemon", "logs")
	if h.out() != "one\ntwo\nthree\nfour\n" {
		t.Errorf("logs = %q", h.out())
	}
	h.mustRun(0, "daemon", "logs", "--tail", "2")
	if h.out() != "three\nfour\n" {
		t.Errorf("logs --tail 2 = %q", h.out())
	}
	h.mustRun(0, "daemon", "logs", "-n", "9")
	if h.out() != "one\ntwo\nthree\nfour\n" {
		t.Errorf("logs -n 9 = %q", h.out())
	}

	done := make(chan int, 1)
	go func() { done <- h.run("daemon", "logs", "-f", "-n", "1") }()
	waitUntil(t, "the last line", func() bool { return h.out() == "four\n" })
	f, err := os.OpenFile(log, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("five\n")
	f.Close()
	waitUntil(t, "the new line", func() bool { return h.out() == "four\nfive\n" })
	// The log rotates.
	if err := os.Rename(log, log+".1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte("six\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the line of the new file", func() bool { return h.out() == "four\nfive\nsix\n" })
	waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	if code := <-done; code != 0 {
		t.Errorf("logs -f: exit %d", code)
	}
}

func TestApprovals(t *testing.T) {
	h := newHarness(t)
	exp := time.Now().Add(31 * time.Second)
	h.srv.Lock()
	h.srv.Approvals = []api.Approval{
		{Id: "ap-1", Sandbox: "box", Host: "api.example.com", Port: 443, ExpiresAt: exp, CreatedAt: time.Now(), State: api.ApprovalStatePending,
			Process: &api.ProcessInfo{Command: ptr("curl"), Pid: ptr(42)}, Warning: ptr("the host is new\x1b]0;x\a")},
		{Id: "ap-2", Sandbox: "box", Host: "", Ip: ptr("10.0.0.7"), Port: 22, ExpiresAt: exp, CreatedAt: time.Now(), State: api.ApprovalStatePending},
	}
	h.srv.Unlock()
	h.mustRun(0, "approvals")
	for _, want := range []string{"ap-1", "api.example.com", "curl (42)", "10.0.0.7", `the host is new\x1b]0;x\a`} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("approvals output has no %q: %q", want, h.out())
		}
	}
	if strings.ContainsAny(h.out(), "\x1b\a") {
		t.Errorf("raw control characters: %q", h.out())
	}
	h.mustRun(0, "approvals", "-q")
	if h.out() != "ap-1\nap-2\n" {
		t.Errorf("-q = %q", h.out())
	}

	h.mustRun(0, "approve", "ap-1", "--scope", "sandbox")
	if h.out() != "Allowed api.example.com:443 for box (sandbox).\n" || !strings.Contains(h.errs(), "Warning: the host is new") {
		t.Errorf("approve: %q, %q", h.out(), h.errs())
	}
	// A deny has no scope: it adds no rule.
	if code := h.run("deny", "ap-2", "--scope", "always"); code != 125 || !strings.Contains(h.errs(), "--scope") {
		t.Errorf("deny --scope: exit %d, %q", code, h.errs())
	}
	h.mustRun(0, "deny", "ap-2")
	if strings.Contains(h.out(), "(") {
		t.Errorf("deny shows a scope: %q", h.out())
	}
	h.srv.Lock()
	a1, a2 := h.srv.Answers["ap-1"], h.srv.Answers["ap-2"]
	h.srv.Unlock()
	if a1.Decision != api.ApprovalAnswerDecisionAllow || *a1.Scope != api.ApprovalAnswerScopeSandbox ||
		a2.Decision != api.ApprovalAnswerDecisionDeny || *a2.Scope != api.ApprovalAnswerScopeOnce {
		t.Errorf("answers %+v %+v", a1, a2)
	}
	if code := h.run("approve", "ap-9"); code != 125 || !strings.Contains(h.errs(), "not found") {
		t.Errorf("missing: exit %d, %q", code, h.errs())
	}
	if code := h.run("approve", "ap-1", "--scope", "forever"); code != 125 {
		t.Errorf("bad scope: exit %d", code)
	}

	done := make(chan int, 1)
	go func() { done <- h.run("approvals", "-f") }()
	waitUntil(t, "the event stream", func() bool { return len(h.srv.RequestsTo("GET", "/v1/approvals")) >= 2 })
	ap := api.Approval{Id: "ap-3", Sandbox: "box", Host: "x.example", Port: 443, ExpiresAt: exp, State: api.ApprovalStatePending}
	h.srv.Publish("approval.requested", "box", eventData(t, ap))
	ap.State = api.ApprovalStateAllowed
	h.srv.Publish("approval.resolved", "box", eventData(t, ap))
	waitUntil(t, "the resolved line", func() bool { return strings.Contains(h.out(), "Resolved ap-3: x.example:443 is allowed.") })
	if !strings.Contains(h.out(), "Request ap-3: box wants x.example:443") || !strings.Contains(h.out(), "Answer: sandpit approve ap-3") {
		t.Errorf("follow output = %q", h.out())
	}
	waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	if code := <-done; code != 0 {
		t.Errorf("approvals -f: exit %d", code)
	}
}

func TestSystemCommands(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "b-box", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "a-box", Agent: "codex", State: api.SandboxStateStopped})
	h.srv.Lock()
	h.srv.Rules = []api.PolicyRule{{Id: "r-1", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"a.com"}, Sandbox: ptr("a-box"), Source: api.PolicyRuleSourceUser}}
	h.srv.Unlock()

	h.mustRun(0, "df")
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	if len(lines) != 6 || !strings.Contains(lines[1], "3.0 GiB") || !strings.Contains(lines[2], "a-box") ||
		!strings.HasPrefix(lines[4], "mirror") || !strings.Contains(lines[5], "3.0 GiB") {
		t.Errorf("df = %q", h.out())
	}
	h.mustRun(0, "--format", "json", "df")
	var du api.DiskUsage
	if err := json.Unmarshal([]byte(h.out()), &du); err != nil || len(du.Sandboxes) != 2 {
		t.Errorf("df json = %q (%v)", h.out(), err)
	}

	h.mustRun(0, "version")
	if !strings.HasPrefix(h.out(), "Client: ") || !strings.Contains(h.out(), "Daemon: 0.1.0-fake (linux/amd64)") {
		t.Errorf("version = %q", h.out())
	}
	h.mustRun(0, "--format", "json", "version")
	var v versionInfo
	if err := json.Unmarshal([]byte(h.out()), &v); err != nil || v.Daemon == nil || v.Daemon.Version != "0.1.0-fake" || v.Client.API == "" {
		t.Errorf("version json = %q (%v)", h.out(), err)
	}

	h.mustRun(0, "system", "info")
	for _, want := range []string{"Version:", "0.1.0-fake", "Default backend:", "Backend gvisor:", "Sandboxes:", "2 (1 running)", "Path socket:"} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("info has no %q: %q", want, h.out())
		}
	}
	h.srv.Lock()
	h.srv.Info.UserSid = ptr("S-1-5-21-1-2-3-1001")
	h.srv.Info.ApiAddress = ptr("npipe:////./pipe/sandpitd-S-1-5-21-1-2-3-1001")
	h.srv.Unlock()
	h.mustRun(0, "system", "info")
	for _, want := range []string{"User SID:", "S-1-5-21-1-2-3-1001", "API address:", "npipe:////./pipe/sandpitd-S-1-5-21-1-2-3-1001"} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("info has no %q: %q", want, h.out())
		}
	}

	if code := h.run("--no-input", "reset"); code != 125 || !strings.Contains(h.errs(), "Hint: Run: sandpit reset -f") {
		t.Errorf("reset --no-input: exit %d, %q", code, h.errs())
	}
	h.mustRun(0, "reset", "-f")
	if h.out() != "a-box\nb-box\n" {
		t.Errorf("reset output = %q", h.out())
	}
	h.srv.Lock()
	n, rules := len(h.srv.Sandboxes), len(h.srv.Rules)
	h.srv.Unlock()
	if n != 0 || rules != 0 {
		t.Errorf("after reset: %d sandboxes, %d rules", n, rules)
	}

	noSocket(t, h)
	h.mustRun(0, "version")
	if !strings.Contains(h.out(), "Daemon: not reachable") {
		t.Errorf("version with no daemon = %q", h.out())
	}
	if code := h.run("df"); code != 125 || !strings.Contains(h.errs(), "sandpit daemon start") {
		t.Errorf("df with no daemon: exit %d, %q", code, h.errs())
	}
}
