//go:build linux

package agent

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// replayCase is one batch for the replay, with the result that it must
// give.
type replayCase struct {
	name   string
	events []guestproto.FSEvent
	// skipped is the wanted FSAck.Skipped. FSAck.N must be len(events).
	skipped int
	// want are the wanted inotify events of each watch, in sequence, as
	// "name:MASK". The events of a watch on a folder itself have no name.
	// The check ignores OPEN, ACCESS and CLOSE_NOWRITE of folders.
	want map[string][]string
	// readOnly tells that the case needs root 1, a read-only folder.
	readOnly bool
}

// replayFileEvents are the guest events of the replay of a write to a file.
func replayFileEvents(name string) []string {
	return []string{name + ":OPEN", name + ":ATTRIB", name + ":CLOSE_WRITE"}
}

// noFSSeen makes a replay that repeats an event for a file that did not change.
func noFSSeen() *fsSeen { return nil }

// fsEv makes an event in root 0.
func fsEv(kind, p string) guestproto.FSEvent { return guestproto.FSEvent{Path: p, Kind: kind} }

// replayCases are the replay operations. The tests run them on the host
// kernel (TestFSReplayEvents) and in gVisor (TestGVisorReplayProbe). Root 0
// is a folder made by makeReplayTree, with a watch "ws" on it and a watch
// "sub" on its folder sub. Root 1 is a read-only folder with a watch "ro".
var replayCases = []replayCase{
	{name: "write a file", events: []guestproto.FSEvent{fsEv(guestproto.FSWrite, "f.txt")},
		want: map[string][]string{"ws": replayFileEvents("f.txt")}},
	{name: "create a file in a folder", events: []guestproto.FSEvent{fsEv(guestproto.FSCreate, "sub/g.txt")},
		want: map[string][]string{"sub": replayFileEvents("g.txt")}},
	{name: "rename to a file", events: []guestproto.FSEvent{fsEv(guestproto.FSRename, "f.txt")},
		want: map[string][]string{"ws": replayFileEvents("f.txt")}},
	{name: "attributes of a file", events: []guestproto.FSEvent{fsEv(guestproto.FSAttrib, "f.txt")},
		want: map[string][]string{"ws": {"f.txt:OPEN", "f.txt:ATTRIB", "f.txt:CLOSE_NOWRITE"}}},
	{name: "write a script", events: []guestproto.FSEvent{fsEv(guestproto.FSWrite, "run.sh")},
		want: map[string][]string{"ws": {"run.sh:OPEN", "run.sh:ACCESS", "run.sh:ATTRIB", "run.sh:CLOSE_NOWRITE"}}},
	{name: "write a text file with an execute bit", events: []guestproto.FSEvent{fsEv(guestproto.FSWrite, "x.txt")},
		want: map[string][]string{"ws": append([]string{"x.txt:OPEN", "x.txt:ACCESS", "x.txt:CLOSE_NOWRITE"}, replayFileEvents("x.txt")...)}},
	{name: "create a folder", events: []guestproto.FSEvent{{Path: "newdir", Kind: guestproto.FSCreate, Dir: true}},
		want: map[string][]string{"ws": {"newdir:ATTRIB|ISDIR", ":ATTRIB|ISDIR"}}},
	{name: "attributes of a folder", events: []guestproto.FSEvent{{Path: "sub", Kind: guestproto.FSAttrib, Dir: true}},
		want: map[string][]string{"ws": {"sub:ATTRIB|ISDIR"}, "sub": {":ATTRIB|ISDIR"}}},
	{name: "remove a file", events: []guestproto.FSEvent{fsEv(guestproto.FSRemove, "sub/gone.txt")},
		want: map[string][]string{"ws": {"sub:ATTRIB|ISDIR"}, "sub": {":ATTRIB|ISDIR"}}},
	{name: "rename from a file", events: []guestproto.FSEvent{fsEv(guestproto.FSRename, "gone.txt")},
		want: map[string][]string{"ws": {":ATTRIB|ISDIR"}}},
	{name: "one touch of a folder in a batch", events: []guestproto.FSEvent{
		fsEv(guestproto.FSRemove, "sub/a"), fsEv(guestproto.FSWrite, "f.txt"), fsEv(guestproto.FSRemove, "sub/b")},
		want: map[string][]string{"ws": append([]string{"sub:ATTRIB|ISDIR"}, replayFileEvents("f.txt")...), "sub": {":ATTRIB|ISDIR"}}},
	{name: "the root folder", events: []guestproto.FSEvent{
		{Path: ".", Kind: guestproto.FSAttrib, Dir: true}, fsEv(guestproto.FSWrite, "f.txt"), {Kind: guestproto.FSAttrib, Dir: true}},
		want: map[string][]string{"ws": append([]string{":ATTRIB|ISDIR"}, replayFileEvents("f.txt")...)}},
	{name: "overflow", events: []guestproto.FSEvent{{Kind: guestproto.FSOverflow}},
		want: map[string][]string{"ws": {":ATTRIB|ISDIR"}}},
	{name: "a symbolic link", events: []guestproto.FSEvent{fsEv(guestproto.FSWrite, "link"), fsEv(guestproto.FSAttrib, "link")},
		skipped: 2},
	{name: "a symbolic link to a folder", events: []guestproto.FSEvent{{Path: "dirlink", Kind: guestproto.FSCreate, Dir: true}},
		skipped: 1},
	{name: "a link out of the root", events: []guestproto.FSEvent{fsEv(guestproto.FSWrite, "out"), fsEv(guestproto.FSWrite, "out/passwd"),
		fsEv(guestproto.FSRemove, "out/passwd")}, skipped: 3},
	{name: "a path with ..", events: []guestproto.FSEvent{fsEv(guestproto.FSWrite, "../ws/f.txt"), fsEv(guestproto.FSWrite, "sub/../../f.txt"),
		fsEv(guestproto.FSRemove, "../x")}, skipped: 3},
	{name: "an absolute path", events: []guestproto.FSEvent{fsEv(guestproto.FSWrite, "/etc/passwd")}, skipped: 1},
	{name: "a missing file", events: []guestproto.FSEvent{fsEv(guestproto.FSWrite, "nothere.txt"), fsEv(guestproto.FSCreate, "nothere/x"),
		fsEv(guestproto.FSRemove, "nothere/x")}, skipped: 3},
	{name: "a FIFO", events: []guestproto.FSEvent{fsEv(guestproto.FSWrite, "fifo")}, skipped: 1},
	{name: "an unknown root", events: []guestproto.FSEvent{{Root: 9, Path: "f.txt", Kind: guestproto.FSWrite}}, skipped: 1},
	{name: "an unknown kind", events: []guestproto.FSEvent{fsEv("chmod", "f.txt"), fsEv("", "f.txt")}, skipped: 2},
	{name: "a read-only folder", readOnly: true,
		events:  []guestproto.FSEvent{{Root: 1, Path: "r.txt", Kind: guestproto.FSWrite}, {Root: 1, Path: "r.txt", Kind: guestproto.FSCreate}},
		skipped: 2},
	{name: "overflow with a read-only folder", readOnly: true, events: []guestproto.FSEvent{{Kind: guestproto.FSOverflow}},
		want: map[string][]string{"ws": {":ATTRIB|ISDIR"}}},
}

// makeReplayTree makes the files of replayCases in ws, and the file r.txt
// in ro when ro is not empty.
func makeReplayTree(t *testing.T, ws, ro string) {
	t.Helper()
	writeTestFile(t, filepath.Join(ws, "f.txt"), "hello", 0o644)
	writeTestFile(t, filepath.Join(ws, "sub", "g.txt"), "nested", 0o600)
	writeTestFile(t, filepath.Join(ws, "run.sh"), "#!/bin/sh\nexit 0\n", 0o755)
	writeTestFile(t, filepath.Join(ws, "x.txt"), "text", 0o777)
	if err := os.Mkdir(filepath.Join(ws, "newdir"), 0o750); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"link": "f.txt", "dirlink": "sub", "out": "/etc"} {
		if err := os.Symlink(target, filepath.Join(ws, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Mkfifo(filepath.Join(ws, "fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Set a mode that the umask does not change.
	for name, mode := range map[string]os.FileMode{"f.txt": 0o644, "run.sh": 0o755, "x.txt": 0o777, "sub/g.txt": 0o600, "newdir": 0o750, "sub": 0o755, ".": 0o755} {
		if err := os.Chmod(filepath.Join(ws, name), mode); err != nil {
			t.Fatal(err)
		}
	}
	if ro != "" {
		writeTestFile(t, filepath.Join(ro, "r.txt"), "read-only", 0o644)
	}
}

// replayFileState is what the replay must not change in a file.
type replayFileState struct {
	mode    fs.FileMode
	mtime   time.Time
	content string
}

// replaySnapshot returns the state of each file in the folders. It leaves out
// the files and folders with a name in skip.
func replaySnapshot(t *testing.T, skip []string, dirs ...string) map[string]replayFileState {
	t.Helper()
	m := make(map[string]replayFileState)
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if slices.Contains(skip, d.Name()) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			fi, err := os.Lstat(p)
			if err != nil {
				return err
			}
			st := replayFileState{mode: fi.Mode(), mtime: fi.ModTime()}
			if fi.Mode().IsRegular() {
				b, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				st.content = string(b)
			}
			m[p] = st
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return m
}

// checkReplaySame checks that the content, the mode and the modification time
// of each file did not change.
func checkReplaySame(t *testing.T, before, after map[string]replayFileState) {
	t.Helper()
	for p, b := range before {
		a, ok := after[p]
		switch {
		case !ok:
			t.Errorf("%s is gone after the replay", p)
		case a.content != b.content:
			t.Errorf("the replay changed the content of %s from %q to %q", p, b.content, a.content)
		case a.mode != b.mode:
			t.Errorf("the replay changed the mode of %s from %v to %v", p, b.mode, a.mode)
		case !a.mtime.Equal(b.mtime):
			t.Errorf("the replay changed the modification time of %s from %v to %v", p, b.mtime, a.mtime)
		}
	}
	if len(after) != len(before) {
		t.Errorf("the replay changed the number of files from %d to %d", len(before), len(after))
	}
}

// inotifyMasks are the names of the inotify event bits, in the sequence of
// eventString.
var inotifyMasks = []struct {
	bit  uint32
	name string
}{
	{unix.IN_OPEN, "OPEN"}, {unix.IN_ACCESS, "ACCESS"}, {unix.IN_MODIFY, "MODIFY"}, {unix.IN_ATTRIB, "ATTRIB"},
	{unix.IN_CLOSE_WRITE, "CLOSE_WRITE"}, {unix.IN_CLOSE_NOWRITE, "CLOSE_NOWRITE"},
	{unix.IN_MOVED_FROM, "MOVED_FROM"}, {unix.IN_MOVED_TO, "MOVED_TO"}, {unix.IN_CREATE, "CREATE"},
	{unix.IN_DELETE, "DELETE"}, {unix.IN_DELETE_SELF, "DELETE_SELF"}, {unix.IN_MOVE_SELF, "MOVE_SELF"},
	{unix.IN_UNMOUNT, "UNMOUNT"}, {unix.IN_Q_OVERFLOW, "Q_OVERFLOW"}, {unix.IN_IGNORED, "IGNORED"},
	{unix.IN_ISDIR, "ISDIR"},
}

// inotifyEvent is one inotify event.
type inotifyEvent struct {
	Watch string `json:"watch"`
	Name  string `json:"name"`
	Mask  uint32 `json:"mask"`
}

func (e inotifyEvent) String() string {
	var names []string
	for _, m := range inotifyMasks {
		if e.Mask&m.bit != 0 {
			names = append(names, m.name)
		}
	}
	return e.Name + ":" + strings.Join(names, "|")
}

// noise tells if the check ignores the event: OPEN, ACCESS and CLOSE_NOWRITE of
// a folder. The guest agent opens and lists folders.
func (e inotifyEvent) noise() bool {
	return e.Mask&unix.IN_ISDIR != 0 && e.Mask&^unix.IN_ISDIR&^(unix.IN_OPEN|unix.IN_ACCESS|unix.IN_CLOSE_NOWRITE) == 0
}

// inotifyWatcher is an inotify instance with watches on folders.
type inotifyWatcher struct {
	fd      int
	watches map[int32]string
}

// newInotifyWatcher watches each folder in dirs (label to path) for all events.
func newInotifyWatcher(t *testing.T, dirs map[string]string) *inotifyWatcher {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	w := &inotifyWatcher{fd: fd, watches: make(map[int32]string)}
	t.Cleanup(func() { unix.Close(fd) })
	for label, dir := range dirs {
		wd, err := unix.InotifyAddWatch(fd, dir, unix.IN_ALL_EVENTS|unix.IN_ONLYDIR)
		if err != nil {
			t.Fatalf("watch %s: %v", dir, err)
		}
		w.watches[int32(wd)] = label
	}
	return w
}

// read returns the events that come until no event comes for quiet.
func (w *inotifyWatcher) read(t *testing.T, quiet time.Duration) []inotifyEvent {
	t.Helper()
	var out []inotifyEvent
	buf := make([]byte, 64<<10)
	for {
		pfd := []unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLIN}}
		n, err := unix.Poll(pfd, int(quiet.Milliseconds()))
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return out
		}
		k, err := unix.Read(w.fd, buf)
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for off := 0; off+unix.SizeofInotifyEvent <= k; {
			wd := int32(binary.NativeEndian.Uint32(buf[off:]))
			mask := binary.NativeEndian.Uint32(buf[off+4:])
			size := int(binary.NativeEndian.Uint32(buf[off+12:]))
			start := off + unix.SizeofInotifyEvent
			if start+size > k {
				t.Fatalf("a short inotify event")
			}
			name := string(bytes.TrimRight(buf[start:start+size], "\x00"))
			out = append(out, inotifyEvent{Watch: w.watches[wd], Name: name, Mask: mask})
			off = start + size
		}
	}
}

// replayProbeResult is the result of one replayCase.
type replayProbeResult struct {
	Name   string           `json:"name"`
	Ack    guestproto.FSAck `json:"ack"`
	Events []inotifyEvent   `json:"events"`
}

// runReplayProbe replays each case in replayCases and returns the
// results. ws is root 0, made by makeReplayTree. ro is root 1, a read-only
// folder, or "" when there is no such folder. The function only uses the
// guest side, so the gVisor probe runs it in the guest.
func runReplayProbe(t *testing.T, ws, ro string) []replayProbeResult {
	t.Helper()
	roots := []string{ws}
	dirs := map[string]string{"ws": ws, "sub": filepath.Join(ws, "sub")}
	if ro != "" {
		roots = append(roots, ro)
		dirs["ro"] = ro
	}
	var log bytes.Buffer
	r, err := openFSReplay("", roots, newLogger(&log))
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	r.remember = noFSSeen // The files do not change between the cases.
	w := newInotifyWatcher(t, dirs)
	var results []replayProbeResult
	for _, c := range replayCases {
		if c.readOnly && ro == "" {
			continue
		}
		w.read(t, 0) // drop the events of earlier work
		ack := r.replay(c.events)
		results = append(results, replayProbeResult{Name: c.name, Ack: ack, Events: w.read(t, 100*time.Millisecond)})
	}
	return results
}

// checkReplayProbe checks the results of runReplayProbe against replayCases.
func checkReplayProbe(t *testing.T, results []replayProbeResult) {
	t.Helper()
	for _, res := range results {
		i := slices.IndexFunc(replayCases, func(c replayCase) bool { return c.name == res.Name })
		if i < 0 {
			t.Errorf("unknown case %q", res.Name)
			continue
		}
		c := replayCases[i]
		if want := (guestproto.FSAck{N: len(c.events), Skipped: c.skipped}); res.Ack != want {
			t.Errorf("%s: ack %+v, want %+v", c.name, res.Ack, want)
		}
		got := make(map[string][]string)
		var all []string
		for _, e := range res.Events {
			all = append(all, e.Watch+" "+e.String())
			if !e.noise() {
				got[e.Watch] = append(got[e.Watch], e.String())
			}
		}
		want := c.want
		if want == nil {
			want = map[string][]string{}
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: the guest events are\n  %v\nwant\n  %v\nall events: %q", c.name, got, want, all)
		}
	}
	for _, c := range replayCases {
		if !slices.ContainsFunc(results, func(r replayProbeResult) bool { return r.Name == c.name }) {
			t.Logf("case %q did not run", c.name)
		}
	}
}

// replayReadOnlyDir makes a read-only tmpfs with the file r.txt. It returns ""
// when it cannot mount it, for example with no root.
func replayReadOnlyDir(t *testing.T) string {
	t.Helper()
	if os.Geteuid() != 0 {
		return ""
	}
	dir := filepath.Join(t.TempDir(), "ro")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("tmpfs", dir, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "size=1m,mode=0755"); err != nil {
		t.Logf("no read-only folder: mount: %v", err)
		return ""
	}
	t.Cleanup(func() { _ = unix.Unmount(dir, unix.MNT_DETACH) })
	writeTestFile(t, filepath.Join(dir, "r.txt"), "read-only", 0o644)
	if err := unix.Mount("", dir, "", unix.MS_REMOUNT|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV, ""); err != nil {
		t.Logf("no read-only folder: remount: %v", err)
		return ""
	}
	return dir
}

// TestFSReplayEvents checks the inotify events of each replay operation on
// the host kernel, and that the replay changes no content and no
// modification time.
func TestFSReplayEvents(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "ws")
	makeReplayTree(t, ws, "")
	ro := replayReadOnlyDir(t)
	if ro == "" {
		t.Log("the read-only cases do not run")
	}
	before := replaySnapshot(t, nil, ws)
	results := runReplayProbe(t, ws, ro)
	checkReplayProbe(t, results)
	checkReplaySame(t, before, replaySnapshot(t, nil, ws))
}

// The replay opens a program that runs for reading, because the kernel
// refuses to open it for writing (ETXTBSY). It skips a running program that
// it does not know.
func TestFSReplayRunningProgram(t *testing.T) {
	src, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no shell")
	}
	ws := t.TempDir()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	prog := filepath.Join(ws, "prog")
	writeTestFile(t, prog, string(data), 0o755)
	// The shell writes a line when it runs, and then waits for its input. A
	// copy of "sleep" does not do for this test: in Ubuntu 26.04, one program
	// has the code of all the commands. It finds the command from the name of
	// its file, so that a copy with another name ends at once.
	cmd := exec.Command(prog, "-c", "echo; read x")
	cmd.Args[0] = "sh"
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start a copy of the shell: %v", err)
	}
	t.Cleanup(func() {
		in.Close()
		_ = cmd.Wait()
	})
	if _, err := io.ReadFull(out, make([]byte, 1)); err != nil {
		t.Skipf("a copy of the shell does not run: %v", err)
	}
	f, err := os.OpenFile(prog, os.O_WRONLY, 0)
	if err == nil {
		f.Close()
		t.Skip("this kernel lets a process write to a program that runs")
	}
	var log bytes.Buffer
	r, err := openFSReplay("", []string{ws}, newLogger(&log))
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	r.watched = func() bool { return true }
	if ack := r.replay([]guestproto.FSEvent{fsEv(guestproto.FSWrite, "prog")}); ack != (guestproto.FSAck{N: 1}) {
		t.Fatalf("ack %+v, want no skipped event", ack)
	}
	fi, err := os.Stat(prog)
	if err != nil {
		t.Fatal(err)
	}
	// The mode of the Lstat has no execute bit, so the replay does not look
	// if the file is a program.
	err = replayTouchFile(r.roots[0], "prog", noExecInfo{fi}, os.O_WRONLY)
	if !errors.Is(err, syscall.ETXTBSY) || !expectedReplaySkip(err) {
		t.Errorf("replay of a running program that it does not know: %v", err)
	}
	if strings.Contains(log.String(), "failed") {
		t.Errorf("ETXTBSY made a log line:\n%s", log.String())
	}
}

// noExecInfo is a file info with no execute bits.
type noExecInfo struct{ fs.FileInfo }

func (i noExecInfo) Mode() fs.FileMode { return i.FileInfo.Mode() &^ 0o111 }

// Sys gives os.SameFile nothing, so the replay must fail before it.
func (i noExecInfo) Sys() any { return nil }

// A program starts while the replay works on it. The kernel refuses to
// start a file that is open for writing (ETXTBSY).
func TestFSReplayStartsProgram(t *testing.T) {
	ws := t.TempDir()
	prog := filepath.Join(ws, "run.sh")
	writeTestFile(t, prog, "#!/bin/sh\nexit 0\n", 0o755)
	r, err := openFSReplay("", []string{ws}, newLogger(new(bytes.Buffer)))
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	r.watched = func() bool { return true }
	r.remember = noFSSeen // The script does not change.
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				r.replay([]guestproto.FSEvent{fsEv(guestproto.FSWrite, "run.sh")})
			}
		}
	}()
	defer func() { close(stop); <-done }()
	for i := range 200 {
		if err := exec.Command(prog).Run(); err != nil {
			t.Fatalf("start %d of the script during the replay: %v", i, err)
		}
	}
}

// The replay does not touch a file that changed between the Lstat and
// the open.
func TestReplayTouchFileChanged(t *testing.T) {
	ws := t.TempDir()
	writeTestFile(t, filepath.Join(ws, "a"), "a", 0o644)
	writeTestFile(t, filepath.Join(ws, "b"), "b", 0o644)
	root, err := os.OpenRoot(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	fiA, err := root.Lstat("a")
	if err != nil {
		t.Fatal(err)
	}
	if err := replayTouchFile(root, "b", fiA, os.O_WRONLY); !errors.Is(err, errReplayMove) {
		t.Fatalf("replayTouchFile with the Lstat result of another file: %v, want errReplayMove", err)
	}
	fiDir, err := root.Lstat(".")
	if err != nil {
		t.Fatal(err)
	}
	if err := replayTouchFile(root, ".", fiDir, os.O_RDONLY); !errors.Is(err, errReplayMove) {
		t.Fatalf("replayTouchFile on a folder: %v, want errReplayMove", err)
	}
	if err := replayTouchDir(root, "a"); !errors.Is(err, errReplayType) {
		t.Fatalf("replayTouchDir on a file: %v, want errReplayType", err)
	}
}

// The replay of a write opens a file for reading when the open for
// writing fails with EACCES. A virtio-fs server that runs as the host user
// gives this error for a file of mode 0444. The test makes the same error
// with a file system user that is not root.
func TestReplayTouchFileNotWritable(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to change the file system user")
	}
	const uid = 65534
	ws := t.TempDir()
	writeTestFile(t, filepath.Join(ws, "ro.txt"), "data", 0o444)
	for _, p := range []string{ws, filepath.Join(ws, "ro.txt")} {
		if err := os.Lchown(p, uid, uid); err != nil {
			t.Skipf("cannot change the owner: %v", err)
		}
	}
	if err := os.Chmod(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	fi, err := root.Lstat("ro.txt")
	if err != nil {
		t.Fatal(err)
	}
	before := replaySnapshot(t, nil, ws)
	w := newInotifyWatcher(t, map[string]string{"ws": ws})
	errNoUser := errors.New("the file system user did not change")
	errc := make(chan error, 1)
	go func() {
		// The thread stays locked, so it ends with the goroutine, and no
		// other goroutine runs with this file system user.
		runtime.LockOSThread()
		_ = unix.Setfsgid(uid)
		_ = unix.Setfsuid(uid)
		// setfsuid gives no error when it fails, so read the user back.
		if prev, _ := unix.SetfsuidRetUid(-1); prev != uid {
			errc <- errNoUser
			return
		}
		errc <- replayTouchFile(root, "ro.txt", fi, os.O_WRONLY)
	}()
	switch err := <-errc; {
	case errors.Is(err, errNoUser):
		t.Skip(err)
	case err != nil:
		t.Fatal(err)
	}
	var got []string
	for _, e := range w.read(t, 100*time.Millisecond) {
		if !e.noise() {
			got = append(got, e.String())
		}
	}
	if want := []string{"ro.txt:OPEN", "ro.txt:ATTRIB", "ro.txt:CLOSE_NOWRITE"}; !slices.Equal(got, want) {
		t.Errorf("guest events %q, want %q", got, want)
	}
	checkReplaySame(t, before, replaySnapshot(t, nil, ws))
}

func TestExpectedSkip(t *testing.T) {
	for _, err := range []error{errReplayRoot, errReplayPath, errReplayKind, errReplayLink, errReplayType, errReplayMove,
		&fs.PathError{Op: "openat", Path: "x", Err: syscall.ENOENT}, &fs.PathError{Op: "openat", Path: "x", Err: syscall.EROFS},
		&fs.PathError{Op: "openat", Path: "x", Err: syscall.ETXTBSY}, &fs.PathError{Op: "fstatat", Path: "x", Err: syscall.ENOTDIR},
		&fs.PathError{Op: "openat", Path: "x", Err: syscall.ELOOP}, fmt.Errorf("chmod: %w", syscall.EROFS)} {
		if !expectedReplaySkip(err) {
			t.Errorf("expectedReplaySkip(%v) = false", err)
		}
	}
	for _, err := range []error{&fs.PathError{Op: "openat", Path: "x", Err: syscall.EACCES}, syscall.EPERM, errors.New("other")} {
		if expectedReplaySkip(err) {
			t.Errorf("expectedReplaySkip(%v) = true", err)
		}
	}
	if got := replayErrText(&fs.PathError{Op: "openat", Path: "secret/name", Err: syscall.EACCES}); got != "openat: permission denied" {
		t.Errorf("replayErrText = %q", got)
	}
}

// An unexpected failure makes at most one log line in each minute.
func TestFSReplayFailureLog(t *testing.T) {
	var log bytes.Buffer
	now := time.Unix(1000, 0)
	r := &fsReplay{log: newLogger(&log), now: func() time.Time { return now }}
	for range 5 {
		r.fail(&fs.PathError{Op: "openat", Path: "private/name", Err: syscall.EACCES})
	}
	if n := strings.Count(log.String(), "\n"); n != 1 {
		t.Fatalf("%d log lines after 5 failures, want 1:\n%s", n, log.String())
	}
	now = now.Add(fsReplayLogEvery)
	r.fail(&fs.PathError{Op: "openat", Path: "private/name", Err: syscall.EPERM})
	if !strings.Contains(log.String(), "5 events failed, the last with: openat: operation not permitted") {
		t.Fatalf("bad log after a minute:\n%s", log.String())
	}
	r.fail(syscall.EACCES)
	r.end(nil)
	if !strings.Contains(log.String(), "1 more events failed") || strings.Contains(log.String(), "private") {
		t.Fatalf("bad log at the end:\n%s", log.String())
	}
}

// openFSEventsStream sends an OpFSEvents request and returns the stream.
func openFSEventsStream(t *testing.T, g *testGuest, roots ...string) net.Conn {
	t.Helper()
	st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpFSEvents, Roots: roots})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// The guest agent answers OpFSEvents, replays each batch and answers it
// with an FSAck.
func TestFSEventsStream(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	if resp := g.call(guestproto.Request{Op: guestproto.OpHello}); !slices.Contains(resp.Features, guestproto.FeatureFSEvents) {
		t.Fatalf("hello lists the features %q, with no %q", resp.Features, guestproto.FeatureFSEvents)
	}
	ws := filepath.Join(g.root, "ws")
	makeReplayTree(t, ws, "")
	before := replaySnapshot(t, nil, ws)
	w := newInotifyWatcher(t, map[string]string{"ws": ws})

	// Root 1 does not exist, so its events are skipped.
	st := openFSEventsStream(t, g, "/ws", "/missing")
	events := []guestproto.FSEvent{
		fsEv(guestproto.FSWrite, "f.txt"),
		fsEv(guestproto.FSWrite, "link"),
		{Root: 1, Path: "x", Kind: guestproto.FSWrite},
		fsEv(guestproto.FSRemove, "sub/x"),
	}
	n, err := guestproto.WriteFSBatch(st, events)
	if err != nil || n != len(events) {
		t.Fatalf("WriteFSBatch: %d, %v", n, err)
	}
	ack, err := guestproto.ReadFSAck(st, n)
	if err != nil {
		t.Fatal(err)
	}
	if ack != (guestproto.FSAck{N: 4, Skipped: 2}) {
		t.Fatalf("ack %+v, want 4 events and 2 skipped", ack)
	}
	var got []string
	for _, e := range w.read(t, 100*time.Millisecond) {
		if !e.noise() {
			got = append(got, e.String())
		}
	}
	if want := append(replayFileEvents("f.txt"), "sub:ATTRIB|ISDIR"); !slices.Equal(got, want) {
		t.Errorf("guest events %q, want %q", got, want)
	}

	// A large batch goes in more than one frame. Each frame has an ack.
	long := strings.Repeat("d/", guestproto.MaxFSPath/2-1) + "x"
	var many []guestproto.FSEvent
	for range guestproto.MaxFSBatch {
		many = append(many, fsEv(guestproto.FSRemove, long))
	}
	frames, total := 0, 0
	for rest := many; len(rest) > 0; frames++ {
		n, err := guestproto.WriteFSBatch(st, rest)
		if err != nil {
			t.Fatal(err)
		}
		ack, err := guestproto.ReadFSAck(st, n)
		if err != nil {
			t.Fatal(err)
		}
		if ack.N != n || ack.Skipped != n {
			t.Fatalf("ack %+v for %d missing paths", ack, n)
		}
		total += n
		rest = rest[n:]
	}
	if total != len(many) || frames < 2 {
		t.Fatalf("%d events in %d frames", total, frames)
	}

	// An empty batch has an ack with no events.
	if n, err := guestproto.WriteFSBatch(st, nil); err != nil || n != 0 {
		t.Fatalf("WriteFSBatch with no events: %d, %v", n, err)
	}
	if ack, err := guestproto.ReadFSAck(st, 0); err != nil || ack != (guestproto.FSAck{}) {
		t.Fatalf("ack of an empty batch: %+v, %v", ack, err)
	}

	// A frame that is not a batch ends the stream.
	if err := guestproto.WriteFrame(st, []byte(`{"events":7}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := guestproto.ReadFSAck(st, 1); err == nil {
		t.Fatal("the guest answered a bad batch")
	}
	checkReplaySame(t, before, replaySnapshot(t, nil, ws))
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(g.log.String(), "file event replay ended after"); {
		if time.Now().After(deadline) {
			t.Fatalf("no log line for the end of the replay:\n%s", g.log.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(g.log.String(), "file event replay: cannot open root 1") {
		t.Errorf("no log line for the missing root:\n%s", g.log.String())
	}

	// The session still works.
	if resp := g.call(guestproto.Request{Op: guestproto.OpHealth}); !resp.OK {
		t.Fatalf("health: %+v", resp)
	}
}

// The guest agent refuses a request with bad roots.
func TestFSEventsBadRequest(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	tooMany := make([]string, guestproto.MaxFSRoots+1)
	for i := range tooMany {
		tooMany[i] = "/ws"
	}
	for _, roots := range [][]string{nil, {"ws"}, {"/ws", ""}, {"/" + strings.Repeat("x", guestproto.MaxFSPath)}, tooMany} {
		_, resp, err := g.client.Stream(guestproto.Request{Op: guestproto.OpFSEvents, Roots: roots})
		if err == nil || resp.OK || !strings.Contains(resp.Error, "file event request") {
			t.Errorf("roots %.40q: %+v, %v; want a refusal", roots, resp, err)
		}
	}
}

// TestReplayRefresh checks that refresh changes nothing: the hard link that
// it tries never comes.
func TestReplayRefresh(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sub", "folder"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "file"), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	before := replaySnapshot(t, nil, dir)
	for _, p := range []string{".", "missing", "sub", "sub/file", "sub/folder", "sub/missing", "no/folder"} {
		refresh(root, p)
	}
	checkReplaySame(t, before, replaySnapshot(t, nil, dir))
	if _, err := os.Lstat(filepath.Join(dir, "sub", "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("refresh made a file: %v", err)
	}
}

// TestReplayReview checks the replay in the lower layer of a review
// overlay. The overlay keeps the names of the lower layer, so it does not
// show a file that a host program made, replaced or removed. After the
// replay it shows the host version. The replay changes nothing in the lower
// layer.
func TestReplayReview(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("the test needs root, to mount an overlay")
	}
	top := t.TempDir()
	if err := unix.Mount("tmpfs", top, "tmpfs", 0, ""); err != nil {
		t.Skipf("cannot mount a tmpfs: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(top, unix.MNT_DETACH) })
	sys := sysRoot(top)
	lower, ws := sys.path(guestproto.ReviewLowerDir), sys.path("/ws")
	for _, d := range []string{lower, ws, sys.path("/upper"), sys.path("/work")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(lower, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	replace := func(name, text string) {
		t.Helper()
		write(".tmp", text)
		if err := os.Rename(filepath.Join(lower, ".tmp"), filepath.Join(lower, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"replaced", "gone", "lost"} {
		write(n, "old")
	}
	opts := "lowerdir=" + lower + ",upperdir=" + sys.path("/upper") + ",workdir=" + sys.path("/work")
	if err := unix.Mount("overlay", ws, "overlay", unix.MS_NOSUID|unix.MS_NODEV, opts); err != nil {
		t.Skipf("cannot mount an overlay: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(ws, unix.MNT_DETACH) })
	want := func(when, name, text string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(ws, name))
		switch {
		case text == "" && !errors.Is(err, fs.ErrNotExist):
			t.Errorf("%s: %s in the overlay: %q, %v; want no file", when, name, b, err)
		case text != "" && (err != nil || string(b) != text):
			t.Errorf("%s: %s in the overlay: %q, %v; want %q", when, name, b, err, text)
		}
	}
	for n, text := range map[string]string{"replaced": "old", "gone": "old", "lost": "old", "new": ""} {
		want("at the start", n, text)
	}

	var log bytes.Buffer
	roots := []string{guestproto.ReviewLowerDir}
	r, err := openFSReplay(sys, roots, newLogger(&log))
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	r.setReview(sys, roots, "/ws")

	replace("replaced", "host version")
	if err := os.Remove(filepath.Join(lower, "gone")); err != nil {
		t.Fatal(err)
	}
	write("new", "new file")
	before := replaySnapshot(t, nil, lower)
	ack := r.replay([]guestproto.FSEvent{
		fsEv(guestproto.FSRename, "replaced"), fsEv(guestproto.FSRemove, "gone"), fsEv(guestproto.FSCreate, "new"),
	})
	if ack.N != 3 || ack.Skipped != 0 {
		t.Errorf("ack %+v", ack)
	}
	want("after the replay", "replaced", "host version")
	want("after the replay", "gone", "")
	want("after the replay", "new", "new file")
	checkReplaySame(t, before, replaySnapshot(t, nil, lower))

	// After an overflow, the replay does not know the names.
	replace("lost", "host version")
	if ack := r.replay([]guestproto.FSEvent{fsEv(guestproto.FSOverflow, "")}); ack.N != 1 || ack.Skipped != 0 {
		t.Errorf("ack of the overflow %+v", ack)
	}
	want("after an overflow", "lost", "host version")
	// A name that a program uses during the replay stays. The repeated drop
	// removes it, with no other host change.
	dropped := make(chan struct{}, 1)
	r.dropAgain, r.dropped = 200*time.Millisecond, func() { dropped <- struct{}{} }
	write("used", "old")
	f, err := os.Open(filepath.Join(ws, "used"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	replace("used", "host version")
	r.replay([]guestproto.FSEvent{fsEv(guestproto.FSRename, "used")})
	if b, err := os.ReadFile(filepath.Join(ws, "used")); err == nil && string(b) == "host version" {
		t.Error("the overlay dropped a name in use at once: this part of the test proves nothing")
	}
	f.Close()
	// A read of the test at the moment of the drop would use the name again.
	select {
	case <-dropped:
	case <-time.After(30 * time.Second):
		t.Fatal("no repeated drop")
	}
	want("after the repeated drop", "used", "host version")

	// The mount keeps its flags.
	var st unix.Statfs_t
	if err := unix.Statfs(ws, &st); err != nil || st.Flags&(unix.ST_NOSUID|unix.ST_NODEV) != unix.ST_NOSUID|unix.ST_NODEV {
		t.Errorf("the flags of the overlay after the replay: %#x, %v", st.Flags, err)
	}
	if strings.Contains(log.String(), "failed") {
		t.Errorf("the log: %s", log.String())
	}
}
