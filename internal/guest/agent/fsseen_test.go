//go:build linux

package agent

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// startFSSeen gives the replay a first batch, and waits until the folder dir
// has a watch of the guest agent. A process must watch files.
func startFSSeen(t *testing.T, r *fsReplay, dir string) {
	t.Helper()
	r.replay([]guestproto.FSEvent{fsEv(guestproto.FSAttrib, ".")})
	if r.seen == nil {
		t.Fatal("no process watches files")
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		r.seen.mu.Lock()
		_, ok := r.seen.dirs[replayDirKey{0, dir}]
		r.seen.mu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no watch on %s", dir)
		}
	}
}

// quietEvents returns the events that come until it is quiet, with no noise.
func quietEvents(t *testing.T, w *inotifyWatcher) []string {
	t.Helper()
	var got []string
	for _, e := range w.read(t, 100*time.Millisecond) {
		if !e.noise() {
			got = append(got, e.String())
		}
	}
	return got
}

// missEvents makes the guest agent miss the events of f, as for a change that
// comes from the host.
func missEvents(s *fsSeen, f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drain()
	f()
	for wd := range s.wds {
		s.unwatch(wd)
	}
	s.drain()
}

// A watcher in the guest gets the events of a guest change one time: the
// replay of the host event for the same change gives no more events.
func TestFSReplayOnce(t *testing.T) {
	ws := t.TempDir()
	at := func(p string) string { return filepath.Join(ws, filepath.FromSlash(p)) }
	writeTestFile(t, at("src/a.txt"), "one", 0o644)
	writeTestFile(t, at("src/b.txt"), "one", 0o644)
	w := newInotifyWatcher(t, map[string]string{"ws": ws, "src": at("src")})
	r, err := openFSReplay("", []string{ws}, newLogger(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	startFSSeen(t, r, "src")

	try := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	write := func(p, text string) { try(os.WriteFile(at(p), []byte(text), 0o644)) }
	for _, tc := range []struct {
		name   string
		change func()
		events []guestproto.FSEvent
	}{
		{"write", func() { write("src/a.txt", "two") }, []guestproto.FSEvent{fsEv(guestproto.FSWrite, "src/a.txt")}},
		{"create", func() { write("src/new.txt", "new") }, []guestproto.FSEvent{fsEv(guestproto.FSCreate, "src/new.txt")}},
		{"mode", func() { try(os.Chmod(at("src/new.txt"), 0o600)) }, []guestproto.FSEvent{fsEv(guestproto.FSAttrib, "src/new.txt")}},
		{"time", func() { try(os.Chtimes(at("src/a.txt"), time.Time{}, time.Unix(1000, 0))) }, []guestproto.FSEvent{fsEv(guestproto.FSAttrib, "src/a.txt")}},
		{"rename", func() { try(os.Rename(at("src/new.txt"), at("src/b.txt"))) },
			[]guestproto.FSEvent{fsEv(guestproto.FSRemove, "src/new.txt"), fsEv(guestproto.FSRename, "src/b.txt")}},
		{"remove", func() { try(os.Remove(at("src/b.txt"))) }, []guestproto.FSEvent{fsEv(guestproto.FSRemove, "src/b.txt")}},
		{"folder", func() { try(os.MkdirAll(at("src/d/e"), 0o755)); write("src/d/e/f.txt", "f") },
			[]guestproto.FSEvent{fsEv(guestproto.FSCreate, "src/d"), fsEv(guestproto.FSCreate, "src/d/e"), fsEv(guestproto.FSCreate, "src/d/e/f.txt")}},
		{"rename a folder", func() { try(os.Rename(at("src/d"), at("src/g"))) },
			[]guestproto.FSEvent{fsEv(guestproto.FSRemove, "src/d"), fsEv(guestproto.FSRename, "src/g"), fsEv(guestproto.FSCreate, "src/g/e"), fsEv(guestproto.FSCreate, "src/g/e/f.txt")}},
	} {
		quietEvents(t, w)
		tc.change()
		if got := quietEvents(t, w); len(got) == 0 {
			t.Fatalf("%s: the change gives no event", tc.name)
		}
		known := r.known
		if ack := r.replay(tc.events); ack != (guestproto.FSAck{N: len(tc.events)}) {
			t.Errorf("%s: ack %+v", tc.name, ack)
		}
		if got := quietEvents(t, w); len(got) > 0 || r.known != known+int64(len(tc.events)) {
			t.Errorf("%s: the replay gives the events %q, %d of %d known", tc.name, got, r.known-known, len(tc.events))
		}
	}
	// The watch of the new names works.
	write("src/g/e/f.txt", "again")
	if !r.seen.knows(replayDirKey{0, "src/g/e/f.txt"}, guestproto.FSWrite) {
		t.Error("a write in a folder with a new name is not known")
	}
}

// A host change gives the events of the replay, also after a guest change of
// the same path. The echo of the replay gives no events.
func TestFSReplayHostChange(t *testing.T) {
	ws := t.TempDir()
	file := filepath.Join(ws, "f.txt")
	writeTestFile(t, file, "one", 0o644)
	w := newInotifyWatcher(t, map[string]string{"ws": ws})
	r, err := openFSReplay("", []string{ws}, newLogger(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	startFSSeen(t, r, ".")
	check := func(what, kind string, want []string) {
		t.Helper()
		r.replay([]guestproto.FSEvent{fsEv(kind, "f.txt")})
		if got := quietEvents(t, w); !slices.Equal(got, want) {
			t.Errorf("%s: the events are %q, want %q", what, got, want)
		}
	}
	again := replayFileEvents("f.txt")
	host := func() { missEvents(r.seen, func() { writeTestFile(t, file, "host", 0o644) }); quietEvents(t, w) }

	writeTestFile(t, file, "guest", 0o644)
	host()
	check("a host write after a guest write", guestproto.FSWrite, again)
	check("the echo of the replay", guestproto.FSAttrib, nil)
	check("the same host write", guestproto.FSWrite, nil)

	// The guest had an event for the mode only, after the host write.
	host()
	startFSSeen(t, r, ".")
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	quietEvents(t, w)
	check("a host write before a chmod of the guest", guestproto.FSWrite, again)

	missEvents(r.seen, func() { _ = os.Remove(file) })
	quietEvents(t, w)
	check("a host remove", guestproto.FSRemove, []string{":ATTRIB|ISDIR"})
}

func TestFSSeenLimits(t *testing.T) {
	ws := t.TempDir()
	for i := range maxSeenDirs + 20 {
		if err := os.Mkdir(filepath.Join(ws, fmt.Sprint(i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s := openFSSeen([]*os.Root{openTestRoot(t, ws), nil})
	if s.f == nil {
		t.Skip("no inotify instance")
	}
	for i := range maxSeenDirs + 20 {
		s.knows(replayDirKey{0, fmt.Sprintf("%d/f", i)}, guestproto.FSWrite)
	}
	s.mu.Lock()
	if len(s.wds) > maxSeenDirs || len(s.wds) != len(s.dirs) {
		t.Errorf("%d watches and %d folders, more than %d", len(s.wds), len(s.dirs), maxSeenDirs)
	}
	for i := range 3 * maxSeenPaths {
		s.put(replayDirKey{0, fmt.Sprint("p", i)}, seenState{}, true)
	}
	if n := len(s.states) + len(s.older); n > 2*maxSeenPaths {
		t.Errorf("%d states", n)
	}
	s.mu.Unlock()
	s.close()
	if s.knows(replayDirKey{0, "p1"}, guestproto.FSRemove) {
		t.Error("an old state stays")
	}

	// On a file system with whole seconds, the same time can be another
	// change.
	st := seenState{ino: 1, mode: unix.S_IFREG, data: true}
	if st.covers(st, guestproto.FSWrite) {
		t.Error("a state with whole seconds counts")
	}
	if st.mtime.Nsec = 1; !st.covers(st, guestproto.FSWrite) {
		t.Error("an equal state does not count")
	}
}
