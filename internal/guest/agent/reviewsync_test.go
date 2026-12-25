//go:build linux

package agent

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// syncStream opens an OpReviewSync stream of g.
func syncStream(t *testing.T, g *testGuest) net.Conn {
	t.Helper()
	st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpReviewSync})
	if err != nil {
		t.Fatalf("review.sync: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	_ = st.SetDeadline(time.Now().Add(30 * time.Second))
	return st
}

// syncOne sends one item and returns the result.
func syncOne(t *testing.T, st net.Conn, it guestproto.ReviewSync, body string) string {
	t.Helper()
	if !it.Remove {
		it.Size, it.SHA256 = int64(len(body)), sha256Hex(body)
	}
	if err := guestproto.WriteReviewSync(st, it, []byte(body)); err != nil {
		t.Fatal(err)
	}
	r, err := guestproto.ReadReviewSynced(st)
	if err != nil {
		t.Fatal(err)
	}
	return r.Result
}

// syncWork starts a guest in review mode, and returns the real path of the
// workspace.
func syncWork(t *testing.T) (*testGuest, string) {
	t.Helper()
	g, _ := reviewGuest(t, false)
	work := filepath.Join(g.root, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	return g, work
}

// checkNoTemp checks that no temporary file stays in dir.
func checkNoTemp(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), syncPrefix) {
			t.Errorf("%s stays in the workspace", e.Name())
		}
	}
}

func TestReviewSync(t *testing.T) {
	g, work := syncWork(t)
	for p, s := range map[string]string{"a.txt": "one\n", "run.sh": "#!/bin/sh\n", "dir/b.txt": "b\n", "gone.txt": "gone\n", "agent.txt": "agent's\n", "same.txt": "host\n"} {
		writeTestFile(t, filepath.Join(work, p), s, 0o640)
	}
	st := syncStream(t, g)
	at := time.Now().Add(-time.Hour).Truncate(time.Second)

	reader, err := os.Open(filepath.Join(work, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	for _, c := range []struct {
		name string
		it   guestproto.ReviewSync
		body string
		want string
	}{
		{"a new version", guestproto.ReviewSync{Path: "a.txt", Have: sha256Hex("one\n"), Time: at.UnixNano()}, "two\n", guestproto.SyncDone},
		{"a new mode", guestproto.ReviewSync{Path: "run.sh", Have: sha256Hex("#!/bin/sh\n"), Mode: 0o755}, "#!/bin/sh\n", guestproto.SyncDone},
		{"in a folder", guestproto.ReviewSync{Path: "dir/b.txt", Have: sha256Hex("b\n")}, "", guestproto.SyncDone},
		{"a removal", guestproto.ReviewSync{Path: "gone.txt", Have: sha256Hex("gone\n"), Remove: true}, "", guestproto.SyncDone},
		{"the removal again", guestproto.ReviewSync{Path: "gone.txt", Have: sha256Hex("gone\n"), Remove: true}, "", guestproto.SyncDone},
		{"a new file", guestproto.ReviewSync{Path: "dir/new.txt", Mode: 0o600}, "new\n", guestproto.SyncDone},
		{"the sandbox has the version", guestproto.ReviewSync{Path: "same.txt", Have: sha256Hex("old\n")}, "host\n", guestproto.SyncDone},
		{"the sandbox changed the file", guestproto.ReviewSync{Path: "agent.txt", Have: sha256Hex("one\n")}, "two\n", guestproto.SyncChanged},
		{"the sandbox changed a file that the host removed", guestproto.ReviewSync{Path: "agent.txt", Have: sha256Hex("one\n"), Remove: true}, "", guestproto.SyncChanged},
		{"the sandbox made a file", guestproto.ReviewSync{Path: "agent.txt"}, "two\n", guestproto.SyncChanged},
		{"the sandbox removed the file", guestproto.ReviewSync{Path: "none.txt", Have: sha256Hex("one\n")}, "two\n", guestproto.SyncChanged},
		{"the sandbox removed the folder", guestproto.ReviewSync{Path: "none/a.txt"}, "two\n", guestproto.SyncChanged},
		{"a folder", guestproto.ReviewSync{Path: "dir", Have: sha256Hex("one\n")}, "two\n", guestproto.SyncChanged},
	} {
		if got := syncOne(t, st, c.it, c.body); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	for p, want := range map[string]string{"a.txt": "two\n", "run.sh": "#!/bin/sh\n", "dir/b.txt": "", "dir/new.txt": "new\n", "agent.txt": "agent's\n"} {
		if got := readTestFile(t, filepath.Join(work, p)); got != want {
			t.Errorf("%s has %q, want %q", p, got, want)
		}
	}
	for p, want := range map[string]os.FileMode{"a.txt": 0o640, "run.sh": 0o755, "dir/new.txt": 0o600} {
		if fi, err := os.Stat(filepath.Join(work, p)); err != nil || fi.Mode().Perm() != want {
			t.Errorf("the mode of %s: %v, %v; want %v", p, fi.Mode(), err, want)
		}
	}
	if fi, err := os.Stat(filepath.Join(work, "a.txt")); err != nil || !fi.ModTime().Equal(at) {
		t.Errorf("the time of a.txt: %v, %v; want %v", fi.ModTime(), err, at)
	}
	if _, err := os.Lstat(filepath.Join(work, "gone.txt")); !os.IsNotExist(err) {
		t.Errorf("gone.txt: %v", err)
	}
	checkNoTemp(t, work)
	checkNoTemp(t, filepath.Join(work, "dir"))
	// A program that has the file open keeps a complete old version.
	b := make([]byte, 10)
	if n, _ := reader.Read(b); string(b[:n]) != "one\n" {
		t.Errorf("the open file has %q", b[:n])
	}
}

// The agent never writes through a symbolic link, and it leaves a file with
// two names alone.
func TestReviewSyncLinks(t *testing.T) {
	g, work := syncWork(t)
	writeTestFile(t, filepath.Join(work, "real/a.txt"), "one\n", 0o644)
	writeTestFile(t, filepath.Join(g.root, "out.txt"), "one\n", 0o644)
	writeTestFile(t, filepath.Join(work, "h1"), "one\n", 0o644)
	for _, err := range []error{
		os.Symlink("real", filepath.Join(work, "dirlink")),
		os.Symlink("real/a.txt", filepath.Join(work, "filelink")),
		os.Symlink("../out.txt", filepath.Join(work, "outlink")),
		os.Link(filepath.Join(work, "h1"), filepath.Join(work, "h2")),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	st := syncStream(t, g)
	for _, p := range []string{"dirlink/a.txt", "filelink", "outlink", "h1"} {
		for _, remove := range []bool{false, true} {
			body := "two\n"
			if remove {
				body = ""
			}
			if got := syncOne(t, st, guestproto.ReviewSync{Path: p, Have: sha256Hex("one\n"), Remove: remove}, body); got != guestproto.SyncChanged {
				t.Errorf("%s: %q", p, got)
			}
		}
	}
	if got := syncOne(t, st, guestproto.ReviewSync{Path: "dirlink/new.txt"}, "x"); got != guestproto.SyncChanged {
		t.Errorf("a new file under a link: %q", got)
	}
	for _, p := range []string{"work/real/a.txt", "out.txt", "work/h1", "work/h2"} {
		if got := readTestFile(t, filepath.Join(g.root, p)); got != "one\n" {
			t.Errorf("%s has %q", p, got)
		}
	}
}

// A file that a program has open for writing stays as it is, also when the
// program opens it at the same time as the agent changes it.
func TestReviewSyncBusy(t *testing.T) {
	g, work := syncWork(t)
	p := filepath.Join(work, "a.txt")
	writeTestFile(t, p, "one\n", 0o644)
	st := syncStream(t, g)
	w, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	have := sha256Hex("one\n")
	if got := syncOne(t, st, guestproto.ReviewSync{Path: "a.txt", Have: have}, "two\n"); got != guestproto.SyncBusy {
		t.Errorf("an open file: %q", got)
	}
	if got := syncOne(t, st, guestproto.ReviewSync{Path: "a.txt", Have: have, Remove: true}, ""); got != guestproto.SyncBusy {
		t.Errorf("the removal of an open file: %q", got)
	}
	w.Close()

	root, err := os.OpenRoot(work)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	proc := selfProc(t)
	for _, c := range []struct{ remove, closed, noLease bool }{
		{false, false, false}, {false, true, false}, {true, false, false}, {true, true, false},
		{false, false, true}, {false, true, true}, {true, false, true}, {true, true, true},
	} {
		t.Run(fmt.Sprintf("remove %v, closed %v, no lease %v", c.remove, c.closed, c.noLease), func(t *testing.T) {
			remove, closed := c.remove, c.closed
			// A program opens the file after the first check, and writes it.
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			reader, err := os.Open(p)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			var late *os.File
			s := &reviewSyncer{root: root, procRoot: proc, noLease: c.noLease}
			s.between = func() {
				// The name can have another file now. This opens the old one.
				if late, err = os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", reader.Fd()), os.O_RDWR|os.O_APPEND, 0); err != nil {
					t.Fatal(err)
				}
				if _, err := late.WriteString("late\n"); err != nil {
					t.Error(err)
				}
				if closed {
					late.Close()
				}
			}
			it := guestproto.ReviewSync{Path: "a.txt", Have: sha256Hex(readTestFile(t, p)), Remove: remove}
			data := []byte("two\n")
			if !remove {
				it.SHA256, it.Size = sha256Hex("two\n"), 4
			}
			before := readTestFile(t, p)
			want := errSyncBusy
			if closed {
				want = errSyncChanged
			}
			if err := s.sync([]guestproto.ReviewSyncFile{{Item: it, Data: data}})[0]; err != want {
				t.Errorf("%v, want %v", err, want)
			}
			if got := readTestFile(t, p); got != before+"late\n" {
				t.Errorf("the file has %q", got)
			}
			if now, err := os.Stat(p); err != nil || !os.SameFile(now, fi) || now.Sys().(*syscall.Stat_t).Nlink != 1 {
				t.Errorf("the program does not have the file of the workspace: %v", err)
			}
			late.Close()
			checkNoTemp(t, work)
		})
	}
}

// The guest agent changes the files of a batch together, and each file has its
// own answer.
func TestReviewSyncBatch(t *testing.T) {
	for name, noLease := range map[string]bool{"lease": false, "no lease": true} {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			for _, p := range []string{"a", "busy", "late", "gone", "lost", "other", "saved"} {
				writeTestFile(t, filepath.Join(work, p), "one\n", 0o644)
			}
			root, err := os.OpenRoot(work)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			open := func(p string) *os.File {
				f, err := os.OpenFile(filepath.Join(work, p), os.O_RDWR|os.O_APPEND, 0)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { f.Close() })
				return f
			}
			reader := func(p string) *os.File {
				f, err := os.Open(filepath.Join(work, p))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { f.Close() })
				return f
			}
			open("busy")
			late, lost, saved := reader("late"), reader("lost"), reader("saved")
			s := &reviewSyncer{root: root, procRoot: selfProc(t), noLease: noLease}
			s.between = func() {
				for _, f := range []*os.File{late, lost, saved} {
					w, err := os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", f.Fd()), os.O_RDWR|os.O_APPEND, 0)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { w.Close() })
					if _, err := w.WriteString("late\n"); err != nil {
						t.Fatal(err)
					}
				}
				// An editor saves the file with a new file and a rename.
				writeTestFile(t, filepath.Join(work, "tmp"), "saved\n", 0o644)
				if err := os.Rename(filepath.Join(work, "tmp"), filepath.Join(work, "saved")); err != nil {
					t.Fatal(err)
				}
			}
			var files []guestproto.ReviewSyncFile
			var want []error
			add := func(p, have, body string, remove bool, err error) {
				it := guestproto.ReviewSync{Path: p, Remove: remove}
				if have != "" {
					it.Have = sha256Hex(have)
				}
				if !remove {
					it.SHA256, it.Size = sha256Hex(body), int64(len(body))
				}
				files, want = append(files, guestproto.ReviewSyncFile{Item: it, Data: []byte(body)}), append(want, err)
			}
			add("a", "one\n", "two\n", false, nil)
			add("a", "one\n", "three\n", false, errSyncChanged)
			add("busy", "one\n", "two\n", false, errSyncBusy)
			add("gone", "one\n", "", true, nil)
			add("late", "one\n", "two\n", false, errSyncBusy)
			add("lost", "one\n", "", true, errSyncBusy)
			add("new", "", "new\n", false, nil)
			add("other", "x\n", "two\n", false, errSyncChanged)
			add("saved", "one\n", "two\n", false, errSyncBusy)
			for i, err := range s.sync(files) {
				if err != want[i] {
					t.Errorf("%s: %v, want %v", files[i].Item.Path, err, want[i])
				}
			}
			for p, want := range map[string]string{"a": "two\n", "busy": "one\n", "late": "one\nlate\n", "lost": "one\nlate\n",
				"new": "new\n", "other": "one\n", "saved": "saved\n"} {
				if got := readTestFile(t, filepath.Join(work, p)); got != want {
					t.Errorf("%s has %q, want %q", p, got, want)
				}
			}
			if _, err := os.Lstat(filepath.Join(work, "gone")); !os.IsNotExist(err) {
				t.Errorf("gone: %v", err)
			}
			checkNoTemp(t, work)
		})
	}
}

// selfProc gives a folder like /proc that has only this process.
func selfProc(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Symlink("/proc/self", filepath.Join(dir, "1")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Both checks for a writer give the same result, and a program that opens the
// file during the checks never sees an error.
func TestReviewSyncWriters(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a")
	writeTestFile(t, p, "one\n", 0o644)
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := leaseBusy(f); !ok {
		t.Log("the file system has no leases")
	}
	proc := selfProc(t)
	check := func(want bool) {
		t.Helper()
		for _, noLease := range []bool{false, true} {
			s := &reviewSyncer{procRoot: proc, noLease: noLease}
			c := &syncFile{f: f, fi: fi}
			if s.findWriters([]*syncFile{c}); c.busy != want {
				t.Errorf("no lease %v: open for writing %v, want %v", noLease, c.busy, want)
			}
		}
	}
	check(false)
	for _, flag := range []int{os.O_WRONLY, os.O_RDWR} {
		w, err := os.OpenFile(p, flag, 0)
		if err != nil {
			t.Fatal(err)
		}
		check(true)
		w.Close()
		check(false)
	}
	done := make(chan error, 1)
	go func() {
		for range 2000 {
			w, err := os.OpenFile(p, os.O_WRONLY, 0)
			if err != nil {
				done <- err
				return
			}
			w.Close()
		}
		done <- nil
	}()
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("a program that writes the file: %v", err)
			}
			check(false)
			return
		default:
			leaseBusy(f)
		}
	}
}

// After apply writes the host file, gVisor gives the name a new inode number.
// The agent then finds the program that has the file open by its name.
func TestReviewSyncWriterOldNumber(t *testing.T) {
	for _, tc := range []struct {
		name, link, body, flags string
		want                    error
	}{
		{"writer", "a.txt (deleted)", "one\n", "0102001", errSyncBusy},
		{"writer and reader", "a.txt (deleted)", "one\n", "0100002", errSyncBusy},
		{"reader", "a.txt (deleted)", "one\n", "0100000", nil},
		// A program that has an old version of the file open.
		{"another size", "a.txt (deleted)", "older\n", "0102001", nil},
		{"another file", "b.txt (deleted)", "one\n", "0102001", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work, proc := t.TempDir(), t.TempDir()
			p := filepath.Join(work, "a.txt")
			writeTestFile(t, p, "one\n", 0o644)
			// The file of the program, with another number.
			open := filepath.Join(work, tc.link)
			writeTestFile(t, open, tc.body, 0o644)
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(open, time.Time{}, fi.ModTime()); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, filepath.Join(proc, "7/fdinfo/3"), "pos:\t0\nflags:\t"+tc.flags+"\nmnt_id:\t28\n", 0o644)
			if err := os.Mkdir(filepath.Join(proc, "7/fd"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(open, filepath.Join(proc, "7/fd/3")); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(work)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			s := &reviewSyncer{root: root, procRoot: proc, noLease: true}
			it := guestproto.ReviewSync{Path: "a.txt", Have: sha256Hex("one\n"), SHA256: sha256Hex("two\n"), Size: 4}
			if err := s.sync([]guestproto.ReviewSyncFile{{Item: it, Data: []byte("two\n")}})[0]; err != tc.want {
				t.Errorf("%v, want %v", err, tc.want)
			}
			want := "two\n"
			if tc.want != nil {
				want = "one\n"
			}
			if got := readTestFile(t, p); got != want {
				t.Errorf("the file has %q, want %q", got, want)
			}
		})
	}
}

func TestReviewSyncErrors(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	if _, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpReviewSync}); err == nil || !strings.Contains(err.Error(), "not in review mode") {
		t.Errorf("a sandbox that is not in review mode: %v", err)
	}
	g, work := syncWork(t)
	writeTestFile(t, filepath.Join(work, "a.txt"), "one\n", 0o644)
	// Content that does not have its SHA-256.
	st := syncStream(t, g)
	if err := guestproto.WriteReviewSync(st, guestproto.ReviewSync{Path: "a.txt", Have: sha256Hex("one\n"), SHA256: sha256Hex("x"), Size: 1}, []byte("y")); err != nil {
		t.Fatal(err)
	}
	if r, err := guestproto.ReadReviewSynced(st); err != nil || r.Result != guestproto.SyncFailed {
		t.Errorf("bad content: %+v, %v", r, err)
	}
	// An item that is not valid ends the stream.
	if err := guestproto.WriteJSON(st, guestproto.ReviewSync{Path: "../a", SHA256: sha256Hex("")}); err != nil {
		t.Fatal(err)
	}
	if _, err := guestproto.ReadReviewSynced(st); err == nil {
		t.Error("the agent took a path out of the workspace")
	}
	waitLog(t, g, "review.sync: ")
	if got := readTestFile(t, filepath.Join(work, "a.txt")); got != "one\n" {
		t.Errorf("a.txt has %q", got)
	}
}

func TestFDFlags(t *testing.T) {
	for in, want := range map[string]int{"pos:\t0\nflags:\t0100001\nmnt_id:\t2\n": 0o100001, "flags:\t02": 2} {
		if got, ok := fdFlags(in); !ok || got != want {
			t.Errorf("%q: %o, %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "pos:\t0\n", "flags:\tx\n"} {
		if _, ok := fdFlags(in); ok {
			t.Errorf("%q: no error", in)
		}
	}
}
