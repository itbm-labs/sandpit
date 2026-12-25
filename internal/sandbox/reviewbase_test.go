package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/review"
)

// liveReviewDriver is a reviewDriver that also reads the upper layer of a
// running sandbox, as the gVisor backend does.
type liveReviewDriver struct{ *reviewDriver }

var _ backend.LiveReviewReader = (*liveReviewDriver)(nil)

func (d *liveReviewDriver) upper(id string) (*fakeUpper, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if b := d.boxes[id]; b != nil {
		return b.guest.upper, nil
	}
	return nil, errors.New("no sandbox")
}

func (d *liveReviewDriver) with(id string, f func(u *fakeUpper) error) error {
	u, err := d.upper(id)
	if err != nil {
		return err
	}
	return f(u)
}

func (d *liveReviewDriver) ReviewList(_ context.Context, id string, w io.Writer) error {
	return d.with(id, func(u *fakeUpper) error { return u.writeList(w) })
}

func (d *liveReviewDriver) ReviewScan(_ context.Context, id string, w io.Writer) error {
	return d.with(id, func(u *fakeUpper) error { return u.writeScan(w) })
}

func (d *liveReviewDriver) ReviewGet(_ context.Context, id string, paths []string, w io.Writer) error {
	return d.with(id, func(u *fakeUpper) error { return u.writeTar(w, paths) })
}

func (d *liveReviewDriver) ReviewBoot(_ context.Context, id string, w io.Writer) error {
	return d.with(id, func(u *fakeUpper) error {
		if u.boot == nil {
			return &fs.PathError{Op: "open", Path: "boot.list", Err: fs.ErrNotExist}
		}
		return u.writeBoot(w)
	})
}

func withLiveReader(te *testEnv, o *Options) {
	te.rr = &reviewDriver{fakeDriver: te.drv}
	o.Drivers = map[string]backend.Driver{"gvisor": &liveReviewDriver{te.rr}}
}

// waitBase waits until the review state of the sandbox id has a base record
// for p, and returns it.
func (te *testEnv) waitBase(id, p string) review.Base {
	te.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if b, ok := te.reviewRecords(id).Base[p]; ok {
			return b
		}
	}
	te.t.Fatalf("no base record of %s", p)
	return review.Base{}
}

// scanNow makes the review loop of the sandbox id scan, and waits for a scan
// that starts after the call.
func (te *testEnv) scanNow(id string) {
	te.t.Helper()
	te.mi.mu.Lock()
	rt := te.mi.byID[id].rt
	te.mi.mu.Unlock()
	from := time.Now()
	for deadline := from.Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		rt.hostEvent()
		if te.reviewRecords(id).ScannedAt.After(from) {
			return
		}
	}
	te.t.Fatal("no scan after a host event")
}

// oneChange returns the change of p in a diff of the sandbox.
func (te *testEnv) oneChange(name, p string) review.Change {
	te.t.Helper()
	d, err := te.m.Diff(bg, name, DiffOptions{})
	if err != nil {
		te.t.Fatal(err)
	}
	c := findChange(d, p)
	if c == nil {
		te.t.Fatalf("no change of %s: %v", p, changePaths(d))
	}
	return *c
}

func hexSum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// settleHost waits until the change time of a new host write is after each time
// before it, also with the slack of the base records.
func settleHost() { time.Sleep(80 * time.Millisecond) }

// The agent writes a file two times with a new file and a rename, and the
// host edits the file between the writes. The daemon saw the file in the
// upper layer before the host edit, so the change is in conflict, and an
// apply does not take the host edit back.
func TestReviewBaseConflict(t *testing.T) {
	for name, opt := range map[string]func(*testEnv, *Options){"guest": withReviewReader, "host": withLiveReader} {
		t.Run(name, func(t *testing.T) {
			te := newTestEnv(t, opt)
			sb, ws, u := reviewBox(te, "proj")
			u.file("a.txt", "hello\nagent\n")
			b := te.waitBase(sb.ID, "a.txt")
			if b.Changed || b.Digest != "sha256:"+hexSum("hello\n") || !b.Saved {
				t.Fatalf("the base record %+v", b)
			}
			settleHost()
			writeText(t, filepath.Join(ws, "a.txt"), "HOST\n")
			// The new upper entry has a later birth time than the host edit.
			u.fileAt("a.txt", "hello\nagent\nagain\n", time.Now().Add(time.Hour).UnixNano())
			if c := te.oneChange(sb.Name, "a.txt"); c.Conflict == "" {
				t.Errorf("no conflict: %+v", c)
			}
			res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{})
			if err != nil {
				t.Fatal(err)
			}
			if res.Conflicts != 1 || readText(t, filepath.Join(ws, "a.txt")) != "HOST\n" {
				t.Errorf("apply %+v", res)
			}
			// The saved content.
			dir := filepath.Join(te.paths.SandboxDataDir(sb.ID), reviewBaseDir)
			if got, err := te.mi.readBase(sb.ID, hexSum("hello\n")); err != nil || string(got) != "hello\n" {
				t.Errorf("the saved content %q, %v", got, err)
			}
			if _, err := te.mi.readBase(sb.ID, "../sandbox.json"); err == nil {
				t.Error("readBase read another file")
			}
			// Another file with its content, to see that the store keeps
			// only the used files.
			writeText(t, filepath.Join(dir, "left"), "x")
			u.set(func(u *fakeUpper) { delete(u.entries, "a.txt") })
			te.scanNow(sb.ID)
			te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
			te.mustOp(te.m.Start(bg, sb.Name))
			te.scanNow(sb.ID)
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
				t.Errorf("saved files that nobody uses: %v, %v", files, err)
			}
			if guest := len(te.drv.guest(sb.ID).ops(guestproto.OpReviewList)); (guest == 0) != (name == "host") {
				t.Errorf("%d lists of the guest agent", guest)
			}
		})
	}
}

// An apply, a host edit while the sandbox is stopped, a start, and a new
// edit of the agent: the sandbox saw the host edit, so there is no conflict.
func TestReviewNoConflictAfterStart(t *testing.T) {
	for name, opt := range map[string]func(*testEnv, *Options){"guest": withReviewReader, "host": withLiveReader} {
		t.Run(name, func(t *testing.T) {
			te := newTestEnv(t, opt)
			sb, ws, u := reviewBox(te, "proj")
			u.file("a.txt", "hello\nagent\n")
			u.file("b.txt", "agent b\n")
			te.waitBase(sb.ID, "b.txt")
			if res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"a.txt"}}); err != nil || res.Applied != 1 {
				t.Fatalf("apply %+v, %v", res, err)
			}
			te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
			settleHost()
			writeText(t, filepath.Join(ws, "a.txt"), "hello\nagent\nhost\n")
			writeText(t, filepath.Join(ws, "b.txt"), "host b\n")
			settleHost()
			te.mustOp(te.m.Start(bg, sb.Name))
			if u.has("a.txt") || !u.has("b.txt") {
				t.Fatalf("the upper layer after the prune: %+v", u.list())
			}
			// The agent writes before the first diff.
			u.file("a.txt", "hello\nagent\nhost\nagent2\n")
			if c := te.oneChange(sb.Name, "a.txt"); c.Conflict != "" {
				t.Errorf("a conflict after the start: %s", c.Conflict)
			}
			// The entry that the start did not prune keeps its base.
			if c := te.oneChange(sb.Name, "b.txt"); c.Conflict == "" {
				t.Error("no conflict of an entry that the start kept")
			}
			if res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"a.txt"}}); err != nil || res.Applied != 1 {
				t.Errorf("apply %+v, %v", res, err)
			}
		})
	}
}

// An old guest agent hashes the files for each list, and has no list of its
// start. The review calls still work, and a doubt gives a conflict.
func TestReviewBaseOldGuest(t *testing.T) {
	te := newTestEnv(t)
	sb, ws, u := reviewBox(te, "proj", oldReviewFeatures...)
	u.file("a.txt", "agent\n")
	if c := te.oneChange(sb.Name, "a.txt"); c.Conflict != "" {
		t.Errorf("a conflict with no host edit: %s", c.Conflict)
	}
	settleHost()
	writeText(t, filepath.Join(ws, "a.txt"), "HOST\n")
	if c := te.oneChange(sb.Name, "a.txt"); c.Conflict == "" {
		t.Error("no conflict")
	}
	if n := len(te.drv.guest(sb.ID).ops(guestproto.OpReviewBoot)); n != 0 {
		t.Errorf("%d calls of an operation that the guest agent does not know", n)
	}
	for _, r := range te.drv.guest(sb.ID).ops(guestproto.OpReviewList) {
		if r.NoHash {
			t.Error("a scan with no SHA-256 of an old guest agent")
		}
	}
	if st := te.reviewRecords(sb.ID); !st.Boot.IsZero() {
		t.Errorf("the start is still open: %v", st.Boot)
	}
}

// While no daemon runs, the sandbox writes a file and the host changes files.
// The next daemon cannot know the order for a file that the host changed
// after the last scan.
func TestReviewBaseDaemonRestart(t *testing.T) {
	te := newTestEnv(t, withReviewReader)
	sb, ws, u := reviewBox(te, "proj")
	writeText(t, filepath.Join(ws, "c.txt"), "c\n")
	u.file("c.txt", "agent\n")
	te.waitBase(sb.ID, "c.txt")
	settleHost()
	te.scanNow(sb.ID)
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	settleHost()
	u.file("a.txt", "agent\n")
	u.file("b.txt", "agent\n")
	writeText(t, filepath.Join(ws, "a.txt"), "HOST\n")
	writeText(t, filepath.Join(ws, "c.txt"), "HOST\n")
	te.open(te.options())
	d, err := te.m.Diff(bg, sb.Name, DiffOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for p, conflict := range map[string]bool{"a.txt": true, "b.txt": false, "c.txt": true} {
		if c := findChange(d, p); c == nil || (c.Conflict != "") != conflict {
			t.Errorf("%s: %+v, want a conflict: %v", p, c, conflict)
		}
	}
}

// A daemon that stops records the paths that the sandbox wrote after the last
// scan. A host edit before the next daemon is then a conflict with a base, so
// a merge can use it.
func TestReviewBaseLastScan(t *testing.T) {
	for name, opt := range map[string]func(*testEnv, *Options){"guest": withReviewReader, "host": withLiveReader} {
		t.Run(name, func(t *testing.T) {
			te := newTestEnv(t, opt)
			sb, ws, u := reviewBox(te, "proj")
			settleHost()
			te.scanNow(sb.ID)
			// No scan of an earlier event is open.
			time.Sleep(3 * reviewEventWait)
			u.file("a.txt", "agent\n")
			if err := te.m.Close(); err != nil {
				t.Fatal(err)
			}
			settleHost()
			writeText(t, filepath.Join(ws, "a.txt"), "HOST\n")
			te.open(te.options())
			if c := te.oneChange(sb.Name, "a.txt"); c.Conflict == "" {
				t.Error("no conflict")
			}
			if b := te.reviewRecords(sb.ID).Base["a.txt"]; b.Changed || b.Digest != "sha256:"+hexSum("hello\n") {
				t.Errorf("the record %+v, want the file before the host edit", b)
			}
		})
	}
}

// A diff does not wait for a long apply, and then does not keep its records.
func TestReviewRecordBusy(t *testing.T) {
	te := newTestEnv(t)
	sb, _, u := reviewBox(te, "proj")
	te.scanNow(sb.ID)
	te.mi.mu.Lock()
	e := te.mi.byID[sb.ID]
	te.mi.mu.Unlock()
	if err := lockReview(bg, e); err != nil {
		t.Fatal(err)
	}
	u.file("a.txt", "agent\n")
	if c := te.oneChange(sb.Name, "a.txt"); c.Conflict != "" || c.Kind != review.KindModified {
		t.Errorf("the change %+v", c)
	}
	if _, ok := te.reviewRecords(sb.ID).Base["a.txt"]; ok {
		t.Error("a diff changed the review state with no lock")
	}
	unlockReview(e)
	te.waitBase(sb.ID, "a.txt")
}

// The state file keeps the base records and the time of the last scan, and a
// bad record makes the file not valid.
func TestReviewBaseStateFile(t *testing.T) {
	te := newTestEnv(t)
	sb, _, u := reviewBox(te, "proj")
	u.file("a.txt", "agent\n")
	te.waitBase(sb.ID, "a.txt")
	te.scanNow(sb.ID)
	at := te.reviewRecords(sb.ID).ScannedAt
	te.mustOp(te.m.Stop(bg, sb.Name, 0))
	st, err := readReviewState(te.paths.SandboxDataDir(sb.ID))
	if err != nil {
		t.Fatal(err)
	}
	if st.ScannedAt.Before(at) || st.Base["a.txt"].Digest != "sha256:"+hexSum("hello\n") {
		t.Errorf("the state file %+v, want a scan at %v", st, at)
	}
	fi, err := os.Stat(filepath.Join(te.paths.SandboxDataDir(sb.ID), reviewBaseDir, hexSum("hello\n")))
	if err != nil || hostOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("the saved file: %v, %v", fi, err)
	}
	for _, bad := range []string{
		`{"version":1,"state":{"pending":0,"base":{"../a":{}}}}`,
		`{"version":1,"state":{"pending":0,"base":{"a":{"type":"x"}}}}`,
		`{"version":1,"state":{"pending":0,"base":{"a":{"digest":"x"}}}}`,
	} {
		if _, err := parseReviewState([]byte(bad)); err == nil || !strings.Contains(err.Error(), "base record") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	// A daemon with no base records wrote this file.
	if st, err := parseReviewState([]byte(`{"version":1,"state":{"pending":2,"applied":{"a":{"type":"file"}}}}`)); err != nil || st.Pending != 2 || !st.ScannedAt.IsZero() {
		t.Errorf("an old file: %+v, %v", st, err)
	}
}

// An apply with merge puts the changes of the host and of the agent together,
// also when another daemon runs than the one that saved the base. The next
// change of the agent merges with the merged file, and the next start gives the
// merged file to the sandbox.
func TestReviewMerge(t *testing.T) {
	te := newTestEnv(t, withReviewReader)
	sb, ws, u := reviewBox(te, "proj")
	host := filepath.Join(ws, "m.txt")
	writeText(t, host, "1\n2\n3\n4\n")
	te.scanNow(sb.ID)
	settleHost()
	u.file("m.txt", "1\n2\n3\nG\n")
	u.file("b.txt", "agent\n")
	te.waitBase(sb.ID, "m.txt")
	settleHost()
	writeText(t, host, "H\n2\n3\n4\n")
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	te.open(te.options())
	// The agent has the files open, so the sandbox keeps its versions.
	u.set(func(u *fakeUpper) { u.syncResult = guestproto.SyncBusy })

	res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{})
	if err != nil || res.Conflicts != 1 || res.Applied != 0 {
		t.Fatalf("apply %+v, %v", res, err)
	}
	res, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{Merge: true})
	if err != nil || res.Conflicts != 0 || res.Applied != 2 || readText(t, host) != "H\n2\n3\nG\n" {
		t.Fatalf("merge %+v, %v, file %q", res, err, readText(t, host))
	}
	if r := te.get(sb.Name).Review; r.Pending != 0 {
		t.Errorf("pending %d", r.Pending)
	}
	d, err := te.m.Diff(bg, sb.Name, DiffOptions{})
	if err != nil || len(d.Changes) != 0 {
		t.Errorf("changes after the merge %v, %v", changePaths(d), err)
	}
	// The agent goes on from its own version.
	u.file("m.txt", "1\n2\nG3\nG\n")
	if c := te.oneChange(sb.Name, "m.txt"); c.Conflict == "" {
		t.Error("the change after a merge is not in conflict")
	}
	if res, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{Merge: true}); err != nil || res.Applied != 1 || readText(t, host) != "H\n2\nG3\nG\n" {
		t.Errorf("second merge %+v, %v, file %q", res, err, readText(t, host))
	}
	dir := filepath.Join(te.paths.SandboxDataDir(sb.ID), reviewBaseDir)
	want := map[string]bool{hexSum("1\n2\nG3\nG\n"): true, hexSum("agent\n"): true}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !want[f.Name()] {
			t.Errorf("a saved file that nobody uses: %s", f.Name())
		}
		delete(want, f.Name())
	}
	if len(want) != 0 {
		t.Errorf("the store does not have %v", want)
	}
	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	te.mustOp(te.m.Start(bg, sb.Name))
	if u.has("m.txt") {
		t.Error("the start did not remove the sandbox version")
	}
}
