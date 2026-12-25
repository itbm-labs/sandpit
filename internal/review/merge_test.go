package review

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// load is the LoadFunc of the store.
func (s saves) load(sum string) ([]byte, bool) {
	d, ok := s[sum]
	return []byte(d), ok
}

// apply runs Compare and Apply on the state of w.
func (w *watch) apply(u *upper, req ApplyRequest) *ApplyResult {
	w.t.Helper()
	d := compare(w.t, w.h, u, CompareOptions{State: w.st})
	res, err := Apply(context.Background(), d, w.h.root, &fetcher{u: u}, req, ApplyOptions{
		State: w.st, Save: w.saves.save, Load: w.saves.load, Now: time.Now,
	})
	if err != nil {
		w.t.Fatalf("Apply: %v", err)
	}
	checkCounts(w.t, res)
	for p, b := range w.st.Base {
		if err := CheckBase(b); err != nil {
			w.t.Errorf("the record of %s: %v", p, err)
		}
	}
	return res
}

// TestApplyMerge follows a file that the host and the sandbox change many
// times.
func TestApplyMerge(t *testing.T) {
	h := newHost(t).file("m.txt", "1\n2\n3\n4\n5\n", 0o644).file("other", "o\n", 0o644)
	w := newWatch(t, h)
	u := newUpper().file("m.txt", "1\n2\n3\n4\nG\n", 0o644).file("other", "O\n", 0o644)
	w.scan(u)
	h.file("m.txt", "H\n2\n3\n4\n5\n", 0o600)

	// Without merge, the conflict stops the apply.
	res := w.apply(u, ApplyRequest{})
	checkItems(t, res, map[string]string{"m.txt": "write conflict", "other": "write skipped"})
	// A dry run tells the merge, and writes nothing.
	before := w.st.Rev()
	res = w.apply(u, ApplyRequest{Merge: true, DryRun: true})
	checkItems(t, res, map[string]string{"m.txt": "merge planned", "other": "write planned"})
	if h.read("m.txt") != "H\n2\n3\n4\n5\n" || w.st.Rev() != before {
		t.Error("the dry run changed the host or the state")
	}
	res = w.apply(u, ApplyRequest{Merge: true})
	checkItems(t, res, map[string]string{"m.txt": "merge applied", "other": "write applied"})
	if it := itemOf(t, res, "m.txt"); it.Reason != reasonMerged || it.MergeConflicts != 0 {
		t.Errorf("item %+v", it)
	}
	if got := h.read("m.txt"); got != "H\n2\n3\n4\nG\n" {
		t.Errorf("the merged file %q", got)
	}
	if fi, err := os.Stat(filepath.Join(h.dir, "m.txt")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the mode of the merged file: %v, %v", fi.Mode(), err)
	}
	b := w.st.Base["m.txt"]
	if b.Digest != "sha256:"+sha("H\n2\n3\n4\nG\n") || b.Guest != "sha256:"+sha("1\n2\n3\n4\nG\n") || !b.GuestSaved || w.saves[sha("1\n2\n3\n4\nG\n")] == "" {
		t.Errorf("the record %+v", b)
	}

	// The sandbox file is not the host file, but it has nothing new.
	w.scan(u)
	w.want("after the merge", u, map[string]string{})
	// The next start removes the sandbox file, and then the sandbox sees the
	// merged file.
	if l := w.st.PruneList(); len(l) != 2 || l[0].Path != "m.txt" || l[0].SHA256 != sha("1\n2\n3\n4\nG\n") {
		t.Errorf("the prune list %+v", l)
	}

	// A new change of the sandbox starts from its own file, so it is in
	// conflict, also when the host does not change.
	u2 := newUpper().file("m.txt", "1\n2\nG3\n4\nG\n", 0o644)
	w.want("the next change of the sandbox", u2, map[string]string{"m.txt": conflictMerged})
	res = w.apply(u2, ApplyRequest{Merge: true})
	checkItems(t, res, map[string]string{"m.txt": "merge applied"})
	if got := h.read("m.txt"); got != "H\n2\nG3\n4\nG\n" {
		t.Errorf("the second merge %q", got)
	}
	if b := w.st.Base["m.txt"]; b.Guest != "sha256:"+sha("1\n2\nG3\n4\nG\n") {
		t.Errorf("the record %+v", b)
	}

	// The host changes the merged file.
	h.file("m.txt", "H\n2\nG3\n4\nG\nend\n", 0o600)
	w.want("a host change after the merge", u2, map[string]string{"m.txt": conflictAfterApply})
	res = w.apply(u2, ApplyRequest{Merge: true})
	if it := itemOf(t, res, "m.txt"); it.Status != StatusApplied || it.Reason != reasonMergedSame || h.read("m.txt") != "H\n2\nG3\n4\nG\nend\n" {
		t.Errorf("item %+v, file %q", it, h.read("m.txt"))
	}
	w.want("after the merge with nothing new", u2, map[string]string{})

	// The sandbox gets the host file, for example after a start.
	u3 := newUpper().file("m.txt", "H\n2\nG3\n4\nG\nend\n", 0o600)
	d := compare(t, h, u3, CompareOptions{State: w.st})
	w.st.Observe(d, time.Now())
	if b := w.st.Base["m.txt"]; b.Guest != "" || b.GuestSaved || b.GuestSize != 0 {
		t.Errorf("the record after both have one version %+v", b)
	}
}

func TestApplyMergeConflicts(t *testing.T) {
	old := "1\n2\n3\n4\n5\n"
	h := newHost(t).file("lines", old, 0o644).file("bin", "a\x00", 0o644).file("gone", old, 0o644).file("del", old, 0o644).
		file("large", strings.Repeat("x\n", int(MaxMergeBytes)/2)+"y\n", 0o644).file("nobase", old, 0o644).file("ok", old, 0o644)
	w := newWatch(t, h)
	u := newUpper().file("lines", "1\n2\nG\n4\n5\n", 0o644).file("bin", "g\x00", 0o644).file("gone", "g\n", 0o644).whiteout("del").
		file("large", "g\n", 0o644).file("nobase", "1\n2\n3\n4\nG\n", 0o644).file("new", "same\ng\n", 0o644).link("link", "ok").file("ok", old+"G\n", 0o644)
	w.scan(u)
	h.file("lines", "1\n2\nH\n4\n5\n", 0o644).file("bin", "h\x00", 0o644).file("del", "h\n", 0o644).
		file("large", "h\n"+strings.Repeat("x\n", int(MaxMergeBytes)/2), 0o644).file("nobase", "H\n2\n3\n4\n5\n", 0o644).
		file("new", "same\nh\n", 0o644).file("link", "h\n", 0o644).file("ok", "H\n"+old, 0o644)
	if err := os.Remove(filepath.Join(h.dir, "gone")); err != nil {
		t.Fatal(err)
	}
	b := w.st.Base["nobase"]
	b.Saved = false
	w.st.Base["nobase"] = b

	res := w.apply(u, ApplyRequest{Merge: true})
	checkItems(t, res, map[string]string{
		"lines": "write conflict", "bin": "write conflict", "gone": "write conflict", "del": "delete conflict", "large": "write conflict",
		"nobase": "write conflict", "new": "write conflict", "link": "symlink conflict", "ok": "merge skipped",
	})
	for p, want := range map[string]string{
		"lines": "the host and the sandbox changed the same lines (1 conflict)", "bin": noMergeBinary, "gone": noMergeFile, "del": noMergeFile,
		"large": noMergeLarge, "nobase": noMergeBase, "new": noMergeBase, "link": noMergeFile,
	} {
		if it := itemOf(t, res, p); !strings.HasSuffix(it.Reason, noMerge+want) || it.MergeConflicts != 0 {
			t.Errorf("%s: %+v, want the reason %q", p, it, want)
		}
	}
	if h.read("ok") != "H\n"+old {
		t.Error("the apply wrote a file")
	}

	// With markers, only the files that are no text files stay in conflict.
	// The others are skipped with them, or applied without them.
	res = w.apply(u, ApplyRequest{Merge: true, ConflictMarkers: true, SkipConflicts: true})
	checkItems(t, res, map[string]string{
		"lines": "merge applied", "bin": "write conflict", "gone": "write conflict", "del": "delete conflict", "large": "write conflict",
		"nobase": "merge applied", "new": "merge applied", "link": "symlink conflict", "ok": "merge applied",
	})
	for p, want := range map[string]string{
		"lines":  "1\n2\n<<<<<<< host\nH\n=======\nG\n>>>>>>> sandbox\n4\n5\n",
		"nobase": "<<<<<<< host\nH\n2\n3\n4\n5\n=======\n1\n2\n3\n4\nG\n>>>>>>> sandbox\n",
		"new":    "same\n<<<<<<< host\nh\n=======\ng\n>>>>>>> sandbox\n",
		"ok":     "H\n" + old + "G\n",
		"bin":    "h\x00",
	} {
		if got := h.read(p); got != want {
			t.Errorf("%s: %q, want %q", p, got, want)
		}
	}
	if it := itemOf(t, res, "lines"); it.MergeConflicts != 1 || it.Reason != "the file has 1 conflict with conflict markers; correct the file on the host" {
		t.Errorf("item %+v", it)
	}
	// The user corrects a file. The sandbox has nothing new, but the host
	// file is not the merged file any more.
	h.file("lines", "1\n2\nHG\n4\n5\n", 0o644)
	res = w.apply(u, ApplyRequest{Paths: []string{"lines"}, Merge: true})
	if it := itemOf(t, res, "lines"); it.Reason != reasonMergedSame || h.read("lines") != "1\n2\nHG\n4\n5\n" {
		t.Errorf("item %+v, file %q", it, h.read("lines"))
	}
}

// The mode of the merged file has the mode changes of both sides.
func TestMergeMode(t *testing.T) {
	for _, tc := range []struct{ base, host, guest, want os.FileMode }{
		{0o644, 0o644, 0o755, 0o755},
		{0o644, 0o600, 0o644, 0o600},
		{0o644, 0o600, 0o755, 0o711},
		{0o755, 0o644, 0o700, 0o600},
	} {
		if got := mergeMode(tc.base, tc.host, tc.guest); got != tc.want {
			t.Errorf("mergeMode(%o, %o, %o) = %o, want %o", tc.base, tc.host, tc.guest, got, tc.want)
		}
	}
	h := newHost(t).file("run.sh", "1\n2\n3\n", 0o644)
	w := newWatch(t, h)
	u := newUpper().file("run.sh", "1\n2\nG\n", 0o755)
	w.scan(u)
	h.file("run.sh", "H\n2\n3\n", 0o640)
	w.apply(u, ApplyRequest{Merge: true})
	fi, err := os.Stat(filepath.Join(h.dir, "run.sh"))
	if err != nil || fi.Mode().Perm() != 0o751 || h.read("run.sh") != "H\n2\nG\n" {
		t.Errorf("mode %v, %v, file %q", fi.Mode(), err, h.read("run.sh"))
	}
	w.want("after the merge", u, map[string]string{})
	// Only a new mode of the sandbox.
	u = newUpper().file("run.sh", "1\n2\nG\n", 0o644)
	w.want("a mode change", u, map[string]string{"run.sh": conflictMerged})
	w.apply(u, ApplyRequest{Merge: true})
	if fi, err := os.Stat(filepath.Join(h.dir, "run.sh")); err != nil || fi.Mode().Perm() != 0o640 || h.read("run.sh") != "H\n2\nG\n" {
		t.Errorf("mode %v, %v, file %q", fi.Mode(), err, h.read("run.sh"))
	}
}

// SkipConflicts leaves out only the changes in conflict and what needs them.
func TestApplySkipConflicts(t *testing.T) {
	h := newHost(t).file("a", "1\n", 0o644).file("b", "1\n", 0o644).file("dir/keep", "1\n", 0o644).file("dir/sub/x", "1\n", 0o644).
		file("dir2/y", "1\n", 0o644).file("made", "1\n", 0o644)
	w := newWatch(t, h)
	u := newUpper().file("a", "g\n", 0o644).file("b", "g\n", 0o644).whiteout("dir").whiteout("dir2").
		dir("made", 0o755).file("made/f", "g\n", 0o644)
	w.scan(u)
	h.file("a", "h\n", 0o644).file("dir/sub/x", "h\n", 0o644).file("made", "h\n", 0o644)
	want := map[string]string{
		"a": "write conflict", "b": "write applied",
		"dir": "delete skipped", "dir/keep": "delete applied", "dir/sub": "delete skipped", "dir/sub/x": "delete conflict",
		"dir2": "delete applied", "dir2/y": "delete applied", "made": "mkdir conflict", "made/f": "write skipped",
	}
	res := w.apply(u, ApplyRequest{SkipConflicts: true, DryRun: true})
	dry := map[string]string{}
	for p, s := range want {
		dry[p] = strings.Replace(s, "applied", "planned", 1)
	}
	checkItems(t, res, dry)
	res = w.apply(u, ApplyRequest{SkipConflicts: true})
	checkItems(t, res, want)
	if res.Conflicts != 3 || res.Refused != 0 || h.read("a") != "h\n" || h.read("b") != "g\n" || h.read("dir/sub/x") != "h\n" || h.read("made") != "h\n" {
		t.Errorf("result %+v", res)
	}
	for _, p := range []string{"dir/sub", "dir"} {
		if it := itemOf(t, res, p); !strings.Contains(it.Reason, "the folder keeps \"dir/sub") {
			t.Errorf("%s: %q", p, it.Reason)
		}
	}
	if it := itemOf(t, res, "made/f"); it.Reason != "the change of the parent folder \"made\" is in conflict" {
		t.Errorf("made/f: %q", it.Reason)
	}
	if _, err := os.Lstat(filepath.Join(h.dir, "dir2")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dir2: %v", err)
	}
}

// The host or the sandbox changes a file during the merge.
func TestApplyMergeRaces(t *testing.T) {
	start := func(t *testing.T) (*host, *watch, *upper) {
		h := newHost(t).file("f", "1\n2\n3\n", 0o644).file("g", "1\n2\n3\n", 0o644)
		w := newWatch(t, h)
		u := newUpper().file("f", "1\n2\nG\n", 0o644).file("g", "1\n2\nG\n", 0o644)
		w.scan(u)
		h.file("f", "H\n2\n3\n", 0o644).file("g", "H\n2\n3\n", 0o644)
		return h, w, u
	}
	run := func(t *testing.T, h *host, w *watch, u *upper, ft *fetcher, req ApplyRequest) *ApplyResult {
		t.Helper()
		res, err := Apply(context.Background(), compare(t, h, u, CompareOptions{State: w.st}), h.root, ft, req,
			ApplyOptions{State: w.st, Save: w.saves.save, Load: w.saves.load})
		if err != nil {
			t.Fatal(err)
		}
		checkCounts(t, res)
		return res
	}
	t.Run("the sandbox", func(t *testing.T) {
		h, w, u := start(t)
		ft := &fetcher{u: u, change: func(p, data string) string {
			if p == "f" {
				return "1\n2\nX\n"
			}
			return data
		}}
		res := run(t, h, w, u, ft, ApplyRequest{Merge: true, SkipConflicts: true})
		checkItems(t, res, map[string]string{"f": "write conflict", "g": "merge applied"})
		if it := itemOf(t, res, "f"); it.Reason != conflictGuestDuring || h.read("f") != "H\n2\n3\n" || h.read("g") != "H\n2\nG\n" {
			t.Errorf("item %+v, f %q, g %q", it, h.read("f"), h.read("g"))
		}
	})
	t.Run("the host before the merge", func(t *testing.T) {
		h, w, u := start(t)
		ft := &fetcher{u: u, change: func(p, data string) string {
			h.file("f", "X\n2\n3\n", 0o644)
			return data
		}}
		res := run(t, h, w, u, ft, ApplyRequest{Merge: true})
		checkItems(t, res, map[string]string{"f": "write conflict", "g": "merge skipped"})
		if it := itemOf(t, res, "f"); it.Reason != conflictDuring || h.read("f") != "X\n2\n3\n" {
			t.Errorf("item %+v, f %q", it, h.read("f"))
		}
	})
	t.Run("the host after the merge", func(t *testing.T) {
		h, w, u := start(t)
		save := func(sum string, data []byte) bool {
			// The apply writes f, and saves its sandbox file. Then the host
			// changes g.
			h.file("g", "X\n2\n3\n", 0o644)
			return w.saves.save(sum, data)
		}
		res, err := Apply(context.Background(), compare(t, h, u, CompareOptions{State: w.st}), h.root, &fetcher{u: u}, ApplyRequest{Merge: true},
			ApplyOptions{State: w.st, Save: save, Load: w.saves.load})
		if err != nil {
			t.Fatal(err)
		}
		checkItems(t, res, map[string]string{"f": "merge applied", "g": "merge conflict"})
		if h.read("g") != "X\n2\n3\n" || w.st.Base["g"].Guest != "" {
			t.Errorf("g %q, record %+v", h.read("g"), w.st.Base["g"])
		}
	})
}

// A merge has a base of the state file, and a wrong base gives no merge.
func TestMergeBase(t *testing.T) {
	h := newHost(t).file("f", "1\n2\n3\n", 0o644)
	w := newWatch(t, h)
	u := newUpper().file("f", "1\n2\nG\n", 0o644)
	w.scan(u)
	h.file("f", "H\n2\n3\n", 0o644)
	b, err := json.Marshal(w.st)
	if err != nil {
		t.Fatal(err)
	}
	st := &State{}
	if err := json.Unmarshal(b, st); err != nil {
		t.Fatal(err)
	}
	w.st = st
	sum := sha("1\n2\n3\n")
	w.saves[sum] = "other"
	res := w.apply(u, ApplyRequest{Merge: true})
	if it := itemOf(t, res, "f"); it.Status != StatusConflict || !strings.HasSuffix(it.Reason, noMergeBase) {
		t.Errorf("a base with wrong content: %+v", it)
	}
	w.saves[sum] = "1\n2\n3\n"
	if res = w.apply(u, ApplyRequest{Merge: true}); res.Applied != 1 {
		t.Errorf("result %+v", res)
	}
	// The record of the merge survives the state file too.
	if b, err = json.Marshal(w.st); err != nil {
		t.Fatal(err)
	}
	st = &State{}
	if err := json.Unmarshal(b, st); err != nil || !reflect.DeepEqual(st.Base, w.st.Base) {
		t.Errorf("records %+v, want %+v, %v", st.Base, w.st.Base, err)
	}
	want := []string{sha("1\n2\nG\n")}
	got := st.Contents()
	if len(got) != 1 || !got[want[0]] {
		t.Errorf("contents %v, want %v", got, want)
	}
}

func TestApplyConflictOptions(t *testing.T) {
	for _, tc := range []struct {
		req ApplyRequest
		ok  bool
	}{
		{ApplyRequest{Merge: true}, true},
		{ApplyRequest{Merge: true, ConflictMarkers: true, SkipConflicts: true}, true},
		{ApplyRequest{SkipConflicts: true}, true},
		{ApplyRequest{ConflictMarkers: true}, false},
		{ApplyRequest{Merge: true, Overwrite: true}, false},
		{ApplyRequest{SkipConflicts: true, Overwrite: true}, false},
		{ApplyRequest{Merge: true, Discard: true}, false},
		{ApplyRequest{SkipConflicts: true, Discard: true}, false},
	} {
		if err := CheckApplyRequest(tc.req); (err == nil) != tc.ok || err != nil && !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%+v: %v", tc.req, err)
		}
	}
}

func TestMergeTooMuch(t *testing.T) {
	c := func(old, new int64) *item {
		return &item{path: "f", status: StatusConflict, reason: "r", c: &Change{Path: "f",
			Old: &Side{Type: TypeFile, Size: old}, New: &Side{Type: TypeFile, Size: new}, OldDigest: "sha256:x", NewDigest: "sha256:y"}}
	}
	a := &applier{}
	for range maxMergeTotal / MaxMergeBytes {
		a.items = append(a.items, c(MaxMergeBytes, MaxMergeBytes))
	}
	a.items = slices.Clone(a.items)
	h := newHost(t)
	a.ctx, a.root, a.h = context.Background(), h.root, newHostFS(context.Background(), h.root)
	a.f = &fetcher{u: newUpper()}
	for _, it := range a.items {
		it.c.entry = &newUpper().file("f", "x", 0o644).entries[0]
	}
	_ = a.merge()
	n := 0
	for _, it := range a.items {
		if strings.HasSuffix(it.reason, noMergeTotal) {
			n++
		}
	}
	if want := len(a.items) - int(maxMergeTotal/(3*MaxMergeBytes)); n != want {
		t.Errorf("%d items have too much data, want %d", n, want)
	}
}
