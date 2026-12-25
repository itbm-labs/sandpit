package gvisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/backend/gvisor/runscpath"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// The template store removes root file systems through the driver.
var (
	_ templates.Unpacker    = (*driver)(nil)
	_ templates.TreeRemover = (*driver)(nil)
)

// TestMain lets the test binary act as a fake helper process: with
// GVISOR_TEST_SLEEP set, it sleeps, so that its command line looks like
// "sandpit-vmm gvisor --config <file>".
func TestMain(m *testing.M) {
	if os.Getenv("GVISOR_TEST_SLEEP") == "1" {
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	code := m.Run()
	if testBinDir != "" {
		os.RemoveAll(testBinDir)
	}
	os.Exit(code)
}

const testID = "0123456789ab"

func testDriver(t *testing.T) *driver {
	t.Helper()
	base := t.TempDir()
	p := paths.Paths{
		ConfigDir:  filepath.Join(base, "config"),
		DataDir:    filepath.Join(base, "data"),
		StateDir:   filepath.Join(base, "state"),
		RuntimeDir: filepath.Join(base, "run"),
	}
	drv, err := New(Options{Paths: p})
	if err != nil {
		t.Fatal(err)
	}
	return drv.(*driver)
}

func TestNewNeedsPaths(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("New with no paths worked")
	}
	d := testDriver(t)
	if d.Name() != "gvisor" {
		t.Fatalf("Name = %q", d.Name())
	}
}

func TestStatusAndKillOfFakeHelper(t *testing.T) {
	d := testDriver(t)
	data, run, err := d.dirs(testID)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := d.Status(context.Background(), testID); err != nil || st.State != backend.StateStopped {
		t.Fatalf("Status with no runtime folder = %+v, %v", st, err)
	}
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(run, vmmconf.PIDFile)
	// A PID file of a process that is not a helper: stopped.
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, _ := d.Status(context.Background(), testID); st.State != backend.StateStopped {
		t.Fatalf("Status with a reused PID = %+v", st)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Args = []string{"sandpit-vmm", "gvisor", "--config", filepath.Join(run, vmmconf.ConfigFile)}
	cmd.Env = append(os.Environ(), "GVISOR_TEST_SLEEP=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	defer func() { _ = cmd.Process.Kill(); <-waited }()
	pid := cmd.Process.Pid
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run, vmmconf.GuestPIDs), []byte("77\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, _ := d.Status(context.Background(), testID)
		if st.State == backend.StateRunning {
			if st.HelperPID != pid || st.GuestPID != 77 || st.StartedAt.IsZero() || st.Unreachable {
				t.Fatalf("Status = %+v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Status does not find the fake helper")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := d.Remove(context.Background(), testID); err == nil {
		t.Fatal("Remove of a running sandbox worked")
	}
	// The system can remove the runtime files of a running sandbox. The
	// driver then finds the helper from its lock file.
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(pidFile, filepath.Join(data, vmmconf.LockFile)); err != nil {
		t.Fatal(err)
	}
	if st, _ := d.Status(context.Background(), testID); st.State != backend.StateRunning || st.HelperPID != pid || !st.Unreachable {
		t.Fatalf("Status with only the lock file = %+v", st)
	}
	if err := d.Remove(context.Background(), testID); err == nil {
		t.Fatal("Remove of a running sandbox with only the lock file worked")
	}
	// The fake helper has no sockets, so Stop kills it.
	old := helperStopExtra
	helperStopExtra = 10 * time.Millisecond
	defer func() { helperStopExtra = old }()
	start := time.Now()
	if err := d.Stop(context.Background(), testID, 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 15*time.Second {
		t.Errorf("Stop took %v", time.Since(start))
	}
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("the fake helper still runs after Stop")
	}
	if _, err := os.Lstat(pidFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Stop left the PID file: %v", err)
	}
	if st, _ := d.Status(context.Background(), testID); st.State != backend.StateStopped {
		t.Fatalf("Status after Stop = %+v", st)
	}
	if err := d.Remove(context.Background(), testID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(run); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Remove left the runtime folder: %v", err)
	}
}

// TestHelperOfOtherRuntimeFolder checks that the driver finds a helper that
// a daemon with another runtime folder started, connects to it and stops it.
func TestHelperOfOtherRuntimeFolder(t *testing.T) {
	d := testDriver(t)
	base, err := os.MkdirTemp("", "gv") // a short path, for the socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	data, _, err := d.dirs(testID)
	if err != nil {
		t.Fatal(err)
	}
	old := paths.Paths{RuntimeDir: base}.SandboxRuntimeDir(testID)
	for _, p := range []string{data, old} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Args = []string{"sandpit-vmm", "gvisor", "--config", filepath.Join(old, vmmconf.ConfigFile)}
	cmd.Env = append(os.Environ(), "GVISOR_TEST_SLEEP=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	defer func() { _ = cmd.Process.Kill(); <-waited }()
	pid := cmd.Process.Pid
	for _, p := range []string{filepath.Join(old, vmmconf.PIDFile), filepath.Join(data, vmmconf.LockFile)} {
		if err := os.WriteFile(p, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(old, vmmconf.GuestPIDs), []byte("77\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(old, vmmconf.SocketFile))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	ctx := t.Context()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, err := d.Status(ctx, testID)
		if st.State == backend.StateRunning {
			if st.HelperPID != pid || st.GuestPID != 77 || st.Unreachable {
				t.Fatalf("Status = %+v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Status does not find the helper: %+v, %v", st, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	conn, err := d.DialHelper(ctx, testID)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if err := d.Remove(ctx, testID); err == nil {
		t.Error("Remove of a running sandbox worked")
	}
	ln.Close() // Stop then kills the helper at once.
	if err := d.Stop(ctx, testID, 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("the helper still runs after Stop")
	}
	if _, err := os.Lstat(filepath.Join(old, vmmconf.PIDFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Stop left the PID file: %v", err)
	}
	if st, _ := d.Status(ctx, testID); st.State != backend.StateStopped {
		t.Errorf("Status after Stop = %+v", st)
	}
	// A process that holds the lock keeps the disk.
	lock, err := vmmconf.LockData(data)
	if err != nil {
		t.Fatal(err)
	}
	oldWait := unlockTimeout
	unlockTimeout = 0
	t.Cleanup(func() { unlockTimeout = oldWait })
	if err := d.Remove(ctx, testID); !errors.Is(err, vmmconf.ErrLocked) {
		t.Errorf("Remove of a locked sandbox = %v", err)
	}
	lock.Close()
	if err := d.Remove(ctx, testID); err != nil {
		t.Fatal(err)
	}
}

// shutdownAgent is a guest agent that answers a shutdown and then calls
// off. It keeps the timeouts of the requests.
type shutdownAgent struct {
	timeouts chan int
	off      func()
}

func (a *shutdownAgent) Serve(req guestproto.Request, st net.Conn) {
	defer st.Close()
	switch req.Op {
	case guestproto.OpHello:
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Version: guestproto.Version, Agent: "fake"})
	case guestproto.OpShutdown:
		a.timeouts <- req.TimeoutMS
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
		a.off()
	}
}

// TestStopTimeoutZero checks that a stop with a timeout of 0 asks the guest
// agent to stop at once, and that it does not use a default timeout.
func TestStopTimeoutZero(t *testing.T) {
	d := testDriver(t)
	if os.Geteuid() != 0 {
		// With no root, the driver connects with the help of sandpit-vmm
		// (dialAgent).
		if _, err := userns.NewPlan(); err != nil {
			t.Skipf("no rootless plan for this user: %v", err)
		}
		d.opts.VMMPath, _ = testBinaries(t)
	}
	run := d.opts.Paths.SandboxRuntimeDir(testID)
	guest := filepath.Join(run, vmmconf.GuestDir)
	if err := os.MkdirAll(guest, 0o700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Args = []string{"sandpit-vmm", "gvisor", "--config", filepath.Join(run, vmmconf.ConfigFile)}
	cmd.Env = append(os.Environ(), "GVISOR_TEST_SLEEP=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	defer func() { _ = cmd.Process.Kill(); <-waited }()
	if err := os.WriteFile(filepath.Join(run, vmmconf.PIDFile), []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(guest, vmmconf.AgentSocket))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	agent := &shutdownAgent{timeouts: make(chan int, 1), off: func() { _ = cmd.Process.Kill() }}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _ = guestproto.Serve(conn, agent) }()
		}
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if st, _ := d.Status(context.Background(), testID); st.State == backend.StateRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Status does not find the fake helper")
		}
	}
	if err := d.Stop(context.Background(), testID, 0); err != nil {
		t.Fatal(err)
	}
	select {
	case ms := <-agent.timeouts:
		if ms != 1 {
			t.Errorf("the guest agent got a timeout of %d ms, want 1", ms)
		}
	default:
		t.Error("the guest agent got no shutdown request")
	}
}

func TestValidName(t *testing.T) {
	for _, n := range []string{"a", "my-box", "box.1", strings.Repeat("a", 63)} {
		if !validName(n) {
			t.Errorf("validName(%q) = false", n)
		}
	}
	for _, n := range []string{"", strings.Repeat("a", 64), "a b", "a/b", "a\n", "ü"} {
		if validName(n) {
			t.Errorf("validName(%q) = true", n)
		}
	}
}

func testSpec(d *driver) *backend.Spec {
	data := d.opts.Paths.SandboxDataDir(testID)
	return &backend.Spec{
		ID:      testID,
		Name:    "box",
		Mounts:  []backend.Mount{{Source: "/home/me/src", Destination: "/home/me/src"}},
		Shadows: []backend.Shadow{{GuestPath: "/home/me/src/node_modules", HostDir: filepath.Join(data, vmmconf.ShadowDir, "0")}},
	}
}

func TestCheckSpec(t *testing.T) {
	d := testDriver(t)
	tests := []struct {
		name   string
		change func(s *backend.Spec)
		ok     bool
	}{
		{"good", func(s *backend.Spec) {}, true},
		{"nil", nil, false},
		{"bad ID", func(s *backend.Spec) { s.ID = "../x" }, false},
		{"upper-case ID", func(s *backend.Spec) { s.ID = "0123456789AB" }, false},
		{"bad name", func(s *backend.Spec) { s.Name = "a b" }, false},
		{"other data folder", func(s *backend.Spec) { s.DataDir = "/tmp/x" }, false},
		{"same data folder", func(s *backend.Spec) { s.DataDir = d.opts.Paths.SandboxDataDir(testID) + "/" }, true},
		{"other runtime folder", func(s *backend.Spec) { s.RuntimeDir = "/tmp/x" }, false},
		{"relative source", func(s *backend.Spec) { s.Mounts[0].Source = "src" }, false},
		{"root destination", func(s *backend.Spec) { s.Mounts[0].Destination = "/" }, false},
		{"unclean destination", func(s *backend.Spec) { s.Mounts[0].Destination = "/a/../b" }, false},
		{"shadow out of the sandbox", func(s *backend.Spec) { s.Shadows[0].HostDir = "/etc" }, false},
		{"shadow escape", func(s *backend.Spec) { s.Shadows[0].HostDir = d.opts.Paths.SandboxDataDir(testID) + "/../x" }, false},
		{"shadow guest path", func(s *backend.Spec) { s.Shadows[0].GuestPath = "rel" }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var s *backend.Spec
			if tt.change != nil {
				s = testSpec(d)
				tt.change(s)
			}
			_, _, err := d.checkSpec(s)
			if (err == nil) != tt.ok {
				t.Fatalf("checkSpec: %v, want ok %v", err, tt.ok)
			}
		})
	}
}

func TestPrepareAndGuestFiles(t *testing.T) {
	d := testDriver(t)
	spec := testSpec(d)
	spec.Docker = true
	spec.CACertPEM = []byte("-----BEGIN CERTIFICATE-----\n")
	spec.Guest = guestproto.Config{AgentUser: "agent", AgentUID: 1000}
	for range 2 { // Prepare is idempotent.
		if err := d.Prepare(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
	}
	data := d.opts.Paths.SandboxDataDir(testID)
	for _, p := range []string{vmmconf.UpperDir, vmmconf.WorkDir, vmmconf.GuestFilesDir, vmmconf.DockerDir, "shadow/0"} {
		if fi, err := os.Stat(filepath.Join(data, p)); err != nil || !fi.IsDir() {
			t.Errorf("Prepare did not make %s: %v", p, err)
		}
	}
	if fi, _ := os.Stat(data); fi.Mode().Perm() != 0o700 {
		t.Errorf("data folder mode %v", fi.Mode())
	}
	gf := filepath.Join(data, vmmconf.GuestFilesDir)
	if err := writeGuestFiles(gf, spec); err != nil {
		t.Fatal(err)
	}
	var g guestproto.Config
	raw, err := os.ReadFile(filepath.Join(gf, vmmconf.GuestConfigFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if g.SandboxID != testID || g.Name != "box" || g.Hostname != "box" || !g.Docker || g.AgentUID != 1000 {
		t.Errorf("guest config = %+v", g)
	}
	// The driver sets the Docker flags of gVisor. The spec keeps its own.
	if want := []string{"--iptables=false", "--ip6tables=false", "--mtu=1500"}; !slices.Equal(g.DockerArgs, want) ||
		!g.DockerSNAT || !g.DockerLegacyIPTables || !g.DockerAnnounce {
		t.Errorf("Docker config = %q, SNAT %v, legacy iptables %v, announce %v", g.DockerArgs, g.DockerSNAT, g.DockerLegacyIPTables, g.DockerAnnounce)
	}
	if spec.Guest.DockerArgs != nil || spec.Guest.DockerSNAT {
		t.Errorf("writeGuestFiles changed the spec: %+v", spec.Guest)
	}
	noDocker := *spec
	noDocker.Docker = false
	if err := writeGuestFiles(gf, &noDocker); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(filepath.Join(gf, vmmconf.GuestConfigFile))
	g = guestproto.Config{}
	if err := json.Unmarshal(raw, &g); err != nil || g.Docker || g.DockerArgs != nil || g.DockerSNAT || g.DockerLegacyIPTables || g.DockerAnnounce {
		t.Errorf("guest config with no Docker = %+v (%v)", g, err)
	}
	if err := writeGuestFiles(gf, spec); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(gf, vmmconf.ResolvConfFile)); string(b) != "nameserver 192.168.127.1\n" {
		t.Errorf("resolv.conf = %q", b)
	}
	hosts, _ := os.ReadFile(filepath.Join(gf, vmmconf.HostsFile))
	for _, want := range []string{"127.0.0.1\tlocalhost", "gateway.sandpit.internal", "host.sandpit.internal", "192.168.127.2\tbox"} {
		if !strings.Contains(string(hosts), want) {
			t.Errorf("hosts has no %q:\n%s", want, hosts)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(gf, vmmconf.CACertFile)); string(b) != string(spec.CACertPEM) {
		t.Errorf("ca.pem = %q", b)
	}
	if fi, err := os.Lstat(filepath.Join(gf, vmmconf.InitMountPoint)); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("no init mount point: %v", err)
	}
	// A link at the mount point is refused, not followed.
	mp := filepath.Join(gf, vmmconf.InitMountPoint)
	_ = os.Remove(mp)
	target := filepath.Join(t.TempDir(), "target")
	if err := os.Symlink(target, mp); err != nil {
		t.Fatal(err)
	}
	if err := writeGuestFiles(gf, spec); err == nil {
		t.Error("writeGuestFiles followed a link at the init mount point")
	}
	if _, err := os.Lstat(target); err == nil {
		t.Error("writeGuestFiles made the link target")
	}
}

func TestHostsFile(t *testing.T) {
	h := hostsFile("box", "devbox")
	if !strings.Contains(h, "192.168.127.2\tdevbox box\n") {
		t.Errorf("hosts:\n%s", h)
	}
	h = hostsFile("box", "box")
	if !strings.Contains(h, "192.168.127.2\tbox\n") {
		t.Errorf("hosts:\n%s", h)
	}
	if !strings.Contains(h, "192.168.127.254\thost.sandpit.internal host.docker.internal gateway.docker.internal\n") {
		t.Errorf("hosts:\n%s", h)
	}
	// The registry mirror is a name of the gateway.
	if !strings.Contains(h, "192.168.127.1\tgateway.sandpit.internal registry.sandpit.internal\n") {
		t.Errorf("hosts:\n%s", h)
	}
}

func TestMakeShadowMountPoints(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	spec := &backend.Spec{
		Mounts: []backend.Mount{{Source: ws, Destination: "/work"}, {Source: filepath.Join(ws, "sub"), Destination: "/work/sub"}},
		Shadows: []backend.Shadow{
			{GuestPath: "/work/a/node_modules"},
			{GuestPath: "/work/sub/target"},
			{GuestPath: "/opt/cache"}, // In the root file system: nothing to do.
		},
	}
	if err := os.Mkdir(filepath.Join(ws, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := makeShadowMountPoints(spec); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"a/node_modules", "sub/target"} {
		if fi, err := os.Lstat(filepath.Join(ws, p)); err != nil || !fi.IsDir() {
			t.Errorf("no folder %s: %v", p, err)
		}
	}
	// Again: the folders exist.
	if err := makeShadowMountPoints(spec); err != nil {
		t.Fatal(err)
	}
	// A link that leads out of the workspace is refused.
	if err := os.Symlink(outside, filepath.Join(ws, "evil")); err != nil {
		t.Fatal(err)
	}
	spec.Shadows = []backend.Shadow{{GuestPath: "/work/evil/x"}}
	if err := makeShadowMountPoints(spec); err == nil {
		t.Error("makeShadowMountPoints followed a link out of the workspace")
	}
	if _, err := os.Lstat(filepath.Join(outside, "x")); err == nil {
		t.Error("a folder was made outside the workspace")
	}
	// A file at the place is an error.
	if err := os.WriteFile(filepath.Join(ws, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	spec.Shadows = []backend.Shadow{{GuestPath: "/work/file"}}
	if err := makeShadowMountPoints(spec); err == nil {
		t.Error("makeShadowMountPoints accepted a file")
	}
}

// The mount point and the data of a shadow file are files. The data stays at
// the next start.
func TestShadowFileData(t *testing.T) {
	ws, data := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := &backend.Spec{
		Mounts: []backend.Mount{{Source: ws, Destination: "/work"}},
		Shadows: []backend.Shadow{
			{GuestPath: "/work/.env", HostDir: filepath.Join(data, "shadow/0"), File: true},
			{GuestPath: "/work/config/new.env", HostDir: filepath.Join(data, "shadow/1"), File: true},
		},
	}
	want := ""
	for range 2 {
		if err := prepareData(data, spec); err != nil {
			t.Fatal(err)
		}
		if err := makeShadowMountPoints(spec); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(spec.Shadows[0].HostDir); err != nil || string(b) != want {
			t.Errorf("the data = %q, %v; want %q", b, err, want)
		}
		want = "OWN"
		if err := os.WriteFile(spec.Shadows[0].HostDir, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for p, want := range map[string]string{".env": "SECRET", "config/new.env": ""} {
		if b, err := os.ReadFile(filepath.Join(ws, p)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", p, b, err, want)
		}
	}
}

func TestDiskUsage(t *testing.T) {
	dir := t.TempDir()
	data := make([]byte, 1<<20)
	if err := os.WriteFile(filepath.Join(dir, "a"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, "a"), filepath.Join(dir, "b")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "c"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	n, err := diskUsage(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	// Two files of 1 MiB; the hard link counts once. File systems can
	// use a little more for folders and metadata.
	if n < 2<<20 || n > 3<<20 {
		t.Errorf("diskUsage = %d", n)
	}
	if n, err := diskUsage(context.Background(), filepath.Join(dir, "none")); err != nil || n != 0 {
		t.Errorf("diskUsage of a missing folder = %d, %v", n, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := range 5000 {
		if err := os.WriteFile(filepath.Join(dir, "sub", strconv.Itoa(i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := diskUsage(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Errorf("diskUsage with a cancelled context: %v", err)
	}
}

func TestResourceLimits(t *testing.T) {
	for _, tc := range []struct {
		root     bool
		cgroup   string
		enforced bool
		detail   string
		scopes   bool
	}{
		{false, "", false, "busctl is missing", false},
		{false, "v2", false, "the daemon has no root", false},
		{false, "", true, "systemd user scope", true},
		{true, "", false, "cannot write to the cgroup file system", false},
		{true, "v1", true, "enforced with cgroup v1", false},
		{true, "v2", true, "enforced with cgroup v2", true},
	} {
		detail, enforced := resourceLimits(tc.root, tc.cgroup, tc.scopes, "busctl is missing")
		if enforced != tc.enforced || !strings.Contains(detail, tc.detail) || strings.HasPrefix(detail, "not ") == enforced {
			t.Errorf("resourceLimits(%v, %q, %v) = %q, %v", tc.root, tc.cgroup, tc.scopes, detail, enforced)
		}
	}
}

func TestParseDiskUsage(t *testing.T) {
	for out, want := range map[string]int64{"0\n": 0, "1048576\n": 1 << 20, " 42 ": 42} {
		if n, err := parseDiskUsage([]byte(out)); err != nil || n != want {
			t.Errorf("parseDiskUsage(%q) = %d, %v; want %d", out, n, err, want)
		}
	}
	for _, out := range []string{"", "-1", "12 MiB", "1\n2", strings.Repeat("x", 200)} {
		if n, err := parseDiskUsage([]byte(out)); err == nil {
			t.Errorf("parseDiskUsage(%q) = %d, want an error", out, n)
		} else if len(err.Error()) > 120 {
			t.Errorf("parseDiskUsage(%q): the error is too long: %v", out, err)
		}
	}
}

func TestDialNotRunning(t *testing.T) {
	d := testDriver(t)
	if _, err := d.DialHelper(context.Background(), testID); !errors.Is(err, backend.ErrNotRunning) {
		t.Errorf("DialHelper: %v", err)
	}
	if _, err := d.DialGuest(context.Background(), testID); !errors.Is(err, backend.ErrNotRunning) {
		t.Errorf("DialGuest: %v", err)
	}
	if _, err := d.DialGuest(context.Background(), "bad"); err == nil || errors.Is(err, backend.ErrNotRunning) {
		t.Errorf("DialGuest with a bad ID: %v", err)
	}
}

func writeExec(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\necho 'runsc version test-1'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestFindRunsc(t *testing.T) {
	dir := t.TempDir()
	runsc := filepath.Join(dir, "a", "runsc")
	writeExec(t, runsc)
	var settings config.Settings
	d := testDriver(t)
	d.settings = func() config.Settings { return settings }

	settings.Runsc.Path = runsc
	if _, err := d.findRunsc(); err == nil || !strings.Contains(err.Error(), sidecarDir) {
		t.Fatalf("findRunsc with no sidecar folder: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "a", sidecarDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if p, err := d.findRunsc(); err != nil || p != runsc {
		t.Fatalf("findRunsc = %q, %v", p, err)
	}
	// A link: the sidecar folder must be next to the real file.
	link := filepath.Join(dir, "b", "runsc")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(runsc, link); err != nil {
		t.Fatal(err)
	}
	settings.Runsc.Path = link
	if p, err := d.findRunsc(); err != nil || p != runsc {
		t.Fatalf("findRunsc of a link = %q, %v", p, err)
	}
	settings.Runsc.Path = filepath.Join(dir, "none")
	if _, err := d.findRunsc(); err == nil || !strings.Contains(err.Error(), "runsc.path") {
		t.Fatalf("findRunsc of a missing file: %v", err)
	}
	notExec := filepath.Join(dir, "a", "plain")
	if err := os.WriteFile(notExec, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	settings.Runsc.Path = notExec
	if _, err := d.findRunsc(); err == nil {
		t.Fatal("findRunsc accepted a file that is not executable")
	}
	// No settings path: PATH, then the fallbacks.
	settings.Runsc.Path = ""
	t.Setenv("PATH", t.TempDir())
	old := runscFallbacks
	defer func() { runscFallbacks = old }()
	runscFallbacks = []string{filepath.Join(dir, "none"), runsc}
	if p, err := d.findRunsc(); err != nil || p != runsc {
		t.Fatalf("findRunsc with fallbacks = %q, %v", p, err)
	}
	runscFallbacks = []string{filepath.Join(dir, "none")}
	if _, err := d.findRunsc(); !errors.Is(err, runscpath.ErrNotInstalled) || !strings.Contains(err.Error(), "sandpit doctor") {
		t.Fatalf("findRunsc with no runsc: %v", err)
	}
	// A runsc in PATH with no sidecar folder, for example an older gVisor
	// of the distribution, does not hide the runsc of the package.
	pathDir := t.TempDir()
	writeExec(t, filepath.Join(pathDir, "runsc"))
	t.Setenv("PATH", pathDir)
	runscFallbacks = []string{filepath.Join(dir, "none"), runsc}
	if p, err := d.findRunsc(); err != nil || p != runsc {
		t.Fatalf("findRunsc with a PATH runsc that has no sidecar = %q, %v", p, err)
	}
	// With no runsc that has a sidecar folder, the error names each one.
	other := filepath.Join(dir, "c", "runsc")
	writeExec(t, other)
	runscFallbacks = []string{other}
	_, err := d.findRunsc()
	var nse *runscpath.NoSidecarError
	if !errors.As(err, &nse) || len(nse.Paths) != 2 || nse.Paths[0] != filepath.Join(pathDir, "runsc") || nse.Paths[1] != other ||
		!strings.Contains(err.Error(), runscpath.LibDir) {
		t.Fatalf("findRunsc with no sidecar anywhere: %v", err)
	}
	// runsc.path stays strict: no search when its runsc has no sidecar.
	settings.Runsc.Path = other
	runscFallbacks = []string{runsc}
	if _, err := d.findRunsc(); err == nil || !strings.Contains(err.Error(), "runsc.path") || !strings.Contains(err.Error(), sidecarDir) {
		t.Fatalf("findRunsc of a runsc.path with no sidecar: %v", err)
	}
}

func TestFindBinary(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sandpit-vmm")
	writeExec(t, p)
	if got, err := findBinary("sandpit-vmm", p); err != nil || got != p {
		t.Fatalf("findBinary = %q, %v", got, err)
	}
	if _, err := findBinary("sandpit-vmm", filepath.Join(dir, "none")); err == nil {
		t.Fatal("findBinary accepted a missing explicit path")
	}
	t.Setenv("PATH", dir)
	if got, err := findBinary("sandpit-vmm", ""); err != nil || got != p {
		t.Fatalf("findBinary in PATH = %q, %v", got, err)
	}
	if _, err := findBinary("sandpit-none", ""); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("findBinary of a missing binary: %v", err)
	}
}

func TestLimitedBuffer(t *testing.T) {
	lb := &limitedBuffer{buf: new(bytes.Buffer), max: 5}
	for _, s := range []string{"abc", "defg", "hij"} {
		if n, err := lb.Write([]byte(s)); err != nil || n != len(s) {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	if got := lb.buf.String(); got != "abcde" {
		t.Fatalf("buffer = %q", got)
	}
}

func TestProbeProblems(t *testing.T) {
	if err := probeProblems(vmmconf.ProbeResult{Caps: true}, "/d", false); err != nil {
		t.Fatalf("a good result: %v", err)
	}
	tests := []struct {
		r    vmmconf.ProbeResult
		want []string
	}{
		{vmmconf.ProbeResult{}, []string{"CAP_SYS_ADMIN"}},
		{vmmconf.ProbeResult{Caps: true, TAP: "EPERM"}, []string{"TAP", "EPERM"}},
		{vmmconf.ProbeResult{Caps: true, Overlay: "EINVAL"}, []string{"overlay", "/d", "EINVAL", "5.11"}},
		{vmmconf.ProbeResult{Caps: true, Mounts: "x"}, []string{"private"}},
		{vmmconf.ProbeResult{Caps: true, Jail: "y"}, []string{"seccomp", "y"}},
	}
	for _, tt := range tests {
		err := probeProblems(tt.r, "/d", true)
		if err == nil {
			t.Errorf("probeProblems(%+v) = nil", tt.r)
			continue
		}
		for _, w := range tt.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("probeProblems(%+v) = %q, want %q in it", tt.r, err, w)
			}
		}
	}
}

func TestHasFilesystem(t *testing.T) {
	p := filepath.Join(t.TempDir(), "filesystems")
	if err := os.WriteFile(p, []byte("nodev\tsysfs\nnodev\toverlay\n\text4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !hasFilesystem(p, "overlay") || !hasFilesystem(p, "ext4") {
		t.Error("hasFilesystem does not find a listed file system")
	}
	if hasFilesystem(p, "xfs") || hasFilesystem(p, "nodev") || hasFilesystem(p+".none", "ext4") {
		t.Error("hasFilesystem finds a file system that is not listed")
	}
}

// TestCheckProblems runs Check with missing binaries and devices, and
// checks that the reason tells what to do.
func TestCheckProblems(t *testing.T) {
	d := testDriver(t)
	d.settings = func() config.Settings {
		s := config.Defaults()
		s.Runsc.Path = "/nonexistent/runsc"
		return s
	}
	d.opts.VMMPath = "/nonexistent/sandpit-vmm"
	d.opts.InitPath = "/nonexistent/sandpit-init"
	old := tunDevice
	tunDevice = "/nonexistent/tun"
	defer func() { tunDevice = old }()
	c := d.Check(context.Background())
	want := []string{"docker"}
	scopesOK, scopesWhy := d.scopes.available()
	if _, enforced := resourceLimits(os.Geteuid() == 0, cgroupMode(), scopesOK, scopesWhy); !enforced {
		want = append(want, FeatureResourceLimits)
	}
	if os.Geteuid() == 0 {
		want = append(want, FeatureFileOwnership)
	}
	if c.Available || c.Name != "gvisor" || !slices.Equal(c.Limited, want) {
		t.Fatalf("Check = %+v, want the limited features %v", c, want)
	}
	if !strings.HasPrefix(c.Details["resource_limits"], "enforced") && !strings.HasPrefix(c.Details["resource_limits"], "not enforced") {
		t.Errorf("resource_limits detail = %q", c.Details["resource_limits"])
	}
	for _, want := range []string{"runsc.path", "sandpit-vmm", "sandpit-init", "modprobe tun"} {
		if !strings.Contains(c.Reason, want) {
			t.Errorf("reason has no %q: %s", want, c.Reason)
		}
	}
	if c.Details["platform"] != "systrap" || c.Details["mode"] == "" {
		t.Errorf("details = %v", c.Details)
	}
}

// TestCheckHost runs Check on this host. It logs the result; with
// SANDPIT_TEST_RUNSC=1 the host must pass.
func TestCheckHost(t *testing.T) {
	if os.Getenv("SANDPIT_TEST_RUNSC") != "1" && os.Getenv("SANDPIT_TEST_VMM") == "" {
		t.Skip("set SANDPIT_TEST_RUNSC=1 or SANDPIT_TEST_VMM to run the host check")
	}
	d := testDriver(t)
	vmm, _ := testBinaries(t)
	d.opts.VMMPath = vmm
	d.opts.InitPath = vmm // Any executable file.
	c := d.Check(context.Background())
	t.Logf("Check: available %v, reason %q", c.Available, c.Reason)
	keys := make([]string, 0, len(c.Details))
	for k := range c.Details {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		t.Logf("  %s: %s", k, c.Details[k])
	}
	if os.Getenv("SANDPIT_TEST_RUNSC") == "1" && !c.Available {
		t.Fatalf("Check failed: %s", c.Reason)
	}
	if c.Available && c.Details["probe"] != "ok" {
		t.Errorf("Check is available with no probe")
	}
	entries, _ := os.ReadDir(d.opts.Paths.SandboxesDir())
	for _, e := range entries {
		t.Errorf("Check left %s", e.Name())
	}
}

func TestRecvConn(t *testing.T) {
	pair := func() [2]int {
		fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { unix.Close(fds[0]); unix.Close(fds[1]) })
		return fds
	}
	// A connected stream socket pair: one end goes through recvConn.
	stream, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(stream[1])
	p := pair()
	if err := unix.Sendmsg(p[1], []byte{0}, unix.UnixRights(stream[0]), nil, 0); err != nil {
		t.Fatal(err)
	}
	unix.Close(stream[0])
	c, err := recvConn(p[0])
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := unix.Write(stream[1], []byte("hi")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hi" {
		t.Fatalf("read %q, %v", buf, err)
	}

	// No message, no file descriptor, two file descriptors, not a socket.
	p = pair()
	if _, err := recvConn(p[0]); err == nil {
		t.Error("recvConn with no message worked")
	}
	if err := unix.Sendmsg(p[1], []byte{0}, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := recvConn(p[0]); err == nil {
		t.Error("recvConn with no file descriptor worked")
	}
	if err := unix.Sendmsg(p[1], []byte{0}, unix.UnixRights(stream[1], stream[1]), nil, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := recvConn(p[0]); err == nil {
		t.Error("recvConn with two file descriptors worked")
	}
	f, err := os.CreateTemp(t.TempDir(), "x")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := unix.Sendmsg(p[1], []byte{0}, unix.UnixRights(int(f.Fd())), nil, 0); err != nil {
		t.Fatal(err)
	}
	if c, err := recvConn(p[0]); err == nil {
		c.Close()
		t.Error("recvConn accepted a file")
	}
}
