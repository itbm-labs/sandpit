package gvisor

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/itbm/sandpit/internal/backend"
	"github.com/itbm/sandpit/internal/config"
	"github.com/itbm/sandpit/internal/gateway/netconf"
	"github.com/itbm/sandpit/internal/guestproto"
	"github.com/itbm/sandpit/internal/helperproto"
	"github.com/itbm/sandpit/internal/paths"
	"github.com/itbm/sandpit/internal/userns"
	"github.com/itbm/sandpit/internal/vmm/vmmconf"
)

var (
	binOnce          sync.Once
	binVMM, binInit  string
	binErr           error
	defaultRootfsTar = "/tmp/claude-0/fixtures/busybox-rootfs.tar"
)

// testBinaries returns sandpit-vmm and the test init. SANDPIT_TEST_VMM and
// SANDPIT_TEST_INIT give built binaries; otherwise the test builds them
// with the go command.
func testBinaries(t *testing.T) (vmm, init string) {
	t.Helper()
	binOnce.Do(func() {
		binVMM, binInit = os.Getenv("SANDPIT_TEST_VMM"), os.Getenv("SANDPIT_TEST_INIT")
		if binVMM != "" && binInit != "" {
			return
		}
		dir, err := os.MkdirTemp("", "sandpit-gvisor-bin-")
		if err != nil {
			binErr = err
			return
		}
		testBinDir = dir
		build := func(out, pkg string) error {
			cmd := exec.Command("go", "build", "-trimpath", "-o", out, pkg)
			cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
			if b, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("go build %s: %w\n%s", pkg, err, b)
			}
			return nil
		}
		if binVMM == "" {
			binVMM = filepath.Join(dir, "sandpit-vmm")
			if binErr = build(binVMM, "github.com/itbm/sandpit/cmd/sandpit-vmm"); binErr != nil {
				return
			}
		}
		if binInit == "" {
			binInit = filepath.Join(dir, "testinit")
			binErr = build(binInit, "./testdata/testinit")
		}
	})
	if binErr != nil {
		t.Fatal(binErr)
	}
	return binVMM, binInit
}

// testBinDir holds the binaries that the test built. TestMain removes it.
var testBinDir string

// hostIDOfGuest returns the host UID of the files of guest UID id.
func hostIDOfGuest(t *testing.T, plan userns.Plan, id int) int {
	t.Helper()
	outer, _, ok := plan.GuestToHost(id, id)
	if !ok {
		t.Fatalf("guest ID %d has no mapping", id)
	}
	if !plan.Rootless {
		return outer
	}
	// The outer namespace: 0 is the user, 1 to N are the subordinate IDs.
	if outer == 0 {
		return plan.HostUID
	}
	return plan.SubUID.Start + outer - 1
}

func mustPlan(t *testing.T) userns.Plan {
	t.Helper()
	plan, err := userns.NewPlan()
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

// fakeGateway is the daemon side of the helper socket: it answers TCP
// streams with "echo:" and the data, and DNS queries with "answer:" and
// the query. It drops the DNS query "drop".
type fakeGateway struct {
	sess    *helperproto.Session
	hello   helperproto.Hello
	headers chan helperproto.StreamHeader
}

func startGateway(t *testing.T, d *driver, id string) *fakeGateway {
	t.Helper()
	conn, err := d.DialHelper(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	sess, hello, err := helperproto.Client(conn)
	if err != nil {
		t.Fatal(err)
	}
	g := &fakeGateway{sess: sess, hello: hello, headers: make(chan helperproto.StreamHeader, 64)}
	go func() {
		for {
			h, st, err := sess.Accept()
			if err != nil {
				return
			}
			select {
			case g.headers <- h:
			default:
			}
			go func() {
				defer st.Close()
				_ = st.SetDeadline(time.Now().Add(20 * time.Second))
				switch h.Type {
				case helperproto.TypeTCP:
					data, err := io.ReadAll(io.LimitReader(st, 1<<20))
					if err != nil {
						return
					}
					_, _ = st.Write(append([]byte("echo:"), data...))
				case helperproto.TypeDNS:
					q, err := helperproto.ReadFrame(st)
					if err != nil {
						return
					}
					if string(q) == "drop" {
						_ = helperproto.WriteFrame(st, nil)
						return
					}
					_ = helperproto.WriteFrame(st, append([]byte("answer:"), q...))
				}
			}()
		}
	}()
	t.Cleanup(func() { sess.Close() })
	return g
}

func (g *fakeGateway) header(t *testing.T, typ string) helperproto.StreamHeader {
	t.Helper()
	for {
		select {
		case h := <-g.headers:
			if h.Type == typ {
				return h
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no %s stream", typ)
		}
	}
}

type guest struct {
	t  *testing.T
	cl *guestproto.Client
}

func dialTestGuest(t *testing.T, d *driver, id string) *guest {
	t.Helper()
	conn, err := d.DialGuest(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	cl, hello, err := guestproto.NewClient(conn)
	if err != nil {
		t.Fatal(err)
	}
	if hello.Agent != "testinit" {
		t.Fatalf("hello = %+v", hello)
	}
	t.Cleanup(func() { cl.Close() })
	return &guest{t: t, cl: cl}
}

// op runs a test operation of the test init and returns its output.
func (g *guest) op(user string, argv ...string) (string, int) {
	g.t.Helper()
	resp, err := g.cl.Call(guestproto.Request{Op: guestproto.OpExecStart, Argv: argv, User: user})
	if err != nil {
		g.t.Fatalf("%v: %v", argv, err)
	}
	code := 0
	if resp.ExitCode != nil {
		code = *resp.ExitCode
	}
	return resp.Command, code
}

// sh runs a shell command in the guest and fails on an exit code.
func (g *guest) sh(user, script string) string {
	g.t.Helper()
	out, code := g.op(user, "run", "/bin/sh", "-c", script)
	if code != 0 {
		g.t.Fatalf("%q as %q: exit %d: %s", script, user, code, out)
	}
	return strings.TrimSpace(out)
}

func randomID(t *testing.T) string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// testEnv is a driver with temporary folders and an unpacked busybox
// template, for the integration tests.
type testEnv struct {
	ctx      context.Context
	base     string
	p        paths.Paths
	d        *driver
	settings func() config.Settings
	vmm      string
	init     string
	rootfs   string
	rootless bool
}

// newTestEnv makes a testEnv. initBin is the guest init; empty means the
// test init. It skips the test with no SANDPIT_TEST_RUNSC=1.
func newTestEnv(t *testing.T, initBin string) *testEnv {
	t.Helper()
	if os.Getenv("SANDPIT_TEST_RUNSC") != "1" {
		t.Skip("set SANDPIT_TEST_RUNSC=1 to run the gVisor integration test")
	}
	tarPath := defaultRootfsTar
	if v := os.Getenv("SANDPIT_TEST_ROOTFS_TAR"); v != "" {
		tarPath = v
	}
	if _, err := os.Stat(tarPath); err != nil {
		t.Skipf("no busybox root file system tar: %v", err)
	}
	vmm, testInit := testBinaries(t)
	if initBin == "" {
		initBin = testInit
	}
	ctx := context.Background()

	// Short paths: the socket paths must fit in 108 bytes.
	base, err := os.MkdirTemp("", "spg-")
	if err != nil {
		t.Fatal(err)
	}
	p := paths.Paths{
		ConfigDir:  filepath.Join(base, "c"),
		DataDir:    filepath.Join(base, "d"),
		StateDir:   filepath.Join(base, "s"),
		RuntimeDir: filepath.Join(base, "r"),
	}
	// SANDPIT_TEST_RUNSC_FLAGS adds runsc flags, for example
	// "--debug --debug-log=/tmp/runsc/".
	settings := func() config.Settings {
		s := config.Defaults()
		s.Runsc.ExtraFlags = strings.Fields(os.Getenv("SANDPIT_TEST_RUNSC_FLAGS"))
		return s
	}
	drv, err := New(Options{Paths: p, Settings: settings, VMMPath: vmm, InitPath: initBin})
	if err != nil {
		t.Fatal(err)
	}
	d := drv.(*driver)
	rootless := os.Geteuid() != 0
	t.Logf("rootless: %v", rootless)

	c := d.Check(ctx)
	if !c.Available {
		t.Fatalf("Check: %s", c.Reason)
	}
	t.Logf("Check details: %v", c.Details)

	// The template root file system, as the template store makes it: it
	// makes the folder, and unpacks one layer for each call, in order. The
	// second "layer" is the same tar.
	rootfs := filepath.Join(p.TemplatesDir(), "busybox", "rootfs")
	if err := os.MkdirAll(rootfs, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.RemoveTree(ctx, rootfs); err != nil {
			t.Errorf("RemoveTree: %v", err)
		}
		if _, err := os.Lstat(rootfs); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("RemoveTree left %s: %v", rootfs, err)
		}
		// The sandbox disk of a failed start can hold files of
		// subordinate IDs.
		if err := d.RemoveTree(ctx, base); err != nil {
			t.Errorf("remove the test folder: %v", err)
		}
	})
	for range 2 {
		if err := d.UnpackLayers(ctx, []string{tarPath}, rootfs); err != nil {
			t.Fatal(err)
		}
	}
	plan := mustPlan(t)
	for _, f := range []string{"", "bin"} {
		var rst syscall.Stat_t
		if err := syscall.Lstat(filepath.Join(rootfs, f), &rst); err != nil {
			t.Fatal(err)
		}
		if want := hostIDOfGuest(t, plan, 0); int(rst.Uid) != want {
			t.Errorf("the template /%s belongs to host UID %d, want %d", f, rst.Uid, want)
		}
	}
	if plan.Rootless {
		// The daemon cannot remove these files itself.
		if err := os.RemoveAll(filepath.Join(rootfs, "bin")); err == nil {
			t.Error("the user removed template files of subordinate IDs with no namespace")
		}
	}
	return &testEnv{ctx: ctx, base: base, p: p, d: d, settings: settings, vmm: vmm, init: initBin, rootfs: rootfs, rootless: rootless}
}

// workspace makes the workspace folder, which the agent user can write.
func (e *testEnv) workspace(t *testing.T) (ws string, agentUID, agentGID int) {
	t.Helper()
	ws = filepath.Join(e.base, "ws")
	if err := os.Mkdir(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	agentUID, agentGID = os.Getuid(), os.Getgid()
	if !e.rootless {
		agentUID, agentGID = 1000, 1000
		if err := os.Chown(ws, agentUID, agentGID); err != nil {
			t.Fatal(err)
		}
	}
	return ws, agentUID, agentGID
}

// TestIntegration starts a real gVisor sandbox with runsc. It runs as root
// or as a user with subordinate IDs (rootless). Set SANDPIT_TEST_RUNSC=1.
func TestIntegration(t *testing.T) {
	e := newTestEnv(t, "")
	ctx, p, d, rootfs, rootless := e.ctx, e.p, e.d, e.rootfs, e.rootless
	vmm, initBin, settings := e.vmm, e.init, e.settings

	// The workspace, at the same path in the guest.
	ws, agentUID, agentGID := e.workspace(t)
	id := randomID(t)
	data := p.SandboxDataDir(id)
	shadowHost := filepath.Join(data, vmmconf.ShadowDir, "0")
	spec := &backend.Spec{
		ID:   id,
		Name: "itest",
		Image: backend.Image{
			Ref:       "busybox",
			RootfsDir: rootfs,
			Env:       []string{"PATH=/bin:/usr/bin:/sbin:/usr/sbin", "FOO=bar"},
		},
		Mounts:    []backend.Mount{{Source: ws, Destination: ws}},
		Shadows:   []backend.Shadow{{GuestPath: ws + "/node_modules", HostDir: shadowHost}},
		Resources: backend.Resources{CPUs: 1, MemoryBytes: 512 << 20},
		Guest:     guestproto.Config{AgentUser: "agent", AgentUID: agentUID, AgentGID: agentGID},
		CACertPEM: []byte("test-ca\n"),
	}
	if err := d.Prepare(ctx, spec); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := d.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	t.Logf("Start took %v", time.Since(started))
	t.Cleanup(func() {
		_ = d.Stop(ctx, id, time.Second)
		if err := d.Remove(ctx, id); err != nil {
			t.Errorf("Remove: %v", err)
		}
	})
	if err := d.Start(ctx, spec); err == nil {
		t.Error("a second Start of a running sandbox worked")
	}

	st, err := d.Status(ctx, id)
	if err != nil || st.State != backend.StateRunning || st.HelperPID <= 1 || st.GuestPID <= 1 {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	gw := startGateway(t, d, id)
	if gw.hello.SandboxID != id || gw.hello.HelperPID <= 0 {
		t.Errorf("helper hello = %+v", gw.hello)
	}
	g := dialTestGuest(t, d, id)
	if _, err := g.cl.Call(guestproto.Request{Op: guestproto.OpHealth}); err != nil {
		t.Fatal(err)
	}

	t.Run("tcp", func(t *testing.T) {
		g.t = t
		out, _ := g.op("", "dial-tcp", "203.0.113.7:8080", "hello")
		if out != "echo:hello" {
			t.Fatalf("reply %q", out)
		}
		h := gw.header(t, helperproto.TypeTCP)
		if h.Dst != netip.MustParseAddrPort("203.0.113.7:8080") || h.Src.Addr() != netconf.GuestIP {
			t.Errorf("header %+v", h)
		}
		out, _ = g.op("", "dial-tcp", netconf.GatewayIP.String()+":3128", "proxy")
		if out != "echo:proxy" {
			t.Fatalf("reply %q", out)
		}
		if h := gw.header(t, helperproto.TypeTCP); h.Dst.Port() != 3128 || h.Dst.Addr() != netconf.GatewayIP {
			t.Errorf("header %+v", h)
		}
	})
	t.Run("dns", func(t *testing.T) {
		g.t = t
		if out, _ := g.op("", "dns-udp", "q1"); out != "answer:q1" {
			t.Fatalf("UDP answer %q", out)
		}
		h := gw.header(t, helperproto.TypeDNS)
		if h.Transport != "udp" || h.Dst != netip.AddrPortFrom(netconf.GatewayIP, 53) {
			t.Errorf("header %+v", h)
		}
		if out, _ := g.op("", "dns-udp", "drop"); out != "timeout" {
			t.Errorf("dropped query got %q", out)
		}
		gw.header(t, helperproto.TypeDNS)
		if out, _ := g.op("", "dns-tcp", "q2"); out != "answer:q2" {
			t.Fatalf("TCP answer %q", out)
		}
		if h := gw.header(t, helperproto.TypeDNS); h.Transport != "tcp" {
			t.Errorf("header %+v", h)
		}
	})
	t.Run("udp dropped", func(t *testing.T) {
		g.t = t
		for _, addr := range []string{netconf.GatewayIP.String() + ":9999", "198.51.100.1:123"} {
			if out, _ := g.op("", "udp-send", addr); out != "timeout" {
				t.Errorf("UDP to %s got %q", addr, out)
			}
		}
		resp, err := gw.sess.Control(helperproto.ControlRequest{Op: helperproto.OpStats})
		if err != nil {
			t.Fatal(err)
		}
		if resp.UDPDropped < 2 || resp.TCPFlows < 2 || resp.DNSQueries < 3 {
			t.Errorf("stats %+v", resp)
		}
		resp, err = gw.sess.Control(helperproto.ControlRequest{Op: helperproto.OpStatus})
		if err != nil || resp.State != "running" || resp.GuestPID != st.GuestPID {
			t.Errorf("status %+v, %v", resp, err)
		}
	})
	t.Run("files", func(t *testing.T) {
		g.t = t
		agent := fmt.Sprintf("%d:%d", agentUID, agentGID)
		if out := g.sh(agent, "echo hi > "+ws+"/f && id -u"); out != strconv.Itoa(agentUID) {
			t.Errorf("id -u = %q", out)
		}
		var fst syscall.Stat_t
		if err := syscall.Stat(filepath.Join(ws, "f"), &fst); err != nil {
			t.Fatal(err)
		}
		if int(fst.Uid) != agentUID || int(fst.Gid) != agentGID {
			t.Errorf("the workspace file belongs to %d:%d on the host, want %d:%d", fst.Uid, fst.Gid, agentUID, agentGID)
		}
		// The host sees the host file in the guest.
		if err := os.WriteFile(filepath.Join(ws, "from-host"), []byte("host\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if out := g.sh(agent, "cat "+ws+"/from-host"); out != "host" {
			t.Errorf("host file in the guest: %q", out)
		}
		// The shadow folder keeps its data out of the workspace.
		g.sh(agent, "echo s > "+ws+"/node_modules/x")
		if _, err := os.Lstat(filepath.Join(ws, "node_modules", "x")); err == nil {
			t.Error("the shadow file is in the host workspace")
		}
		if b, err := os.ReadFile(filepath.Join(shadowHost, "x")); err != nil || string(b) != "s\n" {
			t.Errorf("shadow file: %q, %v", b, err)
		}
		if out := g.sh("", "cat /etc/resolv.conf"); out != "nameserver "+netconf.GatewayIP.String() {
			t.Errorf("resolv.conf %q", out)
		}
		if out := g.sh("", "cat /etc/hosts"); !strings.Contains(out, netconf.GatewayName) {
			t.Errorf("hosts %q", out)
		}
		if out := g.sh("", "hostname"); out != "itest" {
			t.Errorf("hostname %q", out)
		}
		if out := g.sh("", "cat /.sandpit/ca.pem"); out != "test-ca" {
			t.Errorf("ca.pem %q", out)
		}
		if out := g.sh("", "echo $FOO"); out != "bar" {
			t.Errorf("FOO=%q", out)
		}
		if out, code := g.op("", "run", "/bin/sh", "-c", "touch /.sandpit/x"); code == 0 {
			t.Errorf("/.sandpit is writable: %s", out)
		}
		if out := g.sh("", "id -u"); out != "0" {
			t.Errorf("init user %q", out)
		}
		// The guest cannot see host processes.
		if out := g.sh("", "ls /proc | grep -c '^[0-9]'"); out == "" || out == "0" {
			t.Errorf("guest processes: %q", out)
		}
		g.sh("", "mkdir -p /persist && echo p1 > /persist/file")
		// Changes for the export after the stop.
		g.sh("", fmt.Sprintf("rm /bin/cal && mkdir -p /opt/x && echo o > /opt/x/f && chown %d:%d /opt/x/f", agentUID, agentGID))
	})
	if mode := cgroupMode(); !rootless && mode != "" {
		f := filepath.Join(cgroupRoot, "sandpit", id, "memory.max")
		if mode == "v1" {
			f = filepath.Join(cgroupRoot, "memory", "sandpit", id, "memory.limit_in_bytes")
		}
		b, err := os.ReadFile(f)
		if err != nil || strings.TrimSpace(string(b)) != strconv.Itoa(512<<20) {
			t.Errorf("the memory limit of the sandbox cgroup (%s): %q, %v", f, b, err)
		}
	}
	if n, err := d.DiskUsage(ctx, id); err != nil || n <= 0 {
		t.Errorf("DiskUsage = %d, %v", n, err)
	}
	g.t = t

	// A new driver finds the running helper, as after a daemon restart.
	drv2, err := New(Options{Paths: p, Settings: settings, VMMPath: vmm, InitPath: initBin})
	if err != nil {
		t.Fatal(err)
	}
	d2 := drv2.(*driver)
	if st2, err := d2.Status(ctx, id); err != nil || st2.State != backend.StateRunning || st2.HelperPID != st.HelperPID {
		t.Fatalf("Status of a new driver = %+v, %v", st2, err)
	}
	gw2 := startGateway(t, d2, id)
	select {
	case <-gw.sess.Done():
	case <-time.After(5 * time.Second):
		t.Error("a new helper session did not replace the old one")
	}
	if out, _ := g.op("", "dial-tcp", "203.0.113.9:80", "again"); out != "echo:again" {
		t.Errorf("reply on the new session %q", out)
	}
	gw2.header(t, helperproto.TypeTCP)

	stopStart := time.Now()
	if err := d.Stop(ctx, id, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	t.Logf("Stop took %v", time.Since(stopStart))
	if time.Since(stopStart) > 8*time.Second {
		t.Errorf("Stop took %v: the graceful stop did not work", time.Since(stopStart))
	}
	if st, err := d.Status(ctx, id); err != nil || st.State != backend.StateStopped {
		t.Fatalf("Status after Stop = %+v, %v", st, err)
	}
	if _, err := d.DialGuest(ctx, id); !errors.Is(err, backend.ErrNotRunning) {
		t.Errorf("DialGuest after Stop: %v", err)
	}
	run := p.SandboxRuntimeDir(id)
	for _, f := range []string{vmmconf.PIDFile, vmmconf.SocketFile, vmmconf.GuestPIDs} {
		if _, err := os.Lstat(filepath.Join(run, f)); err == nil {
			t.Errorf("%s is still there after Stop", f)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(run, vmmconf.RunscDir)); len(entries) != 0 {
		for _, e := range entries {
			t.Errorf("runsc state is still there after Stop: %s", e.Name())
		}
	}
	if err := d.Stop(ctx, id, time.Second); err != nil {
		t.Errorf("Stop of a stopped sandbox: %v", err)
	}
	t.Run("export", func(t *testing.T) { checkExport(t, d, id, agentUID) })

	// The second start keeps the files of the overlay.
	if err := d.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	startGateway(t, d, id)
	g = dialTestGuest(t, d, id)
	if out := g.sh("", "cat /persist/file"); out != "p1" {
		t.Errorf("the overlay file after a restart: %q", out)
	}
	if out := g.sh(fmt.Sprintf("%d:%d", agentUID, agentGID), "cat "+ws+"/node_modules/x"); out != "s" {
		t.Errorf("the shadow file after a restart: %q", out)
	}

	// A stop through the helper only: the guest does not answer the agent
	// socket, so the driver goes on to the helper and then the kill.
	// The folder belongs to guest root, so RemoveTree removes the socket.
	if err := d.RemoveTree(ctx, filepath.Join(run, vmmconf.GuestDir, vmmconf.AgentSocket)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DialGuest(ctx, id); !errors.Is(err, backend.ErrNotRunning) {
		t.Fatalf("DialGuest with no agent socket: %v", err)
	}
	stopStart = time.Now()
	if err := d.Stop(ctx, id, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	t.Logf("Stop with no agent socket took %v", time.Since(stopStart))
	if st, _ := d.Status(ctx, id); st.State != backend.StateStopped {
		t.Fatalf("Status after the second Stop = %+v", st)
	}
	if err := d.Remove(ctx, id); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{data, run} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("Remove left %s: %v", p, err)
		}
	}
}

// checkExport exports the changes of the stopped sandbox id and checks the
// changes of the "files" subtest in the layer.
func checkExport(t *testing.T, d *driver, id string, agentUID int) {
	var buf bytes.Buffer
	st, err := d.ExportChanges(context.Background(), id, backend.ExportOptions{Exclude: []string{"/persist/none"}}, &buf)
	if err != nil {
		t.Fatal(err)
	}
	got, order := readLayer(t, buf.Bytes())
	t.Logf("the layer has %d entries, %d bytes: %q", st.Entries, st.Bytes, order)
	if st.Entries != int64(len(order)) || st.Bytes != int64(buf.Len()) {
		t.Errorf("stats = %+v", st)
	}
	if e, ok := got["bin/.wh.cal"]; !ok || e.typ != tar.TypeReg {
		t.Error("the layer has no whiteout of /bin/cal")
	}
	if e := got["persist/file"]; e.data != "p1\n" || e.uid != 0 || e.gid != 0 {
		t.Errorf("persist/file: %+v", e)
	}
	if e := got["opt/x/f"]; e.data != "o\n" || e.uid != agentUID {
		t.Errorf("opt/x/f: %+v, want the owner %d", e, agentUID)
	}
	if _, ok := got["bin/cal"]; ok {
		t.Error("the layer has the deleted file")
	}
}

// TestIntegrationSandpitInit boots the real guest agent (cmd/sandpit-init)
// in gVisor: Start waits for its OpHello, an exec runs as the agent user,
// and Stop uses OpShutdown. SANDPIT_TEST_SANDPIT_INIT gives a built binary.
func TestIntegrationSandpitInit(t *testing.T) {
	if os.Getenv("SANDPIT_TEST_RUNSC") != "1" {
		t.Skip("set SANDPIT_TEST_RUNSC=1 to run the gVisor integration test")
	}
	initBin := os.Getenv("SANDPIT_TEST_SANDPIT_INIT")
	if initBin == "" {
		testBinaries(t)
		initBin = filepath.Join(testBinDir, "sandpit-init")
		cmd := exec.Command("go", "build", "-trimpath", "-o", initBin, "github.com/itbm/sandpit/cmd/sandpit-init")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build sandpit-init: %v\n%s", err, b)
		}
	}
	e := newTestEnv(t, initBin)
	ctx, d := e.ctx, e.d
	ws, agentUID, agentGID := e.workspace(t)
	id := randomID(t)
	spec := &backend.Spec{
		ID:     id,
		Name:   "realinit",
		Image:  backend.Image{Ref: "busybox", RootfsDir: e.rootfs, Env: []string{"PATH=/bin:/usr/bin:/sbin:/usr/sbin"}},
		Mounts: []backend.Mount{{Source: ws, Destination: ws}},
		Guest: guestproto.Config{
			AgentUser: "agent",
			AgentUID:  agentUID,
			AgentGID:  agentGID,
			AgentHome: "/home/agent",
			Workdir:   ws,
			Env:       map[string]string{"FOO": "bar"},
		},
		CACertPEM: []byte("test-ca\n"),
	}
	if err := d.Prepare(ctx, spec); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := d.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	t.Logf("Start took %v", time.Since(started))
	t.Cleanup(func() {
		_ = d.Stop(ctx, id, time.Second)
		if err := d.Remove(ctx, id); err != nil {
			t.Errorf("Remove: %v", err)
		}
	})
	startGateway(t, d, id)
	conn, err := d.DialGuest(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	cl, hello, err := guestproto.NewClient(conn)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	t.Logf("agent hello: %+v", hello)
	if _, err := cl.Call(guestproto.Request{Op: guestproto.OpHealth}); err != nil {
		t.Fatal(err)
	}

	// An exec as the agent user, with its output.
	resp, err := cl.Call(guestproto.Request{
		Op:     guestproto.OpExecStart,
		ExecID: "t1",
		Argv:   []string{"/bin/sh", "-c", "id -u; echo $FOO; touch " + ws + "/by-agent"},
		Cwd:    ws,
	})
	if err != nil {
		t.Fatalf("exec start: %v", err)
	}
	st, _, err := cl.Stream(guestproto.Request{Op: guestproto.OpExecAttach, ExecID: "t1"})
	if err != nil {
		t.Fatalf("exec attach (start answer %+v): %v", resp, err)
	}
	_ = st.SetDeadline(time.Now().Add(30 * time.Second))
	var out strings.Builder
	code := -1
	for code < 0 {
		typ, data, err := guestproto.ReadTyped(st)
		if err != nil {
			t.Fatalf("attach: %v (output %q)", err, out.String())
		}
		switch typ {
		case guestproto.FrameStdout, guestproto.FrameStderr:
			out.Write(data)
		case guestproto.FrameExit:
			var x guestproto.Exit
			if err := json.Unmarshal(data, &x); err != nil {
				t.Fatal(err)
			}
			code = x.ExitCode
		}
	}
	st.Close()
	if want := fmt.Sprintf("%d\nbar\n", agentUID); code != 0 || out.String() != want {
		t.Errorf("exec: exit %d, output %q, want %q", code, out.String(), want)
	}
	var fst syscall.Stat_t
	if err := syscall.Stat(filepath.Join(ws, "by-agent"), &fst); err != nil {
		t.Fatal(err)
	}
	if int(fst.Uid) != agentUID || int(fst.Gid) != agentGID {
		t.Errorf("the file of the agent belongs to %d:%d on the host, want %d:%d", fst.Uid, fst.Gid, agentUID, agentGID)
	}
	cl.Close()

	stopStart := time.Now()
	if err := d.Stop(ctx, id, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	t.Logf("Stop took %v", time.Since(stopStart))
	if time.Since(stopStart) > 8*time.Second {
		t.Errorf("Stop took %v: the graceful stop did not work", time.Since(stopStart))
	}
}
