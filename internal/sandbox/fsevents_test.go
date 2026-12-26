package sandbox

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/fsevents"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// fsGuest is the file event replay of a fake guest agent. It records the
// calls and the events, and answers each batch with an FSAck.
type fsGuest struct {
	mu       sync.Mutex
	features []string
	// refuse, when it is not empty, is the error answer of each call.
	refuse string
	// ack, when it is not nil, makes the ack of a batch of n events.
	ack func(n int) guestproto.FSAck
	// replay, when it is not nil, runs for each event before the ack.
	replay func(roots []string, ev guestproto.FSEvent)
	roots  [][]string
	events []guestproto.FSEvent

	calls  atomic.Int32 // all OpFSEvents calls
	times  callTimes    // the times of the calls
	active atomic.Int32 // streams that are open
}

func newFSGuest() *fsGuest {
	return &fsGuest{features: []string{guestproto.FeaturePortForward, guestproto.FeatureFSEvents}}
}

func (g *fsGuest) serve(req guestproto.Request, st net.Conn) {
	g.calls.Add(1)
	g.times.add()
	g.mu.Lock()
	supported := slices.Contains(g.features, guestproto.FeatureFSEvents)
	refuse, ack, replay := g.refuse, g.ack, g.replay
	g.roots = append(g.roots, slices.Clone(req.Roots))
	g.mu.Unlock()
	switch {
	case !supported:
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: "unknown operation \"fs.events\""})
		return
	case refuse != "":
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: refuse})
		return
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	g.active.Add(1)
	defer g.active.Add(-1)
	for {
		b, err := guestproto.ReadFSBatch(st)
		if err != nil {
			return
		}
		g.mu.Lock()
		g.events = append(g.events, b.Events...)
		g.mu.Unlock()
		if replay != nil {
			for _, ev := range b.Events {
				replay(req.Roots, ev)
			}
		}
		a := guestproto.FSAck{N: len(b.Events)}
		if ack != nil {
			a = ack(len(b.Events))
		}
		if err := guestproto.WriteJSON(st, a); err != nil {
			return
		}
	}
}

// set changes the guest under its lock.
func (g *fsGuest) set(f func(g *fsGuest)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f(g)
}

// seen returns the events with this path.
func (g *fsGuest) seen(path string) []guestproto.FSEvent {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []guestproto.FSEvent
	for _, ev := range g.events {
		if ev.Path == path {
			out = append(out, ev)
		}
	}
	return out
}

// allRoots returns the Request.Roots of each call.
func (g *fsGuest) allRoots() [][]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.roots)
}

// fsHandler is the guest agent of a sandbox in fsDriver.
type fsHandler struct {
	fake *fakeGuest
	fs   *fsGuest
}

func (h *fsHandler) Serve(req guestproto.Request, st net.Conn) {
	switch req.Op {
	case guestproto.OpHello, guestproto.OpHealth:
		defer st.Close()
		h.fs.mu.Lock()
		features := slices.Clone(h.fs.features)
		h.fs.mu.Unlock()
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Version: guestproto.Version, Agent: "fake", Features: features})
	case guestproto.OpFSEvents:
		defer st.Close()
		h.fs.serve(req, st)
	default:
		h.fake.Serve(req, st)
	}
}

// fsDriver is a fakeDriver whose guest agent replays file events.
type fsDriver struct {
	*fakeDriver
	fs *fsGuest
}

func (d *fsDriver) DialGuest(_ context.Context, id string) (net.Conn, error) {
	d.guestDials.Add(1)
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	if b == nil || !b.running {
		return nil, backend.ErrNotRunning
	}
	c1, c2 := net.Pipe()
	b.conns = append(b.conns, c2)
	h := &fsHandler{fake: b.guest, fs: d.fs}
	go func() {
		_ = guestproto.Serve(c2, h)
		c2.Close()
	}()
	return c1, nil
}

// fsEnv is a test environment with a host file watcher and a guest agent
// that replays file events.
type fsEnv struct {
	*testEnv
	fs  *fsGuest
	src fsevents.Source
}

func newFSEnv(t *testing.T) *fsEnv {
	t.Helper()
	src, err := fsevents.New()
	if errors.Is(err, fsevents.ErrUnsupported) {
		t.Skip("no host file events on this OS")
	}
	if err != nil {
		t.Fatal(err)
	}
	fe := &fsEnv{fs: newFSGuest(), src: src}
	fe.testEnv = newTestEnv(t, func(te *testEnv, o *Options) {
		o.Drivers = map[string]backend.Driver{"gvisor": &fsDriver{fakeDriver: te.drv, fs: fe.fs}}
		o.FileEvents = src
	})
	// The cleanups run in the reverse order: the manager closes first.
	t.Cleanup(func() { src.Close() })
	return fe
}

// options returns the options of a new manager on the same folders,
// driver and Source.
func (fe *fsEnv) options() Options {
	o := fe.testEnv.options()
	o.Drivers = map[string]backend.Driver{"gvisor": &fsDriver{fakeDriver: fe.drv, fs: fe.fs}}
	o.FileEvents = fe.src
	return o
}

// sandbox makes a running sandbox in direct mode with the workspace ws.
func (fe *fsEnv) sandbox(name, ws string) *Sandbox {
	fe.t.Helper()
	return fe.create(CreateRequest{Agent: "claude", Name: name, Workspace: ws, Start: true})
}

// waitReplay writes the file name in dir on the host until the guest gets
// an event for path, so that the watch is in place.
func (fe *fsEnv) waitReplay(dir, name, path string) {
	fe.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for i := 0; time.Now().Before(deadline); i++ {
		if err := os.WriteFile(filepath.Join(dir, name), []byte{byte(i)}, 0o644); err != nil {
			fe.t.Fatal(err)
		}
		for range 20 {
			if len(fe.fs.seen(path)) > 0 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	fe.t.Fatalf("the guest got no event for %s", path)
}

// limited tells if the sandbox has the limited feature file-events.
func (fe *fsEnv) limited(key string) bool {
	return slices.Contains(fe.get(key).Limited, LimitedFileEvents)
}

func TestFileEventsReplay(t *testing.T) {
	fe := newFSEnv(t)
	ws := workspaceDir(t, "replay")
	sb := fe.sandbox("replay", ws)
	fe.waitReplay(ws, "a.txt", "a.txt")

	if roots := fe.fs.allRoots(); len(roots) != 1 || !slices.Equal(roots[0], []string{ws}) {
		t.Fatalf("roots %q, want [[%s]]", roots, ws)
	}
	ev := fe.fs.seen("a.txt")[0]
	if ev.Root != 0 || ev.Dir || (ev.Kind != guestproto.FSCreate && ev.Kind != guestproto.FSWrite) {
		t.Errorf("event %+v", ev)
	}
	// A folder that comes later gets a watch.
	if err := os.MkdirAll(filepath.Join(ws, "src", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	fe.waitReplay(filepath.Join(ws, "src", "pkg"), "b.go", "src/pkg/b.go")
	if err := os.Remove(filepath.Join(ws, "src", "pkg", "b.go")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a remove event", func() bool {
		return slices.ContainsFunc(fe.fs.seen("src/pkg/b.go"), func(ev guestproto.FSEvent) bool { return ev.Kind == guestproto.FSRemove })
	})

	got := fe.get(sb.ID)
	if got.FileEvents.StartedAt.IsZero() || !got.FileEvents.StartedAt.Equal(got.StartedAt) || !got.FileEvents.Enabled ||
		got.FileEvents.MaxWatches != config.DefaultMaxWatches {
		t.Errorf("file event settings of the start %+v, started at %v", got.FileEvents, got.StartedAt)
	}
	if slices.Contains(got.Limited, LimitedFileEvents) {
		t.Errorf("limited %q", got.Limited)
	}
	// A stop ends the stream.
	te := fe.testEnv
	te.mustOp(te.m.Stop(context.Background(), sb.ID, 0))
	eventually(t, "the stream ends", func() bool { return fe.fs.active.Load() == 0 })
}

func TestFileEventsRoots(t *testing.T) {
	fe := newFSEnv(t)
	ws := workspaceDir(t, "roots")
	extra := realTempDir(t)
	ro := realTempDir(t)
	file := filepath.Join(realTempDir(t), "notes.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"node_modules", "keep", "data"} {
		if err := os.MkdirAll(filepath.Join(ws, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sb := fe.create(CreateRequest{
		Agent: "claude", Name: "roots", Workspace: ws, Start: true,
		Shadows: []string{"node_modules"},
		Mounts: []backend.Mount{
			{Source: ro, Destination: "/mnt/ro", ReadOnly: true},
			{Source: extra, Destination: ws + "/data"},
			{Source: file, Destination: "/mnt/notes.txt"},
		},
	})
	fe.waitReplay(ws, "x", "x")
	roots, guest := fileEventRoots(fe.get(sb.ID))
	if !slices.Equal(guest, []string{ws, ws + "/data"}) {
		t.Fatalf("guest roots %q", guest)
	}
	if len(roots) != 2 || roots[0].Path != ws || !slices.Equal(roots[0].Exclude, []string{"node_modules", "data"}) ||
		roots[1].Path != extra || len(roots[1].Exclude) != 0 {
		t.Fatalf("roots %+v", roots)
	}
	if got := fe.fs.allRoots(); len(got) != 1 || !slices.Equal(got[0], guest) {
		t.Fatalf("Request.Roots %q", got)
	}
	// The shadow folder and the nested mount give no event in the
	// workspace root. The nested mount gives events in its own root.
	for _, p := range []string{"node_modules/a.js", "data/d.csv", "keep/k.txt"} {
		if err := os.WriteFile(filepath.Join(ws, p), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(extra, "e.csv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the events of keep and of the extra mount", func() bool {
		return len(fe.fs.seen("keep/k.txt")) > 0 && slices.ContainsFunc(fe.fs.seen("e.csv"), func(ev guestproto.FSEvent) bool { return ev.Root == 1 })
	})
	time.Sleep(2 * fsevents.Window)
	for _, p := range []string{"node_modules/a.js", "data/d.csv"} {
		if ev := fe.fs.seen(p); len(ev) > 0 {
			t.Errorf("events for %s: %+v", p, ev)
		}
	}
}

func TestFileEventRootsTable(t *testing.T) {
	// The mount sources of a sandbox are real paths (checkMounts).
	realDir := func() string {
		d, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	ws := realDir()
	other := realDir()
	file := filepath.Join(other, "f")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(other, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(realDir(), "link")
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	sb := &Sandbox{
		Mode: ModeDirect,
		Mounts: []backend.Mount{
			{Source: ws, Destination: "/w"},
			{Source: other, Destination: "/w/a/b"},
			{Source: other, Destination: "/w/ro", ReadOnly: true},
			{Source: file, Destination: "/w/file"},
			{Source: link, Destination: "/link"},
			// A folder under a link: the guest can put a link above the
			// source of a nested mount.
			{Source: filepath.Join(link, "sub"), Destination: "/under-link"},
			{Source: filepath.Join(ws, "missing"), Destination: "/missing"},
			{Source: other, Destination: "/elsewhere"},
		},
		Shadows: []string{"/w/node_modules", "/w/a/b/c", "/other/x"},
	}
	roots, guest := fileEventRoots(sb)
	if !slices.Equal(guest, []string{"/w", "/w/a/b", "/elsewhere"}) {
		t.Fatalf("guest roots %q", guest)
	}
	want := [][]string{
		{"node_modules", "a/b/c", "a/b", "ro", "file"},
		{"c"},
		nil,
	}
	for i, r := range roots {
		if !slices.Equal(r.Exclude, want[i]) {
			t.Errorf("root %d (%s) excludes %q, want %q", i, guest[i], r.Exclude, want[i])
		}
	}
	if roots[0].Path != ws || roots[1].Path != other || roots[2].Path != other {
		t.Errorf("host roots %+v", roots)
	}
	// In review mode on a microVM, the root is the lower layer of the
	// overlay in the guest. The other mounts are read-only, so they are no
	// roots. On gVisor, the host has the overlay, and there are no roots.
	rev := &Sandbox{
		Mode:    ModeReview,
		Backend: backendLibkrun,
		Mounts: []backend.Mount{
			{Source: ws, Destination: "/w", ReadOnly: true, Review: true},
			{Source: other, Destination: "/w/ro", ReadOnly: true},
		},
		Shadows: []string{"/w/node_modules"},
	}
	roots, guest = fileEventRoots(rev)
	if !slices.Equal(guest, []string{guestproto.ReviewLowerDir}) || len(roots) != 1 || roots[0].Path != ws ||
		!slices.Equal(roots[0].Exclude, []string{"node_modules", "ro"}) {
		t.Errorf("the roots in review mode: %+v, guest %q", roots, guest)
	}
	rev.Backend = backendGVisor
	if roots, _ := fileEventRoots(rev); len(roots) != 0 {
		t.Errorf("the roots in review mode on gVisor: %+v", roots)
	}
	// The guest agent takes at most guestproto.MaxFSRoots roots.
	many := &Sandbox{Mode: ModeDirect}
	for i := range guestproto.MaxFSRoots + 3 {
		many.Mounts = append(many.Mounts, backend.Mount{Source: other, Destination: "/m/" + strings.Repeat("x", i+1)})
	}
	if roots, guest := fileEventRoots(many); len(roots) != guestproto.MaxFSRoots || len(guest) != guestproto.MaxFSRoots {
		t.Errorf("%d roots and %d guest roots", len(roots), len(guest))
	}
}

func TestFileEventsOff(t *testing.T) {
	fe := newFSEnv(t)
	fe.setSettings(func(s *config.Settings) {
		off := false
		s.FileEvents.Enabled = &off
	})
	sb := fe.sandbox("off", workspaceDir(t, "off"))
	// A mountless sandbox has no replay either.
	fe.create(CreateRequest{Agent: "claude", Name: "none", Mode: ModeMountless, Start: true})
	time.Sleep(300 * time.Millisecond)
	if n := fe.fs.calls.Load(); n != 0 {
		t.Fatalf("%d file event calls", n)
	}
	if got := fe.get(sb.ID).FileEvents; got.Enabled || !got.StartedAt.Equal(fe.get(sb.ID).StartedAt) {
		t.Errorf("file event settings of the start %+v", got)
	}
}

func TestFileEventsNoSource(t *testing.T) {
	g := newFSGuest()
	te := newTestEnv(t, func(te *testEnv, o *Options) {
		o.Drivers = map[string]backend.Driver{"gvisor": &fsDriver{fakeDriver: te.drv, fs: g}}
	})
	sb := te.create(CreateRequest{Agent: "claude", Name: "nosrc", Workspace: workspaceDir(t, "nosrc"), Start: true})
	time.Sleep(300 * time.Millisecond)
	if n := g.calls.Load(); n != 0 {
		t.Fatalf("%d file event calls with no Source", n)
	}
	// The sandbox keeps the settings of its start for a later daemon
	// with a Source.
	if got := te.get(sb.ID); !got.FileEvents.Enabled || !got.FileEvents.StartedAt.Equal(got.StartedAt) {
		t.Errorf("file event settings of the start %+v, started at %v", got.FileEvents, got.StartedAt)
	}
}

func TestFileEventsOldGuest(t *testing.T) {
	fe := newFSEnv(t)
	fe.fs.set(func(g *fsGuest) { g.features = []string{guestproto.FeaturePortForward} })
	sb := fe.sandbox("old", workspaceDir(t, "old"))
	time.Sleep(300 * time.Millisecond)
	if n := fe.fs.calls.Load(); n != 0 {
		t.Fatalf("%d file event calls to a guest agent with no file event feature", n)
	}
	if got := fe.get(sb.ID); got.State != StateRunning || slices.Contains(got.Limited, LimitedFileEvents) {
		t.Fatalf("state %s, limited %q", got.State, got.Limited)
	}
}

func TestFileEventsUnknownCall(t *testing.T) {
	// A guest agent that lists the feature, but does not know the call:
	// the loop stops after one call.
	fe := newFSEnv(t)
	fe.fs.set(func(g *fsGuest) { g.refuse = "unknown operation \"fs.events\"" })
	fe.sandbox("unknown", workspaceDir(t, "unknown"))
	eventually(t, "one call", func() bool { return fe.fs.calls.Load() == 1 })
	time.Sleep(300 * time.Millisecond)
	if n := fe.fs.calls.Load(); n != 1 {
		t.Fatalf("%d file event calls", n)
	}
}

func TestFileEventsGuestError(t *testing.T) {
	fe := newFSEnv(t)
	fe.fs.set(func(g *fsGuest) { g.refuse = "cannot open the roots\x1b[2J" })
	ws := workspaceDir(t, "refused")
	fe.sandbox("refused", ws)
	// The loop waits longer after each failure.
	fe.fs.times.checkBackoff(t, fsBackoffMin)
	// The events wait in the Watch, and come when the guest takes them.
	if err := os.WriteFile(filepath.Join(ws, "early.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * fsevents.Window)
	fe.fs.set(func(g *fsGuest) { g.refuse = "" })
	eventually(t, "the event of the time with no stream", func() bool { return len(fe.fs.seen("early.txt")) > 0 })
}

func TestFileEventsReconnect(t *testing.T) {
	fe := newFSEnv(t)
	ws := workspaceDir(t, "again")
	sb := fe.sandbox("again", ws)
	fe.waitReplay(ws, "one.txt", "one.txt")
	calls := fe.fs.calls.Load()
	// The guest connection ends, and the sandbox keeps running.
	fe.drv.dropConns(sb.ID)
	eventually(t, "a new stream", func() bool { return fe.fs.calls.Load() > calls && fe.fs.active.Load() == 1 })
	fe.waitReplay(ws, "two.txt", "two.txt")

	// The guest connection ends again and again, with no host event in
	// between. Each time, a new stream opens soon: the backoff does not
	// grow over reconnects.
	for i := range 6 {
		calls := fe.fs.calls.Load()
		fe.drv.dropConns(sb.ID)
		// A backoff that grows would be 6.4 s after the sixth end.
		const limit = 5 * time.Second
		deadline := time.Now().Add(limit)
		for fe.fs.calls.Load() == calls {
			if time.Now().After(deadline) {
				t.Fatalf("no new stream in %v after the end %d of the guest connection", limit, i+1)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	fe.waitReplay(ws, "three.txt", "three.txt")
}

func TestFileEventsBadAck(t *testing.T) {
	fe := newFSEnv(t)
	// An ack that counts more events than the batch has.
	var bad atomic.Bool
	bad.Store(true)
	fe.fs.set(func(g *fsGuest) {
		g.ack = func(n int) guestproto.FSAck {
			if bad.Swap(false) {
				return guestproto.FSAck{N: n + 1}
			}
			return guestproto.FSAck{N: n}
		}
	})
	ws := workspaceDir(t, "badack")
	fe.sandbox("badack", ws)
	fe.waitReplay(ws, "first.txt", "first.txt")
	// The daemon closes the stream, opens a new one and sends the batch
	// again.
	eventually(t, "a second stream with the batch again", func() bool {
		return fe.fs.calls.Load() >= 2 && len(fe.fs.seen("first.txt")) >= 2
	})
}

func TestFileEventsEcho(t *testing.T) {
	fe := newFSEnv(t)
	ws := workspaceDir(t, "echo")
	// Like the guest agent on a bind mount: the replay changes the mode
	// of the file to the same mode, and the host sees an attrib event.
	fe.fs.set(func(g *fsGuest) {
		g.replay = func(roots []string, ev guestproto.FSEvent) {
			p := filepath.Join(roots[ev.Root], filepath.FromSlash(ev.Path))
			if fi, err := os.Lstat(p); err == nil {
				_ = os.Chmod(p, fi.Mode().Perm())
			}
		}
	})
	fe.sandbox("echo", ws)
	fe.waitReplay(ws, "f.txt", "f.txt")
	// The events of the last host writes can still come. An echo would
	// come again and again, so there would be no time with no event.
	for end, n := time.Now().Add(waittest.Limit), -1; ; {
		got := len(fe.fs.seen("f.txt"))
		if got == n {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("%d events for f.txt after the replay: the echo comes back", got)
		}
		n = got
		time.Sleep(500 * time.Millisecond)
	}
}

func TestFileEventsCap(t *testing.T) {
	if goruntime.GOOS == "darwin" {
		t.Skip("the FSEvents source of macOS watches all folders, and has no watch cap")
	}
	fe := newFSEnv(t)
	fe.setSettings(func(s *config.Settings) { s.FileEvents.MaxWatches = 2 })
	ws := workspaceDir(t, "cap")
	for _, d := range []string{"a", "b", "c"} {
		if err := os.MkdirAll(filepath.Join(ws, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sb := fe.sandbox("cap", ws)
	eventually(t, "the file-events limitation", func() bool { return fe.limited(sb.ID) })
	if got := fe.get(sb.ID).Limited; !slices.Contains(got, "docker") {
		t.Errorf("limited %q: the other features must stay", got)
	}
	// The next start with a higher cap clears it.
	te := fe.testEnv
	te.mustOp(te.m.Stop(context.Background(), sb.ID, 0))
	if !fe.limited(sb.ID) {
		t.Error("a stop removed the file-events limitation")
	}
	fe.setSettings(func(s *config.Settings) { s.FileEvents.MaxWatches = 100 })
	waittest.Later(t) // the time of a start names it
	te.mustOp(te.m.Start(context.Background(), sb.ID))
	fe.waitReplay(filepath.Join(ws, "c"), "c.txt", "c/c.txt")
	if fe.limited(sb.ID) {
		t.Errorf("limited %q after a start under the cap", fe.get(sb.ID).Limited)
	}
}

func TestFileEventsKeepStartSettings(t *testing.T) {
	fe := newFSEnv(t)
	ws := workspaceDir(t, "keep")
	sb := fe.sandbox("keep", ws)
	fe.waitReplay(ws, "one.txt", "one.txt")
	// A change of the settings applies at the next start, also after a
	// restart of the daemon.
	fe.setSettings(func(s *config.Settings) {
		off := false
		s.FileEvents.Enabled = &off
	})
	te := fe.testEnv
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the stream ends", func() bool { return fe.fs.active.Load() == 0 })
	calls := fe.fs.calls.Load()
	te.open(fe.options())
	eventually(t, "a new stream after the restart", func() bool { return fe.fs.calls.Load() > calls })
	fe.waitReplay(ws, "two.txt", "two.txt")

	te.mustOp(te.m.Stop(context.Background(), sb.ID, 0))
	te.mustOp(te.m.Start(context.Background(), sb.ID))
	calls = fe.fs.calls.Load()
	time.Sleep(300 * time.Millisecond)
	if n := fe.fs.calls.Load(); n != calls {
		t.Fatalf("%d file event calls after a start with file events off", n-calls)
	}
	if got := fe.get(sb.ID).FileEvents; got.Enabled {
		t.Errorf("file event settings of the new start %+v", got)
	}
}

func TestFileEventsLimited(t *testing.T) {
	tests := []struct {
		in   []string
		on   bool
		want []string
	}{
		{nil, false, nil},
		{nil, true, []string{LimitedFileEvents}},
		{[]string{"docker"}, true, []string{"docker", LimitedFileEvents}},
		{[]string{LimitedFileEvents, "docker"}, true, []string{"docker", LimitedFileEvents}},
		{[]string{LimitedFileEvents, "docker"}, false, []string{"docker"}},
		{[]string{LimitedFileEvents}, false, nil},
	}
	for _, tc := range tests {
		in := slices.Clone(tc.in)
		if got := fileEventsLimited(tc.in, tc.on); !slices.Equal(got, tc.want) {
			t.Errorf("fileEventsLimited(%q, %v) = %q, want %q", tc.in, tc.on, got, tc.want)
		}
		if !slices.Equal(in, tc.in) {
			t.Errorf("fileEventsLimited changed its input %q", tc.in)
		}
	}
}

func TestValidFSEvents(t *testing.T) {
	in := []guestproto.FSEvent{
		{Root: 0, Path: "a", Kind: guestproto.FSWrite},
		{Root: 2, Path: "b", Kind: guestproto.FSWrite},
		{Root: 1, Path: "c", Kind: "chmod"},
		{Root: 1, Path: "d\xff", Kind: guestproto.FSCreate},
		{Root: 1, Path: strings.Repeat("e", guestproto.MaxFSPath+1), Kind: guestproto.FSCreate},
		{Root: 1, Kind: guestproto.FSOverflow},
	}
	got := validFSEvents(in, 2)
	if len(got) != 2 || got[0].Path != "a" || got[1].Kind != guestproto.FSOverflow {
		t.Fatalf("valid events %+v", got)
	}
}
