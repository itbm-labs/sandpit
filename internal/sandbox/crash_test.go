package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/move"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// The crash tests check what a kill of the daemon (kill -9, a power cut)
// leaves at each point of an operation.
//
// A test runs the operation one time to its end. A crashRecorder copies the
// folders of the daemon at each point where a kill leaves another result:
// after each write of a state file, after each change of a secret, and
// before and after each driver call that changes a sandbox. A copy is
// exactly what the next daemon finds after a kill at that point. Then, for
// each copy, the test puts the copy back, opens a new manager on it, and
// checks the rules:
//
//   - The folders and the list have the same sandboxes, so no sandbox is
//     invisible.
//   - No sandbox stays in a state between two states.
//   - The backend runs a sandbox only when the manager shows it as running,
//     it has an agent and no repair marker, and its guest does not shut
//     down. The install hooks of its kits ran on the root disk that it has
//     now.
//   - A start refuses a sandbox with a repair marker.
//   - The command of the user works when the user gives it again.
//   - After a remove, nothing is left: no folder, rule, secret, template of
//     a move, or running sandbox.
//
// The recovery itself is an operation too. So the test also records the
// points of each recovery, and checks one more manager at each of them.

// crashPoint is the state of the folders and the backend at one point.
type crashPoint struct {
	name string
	// dir is the copy of the folders.
	dir string
	// boxes are the sandboxes of the backend. The value tells if the
	// sandbox runs.
	boxes map[string]bool
	specs map[string]backend.Spec
	// shutdowns are the numbers of shutdown requests of the guests.
	shutdowns map[string]int
	// secrets are the values by scope and name.
	secrets map[[2]string][]byte
}

// crashRecorder copies the state of te at each point while on is true.
type crashRecorder struct {
	t  *testing.T
	te *testEnv
	// root holds the folders of the daemon and the workspaces.
	root string
	// copies holds the copies.
	copies string

	mu     sync.Mutex
	on     bool
	points []crashPoint
	// fail, when it is not nil, returns the error of a write of a state
	// file, or nil for a write that works.
	fail func(file string, data []byte) error
}

// write is manager.stateWrite: it records a point after each write.
func (r *crashRecorder) write(file string, data []byte) error {
	r.mu.Lock()
	fail := r.fail
	r.mu.Unlock()
	if fail != nil {
		if err := fail(file, data); err != nil {
			r.point("after the failed write of " + filepath.Base(file))
			return err
		}
	}
	if err := writeFileAtomic(file, data); err != nil {
		return err
	}
	r.point("after the write of " + filepath.Base(file))
	return nil
}

// failLast lets each write of the state stopped with no repair marker fail
// from now on, as a full disk does. It is the last write of a create, an
// import and a recreate.
func (r *crashRecorder) failLast() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fail = func(file string, data []byte) error {
		if filepath.Base(file) == stateFileName && bytes.Contains(data, []byte(`"state": "stopped"`)) &&
			!bytes.Contains(data, []byte(`"repair": `)) {
			return errors.New("no space left on device")
		}
		return nil
	}
}

// point records the state now.
func (r *crashRecorder) point(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.on {
		return
	}
	n := len(r.points) + 1
	p := crashPoint{
		name:      fmt.Sprintf("%02d %s", n, name),
		dir:       filepath.Join(r.copies, fmt.Sprint(n)),
		boxes:     map[string]bool{},
		specs:     map[string]backend.Spec{},
		shutdowns: map[string]int{},
		secrets:   map[[2]string][]byte{},
	}
	if err := copyFolder(r.root, p.dir); err != nil {
		r.t.Errorf("copy the folders at the point %s: %v", p.name, err)
		return
	}
	r.te.drv.mu.Lock()
	for id, b := range r.te.drv.boxes {
		p.boxes[id] = b.running
		p.specs[id] = r.te.drv.specs[id]
		b.guest.mu.Lock()
		p.shutdowns[id] = b.guest.shutdowns
		b.guest.mu.Unlock()
	}
	r.te.drv.mu.Unlock()
	entries, err := r.te.sec.List()
	if err != nil {
		r.t.Error(err)
	}
	for _, e := range entries {
		if v, err := r.te.sec.Get(e.Scope, e.Name); err == nil {
			p.secrets[[2]string{e.Scope, e.Name}] = v
		}
	}
	r.points = append(r.points, p)
}

// start begins the record, and stop ends it.
func (r *crashRecorder) start() { r.set(true) }
func (r *crashRecorder) stop()  { r.set(false) }

func (r *crashRecorder) set(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.on = on
}

// copyFolder copies the folders, files and links of src to dst. It leaves
// out the files that go away during the copy, and the sockets.
func copyFolder(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		fi, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(to, fi.Mode().Perm()|0o700)
		case d.Type() == fs.ModeSymlink:
			l, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(l, to)
		case !d.Type().IsRegular():
			return nil
		}
		data, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		return os.WriteFile(to, data, fi.Mode().Perm())
	})
}

// crashDriver records a point before and after each call that changes a
// sandbox. The root disk of a sandbox is the folder crashRoot in its data
// folder.
type crashDriver struct {
	backend.Driver
	r *crashRecorder
}

const (
	crashRoot = "upper"
	// crashInstalled is the file that the install hooks of a kit make on
	// the root disk.
	crashInstalled = "installed"
)

func (d *crashDriver) ResetRoot(_ context.Context, id string) error {
	d.r.point("before ResetRoot")
	defer d.r.point("after ResetRoot")
	return os.RemoveAll(filepath.Join(d.r.te.paths.SandboxDataDir(id), crashRoot))
}

// install does the work of the install hooks of the sandbox id.
func (d *crashDriver) install(id string) error {
	return os.WriteFile(filepath.Join(d.r.te.paths.SandboxDataDir(id), crashRoot, crashInstalled), nil, 0o600)
}

func (d *crashDriver) Prepare(ctx context.Context, spec *backend.Spec) error {
	d.r.point("before Prepare")
	defer d.r.point("after Prepare")
	if err := d.Driver.Prepare(ctx, spec); err != nil {
		return err
	}
	return os.MkdirAll(filepath.Join(spec.DataDir, crashRoot), 0o700)
}

func (d *crashDriver) Start(ctx context.Context, spec *backend.Spec) error {
	d.r.point("before Start")
	defer d.r.point("after Start")
	return d.Driver.Start(ctx, spec)
}

func (d *crashDriver) Stop(ctx context.Context, id string, timeout time.Duration) error {
	d.r.point("before Stop")
	defer d.r.point("after Stop")
	return d.Driver.Stop(ctx, id, timeout)
}

func (d *crashDriver) Remove(ctx context.Context, id string) error {
	d.r.point("before Remove")
	defer d.r.point("after Remove")
	return d.Driver.Remove(ctx, id)
}

// crashExportDriver is a crashDriver whose backend can export a disk.
type crashExportDriver struct {
	*crashDriver
	x backend.ChangeExporter
}

func (d *crashExportDriver) ExportChanges(ctx context.Context, id string, o backend.ExportOptions, w io.Writer) (backend.ExportStats, error) {
	d.r.point("before ExportChanges")
	defer d.r.point("after ExportChanges")
	return d.x.ExportChanges(ctx, id, o, w)
}

// crashSecrets records a point after each change of a secret.
type crashSecrets struct {
	secrets.Store
	r *crashRecorder
}

func (s *crashSecrets) Set(scope, name string, v []byte) error {
	defer s.r.point("after Set of a secret")
	return s.Store.Set(scope, name, v)
}

func (s *crashSecrets) Delete(scope, name string) error {
	defer s.r.point("after Delete of a secret")
	return s.Store.Delete(scope, name)
}

// crashReader records a point before each read of a stream.
type crashReader struct {
	io.Reader
	r *crashRecorder
}

func (r *crashReader) Read(p []byte) (int, error) {
	r.r.point("before a read of the bundle")
	return r.Reader.Read(p)
}

// crashTest is one operation of the crash tests.
type crashTest struct {
	// opts are options of each manager of the test.
	opts []envOpt
	// driver returns the driver on te.drv of each manager. Nil is te.drv.
	driver func(te *testEnv) backend.Driver
	// setup makes the state before the operation, or is nil.
	setup func(te *testEnv)
	// run does the operation and waits for its end.
	run func(te *testEnv, r *crashRecorder)
	// recovered checks more rules after the recovery, or is nil. twice is
	// true when the first recovery was killed too.
	recovered func(te *testEnv, twice bool)
	// again gives the command of the user again, after the recovery.
	again func(te *testEnv)
	// want is the state of the sandbox after again. The empty state is no
	// sandbox.
	want State
	// removed checks more rules after the remove of the sandbox, or is nil.
	removed func(te *testEnv)
	// more returns more points that the recorder cannot see, or is nil.
	more func(t *testing.T, points []crashPoint) []crashPoint
}

// crashName is the name of the sandbox in the crash tests.
const crashName = "crash"

// wire gives te the drivers and stores that record for r.
func (ct *crashTest) wire(te *testEnv, r *crashRecorder) envOpt {
	return func(_ *testEnv, o *Options) {
		r.te, r.root = te, filepath.Dir(te.paths.DataDir)
		te.stateWrite = r.write
		te.sec = &crashSecrets{Store: te.sec, r: r}
		o.Secrets = te.sec
		drv := backend.Driver(te.drv)
		if ct.driver != nil {
			drv = ct.driver(te)
		}
		cd := &crashDriver{Driver: drv, r: r}
		if x, ok := drv.(backend.ChangeExporter); ok {
			o.Drivers = map[string]backend.Driver{"gvisor": &crashExportDriver{crashDriver: cd, x: x}}
		} else {
			o.Drivers = map[string]backend.Driver{"gvisor": cd}
		}
		te.drv.newGuest = func(id string) *fakeGuest {
			g := newFakeGuest()
			g.features = append(g.features, guestproto.FeatureKit, guestproto.FeatureKitConfine)
			g.kit = func(op string) guestproto.Response {
				r.point("before the guest step " + op)
				if op == guestproto.OpKitInstall {
					if err := cd.install(id); err != nil {
						return guestproto.Response{Error: err.Error()}
					}
				}
				r.point("after the guest step " + op)
				return guestproto.Response{OK: true}
			}
			return g
		}
	}
}

// do runs the operation, and checks a new manager at each point of it.
func (ct *crashTest) do(t *testing.T) {
	r := &crashRecorder{t: t, copies: t.TempDir()}
	te := newTestEnv(t, append(slices.Clone(ct.opts), func(te *testEnv, o *Options) { ct.wire(te, r)(te, o) })...)
	te.mi.diskFree = func(string) (int64, error) { return 1 << 40, nil }
	if ct.setup != nil {
		ct.setup(te)
	}
	r.start()
	r.point("before the operation")
	ct.run(te, r)
	r.stop()
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	points := r.points
	if ct.more != nil {
		points = append(points, ct.more(t, points)...)
	}
	if len(points) < 4 {
		t.Fatalf("the operation has only %d points", len(points))
	}
	for _, p := range points {
		t.Run(p.name, func(t *testing.T) { ct.check(t, te, p, false) })
	}
}

// check opens a new manager on the state of the point p and checks the
// rules. It does the same for each point of the recovery, unless p is
// such a point (twice).
func (ct *crashTest) check(t *testing.T, old *testEnv, p crashPoint, twice bool) {
	r := &crashRecorder{t: t, copies: t.TempDir(), on: !twice}
	te := ct.restore(t, old, p, r)
	te.settled()
	r.stop()
	if sb := te.crashBox(); sb != nil && sb.Repair != "" {
		op, err := te.m.Start(bg, sb.ID)
		te.wantRefused("a start", "", op, err)
	}
	defer func() {
		if t.Failed() || len(r.points) == 0 {
			return
		}
		if err := te.m.Close(); err != nil {
			t.Fatal(err)
		}
		for _, p := range r.points {
			t.Run(p.name, func(t *testing.T) { ct.check(t, old, p, true) })
		}
	}()
	if ct.recovered != nil {
		ct.recovered(te, twice)
	}
	ct.again(te)
	te.settled()
	sbs := te.m.List(bg, ListFilter{})
	switch {
	case ct.want == "" && len(sbs) != 0:
		t.Fatalf("a sandbox stays: %+v", sbs[0])
	case ct.want == "":
	case len(sbs) != 1:
		t.Fatalf("%d sandboxes, want 1", len(sbs))
	case sbs[0].Name != crashName || sbs[0].State != ct.want || sbs[0].Error != "" || sbs[0].Repair != "" || sbs[0].StartAgain:
		t.Fatalf("after the command again, the sandbox is %+v, want the state %s", sbs[0], ct.want)
	default:
		te.mustOp(te.m.Remove(bg, crashName, true))
		te.settled()
	}
	te.nothingLeft()
	if ct.removed != nil {
		ct.removed(te)
	}
}

// restore puts the copy of p back and opens a manager on it, as a new
// daemon does. The stores of the daemon read their files again. r records
// the points of the new manager.
func (ct *crashTest) restore(t *testing.T, old *testEnv, p crashPoint, r *crashRecorder) *testEnv {
	t.Helper()
	root := filepath.Dir(old.paths.DataDir)
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := copyFolder(p.dir, root); err != nil {
		t.Fatal(err)
	}
	te := &testEnv{t: t, drv: newFakeDriver(), gw: newFakeGateway(), bus: events.NewBus(4096),
		sec: secrets.NewMemory(), paths: old.paths, layout: old.layout, settings: old.getSettings()}
	for k, v := range p.secrets {
		if err := te.sec.Set(k[0], k[1], v); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	if te.pol, err = policy.NewEngine(policy.Options{Path: te.paths.PolicyFile()}); err != nil {
		t.Fatal(err)
	}
	if te.tpl, err = templates.Open(te.paths.TemplatesDir(), te.drv); err != nil {
		t.Fatal(err)
	}
	o := te.options()
	for _, f := range append(slices.Clone(ct.opts), ct.wire(te, r)) {
		f(te, &o)
	}
	for id, running := range p.boxes {
		te.drv.mu.Lock()
		b := te.drv.box(id)
		b.running, b.startedAt, b.guest.shutdowns = running, time.Now(), p.shutdowns[id]
		te.drv.specs[id] = p.specs[id]
		te.drv.mu.Unlock()
	}
	te.open(o)
	return te
}

// settled waits until no operation runs and no sandbox is between two
// states, and checks the rules for each sandbox.
func (te *testEnv) settled() {
	te.t.Helper()
	busy := func() (what string) {
		te.mi.opMu.Lock()
		for _, op := range te.mi.ops {
			if op.State == OpPending || op.State == OpRunning {
				what = fmt.Sprintf("the operation %s %s runs", op.Kind, op.Target)
			}
		}
		te.mi.opMu.Unlock()
		var listed []string
		for _, sb := range te.m.List(bg, ListFilter{}) {
			listed = append(listed, sb.ID)
			if sb.State != StateRunning && sb.State != StateStopped && sb.State != StateError {
				what = fmt.Sprintf("the sandbox is %s (error %q, repair %q)", sb.State, sb.Error, sb.Repair)
			}
		}
		slices.Sort(listed)
		if dirs := folderNames(te.t, te.paths.SandboxesDir()); !slices.Equal(dirs, listed) {
			what = fmt.Sprintf("the data folders are %q, and the list has %q", dirs, listed)
		}
		return what
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		what := busy()
		if what == "" {
			break
		}
		if time.Now().After(deadline) {
			te.t.Fatalf("the manager does not settle: %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}

	sbs := map[string]*Sandbox{}
	for _, sb := range te.m.List(bg, ListFilter{}) {
		sbs[sb.ID] = sb
		// A stopped sandbox with a stop reason tells why it stopped.
		if (sb.State == StateError) != (sb.Error != "") && !(sb.State == StateStopped && sb.StopReason != "") {
			te.t.Errorf("the sandbox has the state %s and the error %q", sb.State, sb.Error)
		}
		if sb.Repair != "" && sb.State != StateError {
			te.t.Errorf("the sandbox has the state %s and the repair marker %q", sb.State, sb.Repair)
		}
		if sb.StartAgain && sb.State == StateRunning {
			te.t.Error("the sandbox is running, and it has the mark to start again")
		}
	}
	te.drv.mu.Lock()
	defer te.drv.mu.Unlock()
	for id, b := range te.drv.boxes {
		sb := sbs[id]
		switch {
		case !b.running:
			if sb != nil && sb.State == StateRunning {
				te.t.Errorf("the sandbox is %s, and the backend does not run it", sb.State)
			}
		case sb == nil:
			te.t.Errorf("the backend runs a sandbox %s that is not in the list", id)
		case sb.State != StateRunning:
			te.t.Errorf("the backend runs a sandbox with the state %s (error %q)", sb.State, sb.Error)
		case len(te.drv.specs[id].Guest.AgentCommand) == 0 || sb.Template.Digest == "":
			te.t.Errorf("a sandbox with no agent runs: %+v", sb)
		case b.guest.shuttingDown():
			te.t.Error("the sandbox is running, and its guest shuts down")
		case sb.Kit != nil && !fileExists(filepath.Join(te.paths.SandboxDataDir(id), crashRoot, crashInstalled)):
			te.t.Error("a sandbox runs, and the install hooks of its kits did not run on its root disk")
		}
	}
}

// nothingLeft checks that the manager with no sandbox has no data of one.
func (te *testEnv) nothingLeft() {
	te.t.Helper()
	// A new manager removes the logs of a sandbox that is gone in the
	// background, and settled does not wait for that.
	eventually(te.t, "the logs of the sandbox go", func() bool { return len(folderNames(te.t, te.paths.SandboxLogsDir())) == 0 })
	for _, d := range []string{te.paths.SandboxesDir(), filepath.Dir(te.paths.SandboxRuntimeDir("x")), te.paths.ImportDir()} {
		if got := folderNames(te.t, d); len(got) != 0 {
			te.t.Errorf("the folder %s has %q", d, got)
		}
	}
	for _, r := range te.pol.Rules(crashName, false) {
		if r.Sandbox == crashName {
			te.t.Errorf("a rule stays: %+v", r)
		}
	}
	entries, err := te.sec.List()
	if err != nil {
		te.t.Fatal(err)
	}
	for _, e := range entries {
		te.t.Errorf("a secret stays: %+v", e)
	}
	eventually(te.t, "the templates of the move go", func() bool {
		return !slices.ContainsFunc(te.tpl.List(), func(tp *templates.Template) bool {
			return slices.ContainsFunc(tp.Refs, func(ref string) bool { return strings.HasPrefix(ref, movedRefPrefix) })
		})
	})
}

// shuttingDown tells if the guest got a shutdown request.
func (g *fakeGuest) shuttingDown() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.shutdowns > 0
}

// folderNames returns the sorted names in the folder d. A folder that does
// not exist has none.
func folderNames(t *testing.T, d string) []string {
	t.Helper()
	ents, err := os.ReadDir(d)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// crashBox returns the sandbox of a crash test, or nil.
func (te *testEnv) crashBox() *Sandbox {
	te.t.Helper()
	sbs := te.m.List(bg, ListFilter{})
	if len(sbs) == 0 {
		return nil
	}
	if len(sbs) > 1 {
		te.t.Fatalf("%d sandboxes", len(sbs))
	}
	return sbs[0]
}

// runAgain does what "sandpit run" does: it makes the sandbox, or uses the
// sandbox that exists.
func runAgain(req func(te *testEnv) CreateRequest) func(te *testEnv) {
	return func(te *testEnv) {
		te.t.Helper()
		sb := te.crashBox()
		switch {
		case sb == nil || sb.Repair == RepairCreate:
			te.mustOp(te.m.Create(bg, req(te)))
		case sb.State != StateRunning:
			te.mustOp(te.m.Start(bg, sb.ID))
		}
	}
}

// noneBroken checks that the recovery left no sandbox in the state error.
func noneBroken(te *testEnv, _ bool) {
	te.t.Helper()
	if sb := te.crashBox(); sb != nil && sb.State == StateError {
		te.t.Errorf("the sandbox has the error %q (repair %q)", sb.Error, sb.Repair)
	}
}

func TestCrashCreate(t *testing.T) {
	req := func(*testEnv) CreateRequest {
		return CreateRequest{Agent: "claude", Name: crashName, Start: true, Env: map[string]string{"A": "1"}}
	}
	(&crashTest{
		run:   func(te *testEnv, _ *crashRecorder) { te.mustOp(te.m.Create(bg, req(te))) },
		again: runAgain(req),
		want:  StateRunning,
	}).do(t)
}

// The cancel of a create removes the new sandbox.
func TestCrashCancelCreate(t *testing.T) {
	req := func(*testEnv) CreateRequest { return CreateRequest{Agent: "claude", Name: crashName, Start: true} }
	(&crashTest{
		run: func(te *testEnv, _ *crashRecorder) {
			te.drv.mu.Lock()
			te.drv.startDelay = time.Minute
			te.drv.mu.Unlock()
			op, err := te.m.Create(bg, req(te))
			if err != nil {
				te.t.Fatal(err)
			}
			te.cancelAt(op, "the start", func(o *Operation) bool { return o.Progress == "starting the sandbox" })
			if sb := te.crashBox(); sb != nil {
				te.t.Errorf("the cancel left the sandbox %+v", sb)
			}
		},
		again: runAgain(req),
		want:  StateRunning,
	}).do(t)
}

func TestCrashStart(t *testing.T) {
	(&crashTest{
		setup:     func(te *testEnv) { te.create(CreateRequest{Agent: "claude", Name: crashName}) },
		run:       func(te *testEnv, _ *crashRecorder) { te.mustOp(te.m.Start(bg, crashName)) },
		recovered: noneBroken,
		again: func(te *testEnv) {
			if te.crashBox().State != StateRunning {
				te.mustOp(te.m.Start(bg, crashName))
			}
		},
		want: StateRunning,
	}).do(t)
}

func TestCrashStop(t *testing.T) {
	(&crashTest{
		setup:     func(te *testEnv) { te.create(CreateRequest{Agent: "claude", Name: crashName, Start: true}) },
		run:       func(te *testEnv, _ *crashRecorder) { te.mustOp(te.m.Stop(bg, crashName, time.Second)) },
		recovered: noneBroken,
		again:     func(te *testEnv) { te.mustOp(te.m.Stop(bg, crashName, 0)) },
		want:      StateStopped,
	}).do(t)
}

// The stop of the idle timeout. The next daemon finishes the stop, and the
// sandbox still tells why it stopped.
func TestCrashIdleStop(t *testing.T) {
	const why = "nobody used the sandbox"
	(&crashTest{
		setup: func(te *testEnv) { te.create(CreateRequest{Agent: "claude", Name: crashName, Start: true}) },
		run: func(te *testEnv, _ *crashRecorder) {
			e, _ := te.mi.lookup(crashName)
			if err := lockEntry(bg, e); err != nil {
				te.t.Fatal(err)
			}
			defer unlockEntry(e)
			if err := te.mi.doStopFor(bg, e, time.Second, StopReasonIdleTimeout, why); err != nil {
				te.t.Fatal(err)
			}
		},
		recovered: func(te *testEnv, _ bool) {
			sb := te.crashBox()
			if sb.State != StateRunning && (sb.State != StateStopped || sb.StopReason != StopReasonIdleTimeout || sb.Error != why) {
				te.t.Errorf("the sandbox is %s, stop reason %q, error %q", sb.State, sb.StopReason, sb.Error)
			}
		},
		again: func(te *testEnv) { te.mustOp(te.m.Start(bg, crashName)) },
		want:  StateRunning,
	}).do(t)
}

// The stop of a sandbox with automatic removal.
func TestCrashStopAutoRemove(t *testing.T) {
	(&crashTest{
		setup: func(te *testEnv) {
			te.create(CreateRequest{Agent: "claude", Name: crashName, AutoRemove: true, Start: true})
		},
		run:       func(te *testEnv, _ *crashRecorder) { te.mustOp(te.m.Stop(bg, crashName, time.Second)) },
		recovered: noneBroken,
		again: func(te *testEnv) {
			if te.crashBox() != nil {
				te.mustOp(te.m.Remove(bg, crashName, true))
			}
		},
	}).do(t)
}

// guestSettings checks that a sandbox that runs shows the settings of its
// guest, and not those of an update that waits for a restart.
func (te *testEnv) guestSettings() {
	te.t.Helper()
	sb := te.crashBox()
	if sb == nil || sb.State != StateRunning {
		return
	}
	spec := te.drv.spec(sb.ID)
	if sb.Resources != spec.Resources || sb.Env["A"] != spec.Guest.Env["A"] {
		te.t.Errorf("the guest has the limits %+v and A=%s, and the sandbox shows %+v and A=%s", spec.Resources, spec.Guest.Env["A"], sb.Resources, sb.Env["A"])
	}
}

// An update of a running sandbox, and the restart that gives the settings
// to the guest.
func TestCrashUpdate(t *testing.T) {
	const memory = 300 * mib
	update := func(te *testEnv) {
		te.t.Helper()
		idle, keep := time.Hour, RestartUnlessStopped
		if _, err := te.m.Update(bg, crashName, UpdateRequest{Resources: backend.Resources{MemoryBytes: memory},
			Env: map[string]string{"A": "2"}, IdleTimeout: &idle, RestartPolicy: &keep}); err != nil {
			te.t.Fatal(err)
		}
		te.mustOp(te.m.Restart(bg, crashName, time.Second))
	}
	withRestartDelay(t, time.Millisecond)
	(&crashTest{
		setup: func(te *testEnv) {
			te.create(CreateRequest{Agent: "claude", Name: crashName, Env: map[string]string{"A": "1"}, Start: true})
		},
		run: func(te *testEnv, _ *crashRecorder) { update(te) },
		recovered: func(te *testEnv, _ bool) {
			te.guestSettings()
			sb := te.crashBox()
			if sb.State != StateRunning {
				te.t.Errorf("the update left the sandbox %+v", sb)
			}
			// The sandbox has the whole update, or nothing of it.
			next := sb.currentSettings()
			if sb.Pending != nil {
				next = *sb.Pending
			}
			done := next.Resources.MemoryBytes == memory
			if (next.Env["A"] == "2") != done || (sb.IdleTimeout == time.Hour) != done || (sb.RestartPolicy == RestartUnlessStopped) != done {
				te.t.Errorf("the sandbox has a part of the update: %+v", sb)
			}
		},
		again: func(te *testEnv) {
			update(te)
			te.guestSettings()
			if sb := te.crashBox(); sb.Resources.MemoryBytes != memory || sb.Pending != nil || sb.IdleTimeout != time.Hour {
				te.t.Errorf("after the update, the sandbox is %+v", sb)
			}
		},
		want: StateRunning,
	}).do(t)
}

func TestCrashRestart(t *testing.T) {
	withRestartDelay(t, time.Millisecond)
	for _, policy := range []RestartPolicy{RestartNo, RestartUnlessStopped} {
		t.Run(string(policy), func(t *testing.T) {
			(&crashTest{
				setup: func(te *testEnv) {
					te.create(CreateRequest{Agent: "claude", Name: crashName, RestartPolicy: policy, Start: true})
				},
				run: func(te *testEnv, _ *crashRecorder) { te.mustOp(te.m.Restart(bg, crashName, time.Second)) },
				recovered: func(te *testEnv, twice bool) {
					// The sandbox ran before the restart, so it runs again.
					// With no restart policy, a manager tries the start one
					// time (startAgain).
					sb := te.crashBox()
					if ok := sb.State == StateRunning || twice && policy == RestartNo && sb.State == StateStopped; !ok {
						te.t.Errorf("the restart left the sandbox %+v", sb)
					}
				},
				again: func(te *testEnv) { te.mustOp(te.m.Restart(bg, crashName, time.Second)) },
				want:  StateRunning,
			}).do(t)
		})
	}
}

func TestCrashRemove(t *testing.T) {
	(&crashTest{
		setup: func(te *testEnv) {
			te.create(CreateRequest{Agent: "claude", Name: crashName, Start: true})
			if err := te.sec.Set(crashName, "token", []byte("value")); err != nil {
				te.t.Fatal(err)
			}
			if _, err := te.pol.AddRule(policy.Rule{Action: policy.Allow, Kind: policy.KindNetwork,
				Hosts: []string{"example.com:443"}, Sandbox: crashName}); err != nil {
				te.t.Fatal(err)
			}
		},
		run: func(te *testEnv, _ *crashRecorder) { te.mustOp(te.m.Remove(bg, crashName, true)) },
		again: func(te *testEnv) {
			if te.crashBox() != nil {
				te.mustOp(te.m.Remove(bg, crashName, true))
			}
		},
		more: func(t *testing.T, points []crashPoint) []crashPoint {
			// A kill in the middle of the delete of the data folder leaves a
			// part of the files.
			i := slices.IndexFunc(points, func(p crashPoint) bool { return strings.HasSuffix(p.name, "after Remove") })
			if i < 0 {
				t.Fatal("no point after Remove")
			}
			var out []crashPoint
			for _, keep := range []bool{true, false} {
				p := points[i]
				p.name, p.dir = fmt.Sprintf("state file kept %v", keep), t.TempDir()
				if err := copyFolder(points[i].dir, p.dir); err != nil {
					t.Fatal(err)
				}
				files, _ := filepath.Glob(filepath.Join(p.dir, "d", "sandboxes", "*", "*"))
				if len(files) < 1 {
					t.Fatal("the point has no data folder")
				}
				for _, f := range files {
					if (filepath.Base(f) == stateFileName) != keep {
						if err := os.RemoveAll(f); err != nil {
							t.Fatal(err)
						}
					}
				}
				out = append(out, p)
			}
			return out
		},
	}).do(t)
}

// kitCrashRequest returns a request for a sandbox with a hookKit. The kit
// is one for all managers of the test.
func kitCrashRequest() func(te *testEnv) CreateRequest {
	var ref string
	return func(te *testEnv) CreateRequest {
		if ref == "" {
			ref = hookKit(te)
		}
		return CreateRequest{Agent: "shell", Name: crashName, Start: true, Kits: []kits.RefArgs{{Ref: ref}}}
	}
}

func TestCrashCreateKit(t *testing.T) {
	req := kitCrashRequest()
	(&crashTest{
		opts:  []envOpt{withKitGrants},
		setup: func(te *testEnv) { req(te) },
		run:   func(te *testEnv, _ *crashRecorder) { te.mustOp(te.m.Create(bg, req(te))) },
		again: runAgain(req),
		want:  StateRunning,
	}).do(t)
}

func TestCrashRecreate(t *testing.T) {
	req := kitCrashRequest()
	(&crashTest{
		opts:  []envOpt{withKitGrants},
		setup: func(te *testEnv) { te.create(req(te)) },
		run:   func(te *testEnv, _ *crashRecorder) { te.mustOp(te.m.Recreate(bg, crashName, RecreateRequest{})) },
		recovered: func(te *testEnv, twice bool) {
			// The sandbox ran before the recreate, so it runs again, or
			// the user must give the recreate again. A manager tries the
			// start one time (startAgain).
			if sb := te.crashBox(); sb == nil || sb.State == StateStopped && !twice {
				te.t.Errorf("the recreate left the sandbox %+v", sb)
			}
		},
		again: recreateAgain,
		want:  StateRunning,
	}).do(t)
}

// recreateAgain makes the sandbox again from its kits, and starts it.
func recreateAgain(te *testEnv) {
	te.t.Helper()
	te.mustOp(te.m.Recreate(bg, crashName, RecreateRequest{}))
	// A recreate keeps a stopped sandbox stopped.
	if te.crashBox().State == StateStopped {
		te.mustOp(te.m.Start(bg, crashName))
	}
}

// failWrite waits for the operation op, which must fail because its last write
// of the state failed.
func (te *testEnv) failWrite(op *Operation, err error) {
	te.t.Helper()
	if err != nil {
		te.t.Fatal(err)
	}
	if o := te.wait(op); o.State != OpFailed || o.Err == nil || !strings.Contains(o.Err.Message, "cannot write the state of sandbox "+crashName) {
		te.t.Fatalf("the operation is %s, error %+v", o.State, o.Err)
	}
}

// A create, an import and a recreate whose last write of the state fails,
// for example because the disk is full, do not report success: the marker
// is still in the file, so the next daemon does not know that the sandbox is
// complete.
func TestCrashCreateLastWrite(t *testing.T) {
	req := func(*testEnv) CreateRequest { return CreateRequest{Agent: "claude", Name: crashName, Start: true} }
	(&crashTest{
		run: func(te *testEnv, r *crashRecorder) {
			r.failLast()
			te.failWrite(te.m.Create(bg, req(te)))
			if sb := te.crashBox(); sb != nil {
				te.t.Errorf("the create failed, and left the sandbox %+v", sb)
			}
		},
		again: runAgain(req),
		want:  StateRunning,
	}).do(t)
}

func TestCrashRecreateLastWrite(t *testing.T) {
	req := kitCrashRequest()
	(&crashTest{
		opts:  []envOpt{withKitGrants},
		setup: func(te *testEnv) { te.create(req(te)); te.mustOp(te.m.Stop(bg, crashName, 0)) },
		run: func(te *testEnv, r *crashRecorder) {
			r.failLast()
			te.failWrite(te.m.Recreate(bg, crashName, RecreateRequest{}))
			if sb := te.crashBox(); sb == nil || sb.State != StateError || sb.Repair != RepairRecreate {
				te.t.Errorf("the recreate failed, and left the sandbox %+v", sb)
			}
		},
		again: recreateAgain,
		want:  StateRunning,
	}).do(t)
}

func TestCrashCreateClone(t *testing.T) {
	allowTempClones(t)
	repo := func(te *testEnv) string { return filepath.Join(filepath.Dir(te.paths.DataDir), "repo") }
	req := func(te *testEnv) CreateRequest {
		return CreateRequest{Agent: "claude", Name: crashName, Mode: ModeClone, Workspace: repo(te), Start: true}
	}
	(&crashTest{
		driver: func(te *testEnv) backend.Driver { return newCloneDriver(te.drv) },
		setup: func(te *testEnv) {
			// In the folder that the recorder copies.
			if err := os.Rename(gitRepo(te.t, "repo"), repo(te)); err != nil {
				te.t.Fatal(err)
			}
		},
		run: func(te *testEnv, _ *crashRecorder) { te.mustOp(te.m.Create(bg, req(te))) },
		again: func(te *testEnv) {
			runAgain(req)(te)
			if sb := te.crashBox(); sb.Clone == nil || !sb.Clone.Ready {
				te.t.Errorf("the sandbox runs with no clone: %+v", sb)
			}
		},
		want: StateRunning,
		removed: func(te *testEnv) {
			if u := remoteURL(te.t, repo(te), "sandpit-"+crashName); u != "" {
				te.t.Errorf("the remote of the sandbox stays: %s", u)
			}
		},
	}).do(t)
}

func TestCrashSaveStop(t *testing.T) {
	(&crashTest{
		driver: func(te *testEnv) backend.Driver {
			xd := &exportDriver{fakeDriver: te.drv, started: make(chan struct{})}
			xd.setLayer(reg("home/agent/a.txt", "a"))
			return xd
		},
		setup: func(te *testEnv) { te.create(CreateRequest{Agent: "claude", Name: crashName, Start: true}) },
		run: func(te *testEnv, _ *crashRecorder) {
			te.mustOp(te.m.SaveTemplate(bg, SaveRequest{Sandbox: crashName, Ref: "saved:1", Stop: true}))
		},
		recovered: func(te *testEnv, twice bool) {
			// The sandbox ran before the save, so it runs again. A manager
			// tries this one time (startAgain).
			sb := te.crashBox()
			if ok := sb != nil && (sb.State == StateRunning || twice && sb.State == StateStopped); !ok {
				te.t.Fatalf("the save left the sandbox %+v", sb)
			}
			if sb.State == StateStopped {
				te.mustOp(te.m.Start(bg, crashName))
			}
		},
		again: func(te *testEnv) {
			te.mustOp(te.m.SaveTemplate(bg, SaveRequest{Sandbox: crashName, Ref: "saved:1", Stop: true}))
			if tpl, err := te.tpl.Get("saved:1"); err != nil || layerOf(te.t, te, tpl)["home/agent/a.txt"] != "a" {
				te.t.Errorf("the saved template: %+v, %v", tpl, err)
			}
		},
		want: StateRunning,
	}).do(t)
}

// importCrashTest returns the crash test of an import. again gives the
// import again, unless the sandbox is there.
func importCrashTest(t *testing.T, run func(te *testEnv, r *crashRecorder, bundle []byte)) *crashTest {
	t.Helper()
	src, xd := newMoveSource(t)
	src.create(CreateRequest{Agent: "claude", Name: crashName, Env: map[string]string{"A": "1"}})
	xd.setLayer(reg("home/agent/a.txt", "a"))
	if _, err := src.pol.AddRule(policy.Rule{Action: policy.Deny, Kind: policy.KindNetwork,
		Hosts: []string{"bad.example.com:443"}, Sandbox: crashName}); err != nil {
		t.Fatal(err)
	}
	var bundle bytes.Buffer
	if err := src.m.Export(bg, crashName, ExportOptions{Disk: move.DiskFormatLayer}, &bundle); err != nil {
		t.Fatal(err)
	}
	return &crashTest{
		run: func(te *testEnv, r *crashRecorder) { run(te, r, bundle.Bytes()) },
		again: func(te *testEnv) {
			switch sb := te.crashBox(); {
			case sb == nil:
				te.mustOp(te.m.Import(bg, bytes.NewReader(bundle.Bytes()), ImportOptions{Start: true}))
			case sb.State != StateRunning:
				te.mustOp(te.m.Start(bg, sb.ID))
			}
			tpl, err := te.tpl.Get(te.crashBox().Template.Digest)
			if err != nil || layerOf(te.t, te, tpl)["home/agent/a.txt"] != "a" {
				te.t.Errorf("the template of the move: %+v, %v", tpl, err)
			}
			if rules := te.pol.Rules(crashName, false); !slices.ContainsFunc(rules, func(r policy.Rule) bool { return r.Action == policy.Deny }) {
				te.t.Errorf("the rules of the moved sandbox are %+v", rules)
			}
		},
		want: StateRunning,
	}
}

func TestCrashImport(t *testing.T) {
	importCrashTest(t, func(te *testEnv, r *crashRecorder, bundle []byte) {
		te.mustOp(te.m.Import(bg, &crashReader{Reader: bytes.NewReader(bundle), r: r}, ImportOptions{Start: true}))
	}).do(t)
}

// The import must fail: a client removes the source of a move after an
// import that succeeds, and the next daemon would remove the new sandbox
// with the marker RepairRemove.
func TestCrashImportLastWrite(t *testing.T) {
	importCrashTest(t, func(te *testEnv, r *crashRecorder, bundle []byte) {
		r.failLast()
		te.failWrite(te.m.Import(bg, bytes.NewReader(bundle), ImportOptions{}))
		if sb := te.crashBox(); sb != nil {
			te.t.Errorf("the import failed, and left the sandbox %+v", sb)
		}
	}).do(t)
}
