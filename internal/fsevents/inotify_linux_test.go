package fsevents

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func newTestSource(t *testing.T) *inotifySource {
	t.Helper()
	src, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })
	return src.(*inotifySource)
}

func watch(t *testing.T, s *inotifySource, opts Options) *Watch {
	t.Helper()
	w, err := s.Watch(opts)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w
}

func mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, p, data string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// collect returns the events of w until each event of want came, or it
// fails after the timeout. A want event matches an event with the same
// root, path, kind and Dir.
func collect(t *testing.T, w *Watch, want ...guestproto.FSEvent) []guestproto.FSEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	left := map[guestproto.FSEvent]bool{}
	for _, e := range want {
		left[e] = true
	}
	var all []guestproto.FSEvent
	for len(left) > 0 {
		b, err := w.Next(ctx)
		if err != nil {
			t.Fatalf("Next: %v; still waiting for %v; got %v", err, keys(left), all)
		}
		checkBatch(t, b)
		for _, e := range b {
			delete(left, e)
		}
		all = append(all, b...)
	}
	return all
}

// quiet returns the events of w in d.
func quiet(t *testing.T, w *Watch, d time.Duration) []guestproto.FSEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	var all []guestproto.FSEvent
	for {
		b, err := w.Next(ctx)
		if err != nil {
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Next: %v", err)
			}
			return all
		}
		checkBatch(t, b)
		all = append(all, b...)
	}
}

// checkBatch checks that a batch has each path one time.
func checkBatch(t *testing.T, b []guestproto.FSEvent) {
	t.Helper()
	seen := map[key]bool{}
	for _, e := range b {
		k := key{e.Root, e.Path}
		if seen[k] {
			t.Errorf("the batch has %v two times: %v", k, b)
		}
		seen[k] = true
	}
}

func keys(m map[guestproto.FSEvent]bool) []guestproto.FSEvent {
	var out []guestproto.FSEvent
	for k := range m {
		out = append(out, k)
	}
	return out
}

func hasPath(evs []guestproto.FSEvent, f func(guestproto.FSEvent) bool) bool {
	for _, e := range evs {
		if f(e) {
			return true
		}
	}
	return false
}

// waitFor polls cond until it is true.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// dirPaths returns the watched folders of w.
func dirPaths(s *inotifySource, w *Watch) map[key]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[key]bool{}
	for iw := range s.watches {
		if iw.w != w {
			continue
		}
		for k := range iw.dirs {
			out[k] = true
		}
	}
	return out
}

// watchedInode tells if a watch of the Source is on the folder p.
func watchedInode(t *testing.T, s *inotifySource, p string) bool {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Stat(p, &st); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.wds {
		if e.dev == uint64(st.Dev) && e.ino == uint64(st.Ino) {
			return true
		}
	}
	return false
}

func TestWatchLaterFolders(t *testing.T) {
	s := newTestSource(t)
	root := t.TempDir()
	w := watch(t, s, Options{Roots: []Root{{Path: root}}})
	if n := w.Watches(); n != 1 {
		t.Fatalf("Watches %d, want 1", n)
	}

	mkdir(t, filepath.Join(root, "a/b/c"))
	write(t, filepath.Join(root, "a/b/c/f"), "x")
	collect(t, w,
		ev(0, "a", guestproto.FSCreate, true),
		ev(0, "a/b", guestproto.FSCreate, true),
		ev(0, "a/b/c", guestproto.FSCreate, true),
		ev(0, "a/b/c/f", guestproto.FSCreate, false),
	)
	waitFor(t, "4 watches", func() bool { return w.Watches() == 4 })

	// A folder that came later gives events.
	write(t, filepath.Join(root, "a/b/c/f"), "more")
	collect(t, w, ev(0, "a/b/c/f", guestproto.FSWrite, false))

	// A moved folder keeps its watches under the new path.
	if err := os.Rename(filepath.Join(root, "a/b"), filepath.Join(root, "a/z")); err != nil {
		t.Fatal(err)
	}
	collect(t, w,
		ev(0, "a/b", guestproto.FSRemove, true),
		ev(0, "a/z", guestproto.FSRename, true),
	)
	waitFor(t, "watch of a/z/c", func() bool { return dirPaths(s, w)[key{0, "a/z/c"}] })
	write(t, filepath.Join(root, "a/z/c/g"), "")
	collect(t, w, ev(0, "a/z/c/g", guestproto.FSCreate, false))
	paths := dirPaths(s, w)
	if paths[key{0, "a/b"}] || paths[key{0, "a/b/c"}] || len(paths) != 4 {
		t.Errorf("watched folders after the move: %v", paths)
	}

	// A folder moved out of the root has no watch.
	out := t.TempDir()
	if err := os.Rename(filepath.Join(root, "a/z"), filepath.Join(out, "z")); err != nil {
		t.Fatal(err)
	}
	collect(t, w, ev(0, "a/z", guestproto.FSRemove, true))
	waitFor(t, "2 watches", func() bool { return w.Watches() == 2 })
	if watchedInode(t, s, filepath.Join(out, "z/c")) {
		t.Error("a folder that left the root has a watch")
	}

	// Removed folders lose their watches.
	if err := os.RemoveAll(filepath.Join(root, "a")); err != nil {
		t.Fatal(err)
	}
	collect(t, w, ev(0, "a", guestproto.FSRemove, true))
	waitFor(t, "1 watch", func() bool { return w.Watches() == 1 })
	s.mu.Lock()
	nwds := len(s.wds)
	s.mu.Unlock()
	if nwds != 1 {
		t.Errorf("%d watch descriptors, want 1", nwds)
	}
}

func TestWatchEventKinds(t *testing.T) {
	s := newTestSource(t)
	root := t.TempDir()
	write(t, filepath.Join(root, "old"), "x")
	write(t, filepath.Join(root, "gone"), "x")
	w := watch(t, s, Options{Roots: []Root{{Path: root}}})

	if err := os.Rename(filepath.Join(root, "old"), filepath.Join(root, "new")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "gone")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o750); err != nil {
		t.Fatal(err)
	}
	collect(t, w,
		ev(0, "old", guestproto.FSRemove, false),
		ev(0, "new", guestproto.FSRename, false),
		ev(0, "gone", guestproto.FSRemove, false),
		ev(0, ".", guestproto.FSAttrib, true),
	)
}

func TestWatchCoalesce(t *testing.T) {
	s := newTestSource(t)
	root := t.TempDir()
	w := watch(t, s, Options{Roots: []Root{{Path: root}}})
	f, err := os.Create(filepath.Join(root, "f"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if _, err := f.WriteString("line\n"); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()
	// quiet checks that each batch has the path one time.
	all := quiet(t, w, 500*time.Millisecond)
	n := 0
	for _, e := range all {
		if e.Path == "f" {
			n++
		}
	}
	if n == 0 || n > 3 {
		t.Fatalf("%d events of f for 51 host events: %v", n, all)
	}
	if all[0].Path != "f" || all[0].Kind != guestproto.FSCreate {
		t.Errorf("first event %v, want the create of f", all[0])
	}
}

func TestWatchOverflow(t *testing.T) {
	s := newTestSource(t)
	root := t.TempDir()
	w := watch(t, s, Options{Roots: []Root{{Path: root}}})
	for i := 0; i < MaxPending+100; i++ {
		write(t, filepath.Join(root, fmt.Sprintf("f%05d", i)), "")
	}
	waitFor(t, "the overflow", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.overflow
	})
	got := take(t, w)
	if len(got) != 1 || got[0] != (guestproto.FSEvent{Kind: guestproto.FSOverflow}) {
		t.Fatalf("batch of %d events, want one overflow event", len(got))
	}
	// Events come again after the overflow.
	write(t, filepath.Join(root, "after"), "")
	collect(t, w, ev(0, "after", guestproto.FSCreate, false))
}

func TestWatchQueueOverflow(t *testing.T) {
	s := newTestSource(t)
	w1 := watch(t, s, Options{Roots: []Root{{Path: t.TempDir()}}})
	w2 := watch(t, s, Options{Roots: []Root{{Path: t.TempDir()}}})
	s.mu.Lock()
	s.handle(rawEvent{wd: -1, mask: unix.IN_Q_OVERFLOW})
	s.mu.Unlock()
	for _, w := range []*Watch{w1, w2} {
		if got := take(t, w); len(got) != 1 || got[0].Kind != guestproto.FSOverflow {
			t.Errorf("batch %v, want one overflow event", got)
		}
	}
}

// TestWatchQueueOverflowRescan loses the kernel events of new and removed
// folders, as a full kernel queue does, and checks that IN_Q_OVERFLOW
// scans the roots again.
func TestWatchQueueOverflowRescan(t *testing.T) {
	s, err := newInotifySource()
	if err != nil {
		t.Fatal(err)
	}
	started := false
	t.Cleanup(func() {
		if !started {
			go s.readLoop()
		}
		_ = s.Close()
	})
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "gone/sub"))
	mkdir(t, filepath.Join(root, "keep"))
	w := watch(t, s, Options{Roots: []Root{{Path: root}}, MaxWatches: 5})
	if n := w.Watches(); n != 4 {
		t.Fatalf("Watches %d, want 4", n)
	}

	// drop reads the waiting kernel events and drops them.
	drop := func() {
		t.Helper()
		buf := make([]byte, readBufSize)
		for {
			if _, err := unix.Read(s.fd, buf); err != nil {
				if !errors.Is(err, unix.EAGAIN) {
					t.Fatal(err)
				}
				return
			}
		}
	}
	overflow := func() (waits bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.handle(rawEvent{wd: -1, mask: unix.IN_Q_OVERFLOW})
		return s.rescanWait
	}
	takeOverflow := func(what string) {
		t.Helper()
		if got := take(t, w); len(got) != 1 || got[0].Kind != guestproto.FSOverflow {
			t.Fatalf("%s: batch %v, want one overflow event", what, got)
		}
	}

	if err := os.RemoveAll(filepath.Join(root, "gone")); err != nil {
		t.Fatal(err)
	}
	mkdir(t, filepath.Join(root, "keep/new/deep"))
	mkdir(t, filepath.Join(root, "top"))
	drop()
	if overflow() {
		t.Fatal("the first rescan waits")
	}
	got := dirPaths(s, w)
	want := map[key]bool{{0, ""}: true, {0, "keep"}: true, {0, "keep/new"}: true, {0, "keep/new/deep"}: true, {0, "top"}: true}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("watched folders after the rescan %v, want %v", got, want)
	}
	if n := w.Watches(); n != 5 || w.Limited() {
		t.Errorf("Watches %d, limited %v; want 5 and not limited", n, w.Limited())
	}
	s.mu.Lock()
	nwds := len(s.wds)
	s.mu.Unlock()
	if nwds != 5 {
		t.Errorf("%d watch descriptors, want 5", nwds)
	}
	takeOverflow("first overflow")

	// A second IN_Q_OVERFLOW in minRescanGap gives its overflow event at
	// once, but its rescan waits. The delayed rescan gives one more
	// overflow event.
	if err := os.Remove(filepath.Join(root, "top")); err != nil {
		t.Fatal(err)
	}
	mkdir(t, filepath.Join(root, "late"))
	drop()
	if !overflow() {
		t.Error("the second rescan does not wait")
	}
	takeOverflow("second overflow")
	waitFor(t, "the delayed rescan", func() bool {
		p := dirPaths(s, w)
		return p[key{0, "late"}] && !p[key{0, "top"}]
	})
	takeOverflow("delayed rescan")

	started = true
	go s.readLoop()
	// A folder that came in the lost events gives events now.
	write(t, filepath.Join(root, "keep/new/deep/f"), "")
	collect(t, w, ev(0, "keep/new/deep/f", guestproto.FSCreate, false))
	// The tree of the rescan is complete: a move out removes all its
	// watches.
	if err := os.Rename(filepath.Join(root, "keep"), filepath.Join(t.TempDir(), "keep")); err != nil {
		t.Fatal(err)
	}
	collect(t, w, ev(0, "keep", guestproto.FSRemove, true))
	waitFor(t, "2 watches", func() bool { return w.Watches() == 2 })
}

func TestWatchCap(t *testing.T) {
	s := newTestSource(t)
	root := t.TempDir()
	for i := 0; i < 5; i++ {
		mkdir(t, filepath.Join(root, fmt.Sprintf("d%d", i)))
	}
	called := make(chan struct{}, 4)
	w := watch(t, s, Options{Roots: []Root{{Path: root}}, MaxWatches: 3, OnLimit: func() { called <- struct{}{} }})
	if n := w.Watches(); n != 3 {
		t.Errorf("Watches %d, want 3", n)
	}
	if !w.Limited() {
		t.Error("Limited is false at the cap")
	}
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("OnLimit was not called")
	}
	mkdir(t, filepath.Join(root, "later"))
	collect(t, w, ev(0, "later", guestproto.FSCreate, true))
	if n := w.Watches(); n != 3 {
		t.Errorf("Watches %d after a new folder, want 3", n)
	}
	select {
	case <-called:
		t.Error("OnLimit was called two times")
	case <-time.After(20 * time.Millisecond):
	}

	// A Watch under the cap is not limited.
	w2 := watch(t, s, Options{Roots: []Root{{Path: root}}, MaxWatches: 7})
	if w2.Limited() || w2.Watches() != 7 {
		t.Errorf("Watch with a cap of 7: limited %v, %d watches", w2.Limited(), w2.Watches())
	}
}

func TestWatchHostCap(t *testing.T) {
	limit := filepath.Join(t.TempDir(), "max_user_watches")
	write(t, limit, "8\n")
	old := maxUserWatchesFile
	maxUserWatchesFile = limit
	t.Cleanup(func() { maxUserWatchesFile = old })

	s := newTestSource(t)
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "a"))
	mkdir(t, filepath.Join(root, "b"))
	w := watch(t, s, Options{Roots: []Root{{Path: root}}})
	if n := w.Watches(); n != 2 || !w.Limited() {
		t.Errorf("a quarter of 8: %d watches, limited %v", n, w.Limited())
	}
}

func TestWatchLinks(t *testing.T) {
	s := newTestSource(t)
	root := t.TempDir()
	outside := t.TempDir()
	mkdir(t, filepath.Join(outside, "sub"))
	mkdir(t, filepath.Join(root, "inside"))
	if err := os.Symlink(outside, filepath.Join(root, "link-out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("inside", filepath.Join(root, "link-in")); err != nil {
		t.Fatal(err)
	}
	w := watch(t, s, Options{Roots: []Root{{Path: root}}})
	if got := dirPaths(s, w); len(got) != 2 || !got[key{0, ""}] || !got[key{0, "inside"}] {
		t.Errorf("watched folders %v", got)
	}
	if watchedInode(t, s, outside) || watchedInode(t, s, filepath.Join(outside, "sub")) {
		t.Error("a folder outside the root has a watch")
	}
	write(t, filepath.Join(outside, "x"), "")
	write(t, filepath.Join(root, "inside/y"), "")
	all := collect(t, w, ev(0, "inside/y", guestproto.FSCreate, false))
	all = append(all, quiet(t, w, 150*time.Millisecond)...)
	if hasPath(all, func(e guestproto.FSEvent) bool { return strings.HasPrefix(e.Path, "link-") }) {
		t.Errorf("events through a link: %v", all)
	}
}

// TestWatchLinkSwappedInScan puts a link in the place of a folder between
// the read of its parent folder and the open.
func TestWatchLinkSwappedInScan(t *testing.T) {
	s := newTestSource(t)
	root := t.TempDir()
	outside := t.TempDir()
	mkdir(t, filepath.Join(root, "a/b/c"))
	swapped := false
	s.hookOpen = func(_ uint16, rel string) {
		if rel == "a/b" && !swapped {
			swapped = true
			if err := os.Rename(filepath.Join(root, "a/b"), filepath.Join(outside, "b")); err != nil {
				t.Error(err)
			}
			if err := os.Symlink(outside, filepath.Join(root, "a/b")); err != nil {
				t.Error(err)
			}
		}
	}
	w := watch(t, s, Options{Roots: []Root{{Path: root}}})
	s.mu.Lock()
	s.hookOpen = nil
	s.mu.Unlock()
	if !swapped {
		t.Fatal("the hook did not run")
	}
	if got := dirPaths(s, w); len(got) != 2 {
		t.Errorf("watched folders %v, want the root and a", got)
	}
	for _, p := range []string{outside, filepath.Join(outside, "b"), filepath.Join(outside, "b/c")} {
		if watchedInode(t, s, p) {
			t.Errorf("%s has a watch", p)
		}
	}
	write(t, filepath.Join(outside, "b/c/x"), "")
	// The new link a/b gives an event, but nothing under it does.
	all := quiet(t, w, 150*time.Millisecond)
	if hasPath(all, func(e guestproto.FSEvent) bool { return strings.HasPrefix(e.Path, "a/b/") }) {
		t.Errorf("events from outside the root: %v", all)
	}
}

// TestWatchLinkSwappedParent puts a link in the place of the parent of a
// new folder, before the Source opens the parent.
func TestWatchLinkSwappedParent(t *testing.T) {
	for _, target := range []string{"inside", "outside"} {
		t.Run(target, func(t *testing.T) {
			s := newTestSource(t)
			root := t.TempDir()
			outside := t.TempDir()
			mkdir(t, filepath.Join(root, "a"))
			mkdir(t, filepath.Join(root, "b/new"))
			mkdir(t, filepath.Join(outside, "new"))
			w := watch(t, s, Options{Roots: []Root{{Path: root}}})
			linkTo := "b"
			if target == "outside" {
				linkTo = outside
			}
			done := make(chan struct{})
			s.mu.Lock()
			s.hookOpen = func(_ uint16, rel string) {
				if rel != "a" {
					return
				}
				s.hookOpen = nil
				if err := os.Rename(filepath.Join(root, "a"), filepath.Join(root, "a.old")); err != nil {
					t.Error(err)
				}
				if err := os.Symlink(linkTo, filepath.Join(root, "a")); err != nil {
					t.Error(err)
				}
				close(done)
			}
			s.mu.Unlock()
			mkdir(t, filepath.Join(root, "a/new"))
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the hook did not run")
			}
			collect(t, w, ev(0, "a.old", guestproto.FSRename, true))
			waitFor(t, "watch of a.old/new", func() bool { return dirPaths(s, w)[key{0, "a.old/new"}] })
			if dirPaths(s, w)[key{0, "a/new"}] {
				t.Error("a/new has a watch through the link")
			}
			if watchedInode(t, s, filepath.Join(outside, "new")) {
				t.Error("a folder outside the root has a watch")
			}
		})
	}
}

func TestWatchEcho(t *testing.T) {
	s := newTestSource(t)
	root := t.TempDir()
	write(t, filepath.Join(root, "f"), "x")
	write(t, filepath.Join(root, "g"), "x")
	w := watch(t, s, Options{Roots: []Root{{Path: root}}})
	w.Replayed([]guestproto.FSEvent{ev(0, "f", guestproto.FSWrite, false)})
	// The replay in the guest changes the mode to the same mode.
	for _, p := range []string{"f", "."} {
		fi, err := os.Stat(filepath.Join(root, p))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(root, p), fi.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(root, "g"), 0o600); err != nil {
		t.Fatal(err)
	}
	all := collect(t, w, ev(0, "g", guestproto.FSAttrib, false))
	all = append(all, quiet(t, w, 150*time.Millisecond)...)
	if hasPath(all, func(e guestproto.FSEvent) bool { return e.Path == "f" || e.Path == "." }) {
		t.Errorf("echo events: %v", all)
	}
	// A host write is not an echo.
	write(t, filepath.Join(root, "f"), "new")
	collect(t, w, ev(0, "f", guestproto.FSWrite, false))
}

func TestWatchPathMapping(t *testing.T) {
	s := newTestSource(t)
	top := t.TempDir()
	sub := filepath.Join(top, "sub")
	mkdir(t, sub)
	w1 := watch(t, s, Options{Roots: []Root{{Path: top}, {Path: sub}}})
	w2 := watch(t, s, Options{Roots: []Root{{Path: sub}, {Path: top}}})
	w3 := watch(t, s, Options{Roots: []Root{{Path: top, Exclude: []string{"sub"}}}})

	write(t, filepath.Join(sub, "x"), "")
	collect(t, w1, ev(0, "sub/x", guestproto.FSCreate, false), ev(1, "x", guestproto.FSCreate, false))
	collect(t, w2, ev(0, "x", guestproto.FSCreate, false), ev(1, "sub/x", guestproto.FSCreate, false))

	// Close of one Watch keeps the shared watches of the others.
	if err := w2.Close(); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(sub, "y"), "")
	collect(t, w1, ev(0, "sub/y", guestproto.FSCreate, false), ev(1, "y", guestproto.FSCreate, false))
	if n := w1.Watches(); n != 3 {
		t.Errorf("w1 has %d watches, want 3", n)
	}

	// The excluded folder gives no events.
	write(t, filepath.Join(top, "z"), "")
	all := collect(t, w3, ev(0, "z", guestproto.FSCreate, false))
	all = append(all, quiet(t, w3, 100*time.Millisecond)...)
	if hasPath(all, func(e guestproto.FSEvent) bool { return strings.HasPrefix(e.Path, "sub") }) {
		t.Errorf("events of an excluded folder: %v", all)
	}
	if n := w3.Watches(); n != 1 {
		t.Errorf("w3 has %d watches, want 1", n)
	}
}

func TestWatchGitObjects(t *testing.T) {
	s := newTestSource(t)
	root := t.TempDir()
	mkdir(t, filepath.Join(root, ".git/objects/ab"))
	mkdir(t, filepath.Join(root, ".git/refs"))
	gitRoot := filepath.Join(t.TempDir(), ".git")
	mkdir(t, filepath.Join(gitRoot, "objects/cd"))
	w := watch(t, s, Options{Roots: []Root{{Path: root}, {Path: gitRoot}}})
	got := dirPaths(s, w)
	want := map[key]bool{{0, ""}: true, {0, ".git"}: true, {0, ".git/refs"}: true, {1, ""}: true}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("watched folders %v, want %v", got, want)
	}
	write(t, filepath.Join(root, ".git/objects/ab/obj"), "")
	write(t, filepath.Join(root, ".git/HEAD"), "ref: refs/heads/main\n")
	all := collect(t, w, ev(0, ".git/HEAD", guestproto.FSCreate, false))
	all = append(all, quiet(t, w, 100*time.Millisecond)...)
	if hasPath(all, func(e guestproto.FSEvent) bool { return strings.Contains(e.Path, "objects/") }) {
		t.Errorf("events in .git/objects: %v", all)
	}
}

func TestWatchNotUTF8(t *testing.T) {
	s := newTestSource(t)
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "a"))
	w := watch(t, s, Options{Roots: []Root{{Path: root}}})
	write(t, filepath.Join(root, "a", "bad\xff"), "")
	write(t, filepath.Join(root, "bad\xfe"), "")
	mkdir(t, filepath.Join(root, "a", "dir\xfd"))
	collect(t, w,
		ev(0, "a", guestproto.FSWrite, true),
		ev(0, ".", guestproto.FSWrite, true),
	)
	time.Sleep(50 * time.Millisecond)
	if got := dirPaths(s, w); len(got) != 2 {
		t.Errorf("watched folders %v, want the root and a", got)
	}
}

func TestWatchErrors(t *testing.T) {
	s := newTestSource(t)
	file := filepath.Join(t.TempDir(), "file")
	write(t, file, "")
	for _, o := range []Options{
		{Roots: []Root{{Path: filepath.Join(t.TempDir(), "missing")}}},
		{Roots: []Root{{Path: file}}},
		{Roots: []Root{{Path: "relative"}}},
	} {
		if w, err := s.Watch(o); err == nil {
			w.Close()
			t.Errorf("Watch(%v): no error", o)
		}
	}
	s.mu.Lock()
	n, nw := len(s.wds), len(s.watches)
	s.mu.Unlock()
	if n != 0 || nw != 0 {
		t.Errorf("failed watches left %d descriptors and %d watches", n, nw)
	}
}

func TestSourceClose(t *testing.T) {
	s := newTestSource(t)
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "a"))
	w1 := watch(t, s, Options{Roots: []Root{{Path: root}}})
	w2 := watch(t, s, Options{Roots: []Root{{Path: root}}})

	if err := w1.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w1.Next(context.Background()); !errors.Is(err, ErrClosed) {
		t.Errorf("Next after Close: %v", err)
	}
	if n := w1.Watches(); n != 0 {
		t.Errorf("a closed Watch has %d watches", n)
	}
	s.mu.Lock()
	n := len(s.wds)
	s.mu.Unlock()
	if n != 2 {
		t.Errorf("%d descriptors, want the 2 of w2", n)
	}

	errc := make(chan error, 1)
	go func() {
		_, err := w2.Next(context.Background())
		errc <- err
	}()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-errc; !errors.Is(err, ErrClosed) {
		t.Errorf("Next after the Close of the Source: %v", err)
	}
	if _, err := s.Watch(Options{Roots: []Root{{Path: root}}}); !errors.Is(err, ErrClosed) {
		t.Errorf("Watch after Close: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if err := w2.Close(); err != nil {
		t.Errorf("Close of a Watch after the Source: %v", err)
	}
}

// encodeEvent encodes one inotify event as the kernel does.
func encodeEvent(wd int32, mask, cookie uint32, name string, pad int) []byte {
	n := len(name)
	if n > 0 || pad > 0 {
		n += pad
	}
	b := make([]byte, unix.SizeofInotifyEvent+n)
	binary.NativeEndian.PutUint32(b[0:], uint32(wd))
	binary.NativeEndian.PutUint32(b[4:], mask)
	binary.NativeEndian.PutUint32(b[8:], cookie)
	binary.NativeEndian.PutUint32(b[12:], uint32(n))
	copy(b[16:], name)
	return b
}

func TestParseEvents(t *testing.T) {
	var b []byte
	b = append(b, encodeEvent(1, unix.IN_CREATE, 0, "file.go", 9)...)
	b = append(b, encodeEvent(-1, unix.IN_Q_OVERFLOW, 0, "", 0)...)
	b = append(b, encodeEvent(2, unix.IN_MOVED_TO|unix.IN_ISDIR, 7, "d", 15)...)
	got := parseEvents(b)
	want := []rawEvent{
		{1, unix.IN_CREATE, 0, "file.go"},
		{-1, unix.IN_Q_OVERFLOW, 0, ""},
		{2, unix.IN_MOVED_TO | unix.IN_ISDIR, 7, "d"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("parseEvents\n got %v\nwant %v", got, want)
	}
	// An event that does not fit stops the parser.
	if got := parseEvents(b[:len(b)-1]); len(got) != 2 {
		t.Errorf("%d events from a cut buffer, want 2", len(got))
	}
}

func FuzzParseEvents(f *testing.F) {
	f.Add(encodeEvent(1, unix.IN_CREATE, 0, "a", 15))
	f.Add(append(encodeEvent(3, unix.IN_ATTRIB, 0, "", 0), encodeEvent(4, unix.IN_DELETE, 0, "x\xffy", 1)...))
	f.Add([]byte{1, 2, 3})
	f.Add(encodeEvent(1, unix.IN_CREATE, 0, "", 1<<20)[:32])
	f.Fuzz(func(t *testing.T, b []byte) {
		evs := parseEvents(b)
		used := 0
		for _, e := range evs {
			if strings.IndexByte(e.name, 0) >= 0 {
				t.Fatalf("name with NUL: %q", e.name)
			}
			used += unix.SizeofInotifyEvent + len(e.name)
		}
		if used > len(b) {
			t.Fatalf("%d events use %d bytes of %d", len(evs), used, len(b))
		}
	})
}

// TestProcFdWatch checks the kernel rule that the mask comment of
// watchMask tells about.
func TestProcFdWatch(t *testing.T) {
	dir := t.TempDir()
	fd, err := unix.Open(dir, dirFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	in, err := unix.InotifyInit1(unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(in)
	p := fmt.Sprintf("/proc/self/fd/%d", fd)
	if _, err := unix.InotifyAddWatch(in, p, watchMask|unix.IN_DONT_FOLLOW); !errors.Is(err, unix.ENOTDIR) {
		t.Logf("IN_DONT_FOLLOW on /proc/self/fd/N: %v (this kernel watches the open folder)", err)
	}
	if _, err := unix.InotifyAddWatch(in, p, watchMask); err != nil {
		t.Errorf("watch of /proc/self/fd/N: %v", err)
	}
}
