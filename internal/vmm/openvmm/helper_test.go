//go:build unix

package openvmm

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

// syncBuffer is a log that tests read while the helper writes.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// testEnv is a helper with the fake openvmm.exe (fakeOpenVMM).
type testEnv struct {
	t    *testing.T
	dir  string
	cfg  *vmmconf.Config
	out  *syncBuffer
	h    *helper
	code chan int
}

// shortDir returns a new folder with a short path, for Unix sockets.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ovmm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

// testExe returns the test binary, which is also the fake openvmm.exe.
func testExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

// setVar sets *p to v for the test.
func setVar[T any](t *testing.T, p *T, v T) {
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

func newTestEnv(t *testing.T) *testEnv {
	setVar(t, &netRetryMin, 20*time.Millisecond)
	setVar(t, &consoleRetryMin, 10*time.Millisecond)
	dir := shortDir(t)
	run := filepath.Join(dir, "run")
	data := filepath.Join(dir, "data")
	boot := filepath.Join(data, vmmconf.GuestFilesDir)
	for _, d := range []string{run, filepath.Join(boot, "bin"), filepath.Join(dir, "ws")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range map[string]string{"sandpit-init": "fake init", "vmlinux": "fake kernel", "base.img": "disk"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &vmmconf.Config{
		Version:    vmmconf.Version,
		Kind:       vmmconf.KindOpenVMM,
		SandboxID:  "0123456789ab",
		Hostname:   "box",
		RuntimeDir: run,
		DataDir:    data,
		InitPath:   filepath.Join(dir, "sandpit-init"),
		AgentUID:   1000,
		AgentGID:   1000,
		VM: &vmmconf.VM{
			OpenVMM:   testExe(t),
			Kernel:    filepath.Join(dir, "vmlinux"),
			CPUs:      2,
			MemoryMiB: 512,
			BootDir:   boot,
			Disks:     []vmspec.Disk{{ID: guestproto.DiskSerialBase, Path: filepath.Join(dir, "base.img"), ReadOnly: true}},
			Shares:    []vmspec.Share{{Tag: "m0", Path: filepath.Join(dir, "ws")}},
			MAC:       "5a:94:ef:e4:0c:de",
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	return &testEnv{t: t, dir: dir, cfg: cfg, out: &syncBuffer{}, code: make(chan int, 1)}
}

// start runs the helper with the fake openvmm.exe in the mode mode (see
// fakeOpenVMM).
func (te *testEnv) start(mode string) {
	if err := os.WriteFile(te.cfg.Path(fakeModeFile), []byte(mode), 0o600); err != nil {
		te.t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(te.out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	te.h = newHelper(te.cfg, log, te.out, execStarter{})
	te.h.getenv = func(k string) string {
		if k == "SystemRoot" {
			return `C:\Windows`
		}
		return "secret value"
	}
	go func() { te.code <- te.h.run() }()
	te.t.Cleanup(func() {
		// A test that failed early leaves the helper running: stop it.
		select {
		case <-te.code:
		default:
			te.h.requestQuit(1)
			select {
			case <-te.code:
			case <-time.After(30 * time.Second):
			}
		}
	})
}

// session connects to helper.sock.
func (te *testEnv) session() (*helperproto.Session, helperproto.Hello) {
	te.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		conn, err := net.Dial("unix", te.cfg.Path(vmmconf.SocketFile))
		if err == nil {
			sess, hello, err := helperproto.Client(conn)
			if err != nil {
				te.t.Fatal(err)
			}
			te.t.Cleanup(func() { sess.Close() })
			return sess, hello
		}
		te.checkRunning()
		if time.Now().After(deadline) {
			te.t.Fatalf("no helper.sock: %v\n%s", err, te.out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// guest connects to the guest agent through the agent socket.
func (te *testEnv) guest() *guestproto.Client {
	te.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		conn, err := net.Dial("unix", te.cfg.AgentSocketPath())
		if err == nil {
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			c, hello, err := guestproto.NewClient(conn)
			if err == nil {
				_ = conn.SetDeadline(time.Time{})
				if hello.Agent != "fake" || !hello.OK {
					te.t.Errorf("guest hello %+v", hello)
				}
				te.t.Cleanup(func() { c.Close() })
				return c
			}
		}
		te.checkRunning()
		if time.Now().After(deadline) {
			te.t.Fatalf("the guest agent does not answer: %v\n%s", err, te.out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// checkRunning fails the test when the helper has ended.
func (te *testEnv) checkRunning() {
	te.t.Helper()
	select {
	case code := <-te.code:
		te.code <- code
		te.t.Fatalf("the helper ended with code %d:\n%s", code, te.out.String())
	default:
	}
}

// waitLog waits until the log has s.
func (te *testEnv) waitLog(s string) {
	te.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(te.out.String(), s) {
		if time.Now().After(deadline) {
			te.t.Fatalf("the log has no %q:\n%s", s, te.out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// exitCode waits for the end of the helper.
func (te *testEnv) exitCode() int {
	te.t.Helper()
	select {
	case code := <-te.code:
		te.code <- code
		return code
	case <-time.After(30 * time.Second):
		te.t.Fatalf("the helper did not end:\n%s", te.out.String())
		return -1
	}
}

// checkGone checks that the sockets and helper.pid are gone.
func (te *testEnv) checkGone() {
	te.t.Helper()
	for _, p := range []string{te.cfg.AgentSocketPath(), te.cfg.Path(vmmconf.SocketFile), te.cfg.Path(vmmconf.PIDFile)} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			te.t.Errorf("%s after the end: %v", p, err)
		}
	}
}

func TestHelperRun(t *testing.T) {
	te := newTestEnv(t)
	// An old socket of a guest vsock port goes at the start.
	if err := os.MkdirAll(te.cfg.Path(vmmconf.GuestDir), 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(te.cfg.Path(vmmconf.GuestDir), "vsock.sock_2000")
	if err := os.WriteFile(stale, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	te.start("")
	sess, hello := te.session()
	if hello.SandboxID != te.cfg.SandboxID || hello.Backend != vmmconf.KindOpenVMM || hello.HelperPID != os.Getpid() ||
		!slices.Contains(hello.Features, helperproto.FeatureVM) {
		t.Errorf("hello %+v", hello)
	}
	resp, err := sess.Control(helperproto.ControlRequest{Op: helperproto.OpStatus})
	if err != nil || !resp.OK || resp.State != "running" || resp.StartedAt == 0 {
		t.Errorf("status %+v %v", resp, err)
	}
	resp, err = sess.Control(helperproto.ControlRequest{Op: "other"})
	if resp.OK {
		t.Errorf("unknown op %+v %v", resp, err)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old vsock socket: %v", err)
	}

	// The agent socket goes to the guest agent over the hybrid vsock
	// socket.
	g := te.guest()
	for _, p := range []string{te.cfg.AgentSocketPath(), te.cfg.Path(vmmconf.SocketFile)} {
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode().Type() != os.ModeSocket || fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v %v", p, fi.Mode(), err)
		}
	}
	if fi, err := os.Stat(te.cfg.Path(vmmconf.GuestDir)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("guest folder: %v %v", fi.Mode(), err)
	}

	// After the first agent connection, the network link comes up. The
	// fake bridge refuses the first connect and closes the first
	// connection, so the helper connects three times.
	te.waitLog("openvmm: net: the gateway answered on connection 2\n")
	if log := te.out.String(); !strings.Contains(log, "openvmm: net: the gateway answered on connection 1\n") ||
		strings.Count(log, "the network link to the guest is up") != 2 {
		t.Errorf("log:\n%s", log)
	}
	resp, err = sess.Control(helperproto.ControlRequest{Op: helperproto.OpStats})
	if err != nil || !resp.OK || resp.MemoryBytes != 0 || resp.CPUNanos != 0 {
		t.Errorf("stats %+v %v", resp, err)
	}

	// The arguments of openvmm.exe are the arguments of Args.
	want, err := Args(te.cfg, newRuntime(te.cfg))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	data, err := os.ReadFile(te.cfg.Path(fakeArgsFile))
	if err != nil || json.Unmarshal(data, &got) != nil || !slices.Equal(got, want) {
		t.Errorf("arguments %q, want %q (%v)", got, want, err)
	}
	checkNoNetwork(t, got)

	// sandpit-init is in the boot share, and helper.pid has the PID.
	initPath := filepath.Join(te.cfg.VM.BootDir, vmmconf.InitMountPoint)
	if data, err := os.ReadFile(initPath); err != nil || string(data) != "fake init" {
		t.Errorf("init %q %v", data, err)
	}
	if fi, err := os.Stat(initPath); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("init mode %v %v", fi.Mode(), err)
	}
	if data, err := os.ReadFile(te.cfg.Path(vmmconf.PIDFile)); err != nil || string(data) != strconv.Itoa(os.Getpid())+"\n" {
		t.Errorf("helper.pid %q %v", data, err)
	}

	// The guest powers off.
	if resp, err := g.Call(guestproto.Request{Op: guestproto.OpShutdown}); err != nil || !resp.OK {
		t.Fatalf("guest shutdown %+v %v", resp, err)
	}
	if code := te.exitCode(); code != 0 {
		t.Fatalf("exit code %d:\n%s", code, te.out.String())
	}
	te.checkGone()
	log := te.out.String()
	// The child has only its fixed environment, and the console and the
	// output of openvmm.exe are in the log, line by line and cleaned.
	for _, s := range []string{
		"openvmm: env: OPENVMM_LOG=warn SystemRoot=C:\\Windows\n",
		"console: Linux  [31mboots\n",
		"console: second\n",
		"the guest powered off",
	} {
		if !strings.Contains(log, s) {
			t.Errorf("the log has no %q:\n%s", s, log)
		}
	}
	if strings.Contains(log, "secret value") {
		t.Errorf("the child got the environment of the helper:\n%s", log)
	}
}

func TestHelperShutdown(t *testing.T) {
	te := newTestEnv(t)
	te.start("")
	sess, _ := te.session()
	resp, err := sess.Control(helperproto.ControlRequest{Op: helperproto.OpShutdown, TimeoutMS: 50})
	if err != nil || !resp.OK || resp.State != "stopped" {
		t.Errorf("shutdown %+v %v", resp, err)
	}
	if code := te.exitCode(); code != 0 {
		t.Fatalf("exit code %d:\n%s", code, te.out.String())
	}
	te.checkGone()
	// The helper stopped the VM through the standard input of openvmm.exe.
	if log := te.out.String(); !strings.Contains(log, "openvmm: stdin closed\n") || strings.Contains(log, "did not end in time") {
		t.Errorf("log:\n%s", log)
	}
}

func TestHelperKill(t *testing.T) {
	setVar(t, &stopWait, 200*time.Millisecond)
	te := newTestEnv(t)
	te.start("ignore-stdin")
	sess, _ := te.session()
	te.guest()
	if _, err := sess.Control(helperproto.ControlRequest{Op: helperproto.OpShutdown, TimeoutMS: 50}); err != nil {
		t.Fatal(err)
	}
	if code := te.exitCode(); code != 0 {
		t.Fatalf("exit code %d:\n%s", code, te.out.String())
	}
	if log := te.out.String(); !strings.Contains(log, "openvmm: stdin closed\n") || !strings.Contains(log, "did not end in time after its input closed; ending it") {
		t.Errorf("log:\n%s", log)
	}
}

func TestHelperGuestReset(t *testing.T) {
	te := newTestEnv(t)
	te.start("reset")
	te.session()
	g := te.guest()
	if _, err := g.Call(guestproto.Request{Op: guestproto.OpShutdown}); err != nil {
		t.Fatal(err)
	}
	if code := te.exitCode(); code != 1 {
		t.Fatalf("exit code %d:\n%s", code, te.out.String())
	}
	te.checkGone()
	if log := te.out.String(); !strings.Contains(log, "the guest restarted") || !strings.Contains(log, "exit_code=3") {
		t.Errorf("log:\n%s", log)
	}
}

func TestHelperStartErrors(t *testing.T) {
	t.Run("openvmm", func(t *testing.T) {
		te := newTestEnv(t)
		// The kernel file is not executable.
		te.cfg.VM.OpenVMM = te.cfg.VM.Kernel
		te.start("")
		if code := te.exitCode(); code != 1 || !strings.Contains(te.out.String(), "start openvmm.exe") {
			t.Fatalf("exit code %d:\n%s", code, te.out.String())
		}
		te.checkGone()
	})
	t.Run("init", func(t *testing.T) {
		te := newTestEnv(t)
		te.cfg.InitPath = te.dir
		te.start("")
		if code := te.exitCode(); code != 1 || !strings.Contains(te.out.String(), "not a regular file") {
			t.Fatalf("exit code %d:\n%s", code, te.out.String())
		}
		te.checkGone()
	})
	t.Run("early end", func(t *testing.T) {
		// openvmm.exe ends at once with an error. The log has its last
		// output when the helper ends.
		te := newTestEnv(t)
		te.start("fail")
		if code := te.exitCode(); code != 1 {
			t.Fatalf("exit code %d:\n%s", code, te.out.String())
		}
		if log := te.out.String(); !strings.Contains(log, "openvmm: fake: cannot start the VM\n") ||
			!strings.Contains(log, "openvmm.exe ended with an error") {
			t.Errorf("log:\n%s", log)
		}
		te.checkGone()
	})
	t.Run("args", func(t *testing.T) {
		te := newTestEnv(t)
		te.cfg.VM.Shares[0].Path = filepath.Join(te.dir, "a,b")
		te.start("")
		if code := te.exitCode(); code != 1 || !strings.Contains(te.out.String(), "comma") {
			t.Fatalf("exit code %d:\n%s", code, te.out.String())
		}
		te.checkGone()
	})
}

func TestHelperAgentLimit(t *testing.T) {
	te := newTestEnv(t)
	te.start("")
	te.session()
	te.guest()
	// A connection to the agent socket of a VM that has no hybrid vsock
	// socket ends at once.
	os.Remove(te.h.rt.VsockSocket)
	conn, err := net.Dial("unix", te.cfg.AgentSocketPath())
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("the connection did not end")
	}
	conn.Close()
	te.h.requestQuit(0)
	if code := te.exitCode(); code != 0 {
		t.Fatalf("exit code %d:\n%s", code, te.out.String())
	}
}

func TestInstallInit(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "sandpit-init")
	if err := os.WriteFile(src, []byte("init"), 0o700); err != nil {
		t.Fatal(err)
	}
	boot := filepath.Join(dir, "boot")
	outside := filepath.Join(dir, "outside")
	for _, d := range []string{boot, outside} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A link in place of bin goes; the copy does not follow it.
	if err := os.Symlink(outside, filepath.Join(boot, "bin")); err != nil {
		t.Fatal(err)
	}
	if err := installInit(src, boot); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(boot, "bin")); err != nil || !fi.IsDir() {
		t.Errorf("bin: %v %v", fi, err)
	}
	if names, _ := os.ReadDir(outside); len(names) != 0 {
		t.Errorf("the copy followed the link: %v", names)
	}
	if data, err := os.ReadFile(filepath.Join(boot, "bin", "sandpit-init")); err != nil || string(data) != "init" {
		t.Errorf("init %q %v", data, err)
	}
	if err := installInit(dir, boot); err == nil {
		t.Error("a folder as the init: no error")
	}
	if err := installInit(filepath.Join(dir, "none"), boot); err == nil {
		t.Error("no init: no error")
	}
}

// probeEnv returns an empty probe folder with the fake in the mode mode,
// and a kernel file.
func probeEnv(t *testing.T, mode string) (dir, kernel string) {
	t.Helper()
	dir = shortDir(t)
	kernel = filepath.Join(dir, "vmlinux")
	if err := os.WriteFile(kernel, []byte("kernel"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, fakeModeFile), []byte(mode), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, kernel
}

func testProber() prober {
	return prober{
		whp:     func() error { return nil },
		jail:    func() error { return nil },
		version: openvmmVersion,
		starter: execStarter{},
		arch:    "amd64",
	}
}

func TestProbe(t *testing.T) {
	exe := testExe(t)
	dir, kernel := probeEnv(t, "")
	r := testProber().run(dir, kernel, exe)
	if !r.OK() || r.Version != "openvmm 0.5.0 (fake)" {
		t.Fatalf("probe %+v", r)
	}
	var args []string
	data, err := os.ReadFile(filepath.Join(dir, fakeArgsFile))
	if err != nil || json.Unmarshal(data, &args) != nil {
		t.Fatal(err)
	}
	checkNoNetwork(t, args)
	if !slices.Contains(args, "--kernel") || !slices.Contains(args, kernel) || !slices.Contains(args, "sandpit-boot,"+filepath.Join(dir, "boot")+",ro") ||
		!slices.Contains(args, probeCommandLine()) || countFlag(args, "--virtio-blk") != 0 {
		t.Errorf("test VM arguments %q", args)
	}

	for _, tc := range []struct {
		mode, want string
	}{
		{"probe-root", "cannot mount the read-only virtio-fs boot share"},
		{"probe-fail", "exit code 1: fake: cannot make the WHP partition"},
		{"probe-hang", "did not start in"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			setVar(t, &probeBootTimeout, 300*time.Millisecond)
			setVar(t, &probeStopWait, time.Second)
			dir, kernel := probeEnv(t, tc.mode)
			r := testProber().run(dir, kernel, exe)
			if r.OK() || !strings.Contains(r.Boot, tc.want) || r.WHP != "" || r.OpenVMM != "" || r.Jail != "" {
				t.Errorf("probe %+v, want Boot with %q", r, tc.want)
			}
		})
	}

	// A failed check of WHP or of openvmm.exe skips the test boot. Each
	// failed check has its own field.
	dir, kernel = probeEnv(t, "")
	p := testProber()
	p.whp = func() error { return errors.New("no hypervisor") }
	p.jail = func() error { return errors.New("no job") }
	r = p.run(dir, kernel, exe)
	if r.WHP != "no hypervisor" || r.Jail != "no job" || !strings.Contains(r.Boot, "not tried") || r.OpenVMM != "" {
		t.Errorf("probe %+v", r)
	}
	r = testProber().run(dir, kernel, filepath.Join(dir, "none.exe"))
	if r.OpenVMM == "" || r.Version != "" || !strings.Contains(r.Boot, "not tried") {
		t.Errorf("probe with no openvmm.exe %+v", r)
	}
	if _, err := openvmmVersion("openvmm.exe"); err == nil {
		t.Error("a relative openvmm.exe: no error")
	}
	if _, err := openvmmVersion(dir); err == nil {
		t.Error("a folder as openvmm.exe: no error")
	}
	// A probe folder that has a boot folder is not empty.
	if err := os.Mkdir(filepath.Join(dir, "boot"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := testProber().boot(dir, kernel, exe); err == nil {
		t.Error("a probe folder that is not empty: no error")
	}
	if err := testProber().boot("relative", kernel, exe); err == nil {
		t.Error("a relative folder: no error")
	}

	// runProbe prints the result as one JSON object.
	dir, kernel = probeEnv(t, "")
	var out bytes.Buffer
	if code := runProbe(testProber(), dir, kernel, exe, &out); code != 0 {
		t.Fatalf("runProbe = %d", code)
	}
	var res vmmconf.OpenVMMProbeResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || !res.OK() {
		t.Errorf("probe output %q %v", out.String(), err)
	}
}

func TestMainArgs(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"--config"},
		{"--config", "a", "extra"},
		{"--probe", "--dir", "/d", "--kernel", "/k"},
		{"--probe", "--dir", "/d", "--kernel", "/k", "--openvmm", "/o", "--config", "c"},
		{"--config", "c", "--kernel", "/k"},
		{"--config", "c", "--openvmm", "/o"},
		{"--no-such-flag"},
	} {
		if code := Main(args); code != 2 {
			t.Errorf("Main(%q) = %d, want 2", args, code)
		}
	}
	// A configuration that does not exist, or of another kind.
	if code := Main([]string{"--config", filepath.Join(t.TempDir(), "none.json")}); code != 1 {
		t.Errorf("no configuration: %d", code)
	}
	te := newTestEnv(t)
	te.cfg.Kind = vmmconf.KindVZ
	te.cfg.VM.OpenVMM = ""
	p := filepath.Join(te.dir, "vmm.json")
	if err := te.cfg.Write(p); err != nil {
		t.Fatal(err)
	}
	if code := Main([]string{"--config", p}); code != 1 {
		t.Errorf("a vz configuration: %d", code)
	}
}
