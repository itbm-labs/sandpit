//go:build linux || darwin

package fsevents

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// testStream returns a streamWatch for the roots, with a fake clock at the
// time now, and the stream paths of the roots.
func testStream(t *testing.T, roots ...Root) (*streamWatch, *fakeClock, []string) {
	t.Helper()
	specs, _, err := checkOptions(Options{Roots: roots}, 0)
	if err != nil {
		t.Fatal(err)
	}
	sr, err := openStreamRoots(specs, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeStreamRoots(sr) })
	w, c := testWatch(len(sr))
	c.t = time.Now()
	return &streamWatch{w: w, roots: sr}, c, streamPaths(sr)
}

func streamMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func streamWrite(t *testing.T, p string) {
	t.Helper()
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// drain returns the waiting events of w, and removes them.
func drain(w *Watch) []guestproto.FSEvent {
	w.mu.Lock()
	defer w.mu.Unlock()
	b := w.events
	w.events, w.overflow = nil, false
	clear(w.index)
	return b
}

func sortEvents(evs []guestproto.FSEvent) []guestproto.FSEvent {
	slices.SortFunc(evs, func(a, b guestproto.FSEvent) int {
		if a.Root != b.Root {
			return int(a.Root) - int(b.Root)
		}
		return strings.Compare(a.Path, b.Path)
	})
	return evs
}

func TestRelPath(t *testing.T) {
	for _, c := range []struct {
		prefix, p, want string
		ok              bool
	}{
		{"/w", "/w", "", true},
		{"/w", "/w/a/b", "a/b", true},
		{"/w", "/wx/a", "", false},
		{"/w", "/", "", false},
		{"/w", "w/a", "", false},
		{"/w/a", "/w", "", false},
		{"/", "/", "", true},
		{"/", "/a/b", "a/b", true},
		{"/", "a", "", false},
	} {
		got, ok := relPath(c.prefix, c.p)
		if got != c.want || ok != c.ok {
			t.Errorf("relPath(%q, %q) = %q, %v", c.prefix, c.p, got, ok)
		}
	}
}

func TestStreamRel(t *testing.T) {
	specs, _, err := checkOptions(Options{Roots: []Root{{Path: "/w", Exclude: []string{"node_modules", "a/skip"}}}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	r := &specs[0]
	long := strings.Repeat("n", guestproto.MaxFSPath+1)
	for _, c := range []struct {
		rel, want string
		res       relResult
	}{
		{"", "", relEvent},
		{"x.go", "x.go", relEvent},
		{"a/b/c", "a/b/c", relEvent},
		{"node_modules", "", relDrop},
		{"node_modules/x", "", relDrop},
		{"a/skip", "", relDrop},
		{"a/skip/x", "", relDrop},
		{"a/skipx", "a/skipx", relEvent},
		{".git/objects", ".git/objects", relEvent},
		{".git/objects/ab", "", relDrop},
		{"sub/.git/objects/ab/cd", "", relDrop},
		{"a/objects/ab", "a/objects/ab", relEvent},
		{"\xff", "", relParent},
		{"a/\xff", "a", relParent},
		{"a/\xff/b", "", relDrop},
		{"a//b", "", relDrop},
		{"a/./b", "", relDrop},
		{"a/../b", "", relDrop},
		{"a/..", "a", relParent},
		{long, "", relParent},
		{"d/" + long, "d", relParent},
		{long + "/x", "", relDrop},
	} {
		got, res := r.streamRel(c.rel)
		if got != c.want || res != c.res {
			t.Errorf("streamRel(%.20q) = %.20q, %d; want %.20q, %d", c.rel, got, res, c.want, c.res)
		}
	}
}

func TestStreamKind(t *testing.T) {
	for _, c := range []struct {
		flags  uint32
		exists bool
		want   string
	}{
		{fseItemCreated, false, guestproto.FSRemove},
		{fseItemRenamed, false, guestproto.FSRemove},
		{0, false, guestproto.FSRemove},
		{fseItemCreated | fseItemModified, true, guestproto.FSCreate},
		{fseItemRemoved | fseItemCreated, true, guestproto.FSCreate},
		{fseItemRemoved, true, guestproto.FSCreate},
		{fseItemCloned, true, guestproto.FSCreate},
		{fseItemRenamed | fseItemModified, true, guestproto.FSRename},
		{fseItemModified | fseItemInodeMetaMod, true, guestproto.FSWrite},
		{fseItemInodeMetaMod, true, guestproto.FSAttrib},
		{fseItemXattrMod, true, guestproto.FSAttrib},
		{fseItemChangeOwner, true, guestproto.FSAttrib},
		{fseItemFinderInfoMod, true, guestproto.FSAttrib},
		{0, true, guestproto.FSWrite},
	} {
		if got := streamKind(c.flags, c.exists); got != c.want {
			t.Errorf("streamKind(%#x, %v) = %s, want %s", c.flags, c.exists, got, c.want)
		}
	}
}

func TestStreamWatch(t *testing.T) {
	dir := t.TempDir()
	streamMkdir(t, filepath.Join(dir, "a"))
	streamMkdir(t, filepath.Join(dir, "node_modules"))
	streamWrite(t, filepath.Join(dir, "a", "f"))
	streamWrite(t, filepath.Join(dir, "node_modules", "x"))
	sw, _, paths := testStream(t, Root{Path: dir, Exclude: []string{"node_modules"}})
	p := paths[0]
	for _, c := range []struct {
		path  string
		flags uint32
		want  []guestproto.FSEvent
	}{
		{p + "/a/f", fseItemCreated | fseItemModified | fseItemIsFile, []guestproto.FSEvent{ev(0, "a/f", guestproto.FSCreate, false)}},
		{p + "/a/f", fseItemModified, []guestproto.FSEvent{ev(0, "a/f", guestproto.FSWrite, false)}},
		{p + "/a/f", fseItemInodeMetaMod, []guestproto.FSEvent{ev(0, "a/f", guestproto.FSAttrib, false)}},
		{p + "/a/f", fseItemRenamed, []guestproto.FSEvent{ev(0, "a/f", guestproto.FSRename, false)}},
		{p + "/a/old", fseItemRenamed, []guestproto.FSEvent{ev(0, "a/old", guestproto.FSRemove, false)}},
		{p + "/a/gone", fseItemRemoved | fseItemIsDir, []guestproto.FSEvent{ev(0, "a/gone", guestproto.FSRemove, true)}},
		{p + "/a/f", fseItemRemoved | fseItemCreated, []guestproto.FSEvent{ev(0, "a/f", guestproto.FSCreate, false)}},
		// The flag tells a folder, but the path is a file now.
		{p + "/a/f", fseItemModified | fseItemIsDir, []guestproto.FSEvent{ev(0, "a/f", guestproto.FSWrite, false)}},
		{p + "/a", 0, []guestproto.FSEvent{ev(0, "a", guestproto.FSWrite, true)}},
		{p + "/a/", fseItemModified | fseItemIsDir, []guestproto.FSEvent{ev(0, "a", guestproto.FSWrite, true)}},
		{p, fseItemInodeMetaMod | fseItemIsDir, []guestproto.FSEvent{ev(0, ".", guestproto.FSAttrib, true)}},
		{p, fseItemCreated | fseItemIsDir, []guestproto.FSEvent{ev(0, ".", guestproto.FSWrite, true)}},
		{p + "/a/\xff", fseItemCreated, []guestproto.FSEvent{ev(0, "a", guestproto.FSWrite, true)}},
		{p + "/node_modules/x", fseItemModified, nil},
		{p + "/node_modules", fseItemInodeMetaMod, nil},
		{filepath.Dir(p) + "/other", fseItemCreated, nil},
		{p + "x/a", fseItemCreated, nil},
		{"relative/a", fseItemCreated, nil},
		{p + "/a/f", fseHistoryDone, nil},
		{p, fseMustScanSubDirs, []guestproto.FSEvent{{Kind: guestproto.FSOverflow}}},
		{p, fseRootChanged, []guestproto.FSEvent{{Kind: guestproto.FSOverflow}}},
		{"/", fseKernelDropped | fseMustScanSubDirs, []guestproto.FSEvent{{Kind: guestproto.FSOverflow}}},
		{"/Volumes/x", fseMount, []guestproto.FSEvent{{Kind: guestproto.FSOverflow}}},
	} {
		sw.handle(c.path, c.flags)
		if got := drain(sw.w); !slices.Equal(got, c.want) {
			t.Errorf("handle(%q, %#x) = %v, want %v", c.path, c.flags, got, c.want)
		}
	}

	// A path event adds nothing to a waiting FSOverflow event.
	sw.handle(p, fseUserDropped)
	sw.handle(p+"/a/f", fseItemModified)
	if got := drain(sw.w); !slices.Equal(got, []guestproto.FSEvent{{Kind: guestproto.FSOverflow}}) {
		t.Errorf("events after an overflow: %v", got)
	}
}

func TestStreamWatchGone(t *testing.T) {
	dir := t.TempDir()
	sw, _, paths := testStream(t, Root{Path: dir})
	p := paths[0]
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	sw.handle(p+"/a", fseItemCreated)
	if got := drain(sw.w); !slices.Equal(got, []guestproto.FSEvent{ev(0, "a", guestproto.FSRemove, false)}) {
		t.Errorf("events in a root that is gone: %v", got)
	}
}

// TestStreamWatchTree checks the events of a folder that comes later with
// entries in it.
func TestStreamWatchTree(t *testing.T) {
	dir := t.TempDir()
	streamMkdir(t, filepath.Join(dir, "n", "m"))
	streamMkdir(t, filepath.Join(dir, "n", "skip", "y"))
	streamMkdir(t, filepath.Join(dir, "n", ".git", "objects", "ab"))
	streamMkdir(t, filepath.Join(dir, "out"))
	streamWrite(t, filepath.Join(dir, "n", "m", "g"))
	streamWrite(t, filepath.Join(dir, "n", "h"))
	// macOS refuses a name that is not valid UTF-8.
	_ = os.WriteFile(filepath.Join(dir, "n", "\xff"), nil, 0o644)
	streamWrite(t, filepath.Join(dir, "out", "secret"))
	if err := os.Symlink(filepath.Join(dir, "out"), filepath.Join(dir, "n", "link")); err != nil {
		t.Fatal(err)
	}
	sw, _, paths := testStream(t, Root{Path: dir, Exclude: []string{"n/skip"}})
	sw.handle(paths[0]+"/n", fseItemRenamed|fseItemIsDir)
	want := []guestproto.FSEvent{
		ev(0, "n", guestproto.FSRename, true),
		ev(0, "n/.git", guestproto.FSCreate, true),
		ev(0, "n/.git/objects", guestproto.FSCreate, true),
		ev(0, "n/h", guestproto.FSCreate, false),
		ev(0, "n/link", guestproto.FSCreate, false),
		ev(0, "n/m", guestproto.FSCreate, true),
		ev(0, "n/m/g", guestproto.FSCreate, false),
	}
	// The name that is not valid UTF-8 gives an event for "n", which
	// merges with the event of "n".
	if got := sortEvents(drain(sw.w)); !slices.Equal(got, sortEvents(want)) {
		t.Errorf("events %v, want %v", got, want)
	}

	// A modified folder gives no events for its entries.
	sw.handle(paths[0]+"/n", fseItemModified|fseItemIsDir)
	if got := drain(sw.w); !slices.Equal(got, []guestproto.FSEvent{ev(0, "n", guestproto.FSWrite, true)}) {
		t.Errorf("events %v", got)
	}

	// The scan stops at the pending limit.
	big := filepath.Join(dir, "big")
	streamMkdir(t, big)
	for i := range MaxPending + 1 {
		if err := os.WriteFile(filepath.Join(big, "f"+strconv.Itoa(i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sw.handle(paths[0]+"/big", fseItemCreated|fseItemIsDir)
	if got := drain(sw.w); !slices.Equal(got, []guestproto.FSEvent{{Kind: guestproto.FSOverflow}}) {
		t.Errorf("a large folder: %d events", len(got))
	}
}

func TestStreamWatchEcho(t *testing.T) {
	dir := t.TempDir()
	streamMkdir(t, filepath.Join(dir, "a"))
	f := filepath.Join(dir, "a", "f")
	streamWrite(t, f)
	sw, c, paths := testStream(t, Root{Path: dir})
	p := paths[0]
	old := c.t.Add(-time.Minute)
	if err := os.Chtimes(f, old, old); err != nil {
		t.Fatal(err)
	}
	sw.w.Replayed([]guestproto.FSEvent{ev(0, "a/f", guestproto.FSWrite, false)})

	// The echo of the replay has the older flags of the path too.
	c.add(time.Second)
	sw.handle(p+"/a/f", fseItemInodeMetaMod|fseItemModified|fseItemCreated)
	if got := drain(sw.w); len(got) != 0 {
		t.Errorf("an echo gives %v", got)
	}

	// A write after the replay is not an echo.
	newer := c.t
	if err := os.Chtimes(f, newer, newer); err != nil {
		t.Fatal(err)
	}
	sw.handle(p+"/a/f", fseItemInodeMetaMod|fseItemModified)
	if got := drain(sw.w); !slices.Equal(got, []guestproto.FSEvent{ev(0, "a/f", guestproto.FSWrite, false)}) {
		t.Errorf("a write after the replay gives %v", got)
	}

	// After EchoWindow, a mode change is not an echo.
	if err := os.Chtimes(f, old, old); err != nil {
		t.Fatal(err)
	}
	c.add(EchoWindow + time.Millisecond)
	sw.handle(p+"/a/f", fseItemInodeMetaMod)
	if got := drain(sw.w); !slices.Equal(got, []guestproto.FSEvent{ev(0, "a/f", guestproto.FSAttrib, false)}) {
		t.Errorf("a mode change after the echo window gives %v", got)
	}

	// The parent folder of a replayed path, and a root after an
	// FSOverflow replay.
	sw.w.Replayed([]guestproto.FSEvent{ev(0, "a/f", guestproto.FSWrite, false), {Kind: guestproto.FSOverflow}})
	c.add(time.Second)
	sw.handle(p+"/a", fseItemInodeMetaMod|fseItemIsDir)
	sw.handle(p, fseItemInodeMetaMod|fseItemIsDir)
	if got := drain(sw.w); len(got) != 0 {
		t.Errorf("echoes of folders give %v", got)
	}
}

func TestStreamWatchRoots(t *testing.T) {
	dir := t.TempDir()
	streamMkdir(t, filepath.Join(dir, "a"))
	streamWrite(t, filepath.Join(dir, "a", "f"))
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	sw, _, paths := testStream(t, Root{Path: link}, Root{Path: filepath.Join(dir, "a")})
	if !slices.Contains(sw.roots[0].prefixes, link) || len(sw.roots[0].prefixes) != 2 {
		t.Errorf("prefixes %q", sw.roots[0].prefixes)
	}
	sw.handle(paths[0]+"/a/f", fseItemModified)
	want := []guestproto.FSEvent{ev(0, "a/f", guestproto.FSWrite, false), ev(1, "f", guestproto.FSWrite, false)}
	if got := sortEvents(drain(sw.w)); !slices.Equal(got, want) {
		t.Errorf("events %v, want %v", got, want)
	}
	// The path of the link is a prefix of root 0 only.
	sw.handle(link+"/a/f", fseItemModified)
	if got := drain(sw.w); !slices.Equal(got, want[:1]) {
		t.Errorf("events %v, want %v", got, want[:1])
	}
}

func TestOpenStreamRoots(t *testing.T) {
	dir := t.TempDir()
	specs, _, err := checkOptions(Options{Roots: []Root{{Path: dir}}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	// A kernel path that names another folder is not a prefix.
	sr, err := openStreamRoots(specs, func(*os.File) (string, error) { return "/", nil })
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(sr[0].prefixes, "/") {
		t.Errorf("prefixes %q", sr[0].prefixes)
	}
	closeStreamRoots(sr)
	real, _ := filepath.EvalSymlinks(dir)
	sr, err = openStreamRoots(specs, func(*os.File) (string, error) { return real, nil })
	if err != nil || sr[0].prefixes[0] != real {
		t.Fatalf("prefixes %v, %v", sr, err)
	}
	closeStreamRoots(sr)

	specs, _, err = checkOptions(Options{Roots: []Root{{Path: dir}, {Path: filepath.Join(dir, "none")}}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openStreamRoots(specs, nil); err == nil || !strings.Contains(err.Error(), "root 1") {
		t.Errorf("a missing root: %v", err)
	}
}

// FuzzStreamEvent checks that a stream event never gives an event with a
// path that is not local to the root, not valid UTF-8, too long, or in
// an excluded folder. A guest makes the names of the paths.
func FuzzStreamEvent(f *testing.F) {
	dir := f.TempDir()
	for _, d := range []string{"a/b", "node_modules/x", ".git/objects/ab"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			f.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "a", "f"), nil, 0o644); err != nil {
		f.Fatal(err)
	}
	specs, _, err := checkOptions(Options{Roots: []Root{{Path: dir, Exclude: []string{"node_modules"}}}}, 0)
	if err != nil {
		f.Fatal(err)
	}
	sr, err := openStreamRoots(specs, nil)
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { closeStreamRoots(sr) })
	sw := &streamWatch{w: newWatch(1, nil, nil), roots: sr}
	prefix := sr[0].prefixes[0]

	f.Add("a/f", uint32(fseItemCreated), false)
	f.Add("a", uint32(fseItemRenamed|fseItemIsDir), false)
	f.Add("node_modules/x", uint32(fseItemModified), false)
	f.Add("a/../../etc", uint32(fseItemModified), false)
	f.Add("a/\xff/b", uint32(fseItemCreated), false)
	f.Add("/etc/passwd", uint32(fseItemModified), true)
	f.Add("", uint32(fseItemInodeMetaMod), false)
	f.Add("a//", uint32(0), false)
	f.Fuzz(func(t *testing.T, p string, flags uint32, abs bool) {
		full := prefix + "/" + p
		if abs {
			full = p
		}
		sw.handle(full, flags)
		evs := drain(sw.w)
		for _, e := range evs {
			if e.Kind == guestproto.FSOverflow {
				if e.Path != "" || len(evs) != 1 {
					t.Fatalf("overflow %+v", evs)
				}
				continue
			}
			switch e.Kind {
			case guestproto.FSCreate, guestproto.FSRemove, guestproto.FSRename, guestproto.FSWrite, guestproto.FSAttrib:
			default:
				t.Fatalf("kind %q", e.Kind)
			}
			if e.Root != 0 || e.Path == "" || len(e.Path) > guestproto.MaxFSPath || !utf8.ValidString(e.Path) {
				t.Fatalf("event %+v", e)
			}
			if e.Path != "." && (!filepath.IsLocal(e.Path) || path.Clean(e.Path) != e.Path || strings.Contains(e.Path, "\x00")) {
				t.Fatalf("path %q", e.Path)
			}
			if e.Path == "node_modules" || strings.HasPrefix(e.Path, "node_modules/") {
				t.Fatalf("excluded path %q", e.Path)
			}
		}
	})
}
