//go:build linux

package agent

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// watchedProc makes a /proc folder. Each process has the link texts of its file
// descriptors, and the fdinfo text of each of them.
func watchedProc(t *testing.T, procs map[string]map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "version"), "x", 0o644)
	for pid, fds := range procs {
		for _, d := range []string{"fd", "fdinfo"} {
			if err := os.MkdirAll(filepath.Join(dir, pid, d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		n := 0
		for target, info := range fds {
			fd := strconv.Itoa(n)
			n++
			if err := os.Symlink(target, filepath.Join(dir, pid, "fd", fd)); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, filepath.Join(dir, pid, "fdinfo", fd), info, 0o644)
		}
	}
	return dir
}

func openTestRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func TestFSWatchers(t *testing.T) {
	const pos = "pos:\t0\nflags:\t00\nmnt_id:\t15\nino:\t12\n"
	for name, tc := range map[string]struct {
		procs map[string]map[string]string
		want  bool
	}{
		"no process":      {nil, false},
		"other files":     {map[string]map[string]string{"1": {"/dev/null": pos, "anon_inode:[eventpoll]": pos, "/inotify": pos, "socket:[7]": pos}}, false},
		"gvisor":          {map[string]map[string]string{"1": {"/dev/null": pos}, "7": {"anon_inode:[inotifyfd:6]": pos}}, true},
		"fanotify":        {map[string]map[string]string{"7": {"anon_inode:[fanotify]": pos}}, true},
		"no watch":        {map[string]map[string]string{"7": {"anon_inode:inotify": pos}}, false},
		"another disk":    {map[string]map[string]string{"7": {"anon_inode:inotify": pos + "inotify wd:1 ino:2 sdev:2c mask:fce ignored_mask:0 fhandle-bytes:8\n"}}, false},
		"the disk":        {map[string]map[string]string{"7": {"anon_inode:inotify": pos + "inotify wd:1 ino:2 sdev:2c mask:fce\ninotify wd:2 ino:2 sdev:800011 mask:fce\n"}}, true},
		"an unknown line": {map[string]map[string]string{"7": {"anon_inode:inotify": pos + "inotify wd:1 ino:2\n"}}, true},
	} {
		w := &fsWatchers{proc: watchedProc(t, tc.procs), devs: map[uint64]bool{0x800011: true}, now: time.Now}
		if got := w.any(); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	if w := (&fsWatchers{proc: filepath.Join(t.TempDir(), "none"), now: time.Now}); !w.any() {
		t.Error("with no /proc, there is no watcher")
	}
	if d := kernelDev(unix.Mkdev(8, 17)); d != 0x800011 {
		t.Errorf("device %#x", d)
	}
}

// The fdinfo file of this kernel for a watch in the root and for one outside.
func TestFSWatchersOfKernel(t *testing.T) {
	proc := t.TempDir()
	if err := os.Symlink("/proc/self", filepath.Join(proc, "42")); err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	w := newFSWatchers(proc, []*os.Root{openTestRoot(t, ws), nil})
	now := time.Unix(1_700_000_000, 0)
	w.now = func() time.Time { return now }
	if w.any() {
		t.Skip("the test process already watches files")
	}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unix.InotifyAddWatch(fd, "/proc", unix.IN_ATTRIB); err != nil {
		t.Fatal(err)
	}
	if w.any() {
		t.Error("a watch on another file system counts")
	}
	if _, err := unix.InotifyAddWatch(fd, ws, unix.IN_ATTRIB); err != nil {
		t.Fatal(err)
	}
	if !w.any() {
		t.Error("a watch in the root does not count")
	}
	// A found watcher counts for some time.
	unix.Close(fd)
	if !w.any() {
		t.Error("no watcher in the time of the last one")
	}
	now = now.Add(fsWatchersKeep)
	if w.any() {
		t.Error("the closed watcher counts")
	}
}

// With no watcher, the replay does not touch a file.
func TestFSReplayNoWatcher(t *testing.T) {
	ws := t.TempDir()
	writeTestFile(t, filepath.Join(ws, "a"), "a", 0o644)
	var log bytes.Buffer
	r, err := openFSReplay("", []string{ws}, newLogger(&log))
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	ctime := func() unix.Timespec {
		var st unix.Stat_t
		if err := unix.Stat(filepath.Join(ws, "a"), &st); err != nil {
			t.Fatal(err)
		}
		return st.Ctim
	}
	watched := false
	r.watched = func() bool { return watched }
	before := ctime()
	time.Sleep(20 * time.Millisecond)
	events := []guestproto.FSEvent{fsEv(guestproto.FSWrite, "a"), fsEv(guestproto.FSOverflow, "")}
	if ack := r.replay(events); ack != (guestproto.FSAck{N: 2}) || ctime() != before {
		t.Errorf("ack %+v, change time %v, was %v", ack, ctime(), before)
	}
	// An event with a bad path is still a skipped event.
	if ack := r.replay([]guestproto.FSEvent{fsEv(guestproto.FSWrite, "../x")}); ack != (guestproto.FSAck{N: 1, Skipped: 1}) {
		t.Errorf("ack %+v", ack)
	}
	watched = true
	if r.replay(events[:1]); ctime() == before {
		t.Error("the replay does not touch the file for a watcher")
	}
	if r.unwatched != 3 {
		t.Errorf("%d events with no watcher", r.unwatched)
	}
}
