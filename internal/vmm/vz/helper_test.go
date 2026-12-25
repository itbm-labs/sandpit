//go:build unix

package vz

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend/helperproc"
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

// fakeHV is a hypervisor that starts no VM. It keeps copies of the files of
// the VM, as Virtualization.framework does.
type fakeHV struct {
	guest string // the socket of the fake guest agent
	// block, when not nil, makes Connect of the machine wait until it
	// is closed.
	block    chan struct{}
	startErr error
	validErr error

	mu        sync.Mutex
	cfg       vmConfig
	netFD     int
	consoleFD int
	m         *fakeMachine
}

func (f *fakeHV) Validate(c *vmConfig) error {
	f.mu.Lock()
	f.cfg = *c
	f.mu.Unlock()
	if c.VM == nil || c.Net == nil || c.ConsoleIn == nil || c.ConsoleOut == nil {
		return errors.New("a file is missing")
	}
	return f.validErr
}

func (f *fakeHV) Start(c *vmConfig) (machine, error) {
	if f.startErr != nil {
		return nil, f.startErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cfg = *c
	f.netFD = -1
	if c.Net != nil {
		fd, err := syscall.Dup(int(c.Net.Fd()))
		if err != nil {
			return nil, err
		}
		f.netFD = fd
	}
	fd, err := syscall.Dup(int(c.ConsoleOut.Fd()))
	if err != nil {
		return nil, err
	}
	f.consoleFD = fd
	f.m = &fakeMachine{guest: f.guest, block: f.block, done: make(chan struct{})}
	return f.m, nil
}

func (f *fakeHV) machine() *fakeMachine {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.m
}

type fakeMachine struct {
	guest string
	// block, when not nil, makes Connect wait until it is closed.
	block chan struct{}

	requests atomic.Int32
	stops    atomic.Int32
	connects atomic.Int32
	once     sync.Once
	done     chan struct{}
	err      error
}

func (m *fakeMachine) Connect(port uint32) (net.Conn, error) {
	m.connects.Add(1)
	if port != guestproto.VsockPort {
		return nil, errors.New("wrong port")
	}
	if m.block != nil {
		<-m.block
	}
	return net.Dial("unix", m.guest)
}

func (m *fakeMachine) RequestStop() error {
	m.requests.Add(1)
	return errors.New("the guest has no power button")
}

func (m *fakeMachine) Stop() error {
	m.stops.Add(1)
	m.finish(nil)
	return nil
}

func (m *fakeMachine) finish(err error) {
	m.once.Do(func() {
		m.err = err
		close(m.done)
	})
}

func (m *fakeMachine) Done() <-chan struct{} { return m.done }
func (m *fakeMachine) Err() error            { <-m.done; return m.err }

// testEnv is a helper with a fake VMM, a fake guest agent and a fake
// Seatbelt.
type testEnv struct {
	t       *testing.T
	dir     string
	cfg     *vmmconf.Config
	hv      *fakeHV
	out     *syncBuffer
	profile atomic.Value
	jailErr error
	h       *helper
	code    chan int
}

// shortDir returns a new folder with a short path, for Unix sockets.
func shortDir(t *testing.T) string {
	dir, err := os.MkdirTemp("/tmp", "vz")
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

func newTestEnv(t *testing.T) *testEnv {
	dir := shortDir(t)
	run := filepath.Join(dir, "run")
	data := filepath.Join(dir, "data")
	boot := filepath.Join(data, vmmconf.GuestFilesDir)
	for _, d := range []string{run, filepath.Join(boot, "bin")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range map[string]string{"sandpit-init": "fake init", "Image": "fake kernel", "base.img": "disk"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &vmmconf.Config{
		Version:    vmmconf.Version,
		Kind:       vmmconf.KindVZ,
		SandboxID:  "0123456789ab",
		Hostname:   "box",
		RuntimeDir: run,
		DataDir:    data,
		InitPath:   filepath.Join(dir, "sandpit-init"),
		VM: &vmmconf.VM{
			Kernel:    filepath.Join(dir, "Image"),
			CPUs:      2,
			MemoryMiB: 512,
			BootDir:   boot,
			Disks:     []vmspec.Disk{{ID: guestproto.DiskSerialBase, Path: filepath.Join(dir, "base.img"), ReadOnly: true}},
			MAC:       probeMAC,
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	te := &testEnv{t: t, dir: dir, cfg: cfg, out: &syncBuffer{}, code: make(chan int, 1)}
	te.hv = &fakeHV{guest: filepath.Join(dir, "guest.sock")}
	te.serveGuest()
	return te
}

// serveGuest runs the fake guest agent: it answers each line with "echo "
// and the line.
func (te *testEnv) serveGuest() {
	ln, err := net.Listen("unix", te.hv.guest)
	if err != nil {
		te.t.Fatal(err)
	}
	te.t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					if _, err := io.WriteString(c, "echo "+sc.Text()+"\n"); err != nil {
						return
					}
				}
			}()
		}
	}()
}

// start runs the helper and waits for helper.sock.
func (te *testEnv) start() {
	log := slog.New(slog.NewTextHandler(te.out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	jail := func(p string) error {
		te.profile.Store(p)
		return te.jailErr
	}
	te.h = newHelper(te.cfg, log, te.out, te.hv, jail, runOptions{})
	go func() { te.code <- te.h.run() }()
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
		select {
		case code := <-te.code:
			te.t.Fatalf("the helper ended with code %d:\n%s", code, te.out.String())
		default:
		}
		if time.Now().After(deadline) {
			te.t.Fatalf("no helper.sock: %v\n%s", err, te.out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// exitCode waits for the end of the helper.
func (te *testEnv) exitCode() int {
	te.t.Helper()
	select {
	case code := <-te.code:
		return code
	case <-time.After(20 * time.Second):
		te.t.Fatalf("the helper did not end:\n%s", te.out.String())
		return -1
	}
}

func TestHelperRun(t *testing.T) {
	te := newTestEnv(t)
	te.start()
	sess, hello := te.session()
	if hello.SandboxID != te.cfg.SandboxID || hello.Backend != vmmconf.KindVZ || hello.HelperPID != os.Getpid() ||
		!slices.Contains(hello.Features, helperproto.FeatureVM) {
		t.Errorf("hello %+v", hello)
	}
	resp, err := sess.Control(helperproto.ControlRequest{Op: helperproto.OpStatus})
	if err != nil || !resp.OK || resp.State != "running" || resp.StartedAt == 0 {
		t.Errorf("status %+v %v", resp, err)
	}
	resp, err = sess.Control(helperproto.ControlRequest{Op: helperproto.OpStats})
	if err != nil || !resp.OK || resp.MemoryBytes != 0 || resp.MemorySource != "" {
		t.Errorf("stats %+v %v", resp, err)
	}
	resp, err = sess.Control(helperproto.ControlRequest{Op: "other"})
	if resp.OK {
		t.Errorf("unknown op %+v %v", resp, err)
	}

	// The agent socket goes to the vsock port of the guest agent.
	agent := te.cfg.AgentSocketPath()
	for _, p := range []string{agent, te.cfg.Path(vmmconf.SocketFile)} {
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode().Type() != os.ModeSocket || fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v %v", p, fi.Mode(), err)
		}
	}
	if fi, err := os.Stat(filepath.Dir(agent)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("guest folder: %v %v", fi.Mode(), err)
	}
	conn, err := net.Dial("unix", agent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "ping\n"); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || line != "echo ping\n" {
		t.Errorf("agent answer %q %v", line, err)
	}
	conn.Close()

	// The VM description.
	hv := te.hv
	hv.mu.Lock()
	vc := hv.cfg
	netFD, consoleFD := hv.netFD, hv.consoleFD
	hv.mu.Unlock()
	if vc.CommandLine != commandLine() || vc.VM.Kernel != te.cfg.VM.Kernel || vc.VM.Net == nil || vc.VM.Net.MAC != probeMAC ||
		vc.VM.Agent.Port != guestproto.VsockPort || len(vc.VM.Disks) != 1 || vc.MTU != 0 {
		t.Errorf("VM config %+v, VM %+v", vc, vc.VM)
	}
	if typ, err := unix.GetsockoptInt(netFD, unix.SOL_SOCKET, unix.SO_TYPE); err != nil || typ != unix.SOCK_DGRAM {
		t.Errorf("network socket type %d %v", typ, err)
	}

	// sandpit-init is in the boot share.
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

	// The profile limits writes to the runtime folder.
	profile, _ := te.profile.Load().(string)
	if !strings.Contains(profile, `(allow file-write* (literal "/dev/null") (subpath "`+te.cfg.RuntimeDir+`"))`) ||
		!strings.Contains(profile, `(literal "`+te.cfg.InitPath+`")`) {
		t.Errorf("profile:\n%s", profile)
	}

	// The console output goes to the log, line by line and cleaned.
	if _, err := syscall.Write(consoleFD, []byte("Linux \x1b[31mboots\r\nsecond")); err != nil {
		t.Fatal(err)
	}
	syscall.Close(consoleFD)
	syscall.Close(netFD)

	// The guest powers off.
	hv.machine().finish(nil)
	if code := te.exitCode(); code != 0 {
		t.Fatalf("exit code %d:\n%s", code, te.out.String())
	}
	for _, p := range []string{agent, te.cfg.Path(vmmconf.SocketFile), te.cfg.Path(vmmconf.PIDFile)} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s after the end: %v", p, err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(te.out.String(), "console: second\n") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if log := te.out.String(); !strings.Contains(log, "console: Linux  [31mboots\n") || !strings.Contains(log, "console: second\n") {
		t.Errorf("log:\n%s", log)
	}
}

func TestHelperShutdown(t *testing.T) {
	te := newTestEnv(t)
	te.start()
	sess, _ := te.session()
	resp, err := sess.Control(helperproto.ControlRequest{Op: helperproto.OpShutdown, TimeoutMS: 50})
	if err != nil || !resp.OK || resp.State != "stopped" {
		t.Errorf("shutdown %+v %v", resp, err)
	}
	if code := te.exitCode(); code != 0 {
		t.Fatalf("exit code %d:\n%s", code, te.out.String())
	}
	m := te.hv.machine()
	if m.requests.Load() != 1 || m.stops.Load() != 1 {
		t.Errorf("%d stop requests, %d stops", m.requests.Load(), m.stops.Load())
	}
}

func TestHelperStartErrors(t *testing.T) {
	t.Run("start", func(t *testing.T) {
		te := newTestEnv(t)
		te.hv.startErr = errors.New("no virtualisation")
		te.start()
		if code := te.exitCode(); code != 1 || !strings.Contains(te.out.String(), "no virtualisation") {
			t.Fatalf("exit code %d:\n%s", code, te.out.String())
		}
		for _, p := range []string{te.cfg.Path(vmmconf.SocketFile), te.cfg.Path(vmmconf.PIDFile), te.cfg.AgentSocketPath()} {
			if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s after the end: %v", p, err)
			}
		}
	})
	t.Run("seatbelt", func(t *testing.T) {
		te := newTestEnv(t)
		te.jailErr = errors.New("bad profile")
		te.start()
		if code := te.exitCode(); code != 1 || !strings.Contains(te.out.String(), "bad profile") {
			t.Fatalf("exit code %d:\n%s", code, te.out.String())
		}
		if m := te.hv.machine(); m == nil || m.stops.Load() != 1 {
			t.Error("the VM did not stop")
		}
	})
	t.Run("init", func(t *testing.T) {
		te := newTestEnv(t)
		te.cfg.InitPath = te.dir
		te.start()
		if code := te.exitCode(); code != 1 || !strings.Contains(te.out.String(), "not a regular file") {
			t.Fatalf("exit code %d:\n%s", code, te.out.String())
		}
	})
}

func TestHelperConnectTimeout(t *testing.T) {
	old := connectTimeout
	connectTimeout = 50 * time.Millisecond
	t.Cleanup(func() { connectTimeout = old })
	te := newTestEnv(t)
	te.hv.block = make(chan struct{})
	te.start()
	te.session()
	m := te.hv.machine()
	conn, err := net.Dial("unix", te.cfg.AgentSocketPath())
	if err != nil {
		t.Fatal(err)
	}
	// The helper closes the connection when the VMM does not connect in
	// time.
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("read: %v", err)
	}
	conn.Close()
	if n := te.h.pending.Load(); n != 1 {
		t.Errorf("%d pending connects", n)
	}
	close(m.block)
	deadline := time.Now().Add(5 * time.Second)
	for te.h.pending.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := te.h.pending.Load(); n != 0 {
		t.Errorf("%d pending connects after the VMM answered", n)
	}
	m.finish(nil)
	te.exitCode()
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
	data, err := os.ReadFile(filepath.Join(boot, "bin", "sandpit-init"))
	if err != nil || string(data) != "init" {
		t.Errorf("init %q %v", data, err)
	}
	// A second copy replaces the file.
	if err := os.WriteFile(src, []byte("new init"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := installInit(src, boot); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(boot, "bin", "sandpit-init")); string(data) != "new init" {
		t.Errorf("init after the second copy %q", data)
	}
	if err := installInit(dir, boot); err == nil {
		t.Error("a folder as the init: no error")
	}
	if err := installInit(filepath.Join(dir, "none"), boot); err == nil {
		t.Error("no init: no error")
	}
}

func TestCommandLine(t *testing.T) {
	want := "console=hvc0 root=sandpit-boot rootfstype=virtiofs ro init=/bin/sandpit-init panic=-1 panic_print=0 nomodule quiet"
	if got := commandLine(); got != want {
		t.Errorf("commandLine() = %q, want %q", got, want)
	}
}

func TestNetSocketPair(t *testing.T) {
	a, b, err := netSocketPair()
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(a)
	defer unix.Close(b)
	for _, fd := range []int{a, b} {
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err != nil || flags&unix.FD_CLOEXEC == 0 {
			t.Errorf("descriptor %d is not close-on-exec: %d %v", fd, flags, err)
		}
	}
	// One datagram is one Ethernet frame of the largest size.
	frame := bytes.Repeat([]byte{7}, 1514)
	if _, err := unix.Write(a, frame); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	n, err := unix.Read(b, buf)
	if err != nil || n != len(frame) {
		t.Fatalf("read %d %v", n, err)
	}
}

func TestProbe(t *testing.T) {
	dir := shortDir(t)
	kernel := filepath.Join(dir, "Image")
	if err := os.WriteFile(kernel, []byte("kernel"), 0o644); err != nil {
		t.Fatal(err)
	}
	hv := &fakeHV{}
	var profile string
	p := prober{
		hv:      hv,
		jail:    func(s string) error { profile = s; return nil },
		version: func() (string, error) { return "15.1", nil },
		host:    func() error { return nil },
	}
	r := p.run(dir, kernel)
	if !r.OK() || r.MacOS != "15.1" {
		t.Errorf("probe %+v", r)
	}
	if hv.cfg.VM == nil || hv.cfg.VM.Kernel != kernel || hv.cfg.VM.BootDir != filepath.Join(dir, "boot") || hv.cfg.CommandLine != commandLine() {
		t.Errorf("test VM %+v", hv.cfg)
	}
	if !strings.Contains(profile, `(subpath "`+dir+`")`) {
		t.Errorf("profile:\n%s", profile)
	}

	// Each failed check has its own field. The boot folder of the first
	// run is still there, so the test VM fails too.
	hv.validErr = errors.New("no hypervisor")
	p.version = func() (string, error) { return "", errors.New("no sysctl") }
	p.host = func() error { return errors.New("no entitlement") }
	p.jail = func(string) error { return errors.New("bad profile") }
	r = p.run(dir, kernel)
	if r.OK() || r.MacOS != "" || r.VZ != "no entitlement" || r.Config == "" || r.Seatbelt != "bad profile" {
		t.Errorf("probe %+v", r)
	}
	os.Remove(filepath.Join(dir, "boot"))
	r = p.run(dir, kernel)
	if r.Config != "no hypervisor" {
		t.Errorf("probe %+v", r)
	}
	if err := probeConfig(hv, "relative", kernel); err == nil {
		t.Error("a relative folder: no error")
	}
}

func TestMainArgs(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"--config"},
		{"--config", "a", "extra"},
		{"--probe", "--dir", "/d"},
		{"--probe", "--dir", "/d", "--kernel", "/k", "--config", "c"},
		{"--config", "c", "--kernel", "/k"},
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
	te.cfg.Kind = vmmconf.KindLibkrun
	te.cfg.VM.Kernel = ""
	te.cfg.VM.Libkrun, te.cfg.VM.Libkrunfw = te.cfg.InitPath, te.cfg.InitPath
	p := filepath.Join(te.dir, "vmm.json")
	if err := te.cfg.Write(p); err != nil {
		t.Fatal(err)
	}
	if code := Main([]string{"--config", p}); code != 1 {
		t.Errorf("a libkrun configuration: %d", code)
	}
}

// TestHelperLocked checks that a second helper for the data folder of a
// running helper does not start, and does not touch the files of the
// first helper.
func TestHelperLocked(t *testing.T) {
	te := newTestEnv(t)
	te.start()
	te.session()
	pid := te.cfg.Path(vmmconf.PIDFile)
	before, err := os.ReadFile(pid)
	if err != nil {
		t.Fatal(err)
	}
	out := &syncBuffer{}
	h := newHelper(te.cfg, slog.New(slog.NewTextHandler(out, nil)), out, te.hv, func(string) error { return nil }, runOptions{})
	if code := h.run(); code != 1 || !strings.Contains(out.String(), (&vmmconf.LockedError{PID: os.Getpid()}).Error()) {
		t.Errorf("a second helper: code %d, log:\n%s", code, out.String())
	}
	if after, err := os.ReadFile(pid); err != nil || string(after) != string(before) {
		t.Errorf("helper.pid after the second helper: %q, %v; want %q", after, err, before)
	}
}

// TestHelperPowerOff checks that a guest that powers off never looks like
// a helper that lost its runtime files: the driver sees a running helper, or
// no helper, also while the process of the helper still needs time to end.
func TestHelperPowerOff(t *testing.T) {
	te := newTestEnv(t)
	te.start()
	te.session()
	// The process of the helper is the test process, so it never ends.
	search := helperproc.Search{RuntimeDir: te.cfg.RuntimeDir, DataDir: te.cfg.DataDir, RunOf: func(pid int) string {
		if pid != os.Getpid() {
			return ""
		}
		return te.cfg.RuntimeDir
	}}
	if h, err := search.Find(); err != nil || h.PID != os.Getpid() || h.Lost {
		t.Fatalf("the helper that runs: %+v, %v", h, err)
	}
	te.hv.machine().finish(nil)
	var code int
	for ended := false; !ended; {
		select {
		case code = <-te.code:
			ended = true
		default:
		}
		if h, _ := search.Find(); h.Lost {
			t.Fatalf("the helper looks lost: %+v\n%s", h, te.out.String())
		}
	}
	if h, err := search.Find(); h.PID != 0 || err == nil {
		t.Errorf("the helper that ended: %+v, %v", h, err)
	}
	if code != 0 {
		t.Errorf("code %d:\n%s", code, te.out.String())
	}
}
