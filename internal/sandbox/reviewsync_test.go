package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// waitUpper waits until the sandbox has the content want in the file p. An
// empty want is a file that is gone.
func waitUpper(t *testing.T, u *fakeUpper, p, want string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if want == "" && !u.has(p) || want != "" && u.has(p) && u.text(p) == want {
			return
		}
	}
	t.Fatalf("the sandbox has %q in %s, want %q", u.text(p), p, want)
}

// After an apply, a running sandbox gets the later host versions of the files,
// and the result of a merge. Its next change has no conflict with them.
func TestReviewHostVersions(t *testing.T) {
	for name, opt := range map[string]func(*testEnv, *Options){"guest": withReviewReader, "host": withLiveReader} {
		t.Run(name, func(t *testing.T) {
			te := newTestEnv(t, opt)
			sb, ws, u := reviewBox(te, "proj")
			u.file("a.txt", "agent\n")
			u.file("b.txt", "agent b\n")
			u.file("new.txt", "new\n")
			te.waitBase(sb.ID, "new.txt")
			if res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{}); err != nil || res.Applied != 3 {
				t.Fatalf("apply %+v, %v", res, err)
			}
			settleHost()
			writeText(t, filepath.Join(ws, "a.txt"), "agent\nhost\n")
			if err := os.Remove(filepath.Join(ws, "new.txt")); err != nil {
				t.Fatal(err)
			}
			te.scanNow(sb.ID)
			waitUpper(t, u, "a.txt", "agent\nhost\n")
			waitUpper(t, u, "new.txt", "")
			te.scanNow(sb.ID)
			d, err := te.m.Diff(bg, sb.Name, DiffOptions{})
			if err != nil || len(d.Changes) != 0 {
				t.Errorf("changes after the host versions %v, %v", changePaths(d), err)
			}
			st := te.reviewRecords(sb.ID)
			if _, ok := st.Applied["new.txt"]; ok || st.Applied["a.txt"].Guest != "sha256:"+hexSum("agent\nhost\n") {
				t.Errorf("the records %+v", st.Applied)
			}
			// The sandbox goes on from the host version.
			u.file("a.txt", "agent\nhost\nagent\n")
			if c := te.oneChange(sb.Name, "a.txt"); c.Conflict != "" {
				t.Errorf("a conflict: %q", c.Conflict)
			}
			// The host edits the file again. The sandbox has a change now, so
			// the daemon does not touch it.
			settleHost()
			writeText(t, filepath.Join(ws, "a.txt"), "HOST\nhost\n")
			te.scanNow(sb.ID)
			te.scanNow(sb.ID)
			waitUpper(t, u, "a.txt", "agent\nhost\nagent\n")
			if c := te.oneChange(sb.Name, "a.txt"); c.Conflict == "" {
				t.Error("no conflict after a host change")
			}
			var tries int
			u.set(func(u *fakeUpper) {
				for _, it := range u.synced {
					if it.Path == "a.txt" && it.SHA256 == hexSum("HOST\nhost\n") {
						tries++
					}
				}
			})
			if tries != 1 {
				t.Errorf("the daemon sent the version %d times to a sandbox that has a change", tries)
			}
			res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{Merge: true})
			if err != nil || res.Conflicts != 0 || readText(t, filepath.Join(ws, "a.txt")) != "HOST\nhost\nagent\n" {
				t.Fatalf("merge %+v, %v", res, err)
			}
			// The apply starts a scan at once.
			waitUpper(t, u, "a.txt", "HOST\nhost\nagent\n")
			te.scanNow(sb.ID)
			te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
			te.mustOp(te.m.Start(bg, sb.Name))
			if u.has("a.txt") || u.has("b.txt") {
				t.Errorf("the start did not remove the applied files: %+v", u.list())
			}
		})
	}
}

// Directly after an apply with a merge, the sandbox still has its own version of
// the file, and the reviewLoop writes the result into the sandbox at the same
// time as a diff reads it. The diff shows the result, and no error and no stale
// change.
func TestReviewDiffAfterMerge(t *testing.T) {
	for name, opt := range map[string]func(*testEnv, *Options){"guest": withReviewReader, "host": withLiveReader} {
		t.Run(name, func(t *testing.T) {
			te := newTestEnv(t, opt)
			sb, ws, u := reviewBox(te, "proj")
			file := filepath.Join(ws, "a.txt")
			writeText(t, file, "1\n2\n3\n")
			settleHost()
			te.scanNow(sb.ID)
			for i := range 4 {
				agent, host := readText(t, file)+fmt.Sprintf("agent %d\n", i), fmt.Sprintf("host %d\n", i)+readText(t, file)
				u.file("a.txt", agent)
				te.scanNow(sb.ID)
				settleHost()
				writeText(t, file, host)
				if res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{Merge: true}); err != nil || res.Applied != 1 || res.Conflicts != 0 {
					t.Fatalf("apply %d: %+v, %v", i, res, err)
				}
				switch i % 2 {
				case 0:
					for _, o := range []DiffOptions{{Stat: true}, {}} {
						if d, err := te.m.Diff(bg, sb.Name, o); err != nil {
							t.Fatalf("diff %d with %+v after the apply: %v", i, o, err)
						} else if len(d.Changes) != 0 {
							t.Fatalf("diff %d with %+v after the apply: %v", i, o, changePaths(d))
						}
					}
				case 1:
					if p := readPatch(t, te, sb.Name, PatchOptions{}); p != "" {
						t.Fatalf("patch %d after the apply: %q", i, p)
					}
				}
				if want := readText(t, file); u.text("a.txt") != want {
					t.Fatalf("the sandbox has %q, want %q", u.text("a.txt"), want)
				}
			}
			// The merge is no edit of the user.
			u.file("a.txt", readText(t, file)+"last\n")
			if c := te.oneChange(sb.Name, "a.txt"); c.Conflict != "" || len(c.Notes) != 0 {
				t.Errorf("the next change: %+v", c)
			}
		})
	}
}

// The sandbox changes a file between the list and the read of the file. The diff
// and the patch try again.
func TestReviewDiffFileChanges(t *testing.T) {
	te := newTestEnv(t)
	sb, _, u := reviewBox(te, "proj")
	u.file("a.txt", "one\n")
	te.waitBase(sb.ID, "a.txt")
	change := func(times int) {
		u.set(func(u *fakeUpper) {
			u.onGet = func(u *fakeUpper) {
				if times--; times >= 0 {
					u.data["a.txt"] = fmt.Appendf(nil, "%d\n", times)
					e := u.entries["a.txt"]
					e.SHA256, e.Size = hexSum(string(u.data["a.txt"])), int64(len(u.data["a.txt"]))
					u.entries["a.txt"] = e
				}
			}
		})
	}
	change(1)
	if d, err := te.m.Diff(bg, sb.Name, DiffOptions{Stat: true}); err != nil || len(d.Changes) != 1 || d.Changes[0].LinesAdded != 1 {
		t.Errorf("a diff while the file changes one time: %+v, %v", d, err)
	}
	change(1)
	if p := readPatch(t, te, sb.Name, PatchOptions{}); !strings.Contains(p, "+0") {
		t.Errorf("a patch while the file changes one time: %q", p)
	}
	change(100)
	if _, err := te.m.Diff(bg, sb.Name, DiffOptions{Stat: true}); err == nil || !strings.Contains(err.Error(), "the sandbox changed the file") {
		t.Errorf("a diff while the file changes all the time: %v", err)
	}
	if _, err := te.m.Patch(bg, sb.Name, PatchOptions{}); err == nil || !strings.Contains(err.Error(), "the sandbox changed the file") {
		t.Errorf("a patch while the file changes all the time: %v", err)
	}
}

// An older guest agent does not get host versions, and a file that a program
// has open for writing waits.
func TestReviewHostVersionsNotNow(t *testing.T) {
	te := newTestEnv(t, withReviewReader)
	sb, ws, u := reviewBox(te, "old", guestproto.FeaturePortForward, guestproto.FeatureReview, guestproto.FeatureReviewScan)
	u.file("a.txt", "agent\n")
	te.waitBase(sb.ID, "a.txt")
	if _, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{}); err != nil {
		t.Fatal(err)
	}
	writeText(t, filepath.Join(ws, "a.txt"), "host\n")
	te.scanNow(sb.ID)
	te.scanNow(sb.ID)
	if n := len(te.drv.guest(sb.ID).ops(guestproto.OpReviewSync)); n != 0 || u.text("a.txt") != "agent\n" {
		t.Errorf("%d calls of an operation that the guest agent does not know", n)
	}

	sb, ws, u = reviewBox(te, "busy")
	u.set(func(u *fakeUpper) { u.syncResult = guestproto.SyncBusy })
	u.file("a.txt", "agent\n")
	te.waitBase(sb.ID, "a.txt")
	if _, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{}); err != nil {
		t.Fatal(err)
	}
	writeText(t, filepath.Join(ws, "a.txt"), "host\n")
	for range 4 {
		te.scanNow(sb.ID)
	}
	n := 0
	u.set(func(u *fakeUpper) { n = len(u.synced) })
	if n != 1 || u.text("a.txt") != "agent\n" {
		t.Errorf("%d tries for a file that a program writes, want 1", n)
	}
	// The conflict check still has the base of the apply.
	if c := te.oneChange(sb.Name, "a.txt"); c.Conflict == "" {
		t.Errorf("no conflict: %+v", c)
	}
}

// The time between two scans follows the work of a scan, and not the wait for a
// long apply.
func TestReviewScanTook(t *testing.T) {
	te := newTestEnv(t, withLiveReader)
	sb, _, u := reviewBox(te, "proj")
	u.file("a.txt", "agent\n")
	te.waitBase(sb.ID, "a.txt")
	te.mi.mu.Lock()
	e := te.mi.byID[sb.ID]
	rt := e.rt
	te.mi.mu.Unlock()
	if err := lockReview(bg, e); err != nil {
		t.Fatal(err)
	}
	// The clock of Windows can stand still for 16 ms, so the scan itself takes
	// longer.
	const hold, scan = 2 * time.Second, 100 * time.Millisecond
	u.set(func(u *fakeUpper) { u.scanTime = scan })
	time.AfterFunc(hold, func() { unlockReview(e) })
	from := time.Now()
	res, err := rt.reviewScan(bg, false)
	if err != nil {
		t.Fatal(err)
	}
	if all := time.Since(from); all < hold || res.took < scan/2 || res.took >= hold {
		t.Errorf("a scan of %v tells that it took %v", all, res.took)
	}
}

// Many host versions go in batches, and each one gets its answer.
func TestReviewHostVersionsBatches(t *testing.T) {
	te := newTestEnv(t, withLiveReader)
	sb, ws, u := reviewBox(te, "proj")
	const files = 2*guestproto.MaxReviewSyncBatch + 3
	name := func(i int) string { return fmt.Sprintf("n%03d", i) }
	for i := range files {
		u.file(name(i), "agent\n")
	}
	te.waitBase(sb.ID, name(files-1))
	if res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{}); err != nil || res.Applied != files {
		t.Fatalf("apply %+v, %v", res, err)
	}
	// The host changes the files in one step: the scans do not run.
	te.mi.mu.Lock()
	e := te.mi.byID[sb.ID]
	te.mi.mu.Unlock()
	if err := lockReview(bg, e); err != nil {
		t.Fatal(err)
	}
	for i := range files {
		writeText(t, filepath.Join(ws, name(i)), fmt.Sprintf("host %d\n", i))
	}
	unlockReview(e)
	te.scanNow(sb.ID)
	for i := range files {
		waitUpper(t, u, name(i), fmt.Sprintf("host %d\n", i))
	}
	u.set(func(u *fakeUpper) {
		if want := []int{guestproto.MaxReviewSyncBatch, guestproto.MaxReviewSyncBatch, 3}; !slices.Equal(u.batches, want) {
			t.Errorf("the batches have %v files, want %v", u.batches, want)
		}
	})
}

func TestSyncBatch(t *testing.T) {
	list := func(sizes ...int64) (out []review.HostVersion) {
		for _, n := range sizes {
			out = append(out, review.HostVersion{Item: guestproto.ReviewSync{Size: n}})
		}
		return out
	}
	const most = guestproto.MaxReviewSyncBytes
	for _, c := range []struct {
		list []review.HostVersion
		want int
	}{
		{list(1), 1},
		{list(most, most), 2},
		{list(most, most, 1), 2},
		{list(most, 1, most), 2},
		{list(make([]int64, guestproto.MaxReviewSyncBatch)...), guestproto.MaxReviewSyncBatch},
		{list(make([]int64, guestproto.MaxReviewSyncBatch+1)...), guestproto.MaxReviewSyncBatch},
	} {
		if got := syncBatch(c.list); got != c.want {
			t.Errorf("%d versions: a batch of %d, want %d", len(c.list), got, c.want)
		}
	}
}

func TestHostSyncRest(t *testing.T) {
	var h hostSync
	h.rest(hostSyncSlow)
	if !h.next.IsZero() {
		t.Errorf("a wait after a fast round: %v", h.next)
	}
	h.rest(3 * time.Second)
	if d := time.Until(h.next); d < 10*time.Second || d > 12*time.Second {
		t.Errorf("the wait after a round of 3 s is %v", d)
	}
}

func TestHostSyncKnown(t *testing.T) {
	var h hostSync
	var k review.HostKey
	if h.known("a", k) {
		t.Error("an empty record knows a path")
	}
	h.note("a", k, 0)
	h.note("b", k, time.Hour)
	h.note("c", k, time.Nanosecond)
	time.Sleep(time.Millisecond)
	waittest.Later(t)
	if !h.known("a", k) || !h.known("b", k) || h.known("c", k) || h.known("d", k) {
		t.Errorf("the records %+v", h.seen)
	}
}
