//go:build unix

package plugin

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc/connectivity"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/pkg/driverplugin"
)

// The fake plug-in program, built once for the tests.
var fakeBuild struct {
	once sync.Once
	dir  string
	bin  string
	sum  string
	err  error
}

func TestMain(m *testing.M) {
	code := m.Run()
	if fakeBuild.dir != "" {
		os.RemoveAll(fakeBuild.dir)
	}
	os.Exit(code)
}

// fakeplug builds the fake plug-in and returns its path and its SHA-256
// digest.
func fakeplug(t *testing.T) (string, string) {
	t.Helper()
	fakeBuild.once.Do(func() {
		dir, err := os.MkdirTemp("", "fakeplug")
		if err != nil {
			fakeBuild.err = err
			return
		}
		fakeBuild.dir = dir
		bin := filepath.Join(dir, "fakeplug")
		out, err := exec.Command("go", "build", "-o", bin, "github.com/itbm-labs/sandpit/internal/backend/plugin/internal/fakeplug").CombinedOutput()
		if err != nil {
			fakeBuild.err = fmt.Errorf("build the fake plug-in: %v\n%s", err, out)
			return
		}
		b, err := os.ReadFile(bin)
		if err != nil {
			fakeBuild.err = err
			return
		}
		sum := sha256.Sum256(b)
		fakeBuild.bin, fakeBuild.sum = bin, hex.EncodeToString(sum[:])
	})
	if fakeBuild.err != nil {
		t.Fatal(fakeBuild.err)
	}
	return fakeBuild.bin, fakeBuild.sum
}

// testEnv is the folders, the event bus and the log of a test.
type testEnv struct {
	t      *testing.T
	base   string
	sock   string
	data   string
	run    string
	state  string
	pstate string
	bus    *events.Bus
	alerts <-chan events.Event
	log    *syncBuffer
	timing timing
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	// A short folder: a Unix socket path has at most about 100 bytes.
	base, err := os.MkdirTemp("", "plg")
	if err != nil {
		t.Fatal(err)
	}
	e := &testEnv{
		t:      t,
		base:   base,
		sock:   filepath.Join(base, "plugins"),
		data:   filepath.Join(base, "data"),
		run:    filepath.Join(base, "run"),
		state:  filepath.Join(base, "fake"),
		pstate: filepath.Join(base, "pstate"),
		bus:    events.NewBus(100),
		log:    &syncBuffer{},
		timing: timing{
			start:          10 * time.Second,
			info:           10 * time.Second,
			poll:           20 * time.Millisecond,
			health:         time.Hour,
			healthTimeout:  time.Second,
			healthFailures: 3,
			restartDelay:   20 * time.Millisecond,
			restartWindow:  time.Hour,
			killWait:       3 * time.Second,
			crashWait:      3 * time.Second,
		},
	}
	for _, d := range []string{e.data, e.run, e.state} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ch, cancel := e.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	e.alerts = ch
	t.Cleanup(func() {
		cancel()
		killHelpers(e.run)
		os.RemoveAll(base)
	})
	return e
}

// killHelpers stops the fake helpers in the runtime folder run.
func killHelpers(run string) {
	ents, _ := os.ReadDir(run)
	for _, ent := range ents {
		if pid := readPID(filepath.Join(run, ent.Name(), "helper.pid")); pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func readPID(p string) int {
	b, err := os.ReadFile(p)
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid
}

func (e *testEnv) options() Options {
	tm := e.timing
	return Options{
		SocketDir:    e.sock,
		SandboxesDir: e.data,
		RuntimeDir:   e.run,
		StateDir:     e.pstate,
		Version:      "test-1",
		Env:          []string{"FAKE_EXTRA=1"},
		Logger:       slog.New(slog.NewTextHandler(e.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Bus:          e.bus,
		timing:       &tm,
	}
}

func (e *testEnv) plugin(args ...string) config.DriverPlugin {
	bin, sum := fakeplug(e.t)
	return config.DriverPlugin{Name: "fake", Path: bin, SHA256: sum, Args: append([]string{"-state", e.state}, args...)}
}

// start starts the fake plug-in with args and closes it at the end of
// the test.
func (e *testEnv) start(args ...string) *Driver {
	e.t.Helper()
	return e.startWith(e.plugin(args...), e.options())
}

func (e *testEnv) startWith(p config.DriverPlugin, o Options) *Driver {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	d := New(ctx, p, o)
	e.t.Cleanup(func() { d.Close() })
	return d
}

// spec returns a spec of the sandbox id in the folders of the test.
func (e *testEnv) spec(id string) *backend.Spec {
	return testSpec(id, e.data, e.run)
}

// socketDirs returns the socket folders of the starts of the plug-in.
func (e *testEnv) socketDirs() ([]string, error) {
	ents, err := os.ReadDir(e.sock)
	var dirs []string
	for _, ent := range ents {
		if ent.IsDir() && strings.HasPrefix(ent.Name(), "fake.") {
			dirs = append(dirs, filepath.Join(e.sock, ent.Name()))
		}
	}
	return dirs, err
}

// calls returns the calls that the fake plug-in recorded.
func (e *testEnv) calls() []string {
	b, _ := os.ReadFile(filepath.Join(e.state, "calls.log"))
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (e *testEnv) hasCall(c string) bool {
	for _, l := range e.calls() {
		if l == c {
			return true
		}
	}
	return false
}

func (e *testEnv) countCalls(prefix string) int {
	n := 0
	for _, l := range e.calls() {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

// alert waits for the next driver-plugin alert.
func (e *testEnv) alert() events.Alert {
	e.t.Helper()
	select {
	case ev := <-e.alerts:
		a, ok := ev.Data.(events.Alert)
		if !ok || a.Kind != events.AlertDriverPlugin {
			e.t.Fatalf("the event is not a driver-plugin alert: %+v", ev)
		}
		if !isClean(a.Message) {
			e.t.Fatalf("the alert message is not clean text: %q", a.Message)
		}
		return a
	case <-time.After(20 * time.Second):
		e.t.Fatal("no driver-plugin alert")
	}
	return events.Alert{}
}

// noAlert checks that the bus has no alert.
func (e *testEnv) noAlert() {
	e.t.Helper()
	select {
	case ev := <-e.alerts:
		e.t.Fatalf("an unexpected alert: %+v", ev.Data)
	default:
	}
}

// waitFor waits until cond is true.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// alive tells if the process pid runs and is not a zombie.
func alive(pid int) bool {
	return pid > 0 && syscall.Kill(pid, 0) == nil && !processGone(pid)
}

// waitRunning waits until the plug-in runs with restarts restarts.
func waitRunning(t *testing.T, d *Driver, restarts int) Snapshot {
	t.Helper()
	var s Snapshot
	waitFor(t, fmt.Sprintf("the plug-in runs after %d restarts", restarts), func() bool {
		s = d.Snapshot()
		return s.State == StateRunning && s.Restarts == restarts
	})
	return s
}

func waitState(t *testing.T, d *Driver, st State) Snapshot {
	t.Helper()
	var s Snapshot
	waitFor(t, "the plug-in state "+string(st), func() bool {
		s = d.Snapshot()
		return s.State == st
	})
	return s
}

const sbID = "0123456789ab"

// startSandbox prepares and starts the sandbox sbID and returns the PID
// of its helper.
func startSandbox(t *testing.T, e *testEnv, d *Driver) int {
	t.Helper()
	ctx := context.Background()
	if err := d.Prepare(ctx, e.spec(sbID)); err != nil {
		t.Fatalf("Prepare = %v", err)
	}
	if err := d.Start(ctx, e.spec(sbID)); err != nil {
		t.Fatalf("Start = %v", err)
	}
	pid := readPID(filepath.Join(e.run, sbID, "helper.pid"))
	if !alive(pid) {
		t.Fatalf("the helper does not run (pid %d)", pid)
	}
	return pid
}

func TestStartAndCalls(t *testing.T) {
	t.Setenv("PLG_TEST_SECRET", "daemon-secret-value")
	e := newEnv(t)
	if err := os.MkdirAll(filepath.Join(e.sock, "fake.old"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(e.sock, "fakeother.x"), 0o700); err != nil {
		t.Fatal(err)
	}
	d := e.start("-token", "arg-secret-value")
	ctx := context.Background()

	s := d.Snapshot()
	if s.State != StateRunning || s.Error != "" || s.Kind != "container" || s.Version != "fake-1" || s.PID <= 0 || s.StartedAt.IsZero() || s.Name != "fake" {
		t.Fatalf("Snapshot = %+v", s)
	}
	wantCaps := []string{"change_export", "disk_build", "disk_file", "review_read", "tree_remove"}
	if strings.Join(s.Capabilities, ",") != strings.Join(wantCaps, ",") {
		t.Fatalf("Capabilities = %v, want %v", s.Capabilities, wantCaps)
	}
	if pid := readPID(filepath.Join(e.state, "plugin.pid")); pid != s.PID {
		t.Fatalf("the plug-in PID is %d, the snapshot has %d", pid, s.PID)
	}

	// The socket folder: one new folder of this start, the old folder of
	// the plug-in removed, and the folder of the other plug-in kept.
	if _, err := os.Stat(filepath.Join(e.sock, "fake.old")); !os.IsNotExist(err) {
		t.Errorf("the old socket folder is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.sock, "fakeother.x")); err != nil {
		t.Errorf("the folder of another plug-in name is gone: %v", err)
	}
	dirs, _ := e.socketDirs()
	if len(dirs) != 1 {
		t.Fatalf("socket folders = %v", dirs)
	}
	if fi, err := os.Stat(dirs[0]); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the socket folder mode: %v, %v", fi, err)
	}
	if fi, err := os.Stat(e.sock); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the plug-in folder mode: %v, %v", fi, err)
	}

	// The clean environment.
	var env []string
	b, _ := os.ReadFile(filepath.Join(e.state, "env.json"))
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"PATH": true, "HOME": true, "TMPDIR": true, "XDG_RUNTIME_DIR": true, "FAKE_EXTRA": true, driverplugin.MagicCookieKey: true}
	got := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
		if !allowed[k] && !strings.HasPrefix(k, "PLUGIN_") {
			t.Errorf("the plug-in got the variable %s", k)
		}
		if strings.Contains(v, "daemon-secret-value") {
			t.Errorf("the plug-in got a variable of the daemon: %s", k)
		}
	}
	if got["PATH"] != basePath || got["FAKE_EXTRA"] != "1" || got[driverplugin.MagicCookieKey] != driverplugin.MagicCookieValue || got["PLUGIN_UNIX_SOCKET_DIR"] != dirs[0] {
		t.Fatalf("environment = %v", got)
	}

	// The host information.
	var host driverplugin.Host
	b, _ = os.ReadFile(filepath.Join(e.state, "info.json"))
	if err := json.Unmarshal(b, &host); err != nil {
		t.Fatal(err)
	}
	if host.Name != "fake" || host.Version != "test-1" || host.Protocol != driverplugin.ProtocolVersion || host.SandboxesDir != e.data || host.RuntimeDir != e.run || host.StateDir != e.pstate {
		t.Fatalf("host = %+v", host)
	}

	// Check.
	if c := d.Check(ctx); !c.Available || c.Name != "fake" || c.Details["fake"] != "1" {
		t.Fatalf("Check = %+v", c)
	}

	// Prepare and Start send the spec.
	pid := startSandbox(t, e, d)
	var ps driverplugin.Spec
	b, _ = os.ReadFile(filepath.Join(e.state, "spec-Start-"+sbID+".json"))
	if err := json.Unmarshal(b, &ps); err != nil {
		t.Fatal(err)
	}
	if ps.ID != sbID || ps.Name != "box" || ps.DataDir != filepath.Join(e.data, sbID) || ps.RuntimeDir != filepath.Join(e.run, sbID) ||
		ps.Image.BaseDisk != "" || ps.Image.RootfsDir == "" || len(ps.Mounts) != 1 || !ps.Docker || ps.Resources.CPUs != 2 ||
		!strings.HasPrefix(string(ps.CACertPEM), "-----BEGIN") || !strings.Contains(string(ps.GuestConfigJSON), `"sandbox_id":"`+sbID+`"`) {
		t.Fatalf("spec = %+v", ps)
	}

	// Status.
	st, err := d.Status(ctx, sbID)
	if err != nil || st.State != backend.StateRunning || st.HelperPID != pid || st.LimitsApplied == nil || !*st.LimitsApplied || st.StartedAt.Unix() != 1700000000 {
		t.Fatalf("Status = %+v, %v", st, err)
	}

	// DialHelper checks the hello, and helperproto.Client reads it again.
	conn, err := d.DialHelper(ctx, sbID)
	if err != nil {
		t.Fatalf("DialHelper = %v", err)
	}
	sess, hello, err := helperproto.Client(conn)
	if err != nil {
		t.Fatalf("helperproto.Client = %v", err)
	}
	if hello.SandboxID != sbID || hello.Backend != "fake" || hello.HelperPID != pid {
		t.Fatalf("hello = %+v", hello)
	}
	sess.Close()

	// DialGuest.
	gc, err := d.DialGuest(ctx, sbID)
	if err != nil {
		t.Fatalf("DialGuest = %v", err)
	}
	line, _ := bufio.NewReader(gc).ReadString('\n')
	gc.Close()
	if line != "fake-guest "+sbID+"\n" {
		t.Fatalf("the guest line = %q", line)
	}

	if n, err := d.DiskUsage(ctx, sbID); err != nil || n != 4242 {
		t.Fatalf("DiskUsage = %d, %v", n, err)
	}
	if err := d.UnpackLayers(ctx, []string{"/l/1", "/l/2"}, "/dst"); err != nil || !e.hasCall("UnpackLayers /l/1,/l/2 /dst") {
		t.Fatalf("UnpackLayers = %v, calls %q", err, e.calls())
	}

	// The optional interfaces.
	be := d.Backend()
	if be.Name() != "fake" {
		t.Fatalf("Name = %q", be.Name())
	}
	ce, ok := be.(backend.ChangeExporter)
	if !ok {
		t.Fatal("Backend is not a ChangeExporter")
	}
	var out strings.Builder
	stats, err := ce.ExportChanges(ctx, sbID, backend.ExportOptions{Exclude: []string{"/workspace"}}, &out)
	if err != nil || out.String() != "export-"+sbID || stats.Entries != 1 || len(stats.Skipped) != 1 || !isClean(stats.Skipped[0]) {
		t.Fatalf("ExportChanges = %+v, %q, %v", stats, out.String(), err)
	}
	rr, ok := be.(backend.ReviewReader)
	if !ok {
		t.Fatal("Backend is not a ReviewReader")
	}
	out.Reset()
	if err := rr.ReviewList(ctx, sbID, &out); err != nil || out.String() != "list-"+sbID {
		t.Fatalf("ReviewList = %q, %v", out.String(), err)
	}
	out.Reset()
	if err := rr.ReviewGet(ctx, sbID, []string{"a", "b"}, &out); err != nil || out.String() != "get-a,b" {
		t.Fatalf("ReviewGet = %q, %v", out.String(), err)
	}
	dm, ok := be.(backend.DiskMover)
	if !ok {
		t.Fatal("Backend is not a DiskMover")
	}
	if p, err := dm.DiskFile(sbID); err != nil || p != filepath.Join(e.data, sbID, "disk.img") {
		t.Fatalf("DiskFile = %q, %v", p, err)
	}
	digest := "sha256:" + strings.Repeat("2", 64)
	if err := be.(templates.DiskBuilder).BuildDisk(ctx, []templates.Layer{{Path: "/l/1", Digest: digest}}, "/dst/base.img"); err != nil || !e.hasCall("BuildDisk "+digest+" /dst/base.img") {
		t.Fatalf("BuildDisk = %v, calls %q", err, e.calls())
	}
	tree := filepath.Join(e.base, "tree")
	if err := os.MkdirAll(filepath.Join(tree, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := be.(templates.TreeRemover).RemoveTree(ctx, tree); err != nil || !e.hasCall("RemoveTree "+tree) {
		t.Fatalf("RemoveTree = %v, calls %q", err, e.calls())
	}
	if _, err := os.Stat(tree); !os.IsNotExist(err) {
		t.Fatal("the plug-in did not remove the tree")
	}
	if be.(backend.DiskImager).UsesBaseDisk() || be.(backend.DeviceDiskLimit).DeviceDiskLimit() {
		t.Fatal("the plug-in has no base_disk or device_disk_limit capability")
	}

	// Stop, with a timeout above the limit of the protocol.
	if err := d.Stop(ctx, sbID, 48*time.Hour); err != nil || !e.hasCall("Stop "+sbID+" 24h0m0s") {
		t.Fatalf("Stop = %v, calls %q", err, e.calls())
	}
	if st, err := d.Status(ctx, sbID); err != nil || st.State != backend.StateStopped {
		t.Fatalf("Status after Stop = %+v, %v", st, err)
	}
	if _, err := d.DialHelper(ctx, sbID); !errors.Is(err, backend.ErrNotRunning) {
		t.Fatalf("DialHelper of a stopped sandbox = %v, want ErrNotRunning", err)
	}
	if err := d.Remove(ctx, sbID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.data, sbID)); !os.IsNotExist(err) {
		t.Fatal("Remove did not remove the data folder")
	}

	// The daemon log and the plug-in log hold no argument.
	logs := e.log.String()
	if strings.Contains(logs, "arg-secret-value") || strings.Contains(logs, "daemon-secret-value") {
		t.Fatalf("the daemon log holds a secret: %s", logs)
	}
	if !strings.Contains(logs, "the driver plug-in started") {
		t.Fatalf("the daemon log has no start line: %s", logs)
	}
	plog, err := os.ReadFile(filepath.Join(e.sock, "fake.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plog), "arg-secret-value") {
		t.Fatal("the plug-in log holds an argument")
	}

	// Close stops the plug-in and removes its socket folder.
	ppid := s.PID
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if s := d.Snapshot(); s.State != StateStopped || s.PID != 0 {
		t.Fatalf("Snapshot after Close = %+v", s)
	}
	if alive(ppid) {
		t.Fatal("the plug-in runs after Close")
	}
	if dirs, _ := e.socketDirs(); len(dirs) != 0 {
		t.Fatalf("socket folders after Close = %v", dirs)
	}
	if _, err := d.Status(ctx, sbID); !errors.Is(err, driverplugin.ErrUnavailable) {
		t.Fatalf("Status after Close = %v, want ErrUnavailable", err)
	}
	e.noAlert()
}

// TestCapabilities checks a plug-in with no optional interface, and a
// plug-in with the capabilities base_disk and device_disk_limit.
func TestCapabilities(t *testing.T) {
	ctx := context.Background()
	t.Run("base", func(t *testing.T) {
		e := newEnv(t)
		d := e.start("-optional=false")
		if s := d.Snapshot(); s.State != StateRunning || len(s.Capabilities) != 0 {
			t.Fatalf("Snapshot = %+v", s)
		}
		be := d.Backend()
		if _, ok := be.(backend.ChangeExporter); ok {
			t.Error("Backend is a ChangeExporter")
		}
		if _, ok := be.(backend.ReviewReader); ok {
			t.Error("Backend is a ReviewReader")
		}
		if _, ok := be.(backend.DiskMover); ok {
			t.Error("Backend is a DiskMover")
		}
		if err := d.BuildDisk(ctx, nil, "/dst"); !errors.Is(err, driverplugin.ErrUnsupported) {
			t.Errorf("BuildDisk = %v, want ErrUnsupported", err)
		}
		tree := filepath.Join(e.base, "tree")
		if err := os.MkdirAll(tree, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := d.RemoveTree(ctx, tree); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(tree); !os.IsNotExist(err) || e.countCalls("RemoveTree") != 0 {
			t.Fatal("the daemon did not remove the tree itself")
		}
	})
	t.Run("base disk", func(t *testing.T) {
		e := newEnv(t)
		d := e.start("-caps", "base_disk,device_disk_limit")
		if !d.UsesBaseDisk() || !d.DeviceDiskLimit() {
			t.Fatal("the capabilities base_disk and device_disk_limit are not set")
		}
		if err := d.Prepare(ctx, e.spec(sbID)); err != nil {
			t.Fatal(err)
		}
		var ps driverplugin.Spec
		b, _ := os.ReadFile(filepath.Join(e.state, "spec-Prepare-"+sbID+".json"))
		if err := json.Unmarshal(b, &ps); err != nil {
			t.Fatal(err)
		}
		if ps.Image.BaseDisk != e.spec(sbID).Image.BaseDisk {
			t.Fatalf("BaseDisk = %q", ps.Image.BaseDisk)
		}
	})
}

// TestCrashAndRestart stops the plug-in two times: the driver starts it
// again after the first stop, and stays failed after the second stop.
// The helper of the sandbox keeps running.
func TestCrashAndRestart(t *testing.T) {
	e := newEnv(t)
	d := e.start()
	ctx := context.Background()
	helper := startSandbox(t, e, d)
	first := d.Snapshot()

	if err := syscall.Kill(first.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	a := e.alert()
	if a.Details["plugin"] != "fake" || a.Details["reason"] != "exited" || a.Details["action"] != "restart" {
		t.Fatalf("alert = %+v", a)
	}
	s := waitRunning(t, d, 1)
	if s.PID == first.PID || !alive(s.PID) {
		t.Fatalf("Snapshot after the restart = %+v", s)
	}
	if !alive(helper) {
		t.Fatal("the helper stopped with the plug-in")
	}
	if dirs, _ := e.socketDirs(); len(dirs) != 1 {
		t.Fatalf("socket folders after the restart = %v", dirs)
	}
	if st, err := d.Status(ctx, sbID); err != nil || st.State != backend.StateRunning || st.HelperPID != helper {
		t.Fatalf("Status after the restart = %+v, %v", st, err)
	}
	conn, err := d.DialHelper(ctx, sbID)
	if err != nil {
		t.Fatalf("DialHelper after the restart = %v", err)
	}
	conn.Close()

	// The second stop in the restart window.
	if err := syscall.Kill(s.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	a = e.alert()
	if a.Details["reason"] != "exited" || a.Details["action"] != "none" {
		t.Fatalf("second alert = %+v", a)
	}
	s = waitState(t, d, StateFailed)
	if s.Error == "" || s.PID != 0 || s.Restarts != 1 || !isClean(s.Error) {
		t.Fatalf("Snapshot after the second stop = %+v", s)
	}
	if _, err := d.Status(ctx, sbID); !errors.Is(err, driverplugin.ErrUnavailable) {
		t.Fatalf("Status of a failed plug-in = %v, want ErrUnavailable", err)
	}
	if c := d.Check(ctx); c.Available || c.Reason == "" || !isClean(c.Reason) {
		t.Fatalf("Check of a failed plug-in = %+v", c)
	}
	if !alive(helper) {
		t.Fatal("the helper stopped with the plug-in")
	}
	time.Sleep(100 * time.Millisecond)
	if s := d.Snapshot(); s.State != StateFailed {
		t.Fatalf("the driver started the plug-in a third time: %+v", s)
	}
	e.noAlert()
}

// TestLaunchWaitsForAdoption checks that the driver sees the stop of a
// new process that stops before the driver uses it: the watch of the
// process starts only after the driver uses it.
func TestLaunchWaitsForAdoption(t *testing.T) {
	e := newEnv(t)
	d := e.start()
	np, err := d.launch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(np.pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the new process ends", func() bool { return !alive(np.pid) })
	time.Sleep(5 * e.timing.poll)

	// Use the new process, as a restart does.
	d.mu.Lock()
	old := d.proc
	d.proc = np
	np.adopted()
	d.mu.Unlock()
	old.requestStop()

	if a := e.alert(); a.Details["reason"] != "exited" || a.Details["action"] != "restart" {
		t.Fatalf("alert = %+v", a)
	}
	s := waitRunning(t, d, 1)
	if s.PID == np.pid || !alive(s.PID) {
		t.Fatalf("Snapshot = %+v", s)
	}
}

// TestCloseDuringRestart checks that Close does not wait for the
// information of a plug-in that starts again.
func TestCloseDuringRestart(t *testing.T) {
	e := newEnv(t)
	e.timing.info = time.Hour
	d := e.start()
	// The next Info call of the plug-in does not return.
	writeTestFile(t, filepath.Join(e.state, "info-hang"), "")
	_ = syscall.Kill(d.Snapshot().PID, syscall.SIGKILL)
	e.alert()
	waitFor(t, "the restarted plug-in gets the Info call", func() bool {
		_, err := os.Stat(filepath.Join(e.state, "info-hang"))
		return os.IsNotExist(err)
	})
	pid := readPID(filepath.Join(e.state, "plugin.pid"))

	done := make(chan struct{})
	go func() {
		d.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Close waited for the Info call of the restart")
	}
	if s := d.Snapshot(); s.State != StateStopped {
		t.Fatalf("Snapshot = %+v", s)
	}
	waitFor(t, "the restarted plug-in ends", func() bool { return !alive(pid) })
	if dirs, _ := e.socketDirs(); len(dirs) != 0 {
		t.Fatalf("socket folders after Close = %v", dirs)
	}
}

// TestRestartWindow checks that a stop after the restart window counts
// as a first stop.
func TestRestartWindow(t *testing.T) {
	e := newEnv(t)
	e.timing.restartWindow = 300 * time.Millisecond
	d := e.start()
	_ = syscall.Kill(d.Snapshot().PID, syscall.SIGKILL)
	e.alert()
	s := waitRunning(t, d, 1)
	time.Sleep(400 * time.Millisecond)
	_ = syscall.Kill(s.PID, syscall.SIGKILL)
	if a := e.alert(); a.Details["action"] != "restart" {
		t.Fatalf("alert after the window = %+v", a)
	}
	s = waitRunning(t, d, 2)
	// A slow host can need more than the short window for the next stop.
	d.mu.Lock()
	d.t.restartWindow = time.Hour
	d.mu.Unlock()
	_ = syscall.Kill(s.PID, syscall.SIGKILL)
	if a := e.alert(); a.Details["action"] != "none" {
		t.Fatalf("alert in the window = %+v", a)
	}
	waitState(t, d, StateFailed)
}

// TestCrashInCall stops the plug-in during calls. A call that can run
// twice runs again on the new process; Start does not run again.
func TestCrashInCall(t *testing.T) {
	e := newEnv(t)
	e.timing.restartWindow = time.Nanosecond
	d := e.start()
	ctx := context.Background()
	helper := startSandbox(t, e, d)
	crash := filepath.Join(e.state, "crash-next")

	writeTestFile(t, crash, "")
	st, err := d.Status(ctx, sbID)
	if err != nil || st.State != backend.StateRunning || st.HelperPID != helper {
		t.Fatalf("Status with a crash = %+v, %v", st, err)
	}
	if n := e.countCalls("Status " + sbID); n != 2 {
		t.Fatalf("the plug-in got %d Status calls, want 2", n)
	}
	waitRunning(t, d, 1)
	if a := e.alert(); a.Details["reason"] != "exited" {
		t.Fatalf("alert = %+v", a)
	}

	before := e.countCalls("Start " + sbID)
	writeTestFile(t, crash, "")
	err = d.Start(ctx, e.spec(sbID))
	if !errors.Is(err, driverplugin.ErrUnavailable) {
		t.Fatalf("Start with a crash = %v, want ErrUnavailable", err)
	}
	var pe *Error
	if !errors.As(err, &pe) || !isClean(err.Error()) {
		t.Fatalf("the error is not a clean *Error: %v", err)
	}
	if n := e.countCalls("Start " + sbID); n != before+1 {
		t.Fatalf("the plug-in got %d more Start calls, want 1", n-before)
	}
	waitRunning(t, d, 2)
	e.alert()
}

// TestCallOnClosedConnection makes calls after the driver closed the
// connection to a process that stopped, and before it saw the new process.
// gRPC then gives the status Canceled, but nobody cancelled the call.
func TestCallOnClosedConnection(t *testing.T) {
	e := newEnv(t)
	e.timing.restartWindow = time.Nanosecond
	e.timing.poll = 200 * time.Millisecond
	d := e.start()
	ctx := context.Background()
	helper := startSandbox(t, e, d)
	// stop does the first part of process.terminate.
	stop := func(restarts int) {
		t.Helper()
		waitRunning(t, d, restarts)
		d.mu.Lock()
		p := d.proc
		d.mu.Unlock()
		if err := syscall.Kill(p.pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		if err := p.conn.Close(); err != nil {
			t.Fatal(err)
		}
	}

	stop(0)
	st, err := d.Status(ctx, sbID)
	if err != nil || st.State != backend.StateRunning || st.HelperPID != helper {
		t.Errorf("Status = %+v, %v", st, err)
	}
	waitRunning(t, d, 1)
	e.alert()

	// Start does not run again, and its error tells the reason.
	stop(1)
	err = d.Start(ctx, e.spec(sbID))
	if !errors.Is(err, driverplugin.ErrUnavailable) || errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want ErrUnavailable", err)
	}
	waitRunning(t, d, 2)
	e.alert()

	// A call that the caller cancels keeps its error.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := d.Status(cctx, sbID); !errors.Is(err, context.Canceled) {
		t.Errorf("Status with a cancelled context = %v", err)
	}
}

// TestCallDuringSlowStop makes a call while the driver waits for the pipes
// of a process that stopped. A helper keeps one of them open, so the wait
// takes longer than crashWait.
func TestCallDuringSlowStop(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only on Linux does the driver see the end of a process while a helper keeps its pipe open (processGone)")
	}
	e := newEnv(t)
	e.timing.killWait = 2 * time.Second
	e.timing.crashWait = 100 * time.Millisecond
	writeTestFile(t, filepath.Join(e.state, "keep-stderr"), "")
	d := e.start()
	helper := startSandbox(t, e, d)
	d.mu.Lock()
	p := d.proc
	d.mu.Unlock()
	if err := syscall.Kill(p.pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the closed connection", func() bool { return p.conn.GetState() == connectivity.Shutdown })
	st, err := d.Status(context.Background(), sbID)
	if err != nil || st.State != backend.StateRunning || st.HelperPID != helper {
		t.Errorf("Status = %+v, %v", st, err)
	}
	waitRunning(t, d, 1)
	e.alert()
}

func writeTestFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestHealthCheck stops a plug-in that does not answer the health check.
func TestHealthCheck(t *testing.T) {
	e := newEnv(t)
	e.timing.health = 30 * time.Millisecond
	// A busy host can take a part of a second for an answer.
	e.timing.healthTimeout = time.Second
	e.timing.healthFailures = 2
	d := e.start()
	pid := d.Snapshot().PID
	time.Sleep(300 * time.Millisecond)
	if s := d.Snapshot(); s.State != StateRunning || s.Restarts != 0 {
		t.Fatalf("a healthy plug-in: %+v", s)
	}
	e.noAlert()

	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	defer syscall.Kill(pid, syscall.SIGKILL)
	a := e.alert()
	if a.Details["reason"] != "health" || a.Details["action"] != "restart" {
		t.Fatalf("alert = %+v", a)
	}
	s := waitRunning(t, d, 1)
	if s.PID == pid {
		t.Fatal("the plug-in has the old PID")
	}
	waitFor(t, "the old plug-in ends", func() bool { return !alive(pid) })
	if !strings.Contains(e.log.String(), "did not answer the health check") {
		t.Fatalf("the daemon log has no health line: %s", e.log.String())
	}
}

// TestHandshakeRefused checks that the driver does not connect to an
// address that is not a Unix socket in the socket folder.
func TestHandshakeRefused(t *testing.T) {
	for _, c := range []struct{ mode, want string }{
		{"tcp", "TCP address"},
		{"unix-outside", "not in its socket folder"},
	} {
		t.Run(c.mode, func(t *testing.T) {
			e := newEnv(t)
			d := e.start("-mode", c.mode)
			s := d.Snapshot()
			if s.State != StateFailed || !strings.Contains(s.Error, c.want) || s.PID != 0 {
				t.Fatalf("Snapshot = %+v", s)
			}
			a := e.alert()
			if a.Details["reason"] != "start" || a.Details["action"] != "none" || !strings.Contains(a.Message, c.want) {
				t.Fatalf("alert = %+v", a)
			}
			if _, err := os.Stat(filepath.Join(e.state, "connected")); !os.IsNotExist(err) {
				t.Fatal("the driver connected to the address")
			}
			pid := readPID(filepath.Join(e.state, "plugin.pid"))
			waitFor(t, "the plug-in ends", func() bool { return !alive(pid) })
			if ck := d.Check(context.Background()); ck.Available || !strings.Contains(ck.Reason, c.want) {
				t.Fatalf("Check = %+v", ck)
			}
			if _, err := d.Status(context.Background(), sbID); !errors.Is(err, driverplugin.ErrUnavailable) {
				t.Fatalf("Status = %v, want ErrUnavailable", err)
			}
			if dirs, _ := e.socketDirs(); len(dirs) != 0 {
				t.Fatalf("socket folders = %v", dirs)
			}
		})
	}
}

// TestOversize checks replies that are larger than the limits, and a
// request that is larger than its limit.
func TestOversize(t *testing.T) {
	e := newEnv(t)
	d := e.start("-mode", "oversize")
	ctx := context.Background()
	if s := d.Snapshot(); s.State != StateRunning {
		t.Fatalf("Snapshot = %+v", s)
	}
	if c := d.Check(ctx); c.Available || !isClean(c.Reason) || len(c.Reason) > driverplugin.MaxText || !strings.Contains(c.Reason, "did not answer") {
		t.Fatalf("Check with a large reply = %+v", c)
	}
	rr := d.Backend().(backend.ReviewReader)
	var out strings.Builder
	if err := rr.ReviewList(ctx, sbID, &out); !errors.Is(err, driverplugin.ErrLimit) {
		t.Fatalf("ReviewList with a large part = %v, want ErrLimit", err)
	}
	out.Reset()
	if err := rr.ReviewGet(ctx, sbID, []string{"a"}, &out); !errors.Is(err, driverplugin.ErrInvalid) {
		t.Fatalf("ReviewGet with a large part = %v, want ErrInvalid", err)
	}
	if out.Len() != 0 {
		t.Fatalf("ReviewGet wrote %d bytes", out.Len())
	}

	// A guest configuration above its limit does not go to the plug-in.
	spec := e.spec(sbID)
	spec.Guest.Env["BIG"] = strings.Repeat("x", driverplugin.MaxGuestConfig)
	if err := d.Prepare(ctx, spec); !errors.Is(err, driverplugin.ErrInvalid) {
		t.Fatalf("Prepare with a large guest configuration = %v, want ErrInvalid", err)
	}
	if e.countCalls("Prepare") != 0 {
		t.Fatal("the plug-in got the large spec")
	}

	// The plug-in still works.
	if n, err := d.DiskUsage(ctx, sbID); err != nil || n != 4242 {
		t.Fatalf("DiskUsage = %d, %v", n, err)
	}
	if s := d.Snapshot(); s.State != StateRunning || s.Restarts != 0 {
		t.Fatalf("Snapshot = %+v", s)
	}
	e.noAlert()
}

// TestStartFailures checks plug-ins that do not start.
func TestStartFailures(t *testing.T) {
	bin, sum := fakeplug(t)
	for _, c := range []struct {
		name string
		mod  func(e *testEnv, p *config.DriverPlugin, o *Options)
		want string
	}{
		{"digest", func(_ *testEnv, p *config.DriverPlugin, _ *Options) { p.SHA256 = strings.Repeat("0", 64) }, "SHA-256"},
		{"exit", func(_ *testEnv, p *config.DriverPlugin, _ *Options) { p.Args = append(p.Args, "-mode", "exit") }, "start the plug-in"},
		{"timeout", func(_ *testEnv, p *config.DriverPlugin, o *Options) {
			p.Args = append(p.Args, "-mode", "slow")
			o.StartTimeout = 300 * time.Millisecond
		}, "timeout"},
		{"no program", func(e *testEnv, p *config.DriverPlugin, _ *Options) { p.Path = filepath.Join(e.base, "missing") }, "no such file"},
		{"not executable", func(e *testEnv, p *config.DriverPlugin, _ *Options) {
			p.Path = filepath.Join(e.base, "plain")
			writeTestFile(e.t, p.Path, "#!/bin/sh\n")
		}, "execute permission"},
		{"folder", func(e *testEnv, p *config.DriverPlugin, _ *Options) { p.Path = e.base }, "not a regular file"},
		{"bad name", func(_ *testEnv, p *config.DriverPlugin, _ *Options) { p.Name = "Bad" }, "plug-in name"},
		{"relative socket folder", func(_ *testEnv, _ *config.DriverPlugin, o *Options) { o.SocketDir = "plugins" }, "absolute path"},
		{"long socket folder", func(e *testEnv, _ *config.DriverPlugin, o *Options) {
			o.SocketDir = filepath.Join(e.base, strings.Repeat("s", maxSocketPath))
		}, "socket path"},
		{"bad environment", func(_ *testEnv, _ *config.DriverPlugin, o *Options) { o.Env = []string{"PLUGIN_MIN_PORT=1"} }, "cannot set"},
		{"kind", func(e *testEnv, _ *config.DriverPlugin, _ *Options) {
			writeTestFile(e.t, filepath.Join(e.state, "kind"), "Not A Kind")
		}, "information"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			p := config.DriverPlugin{Name: "fake", Path: bin, SHA256: sum, Args: []string{"-state", e.state}}
			o := e.options()
			c.mod(e, &p, &o)
			start := time.Now()
			d := e.startWith(p, o)
			if time.Since(start) > 8*time.Second {
				t.Fatalf("New took %v", time.Since(start))
			}
			s := d.Snapshot()
			if s.State != StateFailed || !strings.Contains(s.Error, c.want) || !isClean(s.Error) {
				t.Fatalf("Snapshot = %+v, want an error with %q", s, c.want)
			}
			if a := e.alert(); a.Details["reason"] != "start" {
				t.Fatalf("alert = %+v", a)
			}
			ck := d.Check(context.Background())
			if ck.Available || !strings.Contains(ck.Reason, c.want) {
				t.Fatalf("Check = %+v", ck)
			}
			if pid := readPID(filepath.Join(e.state, "plugin.pid")); pid > 0 {
				waitFor(t, "the plug-in ends", func() bool { return !alive(pid) })
			}
			if err := d.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestPluginLog checks that the standard error of the plug-in goes to
// its log file as clean text.
func TestPluginLog(t *testing.T) {
	e := newEnv(t)
	d := e.start("-mode", "exit")
	if s := d.Snapshot(); s.State != StateFailed {
		t.Fatalf("Snapshot = %+v", s)
	}
	// The driver copies the standard error in the background, so the text
	// can come after the failed state.
	const line = "the exit mode stops the plug-in"
	var b []byte
	waitFor(t, "the plug-in log has the whole line", func() bool {
		var err error
		if b, err = os.ReadFile(filepath.Join(e.sock, "fake.log")); err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(b), line) && strings.HasSuffix(string(b), "\n")
	})
	waitFor(t, "the daemon log has the line of the plug-in", func() bool {
		return strings.Contains(e.log.String(), line)
	})
	if !strings.Contains(string(b), line+"  [31mnow") || strings.ContainsRune(string(b), 0x1b) {
		t.Fatalf("plug-in log = %q", b)
	}
}

// TestEndpoints checks the endpoint and hello checks of DialHelper and
// DialGuest, and the disk file check.
func TestEndpoints(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		want error
		text string
	}{
		{"outside", []string{"-endpoints", "outside"}, driverplugin.ErrInvalid, "not in the folder"},
		{"symlink", []string{"-endpoints", "symlink"}, driverplugin.ErrInvalid, "not a socket"},
		{"dirlink", []string{"-endpoints", "dirlink"}, driverplugin.ErrInvalid, "folder of the socket path"},
		{"file", []string{"-endpoints", "file"}, driverplugin.ErrInvalid, "not a socket"},
		{"backend", []string{"-helper-backend", "gvisor"}, driverplugin.ErrInvalid, `backend "gvisor"`},
		{"big hello", []string{"-hello", "big"}, driverplugin.ErrInvalid, "hello"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			d := e.start(c.args...)
			startSandbox(t, e, d)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			conn, err := d.DialHelper(ctx, sbID)
			if err == nil {
				conn.Close()
				t.Fatal("DialHelper accepted the endpoint")
			}
			if !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.text) || !isClean(err.Error()) {
				t.Fatalf("DialHelper = %v, want %v with %q", err, c.want, c.text)
			}
			if c.name == "backend" || c.name == "big hello" {
				return
			}
			conn, err = d.DialGuest(ctx, sbID)
			if err == nil {
				conn.Close()
				t.Fatal("DialGuest accepted the endpoint")
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("DialGuest = %v, want %v", err, c.want)
			}
		})
	}

	t.Run("owner", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("needs root to change the owner of the socket")
		}
		e := newEnv(t)
		d := e.start()
		startSandbox(t, e, d)
		if err := os.Lchown(filepath.Join(e.run, sbID, "helper.sock"), 65534, 65534); err != nil {
			t.Fatal(err)
		}
		_, err := d.DialHelper(context.Background(), sbID)
		if !errors.Is(err, driverplugin.ErrInvalid) || !strings.Contains(err.Error(), "belongs to the user") {
			t.Fatalf("DialHelper = %v, want ErrInvalid", err)
		}
	})

	t.Run("disk file", func(t *testing.T) {
		e := newEnv(t)
		d := e.start("-diskfile", "outside")
		_, err := d.Backend().(backend.DiskMover).DiskFile(sbID)
		if !errors.Is(err, driverplugin.ErrInvalid) {
			t.Fatalf("DiskFile = %v, want ErrInvalid", err)
		}
	})
}

// TestDirtyText checks that all text from the plug-in is clean.
func TestDirtyText(t *testing.T) {
	e := newEnv(t)
	d := e.start("-dirty")
	ctx := context.Background()
	c := d.Check(ctx)
	if c.Available || !isClean(c.Reason) || !strings.Contains(c.Reason, "not here") {
		t.Fatalf("Check = %+v", c)
	}
	for _, l := range c.Limited {
		if !isClean(l) {
			t.Fatalf("Limited = %q", c.Limited)
		}
	}
	for k, v := range c.Details {
		if !isClean(k) || !isClean(v) {
			t.Fatalf("Details = %q", c.Details)
		}
	}
	st, err := d.Status(ctx, sbID)
	if err != nil || !isClean(st.Message) || !strings.Contains(st.Message, "stopped") {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	spec := e.spec(sbID)
	spec.Name = "fail"
	err = d.Prepare(ctx, spec)
	if !errors.Is(err, driverplugin.ErrInvalid) || !isClean(err.Error()) || !strings.Contains(err.Error(), "prepare failed") {
		t.Fatalf("Prepare = %v", err)
	}
}

// TestInfoChange checks that a restarted plug-in with another kind stays
// failed.
func TestInfoChange(t *testing.T) {
	e := newEnv(t)
	d := e.start()
	writeTestFile(t, filepath.Join(e.state, "kind"), "remote")
	_ = syscall.Kill(d.Snapshot().PID, syscall.SIGKILL)
	if a := e.alert(); a.Details["action"] != "restart" {
		t.Fatalf("alert = %+v", a)
	}
	a := e.alert()
	if a.Details["reason"] != "start" || !strings.Contains(a.Message, "another kind") {
		t.Fatalf("alert = %+v", a)
	}
	s := waitState(t, d, StateFailed)
	if s.Kind != "container" {
		t.Fatalf("the kind changed: %+v", s)
	}
	waitFor(t, "the new plug-in ends", func() bool { return !alive(readPID(filepath.Join(e.state, "plugin.pid"))) })
}

// TestCloseKeepsSandboxes checks that Close stops the plug-in and not the
// helpers, also during a restart.
func TestCloseKeepsSandboxes(t *testing.T) {
	e := newEnv(t)
	e.timing.restartDelay = time.Hour
	d := e.start()
	helper := startSandbox(t, e, d)
	_ = syscall.Kill(d.Snapshot().PID, syscall.SIGKILL)
	e.alert()
	waitState(t, d, StateRestarting)

	done := make(chan struct{})
	go func() {
		d.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Close waited for the restart")
	}
	if s := d.Snapshot(); s.State != StateStopped {
		t.Fatalf("Snapshot = %+v", s)
	}
	if !alive(helper) {
		t.Fatal("Close stopped the helper")
	}
}

// TestCallWaitsForRestart checks that a call during a restart waits for
// the new process.
func TestCallWaitsForRestart(t *testing.T) {
	e := newEnv(t)
	e.timing.restartDelay = 300 * time.Millisecond
	d := e.start()
	_ = syscall.Kill(d.Snapshot().PID, syscall.SIGKILL)
	e.alert()
	waitState(t, d, StateRestarting)
	n, err := d.DiskUsage(context.Background(), sbID)
	if err != nil || n != 4242 {
		t.Fatalf("DiskUsage during a restart = %d, %v", n, err)
	}
	if s := d.Snapshot(); s.Restarts != 1 {
		t.Fatalf("Snapshot = %+v", s)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = syscall.Kill(d.Snapshot().PID, syscall.SIGKILL)
	if _, err := d.Status(ctx, sbID); err == nil {
		t.Fatal("Status with an ended context did not fail")
	}
}

func TestLoad(t *testing.T) {
	e := newEnv(t)
	good := e.plugin()
	dup := e.plugin()
	dup.Args = append(dup.Args, "-mode", "exit")
	bad := e.plugin()
	bad.Name = "other"
	bad.SHA256 = strings.Repeat("1", 64)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ds := Load(ctx, []config.DriverPlugin{good, dup, bad}, e.options())
	for _, d := range ds {
		t.Cleanup(func() { d.Close() })
	}
	if len(ds) != 2 {
		t.Fatalf("Load gave %d drivers", len(ds))
	}
	if s := ds["fake"].Snapshot(); s.State != StateRunning {
		t.Fatalf("fake: %+v", s)
	}
	if s := ds["other"].Snapshot(); s.State != StateFailed {
		t.Fatalf("other: %+v", s)
	}
	if !strings.Contains(e.log.String(), "second driver plug-in with the same name") {
		t.Fatalf("the daemon log has no line about the second plug-in: %s", e.log.String())
	}
}

// TestSocketFolderOwner checks that the driver refuses a socket folder
// of another user.
func TestSocketFolderOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to change the owner of the folder")
	}
	e := newEnv(t)
	if err := os.MkdirAll(e.sock, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(e.sock, 65534, 65534); err != nil {
		t.Fatal(err)
	}
	d := e.start()
	if s := d.Snapshot(); s.State != StateFailed || !strings.Contains(s.Error, "belongs to the user") {
		t.Fatalf("Snapshot = %+v", s)
	}
}
