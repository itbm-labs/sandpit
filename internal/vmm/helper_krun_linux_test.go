package vmm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/krun"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// The environment of the helper child (krunHelperChild).
const (
	envKrunArgs  = "SANDPIT_KRUN_ARGS"  // the arguments of main, as JSON
	envKrunKVM   = "SANDPIT_KRUN_KVM"   // "real": the real check of /dev/kvm
	envKrunBlock = "SANDPIT_KRUN_BLOCK" // "1": the VM "runs" after krun_start_enter
	envKrunSkip  = "SANDPIT_KRUN_SKIP"  // "1": no krun_start_enter
	// The fake libkrun (krun/testdata/fakekrun.c).
	envFakeLog   = "SANDPIT_FAKEKRUN_LOG"
	envFakeFail  = "SANDPIT_FAKEKRUN_FAIL"
	envFakeStart = "SANDPIT_FAKEKRUN_START"
	// The real libraries, as in package krun.
	envRealKrun   = "SANDPIT_TEST_LIBKRUN"
	envRealKrunfw = "SANDPIT_TEST_LIBKRUNFW"
)

// init locks the main goroutine of a helper child to the main thread, as
// the init function of the libkrun helper does for "sandpit-vmm krun". The
// child then calls krun_start_enter on the main thread, as the helper does.
func init() {
	if os.Getenv("SANDPIT_JAIL_CHILD") == "krunhelper" {
		runtime.LockOSThread()
	}
}

// krunHelperChild runs sandpit-vmm with the arguments of envKrunArgs. The
// fake libkrun cannot start a VM, so the child replaces the KVM check, and
// with envKrunBlock it waits after krun_start_enter, as libkrun does.
func krunHelperChild() int {
	var args []string
	if err := json.Unmarshal([]byte(os.Getenv(envKrunArgs)), &args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if os.Getenv(envKrunKVM) != "real" {
		krunCheckKVM = func(string) error { return nil }
	}
	if os.Getenv(envKrunSkip) == "1" {
		krunStart = func(*krun.Context) error { return errors.New("the test does not start the VM") }
	}
	if os.Getenv(envKrunBlock) == "1" {
		krunStart = func(c *krun.Context) error {
			_ = c.Start()
			select {}
		}
	}
	return main(args)
}

func init() { jailChildren["krunhelper"] = krunHelperChild }

var (
	fakeKrunOnce sync.Once
	fakeKrunDir  string
	errFakeKrun  error
)

// fakeKrunLibs builds the fake libkrun and libkrunfw of package krun with
// the C compiler of the Go tool chain, and returns their paths.
func fakeKrunLibs(t *testing.T) (lib, fw string) {
	t.Helper()
	if _, err := krun.Open("/nonexistent/libkrun.so.1", "/nonexistent/libkrunfw.so.5"); errors.Is(err, krun.ErrUnsupported) {
		t.Skip("the test needs a cgo build")
	}
	fakeKrunOnce.Do(func() {
		out, err := exec.Command("go", "env", "CC").Output()
		cc := strings.Fields(string(out))
		if err != nil || len(cc) == 0 {
			errFakeKrun = fmt.Errorf("go env CC: %v", err)
			return
		}
		// The folder stays until the test binary ends; the libraries are
		// small.
		fakeKrunDir, errFakeKrun = os.MkdirTemp("", "sandpit-fakekrun")
		if errFakeKrun != nil {
			return
		}
		for _, b := range []struct{ src, out string }{
			{"fakekrunfw.c", "libkrunfw.so.5"},
			{"fakekrun.c", "libkrun.so.1"},
		} {
			args := append(slices.Clone(cc[1:]), "-shared", "-fPIC", "-O1", "-Wall", "-Ikrun/include",
				"-o", filepath.Join(fakeKrunDir, b.out), "-Wl,-soname,"+b.out, filepath.Join("krun/testdata", b.src), "-ldl")
			if out, err := exec.Command(cc[0], args...).CombinedOutput(); err != nil {
				errFakeKrun = fmt.Errorf("build %s: %v\n%s", b.src, err, out)
				return
			}
		}
	})
	if errFakeKrun != nil {
		t.Fatal(errFakeKrun)
	}
	return filepath.Join(fakeKrunDir, "libkrun.so.1"), filepath.Join(fakeKrunDir, "libkrunfw.so.5")
}

// krunSandbox is the folder of one test helper.
type krunSandbox struct {
	dir     string
	cfg     *vmmconf.Config
	cfgPath string
	logPath string
	// callLog is the call log of the fake libkrun. It is in the runtime
	// folder, so that the fake can write it after the jail.
	callLog string
}

// newKrunSandbox writes a vmm.json for the libraries lib and fw, and makes
// the files of the VM.
func newKrunSandbox(t *testing.T, lib, fw string) *krunSandbox {
	t.Helper()
	dir := t.TempDir()
	makeKrunJailDir(t, dir)
	c := krunTestConfig(dir)
	c.Plan = userns.Plan{Rootless: os.Getuid() != 0, HostUID: os.Getuid(), HostGID: os.Getgid()}
	c.VM.Libkrun, c.VM.Libkrunfw = lib, fw
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	s := &krunSandbox{dir: dir, cfg: c, cfgPath: filepath.Join(dir, "vmm.json"),
		logPath: filepath.Join(dir, "run", vmmconf.LogFile), callLog: filepath.Join(dir, "run", "calls.log")}
	if err := c.Write(s.cfgPath); err != nil {
		t.Fatal(err)
	}
	return s
}

// command returns the helper child for args, in a new network namespace,
// with vmm.log as its standard error.
func (s *krunSandbox) command(t *testing.T, args []string, env ...string) *exec.Cmd {
	t.Helper()
	a, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	logf, err := os.OpenFile(s.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logf.Close() })
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), append([]string{"SANDPIT_JAIL_CHILD=krunhelper", envKrunArgs + "=" + string(a),
		envFakeLog + "=" + s.callLog}, env...)...)
	cmd.Stderr = logf
	cmd.SysProcAttr = vmmconf.KrunSysProcAttr(os.Getuid() != 0)
	return cmd
}

func (s *krunSandbox) helperArgs() []string { return []string{"krun", "--config", s.cfgPath} }

func (s *krunSandbox) vmmLog(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(s.logPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// startChild starts cmd, and skips the test when the kernel refuses the
// namespaces of the helper.
func startChild(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	if err := cmd.Start(); err != nil {
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOSPC) {
			t.Skipf("the kernel refuses the namespaces of the helper: %v", err)
		}
		t.Fatal(err)
	}
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	if err != nil {
		return -1
	}
	return 0
}

// TestKrunHelperFakeStart runs the helper with the fake libkrun, whose
// krun_start_enter fails. It checks the libkrun calls, TSI off, the
// network descriptor, the console and the libkrun log, and the exit code.
func TestKrunHelperFakeStart(t *testing.T) {
	lib, fw := fakeKrunLibs(t)
	s := newKrunSandbox(t, lib, fw)
	cmd := s.command(t, s.helperArgs())
	startChild(t, cmd)
	err := cmd.Wait()
	log := s.vmmLog(t)
	if code := exitCode(err); code != 1 {
		t.Fatalf("exit code %d (%v), want 1; log:\n%s", code, err, log)
	}
	for _, want := range []string{
		"console: fake console\n",
		"libkrun: fake libkrun log\n",
		"krun_start_enter: invalid argument",
		"starting the VM",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("vmm.log has no %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "panic") {
		t.Errorf("vmm.log has a panic:\n%s", log)
	}
	calls, err := os.ReadFile(s.callLog)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	names := make([]string, len(lines))
	for i, l := range lines {
		names[i], _, _ = strings.Cut(l, " ")
	}
	order := []string{"krun_init_log", "krun_create_ctx", "krun_set_vm_config", "krun_disable_implicit_vsock", "krun_add_vsock",
		"krun_add_vsock_port2", "krun_disable_implicit_init", "krun_add_virtiofs3", "krun_fs_add_overlay_file", "krun_add_disk3",
		"krun_add_virtiofs4", "krun_add_net_unixgram", "krun_disable_implicit_console", "krun_add_serial_console_default",
		"krun_set_kernel_console", "krun_start_enter"}
	last := -1
	for _, n := range order {
		i := slices.Index(names, n)
		if i <= last {
			t.Errorf("call %s at %d, after %d; calls:\n%s", n, i, last, calls)
		}
		last = i
	}
	if names[len(names)-1] != "krun_start_enter" {
		t.Errorf("the last call is %s, not krun_start_enter", names[len(names)-1])
	}
	for _, want := range []string{
		"krun_init_log level=2 ",
		"krun_add_vsock tsi=0",
		"krun_add_vsock_port2 port=1024 path=" + s.cfg.AgentSocketPath() + " listen=1",
		"krun_add_disk3 id=base path=" + s.cfg.VM.Disks[0].Path + " format=0 ro=1",
		"krun_add_disk3 id=rw path=" + s.cfg.VM.Disks[1].Path + " format=0 ro=0",
		"krun_add_virtiofs4 tag=m1 path=" + s.cfg.VM.Shares[1].Path + " shm=0 ro=1",
		"krun_add_net_unixgram path=(null) fd_given=1 mac=5a:94:ef:e4:0c:de",
		"krun_add_serial_console_default in=-1 out_given=1",
	} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("no call %q; calls:\n%s", want, calls)
		}
	}
	for _, f := range []string{vmmconf.PIDFile, vmmconf.SocketFile} {
		if _, err := os.Lstat(s.cfg.Path(f)); err == nil {
			t.Errorf("%s is still there", f)
		}
	}
	fi, err := os.Stat(s.cfg.Path(vmmconf.GuestDir))
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("guest folder: %v %v", fi, err)
	}
}

// TestKrunHelperFakeRun runs the helper with the fake libkrun as a running
// VM, and talks to it on helper.sock.
func TestKrunHelperFakeRun(t *testing.T) {
	lib, fw := fakeKrunLibs(t)
	s := newKrunSandbox(t, lib, fw)
	// An old agent socket goes, and the mode of the guest folder becomes
	// 0700.
	guest := s.cfg.Path(vmmconf.GuestDir)
	if err := os.Chmod(guest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.cfg.AgentSocketPath(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := s.command(t, s.helperArgs(), envKrunBlock+"=1")
	startChild(t, cmd)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer func() {
		cmd.Process.Kill()
		<-done
	}()

	sess, hello := dialKrunHelper(t, s, done)
	defer sess.Close()
	if hello.Backend != "libkrun" || !slices.Contains(hello.Features, helperproto.FeatureVM) ||
		hello.SandboxID != s.cfg.SandboxID || hello.HelperPID != cmd.Process.Pid {
		t.Errorf("hello %+v", hello)
	}

	// The helper runs in its jail and in its own network namespace.
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\nSeccomp:\t2\n", "\nNoNewPrivs:\t1\n"} {
		if !bytes.Contains(status, []byte(want)) {
			t.Errorf("the helper has no %q in its status", strings.TrimSpace(want))
		}
	}
	if ign, ok := statusMask(status, "SigIgn"); !ok || ign&(1<<(syscall.SIGPIPE-1)) == 0 {
		t.Errorf("the helper does not ignore SIGPIPE (SigIgn %#x)", ign)
	}
	own, _ := os.Readlink("/proc/self/ns/net")
	ns, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", cmd.Process.Pid))
	if err != nil || ns == own {
		t.Errorf("network namespace of the helper %q (%v), own %q", ns, err, own)
	}
	if fi, err := os.Stat(guest); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("guest folder: %v %v", fi, err)
	}
	if _, err := os.Lstat(s.cfg.AgentSocketPath()); err == nil {
		t.Error("the old agent socket is still there")
	}

	resp, err := sess.Control(helperproto.ControlRequest{Op: helperproto.OpStatus})
	if err != nil || !resp.OK || resp.State != "running" || resp.StartedAt == 0 {
		t.Errorf("status %+v %v", resp, err)
	}
	// The fake libkrun sends one short frame on the network descriptor.
	// The network stack drops it, so the stack has the other end.
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err = sess.Control(helperproto.ControlRequest{Op: helperproto.OpStats})
		if err != nil || resp.OtherDropped > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || !resp.OK || resp.OtherDropped != 1 || resp.MemorySource != helperproto.MemorySourceRSS || resp.MemoryBytes < 1<<20 ||
		resp.CPUSource != helperproto.CPUSourceRusage || resp.CPUNanos <= 0 {
		t.Errorf("stats %+v %v", resp, err)
	}
	resp, err = sess.Control(helperproto.ControlRequest{Op: "bad"})
	if resp.OK || err == nil || !strings.Contains(err.Error(), "unknown control operation") {
		t.Errorf("unknown op: %+v %v", resp, err)
	}

	start := time.Now()
	resp, err = sess.Control(helperproto.ControlRequest{Op: helperproto.OpShutdown, TimeoutMS: 200})
	if err != nil || !resp.OK || resp.State != "stopped" {
		t.Errorf("shutdown %+v %v", resp, err)
	}
	if d := time.Since(start); d < 200*time.Millisecond {
		t.Errorf("the helper answered the shutdown after %v, before the timeout", d)
	}
	select {
	case err := <-done:
		done <- err
		if code := exitCode(err); code != 0 {
			t.Errorf("exit code %d after the shutdown: %v", code, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the helper did not stop after the shutdown")
	}
	for _, f := range []string{vmmconf.PIDFile, vmmconf.SocketFile} {
		if _, err := os.Lstat(s.cfg.Path(f)); err == nil {
			t.Errorf("%s is still there", f)
		}
	}
	if log := s.vmmLog(t); !strings.Contains(log, "did not power off in time") {
		t.Errorf("vmm.log:\n%s", log)
	}
}

// statusMask returns the hex mask of a line of /proc/PID/status.
func statusMask(status []byte, name string) (uint64, bool) {
	for line := range bytes.Lines(status) {
		if v, ok := bytes.CutPrefix(line, []byte(name+":")); ok {
			n, err := strconv.ParseUint(string(bytes.TrimSpace(v)), 16, 64)
			return n, err == nil
		}
	}
	return 0, false
}

// dialKrunHelper waits for helper.sock and starts a daemon session.
func dialKrunHelper(t *testing.T, s *krunSandbox, done chan error) (*helperproto.Session, helperproto.Hello) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		conn, err := net.Dial("unix", s.cfg.Path(vmmconf.SocketFile))
		if err == nil {
			sess, hello, err := helperproto.Client(conn)
			if err != nil {
				t.Fatal(err)
			}
			return sess, hello
		}
		select {
		case err := <-done:
			done <- err
			t.Fatalf("the helper stopped: %v; log:\n%s", err, s.vmmLog(t))
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("no helper.sock: %v; log:\n%s", err, s.vmmLog(t))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestKrunHelperSignal checks that SIGTERM ends a running helper.
func TestKrunHelperSignal(t *testing.T) {
	lib, fw := fakeKrunLibs(t)
	s := newKrunSandbox(t, lib, fw)
	cmd := s.command(t, s.helperArgs(), envKrunBlock+"=1")
	startChild(t, cmd)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	sess, _ := dialKrunHelper(t, s, done)
	sess.Close()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if code := exitCode(err); code != 0 {
			t.Errorf("exit code %d after SIGTERM: %v", code, err)
		}
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		t.Fatal("the helper did not stop after SIGTERM")
	}
	if _, err := os.Lstat(s.cfg.Path(vmmconf.SocketFile)); err == nil {
		t.Error("helper.sock is still there")
	}
	// The PID goes from the lock too, so that the driver does not take the
	// end for a loss of the runtime folder.
	if data, err := os.ReadFile(filepath.Join(s.cfg.DataDir, vmmconf.LockFile)); err != nil || len(data) != 0 {
		t.Errorf("the lock has %q, %v", data, err)
	}
}

// TestKrunHelperErrors checks the errors of the helper before the VM
// starts.
func TestKrunHelperErrors(t *testing.T) {
	lib, fw := fakeKrunLibs(t)
	tests := []struct {
		name string
		edit func(*testing.T, *krunSandbox) []string
		env  []string
		want string
		code int
	}{
		{"configure", nil, []string{envFakeFail + "=krun_add_net_unixgram"}, "configure the VM: krun_add_net_unixgram: input/output error", 1},
		{"no config", func(_ *testing.T, s *krunSandbox) []string {
			return []string{"krun", "--config", s.dir + "/missing.json"}
		}, nil, "cannot read the configuration", 1},
		{"usage", func(*testing.T, *krunSandbox) []string { return []string{"krun"} }, nil, "", 2},
		{"gvisor kind", func(t *testing.T, s *krunSandbox) []string {
			c := gvisorSample(s.dir)
			c.Kind = vmmconf.KindGVisor
			if err := c.Write(s.cfgPath); err != nil {
				t.Fatal(err)
			}
			return s.helperArgs()
		}, nil, "not for a libkrun helper", 1},
		{"no disk", func(t *testing.T, s *krunSandbox) []string {
			if err := os.Remove(s.cfg.VM.Disks[1].Path); err != nil {
				t.Fatal(err)
			}
			return s.helperArgs()
		}, nil, "disk rw:", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newKrunSandbox(t, lib, fw)
			args := s.helperArgs()
			if tt.edit != nil {
				args = tt.edit(t, s)
			}
			cmd := s.command(t, args, tt.env...)
			startChild(t, cmd)
			err := cmd.Wait()
			log := s.vmmLog(t)
			if code := exitCode(err); code != tt.code {
				t.Fatalf("exit code %d, want %d; log:\n%s", code, tt.code, log)
			}
			if !strings.Contains(log, tt.want) {
				t.Errorf("vmm.log has no %q:\n%s", tt.want, log)
			}
			if _, err := os.Lstat(s.cfg.Path(vmmconf.PIDFile)); err == nil {
				t.Error("helper.pid is still there")
			}
		})
	}
}

// gvisorSample returns a gVisor configuration in dir.
func gvisorSample(dir string) *vmmconf.Config {
	c := testConfig(true)
	c.RuntimeDir = filepath.Join(dir, "run")
	c.DataDir = filepath.Join(dir, "data")
	c.Shadows = nil
	return c
}

// TestKrunHelperNetNamespace checks that the helper refuses a network
// namespace with an interface other than lo.
func TestKrunHelperNetNamespace(t *testing.T) {
	ifs, err := net.Interfaces()
	if err != nil || len(ifs) < 2 {
		t.Skipf("the test network namespace has no interface but lo (%v)", err)
	}
	lib, fw := fakeKrunLibs(t)
	s := newKrunSandbox(t, lib, fw)
	cmd := s.command(t, s.helperArgs())
	cmd.SysProcAttr = nil
	err = cmd.Run()
	if log := s.vmmLog(t); exitCode(err) != 1 || !strings.Contains(log, "start it in a new network namespace") {
		t.Errorf("exit %v; log:\n%s", err, log)
	}
}

// newNetNamespace gives the test a new network namespace, as the one that
// vmmconf.KrunSysProcAttr makes. The goroutine stays on its thread, and the
// thread and the namespace end with the test.
func newNetNamespace(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("a new network namespace needs root")
	}
	runtime.LockOSThread()
	if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
		t.Skipf("make a network namespace: %v", err)
	}
}

// addInterface makes a network interface in the network namespace of the
// test. It is down and has no address, as the interfaces that the tunnel
// modules of the kernel make.
func addInterface(t *testing.T, name string) {
	t.Helper()
	fd, err := openTAP(name)
	if err != nil {
		t.Skipf("make the interface %s: %v", name, err)
	}
	t.Cleanup(func() { unix.Close(fd) })
}

// With the kernel module sit (a VPN can load it), each new network
// namespace has the interface sit0, and nothing can remove it. A helper
// must start there. This kernel may have no such module, so a TAP device
// has the name.
func TestKrunHelperFallbackTunnel(t *testing.T) {
	lib, fw := fakeKrunLibs(t)
	newNetNamespace(t)
	if err := checkNetNamespace(); err != nil {
		t.Errorf("an empty namespace: %v", err)
	}
	addInterface(t, "sit0")
	if err := checkNetNamespace(); err != nil {
		t.Errorf("a namespace with lo and sit0: %v", err)
	}
	s := newKrunSandbox(t, lib, fw)
	cmd := s.command(t, s.helperArgs())
	cmd.SysProcAttr = nil // it stays in this namespace
	err := cmd.Run()
	if log := s.vmmLog(t); strings.Contains(log, "network interface") {
		t.Errorf("exit %v; log:\n%s", err, log)
	}
}

// The probe reports a network namespace that the helper refuses. So the
// daemon tells the problem before the first sandbox, and the backend auto
// uses gVisor.
func TestKrunProbeNetNamespace(t *testing.T) {
	lib, fw := fakeKrunLibs(t)
	newNetNamespace(t)
	addInterface(t, "eth0")
	r := runProbeIn(t, nil, lib, fw)
	if r.OK() || !strings.Contains(r.Network, `"eth0"`) || r.Config != "" || r.Jail != "" {
		t.Errorf("probe %+v", r)
	}
}

// The same check with no root and no new namespace: the network of the test
// has more interfaces than lo.
func TestKrunProbeHostNetwork(t *testing.T) {
	ifs, err := net.Interfaces()
	if err != nil || len(ifs) < 2 {
		t.Skipf("the test network namespace has no interface but lo (%v)", err)
	}
	lib, fw := fakeKrunLibs(t)
	r := runProbeIn(t, nil, lib, fw)
	if r.OK() || !strings.Contains(r.Network, "network interface") || r.Config != "" || r.Jail != "" {
		t.Errorf("probe %+v", r)
	}
}

func TestCheckInterfaces(t *testing.T) {
	addr := []net.Addr{&net.IPNet{IP: net.IPv4(10, 0, 0, 2), Mask: net.CIDRMask(24, 32)}}
	lo := net.Interface{Name: "lo", Flags: net.FlagUp | net.FlagLoopback}
	for _, tt := range []struct {
		name  string
		list  []net.Interface
		addrs []net.Addr
		err   error
		want  string // a part of the error, or empty
	}{
		{name: "no interface"},
		{name: "lo", list: []net.Interface{lo}, addrs: addr},
		{name: "sit0", list: []net.Interface{lo, {Name: "sit0"}}},
		{name: "all tunnels", list: []net.Interface{lo, {Name: "tunl0"}, {Name: "gre0"}, {Name: "gretap0"}, {Name: "erspan0"},
			{Name: "ip_vti0"}, {Name: "sit0"}, {Name: "ip6tnl0"}, {Name: "ip6gre0"}, {Name: "ip6_vti0"}}},
		{name: "sit0 is up", list: []net.Interface{lo, {Name: "sit0", Flags: net.FlagUp}}, want: `"sit0"`},
		{name: "sit0 has an address", list: []net.Interface{lo, {Name: "sit0"}}, addrs: addr, want: `"sit0"`},
		{name: "no addresses of sit0", list: []net.Interface{lo, {Name: "sit0"}}, err: errors.New("no netlink"), want: "no netlink"},
		{name: "another tunnel", list: []net.Interface{lo, {Name: "sit1"}}, want: `"sit1"`},
		{name: "eth0 is down", list: []net.Interface{lo, {Name: "eth0"}}, want: `"eth0"`},
		{name: "after a tunnel", list: []net.Interface{{Name: "sit0"}, {Name: "wg0", Flags: net.FlagUp}}, want: `"wg0"`},
	} {
		err := checkInterfaces(tt.list, func(net.Interface) ([]net.Addr, error) { return tt.addrs, tt.err })
		if (err == nil) != (tt.want == "") || err != nil && !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
		}
	}
}

// realKrunLibs returns the real libraries of SANDPIT_TEST_LIBKRUN and
// SANDPIT_TEST_LIBKRUNFW, or skips the test.
func realKrunLibs(t *testing.T) (string, string) {
	t.Helper()
	lib, fw := os.Getenv(envRealKrun), os.Getenv(envRealKrunfw)
	if lib == "" || fw == "" {
		t.Skipf("set %s and %s to test with the real libraries", envRealKrun, envRealKrunfw)
	}
	if _, err := krun.Open("/nonexistent/libkrun.so.1", "/nonexistent/libkrunfw.so.5"); errors.Is(err, krun.ErrUnsupported) {
		t.Skip("the test needs a cgo build")
	}
	return lib, fw
}

// TestKrunHelperRealNoKVM runs the helper with the real libkrun on a host
// with no usable /dev/kvm. libkrun would panic in krun_start_enter. The
// helper must stop first with a clear error.
func TestKrunHelperRealNoKVM(t *testing.T) {
	lib, fw := realKrunLibs(t)
	if checkKVM(kvmDevice) == nil {
		t.Skip("this host has KVM")
	}
	s := newKrunSandbox(t, lib, fw)
	cmd := s.command(t, s.helperArgs(), envKrunKVM+"=real")
	startChild(t, cmd)
	err := cmd.Wait()
	log := s.vmmLog(t)
	if code := exitCode(err); code != 1 {
		t.Fatalf("exit code %d (%v), want 1; log:\n%s", code, err, log)
	}
	if !strings.Contains(log, "/dev/kvm") || strings.Contains(log, "panic") || strings.Contains(log, "starting the VM") {
		t.Errorf("vmm.log:\n%s", log)
	}
	t.Logf("vmm.log:\n%s", log)
}

// TestKrunHelperRealNoStart runs the helper with the real libkrun up to
// krun_start_enter: the libkrun log, the configuration of the VM and the
// jail.
func TestKrunHelperRealNoStart(t *testing.T) {
	lib, fw := realKrunLibs(t)
	s := newKrunSandbox(t, lib, fw)
	cmd := s.command(t, s.helperArgs(), envKrunSkip+"=1")
	startChild(t, cmd)
	err := cmd.Wait()
	log := s.vmmLog(t)
	if code := exitCode(err); code != 1 {
		t.Fatalf("exit code %d (%v), want 1; log:\n%s", code, err, log)
	}
	if !strings.Contains(log, "starting the VM") || !strings.Contains(log, "the test does not start the VM") || strings.Contains(log, "panic") {
		t.Errorf("vmm.log:\n%s", log)
	}
	t.Logf("vmm.log:\n%s", log)
}

// runProbeChild runs "probe --krun" in the namespaces of the helper.
func runProbeChild(t *testing.T, lib, fw string, env ...string) vmmconf.KrunProbeResult {
	t.Helper()
	return runProbeIn(t, vmmconf.KrunSysProcAttr(os.Geteuid() != 0), lib, fw, env...)
}

// runProbeIn is runProbeChild with other process attributes.
func runProbeIn(t *testing.T, attr *syscall.SysProcAttr, lib, fw string, env ...string) vmmconf.KrunProbeResult {
	t.Helper()
	s := newKrunSandbox(t, lib, fw)
	dir := filepath.Join(s.dir, "probe")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := s.command(t, []string{"probe", "--krun", "--dir", dir, "--libkrun", lib, "--libkrunfw", fw}, env...)
	cmd.SysProcAttr = attr
	var out bytes.Buffer
	cmd.Stdout = &out
	startChild(t, cmd)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("probe: %v: %s; log:\n%s", err, out.Bytes(), s.vmmLog(t))
	}
	var r vmmconf.KrunProbeResult
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatalf("probe output %q: %v", out.Bytes(), err)
	}
	if names, _ := os.ReadDir(dir); len(names) != 0 {
		t.Errorf("the probe left %d files in its folder", len(names))
	}
	t.Logf("probe: %+v", r)
	return r
}

func TestKrunProbeFake(t *testing.T) {
	lib, fw := fakeKrunLibs(t)
	r := runProbeChild(t, lib, fw)
	if !r.OK() {
		t.Errorf("probe %+v", r)
	}
	r = runProbeChild(t, lib, fw, envFakeFail+"=krun_add_vsock_port2")
	if r.OK() || !strings.Contains(r.Config, "krun_add_vsock_port2") || r.Libkrun != "" || r.Jail != "" {
		t.Errorf("probe with a failed call %+v", r)
	}
	r = runProbeChild(t, "/nonexistent/libkrun.so.1", fw)
	if r.Libkrun == "" || r.Config != "" || r.Jail != "" {
		t.Errorf("probe with no libkrun %+v", r)
	}
}

func TestKrunProbeReal(t *testing.T) {
	lib, fw := realKrunLibs(t)
	r := runProbeChild(t, lib, fw, envKrunKVM+"=real")
	kvm := checkKVM(kvmDevice)
	if (r.KVM == "") != (kvm == nil) || r.Libkrun != "" || r.Config != "" || r.Jail != "" {
		t.Errorf("probe %+v; KVM check here: %v", r, kvm)
	}
}

func TestProbeUsage(t *testing.T) {
	for _, args := range [][]string{{"--krun", "--dir", "/tmp"}, {"--krun", "--libkrun", "/a", "--libkrunfw", "/b"}} {
		if code := runProbe(args); code != 2 {
			t.Errorf("probe %v: exit code %d", args, code)
		}
	}
}

func TestCheckKVM(t *testing.T) {
	dir := t.TempDir()
	if err := checkKVM(filepath.Join(dir, "kvm")); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("missing device: %v", err)
	}
	if err := checkKVM("/dev/null"); err == nil || !strings.Contains(err.Error(), "not a KVM device") {
		t.Errorf("/dev/null: %v", err)
	}
	if os.Getuid() != 0 {
		p := filepath.Join(dir, "ro")
		if err := os.WriteFile(p, nil, 0o400); err != nil {
			t.Fatal(err)
		}
		if err := checkKVM(p); err == nil || !strings.Contains(err.Error(), "kvm group") {
			t.Errorf("no access: %v", err)
		}
	}
}

func TestParseVmRSS(t *testing.T) {
	status := "Name:\tsandpit-vmm\nVmPeak:\t  2000 kB\nVmRSS:\t  1234 kB\nThreads:\t9\n"
	if n, ok := parseVmRSS([]byte(status)); !ok || n != 1234*1024 {
		t.Errorf("VmRSS %d %v", n, ok)
	}
	for _, bad := range []string{"", "Name:\tx\n", "VmRSS:\t12 MB\n", "VmRSS:\tx kB\n", "VmRSS:\t-1 kB\n", "VmRSS:\t99999999999999999999 kB\n"} {
		if _, ok := parseVmRSS([]byte(bad)); ok {
			t.Errorf("parseVmRSS(%q) is ok", bad)
		}
	}
	f, err := os.Open("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for range 2 {
		if n, ok := readRSS(f); !ok || n < 1<<20 {
			t.Errorf("readRSS %d %v", n, ok)
		}
	}
	if _, ok := readRSS(nil); ok {
		t.Error("readRSS(nil) is ok")
	}
}

func TestLineLog(t *testing.T) {
	var out bytes.Buffer
	w := &lineLog{out: &out, prefix: "console: "}
	long := strings.Repeat("é", maxLogLine) // 2 bytes for each rune
	for _, p := range []string{"boot\r\n", "par", "tial\n\n  \n", "\x1b[31mred\x1b[0m\ttab\u202eevil\u2028x\xff\n", long + "\n", "end"} {
		if n, err := w.Write([]byte(p)); n != len(p) || err != nil {
			t.Fatalf("Write %d %v", n, err)
		}
	}
	w.Flush()
	half := strings.Repeat("é", maxLogLine/2)
	want := "console: boot\nconsole: partial\nconsole:  [31mred [0m tab evil x\n" +
		"console: " + half + "\nconsole: " + half + "\nconsole: end\n"
	if out.String() != want {
		t.Errorf("log\n%q\nwant\n%q", out.String(), want)
	}
}

// FuzzLineLog checks that each line of guest output in the log is safe:
// valid UTF-8 with no control characters, and not longer than the limit.
func FuzzLineLog(f *testing.F) {
	f.Add([]byte("boot\r\n\x1b[0mok\n"), uint8(3))
	f.Add([]byte("\u202e\xff\xfe"+strings.Repeat("a", 3000)), uint8(0))
	f.Add([]byte(strings.Repeat("é", 700)+"\n"), uint8(1))
	f.Fuzz(func(t *testing.T, data []byte, step uint8) {
		// A few lines are enough; longer inputs make the minimization slow.
		if len(data) > 16<<10 {
			return
		}
		var out bytes.Buffer
		w := &lineLog{out: &out, prefix: "p: "}
		chunk := int(step) + 1
		for p := data; len(p) > 0; {
			n := min(chunk, len(p))
			w.Write(p[:n])
			p = p[n:]
		}
		w.Flush()
		if len(w.buf) != 0 {
			t.Fatal("Flush kept data")
		}
		text := out.String()
		if !utf8.ValidString(text) {
			t.Fatalf("not UTF-8: %q", text)
		}
		for _, line := range strings.SplitAfter(text, "\n") {
			if line == "" {
				continue
			}
			body, ok := strings.CutPrefix(line, "p: ")
			body, nl := strings.CutSuffix(body, "\n")
			if !ok || !nl || body == "" || strings.HasSuffix(body, " ") || len(body) > maxLogLine {
				t.Fatalf("bad line %q", line)
			}
			for _, r := range body {
				if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
					t.Fatalf("line %q has %U", line, r)
				}
			}
		}
	})
}

// envKVMSmoke turns on TestKVMSmoke.
const envKVMSmoke = "SANDPIT_TEST_KVM_SMOKE"

// envKVMSeccompLog turns on the seccomp log mode (vm.seccomp_log) of the
// helper in TestKVMSmoke. The kernel then logs each system call that the
// filter would refuse.
const envKVMSeccompLog = "SANDPIT_TEST_KVM_SECCOMP_LOG"

// TestKVMSmoke boots the guest kernel of libkrunfw in the libkrun helper,
// with a test init (testdata/smokeinit) as PID 1. It needs KVM and the
// real libraries; the kvm-smoke job of .github/workflows/guest.yml runs it.
// It checks:
//
//   - the hello of the init through the agent socket (vsock),
//   - a file that the init writes in a read-write share (virtio-fs),
//   - the hello of the helper on helper.sock,
//   - the guest console in vmm.log,
//   - that the helper process ends with exit code 0 when the guest powers
//     off.
func TestKVMSmoke(t *testing.T) {
	if os.Getenv(envKVMSmoke) != "1" {
		t.Skipf("set %s=1 to boot a microVM (it needs KVM and the real libraries)", envKVMSmoke)
	}
	lib, fw := realKrunLibs(t)
	if err := checkKVM(kvmDevice); err != nil {
		t.Fatal(err)
	}
	s := newKrunSandbox(t, lib, fw)
	c := s.cfg
	c.VM.SeccompLog = os.Getenv(envKVMSeccompLog) == "1"
	// The VM has the two disks and the two shares of krunTestConfig, so
	// that the VMM opens them in its jail. The init writes a file in the
	// read-write share m0.
	for _, d := range c.VM.Disks {
		if err := os.Truncate(d.Path, 1<<20); err != nil {
			t.Fatal(err)
		}
	}
	// The boot share is read-only. It holds the mount points of the init.
	for _, d := range []string{"dev", "sys", "mnt"} {
		if err := os.Mkdir(filepath.Join(c.VM.BootDir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// makeKrunJailDir wrote a placeholder init. go build does not replace
	// a file that is not an object file, so the test removes it first.
	if err := os.Remove(c.InitPath); err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "build", "-o", c.InitPath, "./testdata/smokeinit")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the test init: %v\n%s", err, out)
	}
	if err := c.Write(s.cfgPath); err != nil {
		t.Fatal(err)
	}

	cmd := s.command(t, s.helperArgs(), envKrunKVM+"=real")
	start := time.Now()
	startChild(t, cmd)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer func() {
		cmd.Process.Kill()
		<-done
		t.Logf("vmm.log:\n%s", s.vmmLog(t))
	}()

	// libkrun accepts on the agent socket at once. It closes a connection
	// while the init does not listen yet, so the test tries again.
	var guest *guestproto.Client
	var hello guestproto.Response
	deadline := time.Now().Add(60 * time.Second)
	for guest == nil {
		conn, err := net.Dial("unix", c.AgentSocketPath())
		if err == nil {
			guest, hello, err = guestproto.NewClient(conn)
		}
		if err != nil {
			select {
			case err := <-done:
				done <- err
				t.Fatalf("the helper stopped before the hello: %v", err)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("no hello from the guest: %v", err)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	defer guest.Close()
	t.Logf("guest hello after %v: %+v", time.Since(start).Round(time.Millisecond), hello)
	if !hello.OK || hello.Agent != "sandpit-smoke-init" {
		t.Errorf("guest hello %+v", hello)
	}
	// The init writes the file before it listens.
	if b, err := os.ReadFile(filepath.Join(c.VM.Shares[0].Path, "smoke")); err != nil || string(b) != "sandpit-smoke-init\n" {
		t.Errorf("the file of the guest in the read-write share: %q, %v", b, err)
	}

	sess, h := dialKrunHelper(t, s, done)
	if h.Backend != "libkrun" || !slices.Contains(h.Features, helperproto.FeatureVM) {
		t.Errorf("helper hello %+v", h)
	}
	resp, err := sess.Control(helperproto.ControlRequest{Op: helperproto.OpStats})
	if err != nil || resp.MemorySource != helperproto.MemorySourceRSS || resp.MemoryBytes < 16<<20 {
		t.Errorf("stats %+v %v", resp, err)
	}
	sess.Close()

	// The answer can be lost when the VM ends first.
	_, _ = guest.Call(guestproto.Request{Op: guestproto.OpShutdown})
	select {
	case err := <-done:
		done <- err
		if code := exitCode(err); code != 0 {
			t.Errorf("the helper ended with exit code %d after the power off: %v", code, err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("the VM process did not end after the guest power off")
	}
	log := s.vmmLog(t)
	for _, want := range []string{"console: ", "sandpit-smoke-init: hello", "sandpit-smoke-init: powering the VM off"} {
		if !strings.Contains(log, want) {
			t.Errorf("vmm.log has no %q", want)
		}
	}
}
