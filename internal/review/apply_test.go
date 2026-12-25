package review

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// applyNow is the time of the records of the apply tests.
var applyNow = time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC)

// past is a Since value before each host change of a test, so that the
// conflict check finds a conflict.
var past = time.Now().Add(-time.Hour).UnixNano()

// setSince sets the Since value of the upper entry p.
func (u *upper) setSince(p string, since int64) *upper {
	for i := range u.entries {
		if u.entries[i].Path == p {
			u.entries[i].Since = since
		}
	}
	return u
}

// applyOpts gives the options of a test apply.
func applyOpts(st *State) ApplyOptions {
	return ApplyOptions{State: st, Now: func() time.Time { return applyNow }}
}

// runApply runs Compare and Apply. It fails the test on an error.
func runApply(t *testing.T, h *host, u *upper, req ApplyRequest, st *State) (*ApplyResult, *Diff) {
	t.Helper()
	d := compare(t, h, u, CompareOptions{State: st, Git: true, Fetch: &fetcher{u: u}})
	res, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, req, applyOpts(st))
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	checkCounts(t, res)
	return res, d
}

// checkCounts checks the counts of a result against its items.
func checkCounts(t testing.TB, res *ApplyResult) {
	t.Helper()
	var applied, refused, conflicts int
	for _, it := range res.Items {
		switch it.Status {
		case StatusApplied:
			applied++
		case StatusPlanned:
			if !res.DryRun {
				t.Errorf("%s: status planned in a real apply", it.Path)
			}
			applied++
		case StatusRefused:
			refused++
		case StatusConflict:
			conflicts++
		case StatusSkipped:
		default:
			t.Errorf("%s: status %q", it.Path, it.Status)
		}
	}
	if res.Applied != applied || res.Refused != refused || res.Conflicts != conflicts {
		t.Errorf("counts %d/%d/%d, items give %d/%d/%d", res.Applied, res.Refused, res.Conflicts, applied, refused, conflicts)
	}
}

// itemStates gives "action status" for each item of res, by path.
func itemStates(res *ApplyResult) map[string]string {
	m := map[string]string{}
	for _, it := range res.Items {
		m[it.Path] = it.Action + " " + it.Status
	}
	return m
}

// checkItems compares the items of res with want ("action status" by path).
func checkItems(t testing.TB, res *ApplyResult, want map[string]string) {
	t.Helper()
	if got := itemStates(res); !reflect.DeepEqual(got, want) {
		t.Errorf("items:\n got %v\nwant %v", got, want)
		for _, it := range res.Items {
			t.Logf("  %s: %s %s (%s)", it.Path, it.Action, it.Status, it.Reason)
		}
	}
}

// itemOf gives the item of res at p.
func itemOf(t testing.TB, res *ApplyResult, p string) ApplyItem {
	t.Helper()
	for _, it := range res.Items {
		if it.Path == p {
			return it
		}
	}
	t.Fatalf("no item at %q", p)
	return ApplyItem{}
}

// snapshot describes each entry under dir: type, mode, content or target.
func snapshot(t testing.TB, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			l, err := os.Readlink(p)
			if err != nil {
				return err
			}
			m[rel] = "link " + l
		case fi.IsDir():
			m[rel] = fmt.Sprintf("dir %04o", UnixMode(fi.Mode()))
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			m[rel] = fmt.Sprintf("file %04o %q", UnixMode(fi.Mode()), b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// read gives the content of the host file p.
func (h *host) read(p string) string {
	h.t.Helper()
	b, err := os.ReadFile(filepath.Join(h.dir, filepath.FromSlash(p)))
	if err != nil {
		h.t.Fatal(err)
	}
	return string(b)
}

// mode gives the Unix mode of the host entry p.
func (h *host) mode(p string) uint32 {
	h.t.Helper()
	fi, err := os.Lstat(filepath.Join(h.dir, filepath.FromSlash(p)))
	if err != nil {
		h.t.Fatal(err)
	}
	return UnixMode(fi.Mode())
}

// exists tells if the host has an entry at p.
func (h *host) exists(p string) bool {
	_, err := os.Lstat(filepath.Join(h.dir, filepath.FromSlash(p)))
	return err == nil
}

// noTemp fails the test when the host has a temporary file of Apply.
func noTemp(t testing.TB, dir string) {
	t.Helper()
	_ = filepath.WalkDir(dir, func(p string, de fs.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(de.Name(), tempPrefix) {
			t.Errorf("a temporary file is left: %s", p)
		}
		return nil
	})
}

func TestApplyAll(t *testing.T) {
	needUnix(t)
	h := newHost(t).
		file("keep.txt", "same\n", 0o644).
		file("mod.txt", "old\n", 0o644).
		file("del.txt", "x\n", 0o644).
		file("gone/a", "a\n", 0o644).file("gone/sub/b", "b\n", 0o644).
		file("f2d", "a file\n", 0o644).
		file("d2f/x", "x\n", 0o644).
		file("f2l", "a file\n", 0o644).
		file("exe.sh", "#!/bin/sh\n", 0o644).
		mkdir("mdir", 0o755)
	u := newUpper().
		file("keep.txt", "same\n", 0o644).
		file("mod.txt", "new\n", 0o644).
		whiteout("del.txt").
		whiteout("gone").
		dir("f2d", 0o755).file("f2d/in.txt", "in\n", 0o640).
		file("d2f", "now a file\n", 0o644).
		link("f2l", "keep.txt").
		file("exe.sh", "#!/bin/sh\n", 0o755).
		dir("mdir", 0o700).
		dir("newdir", 0o750).dir("newdir/sub", 0o755).file("newdir/sub/n.txt", "n\n", 0o600).
		link("link.txt", "mod.txt").
		file("empty.txt", "", 0o644)
	st := &State{}
	res, _ := runApply(t, h, u, ApplyRequest{}, st)
	checkItems(t, res, map[string]string{
		"d2f":              "write applied",
		"d2f/x":            "delete applied",
		"del.txt":          "delete applied",
		"empty.txt":        "write applied",
		"exe.sh":           "chmod applied",
		"f2d":              "mkdir applied",
		"f2d/in.txt":       "write applied",
		"f2l":              "symlink applied",
		"gone":             "delete applied",
		"gone/a":           "delete applied",
		"gone/sub":         "delete applied",
		"gone/sub/b":       "delete applied",
		"link.txt":         "symlink applied",
		"mdir":             "chmod applied",
		"mod.txt":          "write applied",
		"newdir":           "mkdir applied",
		"newdir/sub":       "mkdir applied",
		"newdir/sub/n.txt": "write applied",
	})
	got := snapshot(t, h.dir)
	want := map[string]string{
		".":                "dir 0755",
		"keep.txt":         `file 0644 "same\n"`,
		"mod.txt":          `file 0644 "new\n"`,
		"f2d":              "dir 0755",
		"f2d/in.txt":       `file 0640 "in\n"`,
		"d2f":              `file 0644 "now a file\n"`,
		"f2l":              "link keep.txt",
		"exe.sh":           `file 0755 "#!/bin/sh\n"`,
		"mdir":             "dir 0700",
		"newdir":           "dir 0750",
		"newdir/sub":       "dir 0755",
		"newdir/sub/n.txt": `file 0600 "n\n"`,
		"link.txt":         "link mod.txt",
		"empty.txt":        `file 0644 ""`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("host after apply:\n got %v\nwant %v", got, want)
	}
	noTemp(t, h.dir)

	// The records.
	if r := st.Applied["mod.txt"]; r.Type != guestproto.ReviewFile || r.Guest != "sha256:"+sha("new\n") ||
		r.Host != r.Guest || !r.At.Equal(applyNow) {
		t.Errorf("record of mod.txt: %+v", r)
	}
	if r := st.Applied["gone"]; r.Type != guestproto.ReviewWhiteout || r.Guest != DigestAbsent || r.Host != DigestAbsent {
		t.Errorf("record of gone: %+v", r)
	}
	if r := st.Applied["f2l"]; r.Type != guestproto.ReviewSymlink || r.Link != "keep.txt" || r.Host != r.Guest {
		t.Errorf("record of f2l: %+v", r)
	}
	if r := st.Applied["newdir"]; r.Type != guestproto.ReviewDirectory || r.Host != "dir" {
		t.Errorf("record of newdir: %+v", r)
	}
	if _, ok := st.Applied["gone/a"]; ok {
		t.Error("a removal under a removed folder has a record")
	}
	if !st.AppliedAt.Equal(applyNow) || st.Pending != 0 {
		t.Errorf("AppliedAt = %v, Pending = %d", st.AppliedAt, st.Pending)
	}

	// Now the host has the changes of the sandbox, so the diff is empty.
	d := compare(t, h, u, CompareOptions{State: st})
	checkChanges(t, d, nil)
	// The next start removes all applied upper entries.
	prune := map[string]bool{}
	for _, it := range st.PruneList() {
		prune[it.Path] = true
	}
	for _, p := range []string{"mod.txt", "del.txt", "gone", "f2d", "f2d/in.txt", "d2f", "f2l", "exe.sh", "mdir", "newdir", "newdir/sub/n.txt", "link.txt", "empty.txt"} {
		if !prune[p] {
			t.Errorf("the prune list has no item for %s", p)
		}
	}
}

func TestApplyDryRun(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("a.txt", "old\n", 0o644).file("d/x", "x\n", 0o644)
	u := newUpper().file("a.txt", "new\n", 0o644).whiteout("d").file("b.txt", "b\n", 0o644)
	before := snapshot(t, h.dir)
	st := &State{Pending: 3}
	res, _ := runApply(t, h, u, ApplyRequest{DryRun: true}, st)
	if !res.DryRun || res.Applied != 4 {
		t.Errorf("DryRun = %v, Applied = %d", res.DryRun, res.Applied)
	}
	checkItems(t, res, map[string]string{
		"a.txt": "write planned",
		"b.txt": "write planned",
		"d":     "delete planned",
		"d/x":   "delete planned",
	})
	if after := snapshot(t, h.dir); !reflect.DeepEqual(before, after) {
		t.Errorf("a dry run changed the host:\n%v\n%v", before, after)
	}
	if st.Applied != nil || st.Pending != 3 || !st.AppliedAt.IsZero() {
		t.Errorf("a dry run changed the state: %+v", st)
	}

	// A dry run of a discard needs no state.
	d := compare(t, h, u, CompareOptions{})
	res, err := Apply(context.Background(), d, h.root, nil, ApplyRequest{DryRun: true, Discard: true}, ApplyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied != 4 || res.Items[0].Action != ActionDiscard || res.Items[0].Status != StatusPlanned {
		t.Errorf("discard dry run: %+v", res)
	}
}

func TestApplyConflictBlocksAll(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("a.txt", "host\n", 0o644).file("b.txt", "b\n", 0o644).file("d/x", "x\n", 0o644)
	u := newUpper().file("a.txt", "guest\n", 0o644).file("b.txt", "b2\n", 0o644).
		file("c.txt", "c\n", 0o644).whiteout("d").setSince("a.txt", past)
	before := snapshot(t, h.dir)
	st := &State{}
	res, _ := runApply(t, h, u, ApplyRequest{}, st)
	checkItems(t, res, map[string]string{
		"a.txt": "write conflict",
		"b.txt": "write skipped",
		"c.txt": "write skipped",
		"d":     "delete skipped",
		"d/x":   "delete skipped",
	})
	if it := itemOf(t, res, "a.txt"); it.Reason != conflictHostChanged {
		t.Errorf("reason %q", it.Reason)
	}
	if it := itemOf(t, res, "b.txt"); it.Reason != reasonSkipped {
		t.Errorf("reason %q", it.Reason)
	}
	if res.Applied != 0 || res.Conflicts != 1 {
		t.Errorf("Applied = %d, Conflicts = %d", res.Applied, res.Conflicts)
	}
	if after := snapshot(t, h.dir); !reflect.DeepEqual(before, after) {
		t.Errorf("a conflict did not stop the apply:\n%v\n%v", before, after)
	}
	if len(st.Applied) != 0 || !st.AppliedAt.IsZero() {
		t.Errorf("state: %+v", st)
	}
	// A dry run tells the same.
	res, _ = runApply(t, h, u, ApplyRequest{DryRun: true}, st)
	if s := itemStates(res); s["a.txt"] != "write conflict" || s["b.txt"] != "write skipped" {
		t.Errorf("dry run: %v", s)
	}
}

func TestApplyOverwrite(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("a.txt", "host\n", 0o644).file("b.txt", "b\n", 0o644)
	u := newUpper().file("a.txt", "guest\n", 0o644).file("b.txt", "b2\n", 0o644).setSince("a.txt", past)
	st := &State{}
	res, _ := runApply(t, h, u, ApplyRequest{Overwrite: true}, st)
	checkItems(t, res, map[string]string{"a.txt": "write applied", "b.txt": "write applied"})
	if it := itemOf(t, res, "a.txt"); it.Reason != reasonOverwrite+conflictHostChanged {
		t.Errorf("reason %q", it.Reason)
	}
	if h.read("a.txt") != "guest\n" || h.read("b.txt") != "b2\n" {
		t.Error("overwrite did not write the files")
	}
	// The record makes the next conflict check compare digests.
	if r := st.Applied["a.txt"]; r.Host != "sha256:"+sha("guest\n") {
		t.Errorf("record %+v", r)
	}
	if d := compare(t, h, u, CompareOptions{State: st}); len(d.Changes) != 0 {
		t.Errorf("changes after the apply: %+v", d.Changes)
	}
}

func TestApplyExpect(t *testing.T) {
	needUnix(t)
	setup := func() (*host, *upper) {
		h := newHost(t).file("a.txt", "host\n", 0o644).file("b.txt", "b\n", 0o644)
		u := newUpper().file("a.txt", "guest\n", 0o644).file("b.txt", "b2\n", 0o644)
		return h, u
	}
	oldA, newA := "sha256:"+sha("host\n"), "sha256:"+sha("guest\n")
	other := "sha256:" + sha("something else")

	// The digests that the client saw.
	h, u := setup()
	res, _ := runApply(t, h, u, ApplyRequest{Expect: []Expect{{Path: "a.txt", OldDigest: oldA, NewDigest: newA}}}, nil)
	checkItems(t, res, map[string]string{"a.txt": "write applied", "b.txt": "write applied"})

	// Another host digest: a conflict that Overwrite applies.
	h, u = setup()
	req := ApplyRequest{Expect: []Expect{{Path: "a.txt", OldDigest: other}}}
	res, _ = runApply(t, h, u, req, nil)
	checkItems(t, res, map[string]string{"a.txt": "write conflict", "b.txt": "write skipped"})
	if it := itemOf(t, res, "a.txt"); it.Reason != conflictOldChanged {
		t.Errorf("reason %q", it.Reason)
	}
	req.Overwrite = true
	res, _ = runApply(t, h, u, req, nil)
	checkItems(t, res, map[string]string{"a.txt": "write applied", "b.txt": "write applied"})

	// Another sandbox digest: Overwrite never applies the entry.
	h, u = setup()
	req = ApplyRequest{Overwrite: true, Expect: []Expect{{Path: "a.txt", NewDigest: other}}}
	res, _ = runApply(t, h, u, req, nil)
	checkItems(t, res, map[string]string{"a.txt": "write conflict", "b.txt": "write applied"})
	if it := itemOf(t, res, "a.txt"); it.Reason != conflictNewChanged {
		t.Errorf("reason %q", it.Reason)
	}
	if h.read("a.txt") != "host\n" {
		t.Error("apply wrote a sandbox file that the client did not see")
	}

	// An expected change that is not in the diff now.
	h, u = setup()
	req = ApplyRequest{Expect: []Expect{{Path: "gone.txt", OldDigest: DigestAbsent, NewDigest: other}}}
	res, _ = runApply(t, h, u, req, nil)
	checkItems(t, res, map[string]string{"a.txt": "write skipped", "b.txt": "write skipped", "gone.txt": "write conflict"})
	if it := itemOf(t, res, "gone.txt"); it.Reason != conflictGone {
		t.Errorf("reason %q", it.Reason)
	}
	// An Expect item out of the selected paths does not count.
	req.Paths = []string{"b.txt"}
	res, _ = runApply(t, h, u, req, nil)
	checkItems(t, res, map[string]string{"b.txt": "write applied"})
}

// TestApplyExpectFolder checks that Apply does not take a file that came into
// a selected folder after the client read the diff.
func TestApplyExpectFolder(t *testing.T) {
	needUnix(t)
	setup := func(late bool) (*host, *upper) {
		h := newHost(t).mkdir("d", 0o755).file("d/a.txt", "host\n", 0o644)
		u := newUpper().dir("d", 0o700).file("d/a.txt", "guest\n", 0o644)
		if late {
			u.file("d/late.txt", "late\n", 0o644)
		}
		return h, u
	}
	h, u := setup(false)
	var seen []Expect
	for _, c := range compare(t, h, u, CompareOptions{}).Changes {
		seen = append(seen, Expect{Path: c.Path, OldDigest: c.OldDigest, NewDigest: c.NewDigest})
	}
	if len(seen) != 2 {
		t.Fatalf("the client saw %+v, want the folder and the file", seen)
	}
	req := ApplyRequest{Paths: []string{"d"}, Expect: seen}
	res, _ := runApply(t, h, u, req, nil)
	checkItems(t, res, map[string]string{"d": "chmod applied", "d/a.txt": "write applied"})

	for _, overwrite := range []bool{false, true} {
		h, u = setup(true)
		req.Overwrite = overwrite
		res, _ = runApply(t, h, u, req, nil)
		if it := itemOf(t, res, "d/late.txt"); it.Status != StatusConflict || it.Reason != conflictUnseen {
			t.Errorf("overwrite %v: the late file is %+v", overwrite, it)
		}
		if h.exists("d/late.txt") {
			t.Errorf("overwrite %v: apply wrote a file that the client did not see", overwrite)
		}
	}
	// The path of the late file selects it.
	h, u = setup(true)
	res, _ = runApply(t, h, u, ApplyRequest{Paths: []string{"d/late.txt"}, Expect: seen}, nil)
	checkItems(t, res, map[string]string{"d/late.txt": "write applied"})
}

// TestApplyExpectNoDigest checks that Apply refuses a file with no SHA-256
// from the guest when the client sent an Expect item for it. With no
// digest, the guest can send other content at each read, so the content
// that the client saw is not tied to the content that Apply writes.
func TestApplyExpectNoDigest(t *testing.T) {
	needUnix(t)
	setup := func() (*host, *upper) {
		h := newHost(t).file("a.txt", "host\n", 0o644)
		u := newUpper().file("b.txt", "b\n", 0o644).add(guestproto.ReviewEntry{
			Path: "a.txt", Type: guestproto.ReviewFile, Mode: 0o644, Size: 6, Since: future,
		})
		u.data["a.txt"] = "guest\n"
		return h, u
	}
	h, u := setup()
	d := compare(t, h, u, CompareOptions{})
	c := byPath(d)["a.txt"]
	if c.NewDigest != "" {
		t.Fatalf("new digest %q, want none", c.NewDigest)
	}
	// The client sends the digests that it saw: the new digest is empty.
	// The guest sends other content of the same size at the apply.
	f := &fetcher{u: u, change: func(p, data string) string {
		if p == "a.txt" {
			return "evil!\n"
		}
		return data
	}}
	req := ApplyRequest{Expect: []Expect{
		{Path: "a.txt", OldDigest: c.OldDigest, NewDigest: c.NewDigest},
		{Path: "b.txt", OldDigest: DigestAbsent, NewDigest: "sha256:" + sha("b\n")},
	}}
	res, err := Apply(context.Background(), d, h.root, f, req, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkCounts(t, res)
	checkItems(t, res, map[string]string{"a.txt": "write refused", "b.txt": "write applied"})
	if it := itemOf(t, res, "a.txt"); it.Reason != refusedNoDigest {
		t.Errorf("reason %q", it.Reason)
	}
	if h.read("a.txt") != "host\n" {
		t.Error("apply wrote a file that it cannot tie to the diff that the client saw")
	}

	// With no Expect item, the request names no content that the client
	// saw, so Apply writes the file as it is now.
	h, u = setup()
	res, _ = runApply(t, h, u, ApplyRequest{Paths: []string{"a.txt"}}, nil)
	checkItems(t, res, map[string]string{"a.txt": "write applied"})
	if h.read("a.txt") != "guest\n" {
		t.Errorf("a.txt = %q", h.read("a.txt"))
	}
}

// TestCheckSeen checks the check of a patch against the changes that the
// client saw.
func TestCheckSeen(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("a.txt", "host\n", 0o644).file("gone.txt", "x\n", 0o644)
	u := newUpper().file("a.txt", "guest\n", 0o644).file("b.txt", "b\n", 0o644).whiteout("gone.txt")
	d := compare(t, h, u, CompareOptions{})
	seen := func() []Expect {
		var ex []Expect
		for _, c := range d.Changes {
			ex = append(ex, Expect{Path: c.Path, OldDigest: c.OldDigest, NewDigest: c.NewDigest})
		}
		return ex
	}
	if err := CheckSeen(d, seen()); err != nil {
		t.Fatalf("the changes that the client saw: %v", err)
	}
	if err := CheckSeen(d, nil); err != nil {
		t.Fatalf("no expect items: %v", err)
	}
	other := "sha256:" + sha("other")
	for name, edit := range map[string]func([]Expect) []Expect{
		"new digest": func(ex []Expect) []Expect { ex[0].NewDigest = other; return ex },
		"old digest": func(ex []Expect) []Expect { ex[0].OldDigest = other; return ex },
		"empty digest": func(ex []Expect) []Expect {
			ex[0].NewDigest = ""
			return ex
		},
		"change not seen": func(ex []Expect) []Expect { return ex[1:] },
		"change gone": func(ex []Expect) []Expect {
			return append(ex, Expect{Path: "c.txt", OldDigest: DigestAbsent, NewDigest: other})
		},
	} {
		err := CheckSeen(d, edit(seen()))
		if !errors.Is(err, ErrNotSeen) {
			t.Errorf("%s: error %v, want ErrNotSeen", name, err)
		}
	}
	err := CheckSeen(d, []Expect{{Path: "../x"}})
	if !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("a bad path: error %v, want ErrInvalidRequest", err)
	}
}

func TestApplyDiscard(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("a", "host\n", 0o644).file("d/x", "x\n", 0o644).file("d/y", "y\n", 0o644)
	u := newUpper().file("a", "guest\n", 0o644).whiteout("d").file("n", "n\n", 0o644)
	before := snapshot(t, h.dir)
	st := &State{Applied: map[string]Record{}}

	// A removal under a removed folder needs the folder.
	d := compare(t, h, u, CompareOptions{State: st})
	res, err := Apply(context.Background(), d, h.root, nil, ApplyRequest{Discard: true, Paths: []string{"d/x"}}, applyOpts(st))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"d/x": "discard refused"})
	if it := itemOf(t, res, "d/x"); it.Reason != fmt.Sprintf(refusedDiscardPart, `"d"`) {
		t.Errorf("reason %q", it.Reason)
	}

	res, err = Apply(context.Background(), d, h.root, nil, ApplyRequest{Discard: true, Paths: []string{"a", "d"}}, applyOpts(st))
	if err != nil {
		t.Fatal(err)
	}
	checkCounts(t, res)
	checkItems(t, res, map[string]string{
		"a":   "discard applied",
		"d":   "discard applied",
		"d/x": "discard applied",
		"d/y": "discard applied",
	})
	if after := snapshot(t, h.dir); !reflect.DeepEqual(before, after) {
		t.Error("a discard changed the host")
	}
	wantRecs := map[string]Record{
		"a": {Type: guestproto.ReviewFile, Guest: "sha256:" + sha("guest\n"), At: applyNow},
		"d": {Type: guestproto.ReviewWhiteout, Guest: DigestAbsent, At: applyNow},
	}
	if !reflect.DeepEqual(st.Discarded, wantRecs) {
		t.Errorf("Discarded = %+v", st.Discarded)
	}
	if !st.AppliedAt.Equal(applyNow) || st.Pending != 1 {
		t.Errorf("AppliedAt = %v, Pending = %d", st.AppliedAt, st.Pending)
	}
	// The discarded changes leave the diff, and the next start prunes them.
	d = compare(t, h, u, CompareOptions{State: st})
	checkChanges(t, d, []want{{path: "n", kind: KindAdded}})
	if d.Discarded != 4 {
		t.Errorf("Discarded = %d", d.Discarded)
	}
	wantPrune := []guestproto.ReviewPrune{
		{Path: "a", Type: guestproto.ReviewFile, SHA256: sha("guest\n")},
		{Path: "d", Type: guestproto.ReviewWhiteout},
	}
	if got := st.PruneList(); !reflect.DeepEqual(got, wantPrune) {
		t.Errorf("PruneList = %+v", got)
	}

	// A discard needs the state.
	if _, err := Apply(context.Background(), d, h.root, nil, ApplyRequest{Discard: true}, ApplyOptions{}); err == nil {
		t.Error("a discard with no state did not fail")
	}
}

func TestApplyDiscardCannotPrune(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("o/h1", "1\n", 0o644).file("o/h2", "2\n", 0o644).file("big", "host\n", 0o644)
	u := newUpper().opaque("o", 0o755).file("o/new", "n\n", 0o644).
		file("big", "guest\n", 0o644).
		add(guestproto.ReviewEntry{Path: "raw?", Type: guestproto.ReviewFile, Size: 1, SHA256: sha("r"), RawName: true, Since: future})
	for i := range u.entries {
		if u.entries[i].Path == "big" {
			u.entries[i].SHA256 = "" // past the hash limit of the guest
		}
	}
	st := &State{}
	d := compare(t, h, u, CompareOptions{State: st})
	res, err := Apply(context.Background(), d, h.root, nil, ApplyRequest{Discard: true}, applyOpts(st))
	if err != nil {
		t.Fatal(err)
	}
	checkCounts(t, res)
	checkItems(t, res, map[string]string{
		"big":   "discard refused",
		"o/h1":  "discard applied",
		"o/h2":  "discard applied",
		"o/new": "discard applied",
		"raw?":  "discard applied",
	})
	if it := itemOf(t, res, "big"); it.Reason != refusedDiscardHash {
		t.Errorf("big: reason %q", it.Reason)
	}
	for _, p := range []string{"o/h1", "o/new"} {
		if it := itemOf(t, res, p); it.Reason != fmt.Sprintf(keepOpaque, `"o"`) {
			t.Errorf("%s: reason %q", p, it.Reason)
		}
	}
	if it := itemOf(t, res, "raw?"); it.Reason != keepRawName {
		t.Errorf("raw?: reason %q", it.Reason)
	}
	// The diff hides the changes.
	d = compare(t, h, u, CompareOptions{State: st})
	checkChanges(t, d, []want{{path: "big", kind: KindModified}})
}

func TestApplyLinkParent(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("d/f", "f\n", 0o644).mkdir("other", 0o755)
	u := newUpper().dir("d", 0o755).file("d/new", "n\n", 0o644).file("top", "t\n", 0o644)
	d := compare(t, h, u, CompareOptions{})
	// The host replaces the folder with a link to another folder of the
	// workspace after the diff.
	swap := func() {
		if err := os.RemoveAll(filepath.Join(h.dir, "d")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("other", filepath.Join(h.dir, "d")); err != nil {
			t.Fatal(err)
		}
	}
	swap()
	res, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"d/new": "write refused", "top": "write applied"})
	if it := itemOf(t, res, "d/new"); it.Reason != fmt.Sprintf(refusedParentHost, `"d"`) {
		t.Errorf("reason %q", it.Reason)
	}
	if h.exists("other/new") {
		t.Error("apply wrote through a symbolic link")
	}

	// The same change during the apply.
	h = newHost(t).file("d/f", "f\n", 0o644).mkdir("other", 0o755)
	d = compare(t, h, u, CompareOptions{})
	f := &fetcher{u: u, change: func(p, data string) string {
		if p == "d/new" {
			swap()
		}
		return data
	}}
	res, err = Apply(context.Background(), d, h.root, f, ApplyRequest{}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkCounts(t, res)
	checkItems(t, res, map[string]string{"d/new": "write conflict", "top": "write applied"})
	if it := itemOf(t, res, "d/new"); it.Reason != conflictDuring {
		t.Errorf("reason %q", it.Reason)
	}
	if h.exists("other/new") {
		t.Error("apply wrote through a symbolic link")
	}
	noTemp(t, h.dir)
}

func TestApplyNonEmptyFolder(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("d/x", "x\n", 0o644).file("top", "t\n", 0o644)
	u := newUpper().whiteout("d").file("top", "t2\n", 0o644)
	d := compare(t, h, u, CompareOptions{})
	// The host gets a new file in the folder after the diff.
	h.file("d/extra", "e\n", 0o644)
	res, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"d": "delete conflict", "d/x": "delete skipped", "top": "write skipped"})
	if it := itemOf(t, res, "d"); it.Reason != conflictNotEmpty {
		t.Errorf("reason %q", it.Reason)
	}
	if !h.exists("d/x") {
		t.Error("a conflict did not stop the apply")
	}

	// With Overwrite, Apply removes the listed entries and keeps the
	// folder.
	res, err = Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{Overwrite: true}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkCounts(t, res)
	checkItems(t, res, map[string]string{"d": "delete conflict", "d/x": "delete applied", "top": "write applied"})
	if h.exists("d/x") || h.read("d/extra") != "e\n" {
		t.Error("apply did not keep the folder with its new entry")
	}

	// A folder with an entry that apply refuses to remove.
	h = newHost(t).file("d/x", "x\n", 0o644).file("d/.git/config", "c\n", 0o644)
	res, _ = runApply(t, h, newUpper().whiteout("d"), ApplyRequest{}, nil)
	checkItems(t, res, map[string]string{
		"d":             "delete refused",
		"d/.git":        "delete refused",
		"d/.git/config": "delete refused",
		"d/x":           "delete applied",
	})
	if it := itemOf(t, res, "d"); it.Reason != fmt.Sprintf(refusedKeeps, `"d/.git"`) {
		t.Errorf("reason %q", it.Reason)
	}
	if h.read("d/.git/config") != "c\n" {
		t.Error("apply changed a .git folder")
	}

	// A folder that is not empty at the removal: phase 2 keeps it.
	h = newHost(t).file("d/x", "x\n", 0o644).file("z", "z\n", 0o644)
	u = newUpper().whiteout("d").file("z", "z2\n", 0o644)
	d = compare(t, h, u, CompareOptions{})
	var a *applier
	res, err = applyWith(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{}, applyOpts(nil), func(ap *applier) {
		a = ap
		h.file("d/late", "l\n", 0o644)
	})
	if err != nil || a == nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"d": "delete conflict", "d/x": "delete applied", "z": "write applied"})
	if h.read("d/late") != "l\n" {
		t.Error("apply removed a new host file")
	}
}

// applyWith is Apply with a hook between phase 1 and phase 2.
func applyWith(ctx context.Context, d *Diff, root *os.Root, f Fetcher, req ApplyRequest, o ApplyOptions, hook func(*applier)) (*ApplyResult, error) {
	a := &applier{
		ctx: ctx, d: d, root: root, f: f, req: req, st: o.State, maxBytes: DefaultMaxApplyBytes, now: applyNow,
		h: newHostFS(ctx, root), byPath: map[string]*item{}, changeAt: map[string]*Change{},
		expect: map[string]Expect{}, listings: map[string]map[string][]string{}, dirs: &dirCache{root: root},
	}
	if err := a.plan(); err != nil {
		return nil, err
	}
	hook(a)
	defer a.dirs.close()
	err := a.run()
	a.updateState()
	return a.result(), err
}

// truncFetcher sends a tar stream that stops in the middle of a file.
type truncFetcher struct{ u *upper }

func (f *truncFetcher) Fetch(ctx context.Context, paths []string) (io.ReadCloser, error) {
	rc, err := (&fetcher{u: f.u}).Fetch(ctx, paths)
	if err != nil {
		return nil, err
	}
	b, _ := io.ReadAll(rc)
	return io.NopCloser(bytes.NewReader(b[:512+3])), nil
}

func TestApplyTempRemovedOnError(t *testing.T) {
	needUnix(t)
	// The sandbox changes a file during the apply: the item is in
	// conflict, and Apply writes the other files.
	h := newHost(t).file("b.txt", "old b\n", 0o644)
	u := newUpper().file("a.txt", "a\n", 0o644).file("b.txt", "new b\n", 0o644).file("c.txt", "c\n", 0o644)
	d := compare(t, h, u, CompareOptions{})
	f := &fetcher{u: u, change: func(p, data string) string {
		if p == "b.txt" {
			return "NEW b\n"
		}
		return data
	}}
	res, err := Apply(context.Background(), d, h.root, f, ApplyRequest{}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkCounts(t, res)
	checkItems(t, res, map[string]string{"a.txt": "write applied", "b.txt": "write conflict", "c.txt": "write applied"})
	if it := itemOf(t, res, "b.txt"); it.Reason != conflictGuestDuring {
		t.Errorf("reason %q", it.Reason)
	}
	if h.read("b.txt") != "old b\n" || h.read("c.txt") != "c\n" {
		t.Error("wrong host content")
	}
	if len(f.calls) != 2 || !reflect.DeepEqual(f.calls[1], []string{"c.txt"}) {
		t.Errorf("fetch calls %v", f.calls)
	}
	noTemp(t, h.dir)

	// The stream stops in a file: the apply stops with an error.
	h = newHost(t).file("b.txt", "old b\n", 0o644)
	u = newUpper().file("b.txt", strings.Repeat("new b\n", 100), 0o644).file("c.txt", "c\n", 0o644)
	d = compare(t, h, u, CompareOptions{})
	res, err = Apply(context.Background(), d, h.root, &truncFetcher{u: u}, ApplyRequest{}, applyOpts(nil))
	if err == nil || res == nil {
		t.Fatalf("Apply = %v, %v", res, err)
	}
	checkCounts(t, res)
	checkItems(t, res, map[string]string{"b.txt": "write skipped", "c.txt": "write skipped"})
	if itemOf(t, res, "b.txt").Reason != reasonFailed || itemOf(t, res, "c.txt").Reason != reasonStopped {
		t.Errorf("reasons: %+v", res.Items)
	}
	if h.read("b.txt") != "old b\n" || h.exists("c.txt") {
		t.Error("wrong host content")
	}
	noTemp(t, h.dir)

	// The fetch fails: the error is clean.
	d = compare(t, h, u, CompareOptions{})
	bad := FetchFunc(func(context.Context, []string) (io.ReadCloser, error) {
		return nil, errors.New("guest says \x1b[31mno")
	})
	res, err = Apply(context.Background(), d, h.root, bad, ApplyRequest{}, applyOpts(nil))
	if err == nil || strings.ContainsRune(err.Error(), 0x1b) || res == nil {
		t.Errorf("Apply = %v", err)
	}
	noTemp(t, h.dir)
}

func TestApplySetuidDropped(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("same.sh", "#!/bin/sh\n", 0o644)
	u := newUpper().file("s.bin", "suid\n", 0o4755).dir("sd", 0o3775).file("sd/f", "f\n", 0o2644).
		file("same.sh", "#!/bin/sh\n", 0o6755)
	res, d := runApply(t, h, u, ApplyRequest{}, nil)
	checkItems(t, res, map[string]string{
		"s.bin":   "write applied",
		"same.sh": "chmod applied",
		"sd":      "mkdir applied",
		"sd/f":    "write applied",
	})
	for _, c := range d.Changes {
		if c.Path != "sd" && !strings.Contains(strings.Join(c.Notes, ","), NoteSetuidDropped) {
			t.Errorf("%s: notes %v", c.Path, c.Notes)
		}
	}
	for p, want := range map[string]uint32{"s.bin": 0o755, "sd": 0o775, "sd/f": 0o644, "same.sh": 0o755} {
		if got := h.mode(p); got != want {
			t.Errorf("%s: mode %04o, want %04o", p, got, want)
		}
	}
}

func TestApplyHardLinkChmod(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("a.sh", "#!/bin/sh\n", 0o644).file("one.sh", "#!/bin/sh\necho\n", 0o644)
	if err := os.Link(filepath.Join(h.dir, "a.sh"), filepath.Join(h.dir, "b.sh")); err != nil {
		t.Fatal(err)
	}
	inode := func(p string) fs.FileInfo {
		fi, err := os.Lstat(filepath.Join(h.dir, p))
		if err != nil {
			t.Fatal(err)
		}
		return fi
	}
	oneBefore := inode("one.sh")
	u := newUpper().file("a.sh", "#!/bin/sh\n", 0o755).file("one.sh", "#!/bin/sh\necho\n", 0o755)
	f := &fetcher{u: u}
	d := compare(t, h, u, CompareOptions{})
	res, err := Apply(context.Background(), d, h.root, f, ApplyRequest{}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"a.sh": "chmod applied", "one.sh": "chmod applied"})
	if h.mode("a.sh") != 0o755 || h.mode("b.sh") != 0o644 || h.mode("one.sh") != 0o755 {
		t.Errorf("modes %04o %04o %04o", h.mode("a.sh"), h.mode("b.sh"), h.mode("one.sh"))
	}
	if os.SameFile(inode("a.sh"), inode("b.sh")) {
		t.Error("a mode change of a file with two hard links changed the other link")
	}
	if !os.SameFile(oneBefore, inode("one.sh")) {
		t.Error("a mode change wrote the file again")
	}
	if !reflect.DeepEqual(f.calls, [][]string{{"a.sh"}}) {
		t.Errorf("fetch calls %v", f.calls)
	}
}

func TestApplyCaseCollision(t *testing.T) {
	needUnix(t)
	setCaseFold(t, true)

	h := newHost(t).file("Readme.md", "r\n", 0o644).file("x.txt", "x\n", 0o644).file("c.txt", "c\n", 0o644).
		mkdir("docs", 0o755)
	u := newUpper().file("a.txt", "a\n", 0o644).file("A.txt", "A\n", 0o644).
		file("README.md", "R\n", 0o644).
		whiteout("x.txt").file("X.txt", "X\n", 0o644).
		whiteout("c.txt").file("C.txt", "C\n", 0o644).
		dir("Docs", 0o755).file("Docs/n", "n\n", 0o644)
	st := &State{}
	d := compare(t, h, u, CompareOptions{State: st})

	res, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{Paths: []string{"c.txt"}}, applyOpts(st))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"c.txt": "delete refused"})
	if it := itemOf(t, res, "c.txt"); it.Reason != fmt.Sprintf(refusedCaseUpper, `"C.txt"`) {
		t.Errorf("reason %q", it.Reason)
	}
	res, err = Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{Paths: []string{"C.txt"}}, applyOpts(st))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"C.txt": "write refused"})
	if it := itemOf(t, res, "C.txt"); it.Reason != fmt.Sprintf(refusedCaseHost, `"c.txt"`) {
		t.Errorf("reason %q", it.Reason)
	}

	res, err = Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{}, applyOpts(st))
	if err != nil {
		t.Fatal(err)
	}
	checkCounts(t, res)
	checkItems(t, res, map[string]string{
		"A.txt":     "write refused",
		"a.txt":     "write refused",
		"README.md": "write refused",
		"X.txt":     "write applied",
		"x.txt":     "delete applied",
		"C.txt":     "write applied",
		"c.txt":     "delete applied",
		"Docs":      "mkdir refused",
		"Docs/n":    "write refused",
	})
	for p, want := range map[string]string{
		"a.txt":     fmt.Sprintf(refusedCaseTwin, `"A.txt"`),
		"A.txt":     fmt.Sprintf(refusedCaseTwin, `"a.txt"`),
		"README.md": fmt.Sprintf(refusedCaseHost, `"Readme.md"`),
		"Docs":      fmt.Sprintf(refusedCaseHost, `"docs"`),
		"Docs/n":    fmt.Sprintf(refusedParent, `"Docs"`),
	} {
		if it := itemOf(t, res, p); it.Reason != want {
			t.Errorf("%s: reason %q, want %q", p, it.Reason, want)
		}
	}
	got := snapshot(t, h.dir)
	want := map[string]string{
		".":         "dir 0755",
		"Readme.md": `file 0644 "r\n"`,
		"X.txt":     `file 0644 "X\n"`,
		"C.txt":     `file 0644 "C\n"`,
		"docs":      "dir 0755",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("host:\n got %v\nwant %v", got, want)
	}

	// A host that keeps case writes both names.
	if foldsCase(t) {
		return
	}
	caseFold = false
	h = newHost(t)
	res, _ = runApply(t, h, newUpper().file("a.txt", "a\n", 0o644).file("A.txt", "A\n", 0o644), ApplyRequest{}, nil)
	checkItems(t, res, map[string]string{"a.txt": "write applied", "A.txt": "write applied"})
}

func TestFoldKey(t *testing.T) {
	for _, tc := range []struct{ a, b string }{{"README", "readme"}, {"K", "K"}, {"straße", "STRAßE"}, {"Ǆ", "ǆ"}} {
		if foldKey(tc.a) != foldKey(tc.b) || !strings.EqualFold(tc.a, tc.b) {
			t.Errorf("%q and %q", tc.a, tc.b)
		}
	}
	if foldKey("caf\u00e9") != foldKey("CAFE\u0301") || foldKey("cafe") == foldKey("caf\u00e9") {
		t.Error("foldKey does not ignore only the Unicode form")
	}
	if foldKey("stra\u00dfe") != foldKey("STRASSE") {
		t.Error("foldKey does not use the full case folding")
	}
	if !sameName("caf\u00e9", "cafe\u0301") || sameName("a", "A") || sameName("cafe", "caf\u00e9") {
		t.Error("sameName does not ignore only the Unicode form")
	}
	if foldKey("a") == foldKey("b") {
		t.Error("a and b have one key")
	}
}

func TestApplyChown(t *testing.T) {
	needUnix(t)
	if os.Geteuid() != 0 {
		t.Skip("the test needs root, to give the workspace to another user")
	}
	const uid, gid = 23456, 23457
	h := newHost(t).file("mod.txt", "old\n", 0o644)
	if err := os.Chown(h.dir, uid, gid); err != nil {
		t.Fatal(err)
	}
	u := newUpper().file("mod.txt", "new\n", 0o644).dir("nd", 0o755).file("nd/f", "f\n", 0o644).link("l", "mod.txt")
	runApply(t, h, u, ApplyRequest{}, nil)
	for _, p := range []string{"mod.txt", "nd", "nd/f", "l"} {
		fi, err := os.Lstat(filepath.Join(h.dir, p))
		if err != nil {
			t.Fatal(err)
		}
		if gu, gg, _ := statOwner(fi); gu != uid || gg != gid {
			t.Errorf("%s belongs to %d:%d, want %d:%d", p, gu, gg, uid, gid)
		}
	}
}

func TestApplyRefused(t *testing.T) {
	needUnix(t)
	h := newHost(t).file(".git/config", "host config\n", 0o644)
	u := newUpper().dir(".git", 0o755).file(".git/config", "evil\n", 0o644).file(".git/hooks-x", "x\n", 0o755).
		link("out", "../../etc").link("abs", "/etc/passwd").file("ok", "ok\n", 0o644)
	before := snapshot(t, h.dir)
	res, _ := runApply(t, h, u, ApplyRequest{}, nil)
	checkItems(t, res, map[string]string{
		".git/config":  "write refused",
		".git/hooks-x": "write refused",
		"abs":          "symlink refused",
		"ok":           "write applied",
		"out":          "symlink refused",
	})
	if itemOf(t, res, ".git/config").Reason != refusedGit || itemOf(t, res, "out").Reason != refusedLinkOut {
		t.Errorf("reasons %+v", res.Items)
	}
	after := snapshot(t, h.dir)
	delete(after, "ok")
	if !reflect.DeepEqual(before, after) {
		t.Errorf("apply wrote a refused change:\n%v\n%v", before, after)
	}
}

func TestApplySourceRefused(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("d/x", "x\n", 0o644)
	u := newUpper().link("d", "/etc")
	res, _ := runApply(t, h, u, ApplyRequest{}, nil)
	checkItems(t, res, map[string]string{"d": "symlink refused", "d/x": "delete refused"})
	if it := itemOf(t, res, "d/x"); it.Reason != fmt.Sprintf(refusedSource, `"d"`) {
		t.Errorf("reason %q", it.Reason)
	}
	// A diff of the path only: Apply cannot check the change of the
	// folder.
	d := compare(t, h, u, CompareOptions{Paths: []string{"d/x"}})
	res, err := Apply(context.Background(), d, h.root, nil, ApplyRequest{Paths: []string{"d/x"}}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"d/x": "delete refused"})
	if it := itemOf(t, res, "d/x"); it.Reason != fmt.Sprintf(refusedSourceUnknown, `"d"`) {
		t.Errorf("reason %q", it.Reason)
	}
	if h.read("d/x") != "x\n" {
		t.Error("apply removed a file under a refused change")
	}
	// A removal under a removed folder can be applied alone.
	h = newHost(t).file("w/x", "x\n", 0o644).file("w/y", "y\n", 0o644)
	u = newUpper().whiteout("w")
	st := &State{}
	d = compare(t, h, u, CompareOptions{Paths: []string{"w/x"}, State: st})
	res, err = Apply(context.Background(), d, h.root, nil, ApplyRequest{Paths: []string{"w/x"}}, applyOpts(st))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"w/x": "delete applied"})
	if h.exists("w/x") || !h.exists("w/y") || len(st.Applied) != 0 {
		t.Errorf("host or state wrong: %+v", st)
	}
}

func TestApplyParents(t *testing.T) {
	needUnix(t)
	u := newUpper().dir("a", 0o755).dir("a/b", 0o700).file("a/b/c.txt", "c\n", 0o644).file("a/other", "o\n", 0o644).
		dir("n", 0o755).dir("n/.git", 0o755).file("n/.git/x", "x\n", 0o644)
	for _, filtered := range []bool{false, true} {
		h := newHost(t)
		var o CompareOptions
		if filtered {
			o.Paths = []string{"a/b/c.txt"}
		}
		st := &State{}
		o.State = st
		d := compare(t, h, u, o)
		res, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{Paths: []string{"a/b/c.txt"}}, applyOpts(st))
		if err != nil {
			t.Fatal(err)
		}
		checkItems(t, res, map[string]string{"a": "mkdir applied", "a/b": "mkdir applied", "a/b/c.txt": "write applied"})
		if h.read("a/b/c.txt") != "c\n" || h.mode("a/b") != 0o700 || h.exists("a/other") {
			t.Errorf("filtered %v: wrong host", filtered)
		}
		if r := st.Applied["a/b"]; r.Type != guestproto.ReviewDirectory {
			t.Errorf("filtered %v: record %+v", filtered, r)
		}
		if filtered && st.Pending != 0 {
			t.Errorf("Pending = %d", st.Pending)
		}
	}

	// A parent that the apply does not need is not in the result.
	h := newHost(t)
	res, _ := runApply(t, h, u, ApplyRequest{Paths: []string{"n/.git/x"}}, nil)
	checkItems(t, res, map[string]string{"n/.git/x": "write refused"})
	if h.exists("n") {
		t.Error("apply made a folder that no change needs")
	}

	// A host file where the sandbox has a folder, in a diff of one path.
	h = newHost(t).file("p", "a file\n", 0o644)
	u = newUpper().dir("p", 0o755).file("p/q", "q\n", 0o644)
	d := compare(t, h, u, CompareOptions{Paths: []string{"p/q"}})
	res, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{Paths: []string{"p/q"}}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"p": "mkdir applied", "p/q": "write applied"})
	if h.read("p/q") != "q\n" {
		t.Error("wrong host")
	}

	// The same with a host change after the sandbox read the path.
	h = newHost(t).file("p", "a file\n", 0o644)
	u.setSince("p", past)
	d = compare(t, h, u, CompareOptions{Paths: []string{"p/q"}})
	res, err = Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{Paths: []string{"p/q"}}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"p": "mkdir conflict", "p/q": "write skipped"})
}

func TestApplyHostChangedDuring(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("a.txt", "a\n", 0o644).file("b.txt", "b\n", 0o644)
	u := newUpper().file("a.txt", "a2\n", 0o644).file("b.txt", "b2\n", 0o644)
	d := compare(t, h, u, CompareOptions{})
	f := &fetcher{u: u, change: func(p, data string) string {
		if p == "a.txt" {
			h.file("a.txt", "a host edit\n", 0o644)
		}
		return data
	}}
	res, err := Apply(context.Background(), d, h.root, f, ApplyRequest{}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"a.txt": "write conflict", "b.txt": "write applied"})
	if h.read("a.txt") != "a host edit\n" || h.read("b.txt") != "b2\n" {
		t.Error("wrong host")
	}

	// Host edits with the same size during the apply: of a file to remove
	// after phase 1, and of a file to write during the fetch.
	u = newUpper().file("a.txt", "a2\n", 0o644).whiteout("gone").file("z.txt", "z\n", 0o644)
	for _, overwrite := range []bool{false, true} {
		h := newHost(t).file("a.txt", "a\n", 0o644).file("gone", "g\n", 0o644)
		old := time.Now().Add(-time.Hour)
		for _, p := range []string{"a.txt", "gone"} {
			if err := os.Chtimes(filepath.Join(h.dir, p), old, old); err != nil {
				t.Fatal(err)
			}
		}
		d := compare(t, h, u, CompareOptions{})
		f := &fetcher{u: u, change: func(p, data string) string {
			if p == "a.txt" {
				h.file("a.txt", "b\n", 0o644)
			}
			return data
		}}
		res, err := applyWith(context.Background(), d, h.root, f, ApplyRequest{Overwrite: overwrite}, applyOpts(nil), func(*applier) {
			h.file("gone", "G\n", 0o644)
		})
		if err != nil {
			t.Fatal(err)
		}
		checkCounts(t, res)
		if overwrite {
			// Overwrite accepts the host edits.
			checkItems(t, res, map[string]string{"a.txt": "write applied", "gone": "delete applied", "z.txt": "write applied"})
			if h.read("a.txt") != "a2\n" || h.exists("gone") {
				t.Error("overwrite did not write")
			}
			continue
		}
		checkItems(t, res, map[string]string{"a.txt": "write conflict", "gone": "delete conflict", "z.txt": "write applied"})
		if h.read("a.txt") != "b\n" || h.read("gone") != "G\n" {
			t.Error("apply lost a host edit")
		}
	}
}

func TestApplyRemovedThenStopped(t *testing.T) {
	needUnix(t)
	setup := func() (*host, *upper) {
		h := newHost(t).file("d2f/x", "x\n", 0o644)
		u := newUpper().file("d2f", strings.Repeat("a file\n", 10), 0o644)
		return h, u
	}
	// The sandbox changes the file after phase 2 removed the host folder.
	h, u := setup()
	d := compare(t, h, u, CompareOptions{})
	f := &fetcher{u: u, change: func(p, data string) string { return strings.ToUpper(data) }}
	res, err := Apply(context.Background(), d, h.root, f, ApplyRequest{}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkCounts(t, res)
	checkItems(t, res, map[string]string{"d2f": "write conflict", "d2f/x": "delete applied"})
	if it := itemOf(t, res, "d2f"); it.Reason != conflictGuestDuring+noteRemoved {
		t.Errorf("reason %q", it.Reason)
	}
	if h.exists("d2f") {
		t.Error("wrong host")
	}
	// An error stops the apply after phase 2 removed the host folder.
	h, u = setup()
	d = compare(t, h, u, CompareOptions{})
	res, err = Apply(context.Background(), d, h.root, &truncFetcher{u: u}, ApplyRequest{}, applyOpts(nil))
	if err == nil || res == nil {
		t.Fatalf("Apply = %v", err)
	}
	checkCounts(t, res)
	if it := itemOf(t, res, "d2f"); it.Status != StatusSkipped || it.Reason != reasonFailed+noteRemoved {
		t.Errorf("item %+v", it)
	}
	noTemp(t, h.dir)
}

// The next apply after one that stopped at a file has no conflict at the
// folders that the first one made.
func TestApplyAgainAfterStop(t *testing.T) {
	needUnix(t)
	for _, state := range []*State{nil, {}} { // no state: the daemon ended before it saved it
		h := newHost(t).file("a", "a\n", 0o644)
		u := newUpper().dir("d", 0o755).dir("d/e", 0o750).file("d/e/f", strings.Repeat("new\n", 200), 0o644)
		d := compare(t, h, u, CompareOptions{State: state})
		if _, err := Apply(context.Background(), d, h.root, &truncFetcher{u: u}, ApplyRequest{}, applyOpts(state)); err == nil {
			t.Fatal("the apply did not stop")
		}
		if h.mode("d") != 0o755 || h.mode("d/e") != 0o750 || h.exists("d/e/f") {
			t.Errorf("after the stop: modes %04o %04o", h.mode("d"), h.mode("d/e"))
		}
		d = compare(t, h, u, CompareOptions{State: state})
		res, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{}, applyOpts(state))
		if err != nil {
			t.Fatal(err)
		}
		checkItems(t, res, map[string]string{"d/e/f": "write applied"})
	}
}

// modeFetcher records the modes of the host folders when Apply gets the files.
type modeFetcher struct {
	fetcher
	h     *host
	modes map[string]fs.FileMode
}

func (f *modeFetcher) Fetch(ctx context.Context, paths []string) (io.ReadCloser, error) {
	for p := range f.modes {
		fi, err := os.Lstat(filepath.Join(f.h.dir, p))
		if err != nil {
			return nil, err
		}
		f.modes[p] = fi.Mode()
	}
	return f.fetcher.Fetch(ctx, paths)
}

// Apply can write in its new folders. They keep the setgid bit until they have
// their files, so the files get the group of the project.
func TestApplyNewFolderModeWhileWriting(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("a", "a\n", 0o644)
	if err := os.Chmod(h.dir, 0o755|fs.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	// Linux gives the bit to a new folder, and macOS does not.
	if err := os.Mkdir(filepath.Join(h.dir, "probe"), 0o755); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(filepath.Join(h.dir, "probe"))
	if err != nil {
		t.Fatal(err)
	}
	gid := fi.Mode() & fs.ModeSetgid
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(h.dir, "w"), 0o700) })
	u := newUpper().dir("d", 0o755).file("d/f", "f\n", 0o644).dir("w", 0o300).file("w/f", "f\n", 0o644)
	f := &modeFetcher{fetcher: fetcher{u: u}, h: h, modes: map[string]fs.FileMode{"d": 0, "w": 0}}
	d := compare(t, h, u, CompareOptions{})
	res, err := Apply(context.Background(), d, h.root, f, ApplyRequest{}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"d": "mkdir applied", "d/f": "write applied", "w": "mkdir applied", "w/f": "write applied"})
	if f.modes["d"] != fs.ModeDir|gid|0o755 || f.modes["w"] != fs.ModeDir|gid|0o700 {
		t.Errorf("modes at the write: %v", f.modes)
	}
	if h.mode("d") != 0o755 || h.mode("w") != 0o300 {
		t.Errorf("modes %04o %04o", h.mode("d"), h.mode("w"))
	}
}

// A new mode of a host folder does not remove its setgid bit, so the new files
// in it get the group of the project.
func TestApplyKeepsHostSetgid(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("d/a", "a\n", 0o644).file("ro/a", "a\n", 0o644)
	for _, p := range []string{"d", "ro"} {
		if err := os.Chmod(filepath.Join(h.dir, p), 0o755|fs.ModeSetgid); err != nil {
			t.Fatal(err)
		}
	}
	if h.mode("d") != 0o2755 {
		t.Skip("the host does not keep the setgid bit of a folder")
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(h.dir, "ro"), 0o700) })
	u := newUpper().dir("d", 0o775).file("d/new", "n\n", 0o644).dir("ro", 0o555)
	st := &State{}
	res, _ := runApply(t, h, u, ApplyRequest{}, st)
	checkItems(t, res, map[string]string{"d": "chmod applied", "d/new": "write applied", "ro": "chmod applied"})
	if h.mode("d") != 0o2775 || h.mode("ro") != 0o2555 {
		t.Errorf("modes %04o %04o", h.mode("d"), h.mode("ro"))
	}
	// The kept bit is no new change, and no conflict for the next mode.
	if d := compare(t, h, u, CompareOptions{State: st}); len(d.Changes) != 0 {
		t.Errorf("changes after the apply: %+v", d.Changes)
	}
	res, _ = runApply(t, h, newUpper().dir("d", 0o750), ApplyRequest{}, st)
	checkItems(t, res, map[string]string{"d": "chmod applied"})
	if h.mode("d") != 0o2750 {
		t.Errorf("mode %04o after the second apply", h.mode("d"))
	}
}

func TestApplyFolderModeOrder(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("ro/a", "a\n", 0o644).mkdir("ro", 0o555).file("w/a", "a\n", 0o644)
	t.Cleanup(func() {
		for _, p := range []string{"ro", "w"} {
			_ = os.Chmod(filepath.Join(h.dir, p), 0o755)
		}
	})
	u := newUpper().dir("ro", 0o755).file("ro/new", "n\n", 0o644).dir("w", 0o555).file("w/new", "n\n", 0o644)
	var seen []uint32
	f := &fetcher{u: u, change: func(p, data string) string {
		seen = append(seen, h.mode("ro"), h.mode("w"))
		return data
	}}
	d := compare(t, h, u, CompareOptions{})
	res, err := Apply(context.Background(), d, h.root, f, ApplyRequest{}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"ro": "chmod applied", "ro/new": "write applied", "w": "chmod applied", "w/new": "write applied"})
	// The folder that the sandbox made writable has its mode before the
	// writes. The folder that the sandbox made read-only gets its mode
	// after them.
	if !reflect.DeepEqual(seen, []uint32{0o755, 0o755, 0o755, 0o755}) {
		t.Errorf("modes at the writes: %o", seen)
	}
	if h.mode("ro") != 0o755 || h.mode("w") != 0o555 {
		t.Errorf("modes %04o %04o", h.mode("ro"), h.mode("w"))
	}
}

func TestApplyCaseRename(t *testing.T) {
	needUnix(t)
	setCaseFold(t, true)
	h := newHost(t).file("x.txt", "x\n", 0o644)
	u := newUpper().whiteout("x.txt").file("X.txt", "X\n", 0o644)
	d := compare(t, h, u, CompareOptions{})
	if c := byPath(d)["X.txt"]; c.Kind != KindAdded || c.Old != nil {
		t.Errorf("the diff takes the host file x.txt for X.txt: %+v", c)
	}
	// The host file can be the old side of the new name too, when only the
	// Unicode form of the two names is different.
	for i := range d.Changes {
		if c := &d.Changes[i]; c.Path == "X.txt" {
			c.Kind = KindModified
			c.Old = &Side{Type: TypeFile, Mode: 0o644, Size: 2, SHA256: sha("x\n")}
			c.OldDigest = sideDigest(c.Old)
		}
	}
	res, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{"X.txt": "write applied", "x.txt": "delete applied"})
	want := map[string]string{".": "dir 0755", "X.txt": `file 0644 "X\n"`}
	if got := snapshot(t, h.dir); !reflect.DeepEqual(got, want) {
		t.Errorf("host %v, want %v", got, want)
	}
}

// TestApplyCaseRenameKeepsData renames entries in the sandbox so that only
// the case of the name changes. The content stays the same. On a host that
// ignores case, the host finds the old entry at the new name, but Apply must
// not remove the old entry and leave the new one out.
func TestApplyCaseRenameKeepsData(t *testing.T) {
	needUnix(t)
	setCaseFold(t, true)
	tests := []struct {
		name  string
		host  func(h *host)
		upper *upper
		want  map[string]string
	}{
		{
			name:  "file",
			host:  func(h *host) { h.file("x.txt", "x\n", 0o644) },
			upper: newUpper().whiteout("x.txt").file("X.txt", "x\n", 0o644),
			want:  map[string]string{"X.txt": `file 0644 "x\n"`},
		},
		{
			name: "folder",
			host: func(h *host) { h.file("docs/a", "a\n", 0o644).file("docs/sub/b", "b\n", 0o644) },
			upper: newUpper().whiteout("docs").opaque("Docs", 0o755).file("Docs/a", "a\n", 0o644).
				opaque("Docs/sub", 0o755).file("Docs/sub/b", "b\n", 0o644),
			want: map[string]string{
				"Docs": "dir 0755", "Docs/a": `file 0644 "a\n"`,
				"Docs/sub": "dir 0755", "Docs/sub/b": `file 0644 "b\n"`,
			},
		},
		{
			name:  "file in an opaque folder",
			host:  func(h *host) { h.file("o/a", "a\n", 0o644) },
			upper: newUpper().opaque("o", 0o755).file("o/A", "a\n", 0o644),
			want:  map[string]string{"o": "dir 0755", "o/A": `file 0644 "a\n"`},
		},
		{
			// The host does not have the removed name.
			name:  "removal of another name",
			host:  func(h *host) { h.file("README.md", "r\n", 0o644) },
			upper: newUpper().whiteout("readme.md"),
			want:  map[string]string{"README.md": `file 0644 "r\n"`},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t)
			tc.host(h)
			tc.want["."] = "dir 0755"
			st := &State{}
			res, _ := runApply(t, h, tc.upper, ApplyRequest{}, st)
			if res.Refused != 0 || res.Conflicts != 0 {
				t.Errorf("items %+v", res.Items)
			}
			if got := snapshot(t, h.dir); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("host:\n got %v\nwant %v", got, tc.want)
			}
			// The next diff has no change: it must not show the new entry
			// as a removal of the old name.
			if d := compare(t, h, tc.upper, CompareOptions{State: st}); len(d.Changes) != 0 {
				t.Errorf("changes after the apply: %+v", d.Changes)
			}
		})
	}
}

// TestApplyCaseRenameBlocked checks that Apply removes nothing of a renamed
// folder when it cannot remove the old folder, and so cannot make the new
// name.
func TestApplyCaseRenameBlocked(t *testing.T) {
	needUnix(t)
	setCaseFold(t, true)
	h := newHost(t).file("docs/a", "a\n", 0o644)
	u := newUpper().whiteout("docs").opaque("Docs", 0o755).file("Docs/a", "a\n", 0o644)
	d := compare(t, h, u, CompareOptions{})
	h.file("docs/new", "new\n", 0o644)
	before := snapshot(t, h.dir)
	res, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{Overwrite: true}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	checkItems(t, res, map[string]string{
		"docs": "delete refused", "docs/a": "delete refused",
		"Docs": "mkdir refused", "Docs/a": "write refused",
	})
	if got := snapshot(t, h.dir); !reflect.DeepEqual(got, before) {
		t.Errorf("host:\n got %v\nwant %v", got, before)
	}
}

// TestApplyCaseRenameBlockedDeep is TestApplyCaseRenameBlocked with the new
// host entry in a subfolder: the subfolder keeps its parent folder too.
func TestApplyCaseRenameBlockedDeep(t *testing.T) {
	needUnix(t)
	setCaseFold(t, true)
	h := newHost(t).file("docs/a", "a\n", 0o644).file("docs/s/t/b", "b\n", 0o644)
	u := newUpper().whiteout("docs").opaque("Docs", 0o755).file("Docs/a", "a\n", 0o644).
		opaque("Docs/s", 0o755).opaque("Docs/s/t", 0o755).file("Docs/s/t/b", "b\n", 0o644)
	d := compare(t, h, u, CompareOptions{})
	h.file("docs/s/t/new", "new\n", 0o644)
	before := snapshot(t, h.dir)
	res, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{Overwrite: true}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.Refused != len(res.Items) {
		t.Errorf("items %+v", res.Items)
	}
	if got := snapshot(t, h.dir); !reflect.DeepEqual(got, before) {
		t.Errorf("host:\n got %v\nwant %v", got, before)
	}
}

// TestApplyCaseMkdirDuring makes a host folder during the apply. Its name
// differs only in case from a new sandbox folder. Apply must not tell that
// it made the sandbox folder.
func TestApplyCaseMkdirDuring(t *testing.T) {
	needUnix(t)
	setCaseFold(t, true)
	h := newHost(t).mkdir("docs", 0o700)
	a := &applier{ctx: context.Background(), root: h.root, dirs: &dirCache{root: h.root}}
	it := &item{c: &Change{Path: "Docs", New: &Side{Type: TypeDir, Mode: 0o755}}, path: "Docs", action: ActionMkdir, status: StatusPlanned}
	if err := a.mkdir(it); err != nil {
		t.Fatal(err)
	}
	want := StatusApplied
	if foldsCase(t) {
		want = StatusConflict
	}
	if it.status != want {
		t.Errorf("status %q, want %q", it.status, want)
	}
}

// TestApplyUnicodeTwins checks that Apply refuses two names that differ only
// in their Unicode form. The host keeps only one of them.
func TestApplyUnicodeTwins(t *testing.T) {
	needUnix(t)
	setCaseFold(t, true)
	h := newHost(t)
	u := newUpper().file("caf\u00e9", "1\n", 0o644).file("cafe\u0301", "2\n", 0o644)
	res, _ := runApply(t, h, u, ApplyRequest{Overwrite: true}, nil)
	checkItems(t, res, map[string]string{"caf\u00e9": "write refused", "cafe\u0301": "write refused"})
}

// fetchHook is a Fetcher that calls before at each Fetch call.
type fetchHook struct {
	Fetcher
	before func()
}

// Fetch implements Fetcher.
func (f fetchHook) Fetch(ctx context.Context, paths []string) (io.ReadCloser, error) {
	f.before()
	return f.Fetcher.Fetch(ctx, paths)
}

// TestApplyCaseNewDuring makes a host file during the apply. Its name
// differs only in case from a new sandbox file. Apply must not replace it,
// also with Overwrite.
func TestApplyCaseNewDuring(t *testing.T) {
	needUnix(t)
	setCaseFold(t, true)
	h := newHost(t)
	u := newUpper().file("X.txt", "sandbox\n", 0o644)
	d := compare(t, h, u, CompareOptions{})
	f := fetchHook{&fetcher{u: u}, func() { h.file("x.txt", "host\n", 0o644) }}
	res, err := Apply(context.Background(), d, h.root, f, ApplyRequest{Overwrite: true}, applyOpts(nil))
	if err != nil {
		t.Fatal(err)
	}
	if h.read("x.txt") != "host\n" {
		t.Errorf("apply replaced the new host file: %+v", res.Items)
	}
	if foldsCase(t) {
		checkItems(t, res, map[string]string{"X.txt": "write conflict"})
	}
}

// TestCompareCaseLink checks the target of a sandbox link that names a host
// link in another case. A host that ignores case follows the host link.
func TestCompareCaseLink(t *testing.T) {
	needUnix(t)
	setCaseFold(t, true)
	h := newHost(t).link("out", "/etc").mkdir("d", 0o755).link("d/up", "../..")
	u := newUpper().
		link("a", "OUT/passwd").
		whiteout("OUT").
		link("b", "D/UP/x").
		link("c", "OTHER/x").
		link("in", "d").
		link("e", "IN/up")
	got := byPath(compare(t, h, u, CompareOptions{}))
	want := map[string]string{"a": "", "b": "", "c": "", "e": refusedLinkOut}
	if foldsCase(t) {
		want["a"], want["b"] = refusedLinkVia, refusedLinkOut
	}
	for p, w := range want {
		if c, ok := got[p]; !ok || c.Refused != w {
			t.Errorf("%s: refused %q, want %q", p, c.Refused, w)
		}
	}

	// The host can find its folder d or the sandbox link D at the name D.
	u = newUpper().link("D", "new").dir("new", 0o755).link("f", "D/x")
	w := ""
	if foldsCase(t) {
		w = refusedLinkCase
	}
	if c := byPath(compare(t, h, u, CompareOptions{}))["f"]; c.Refused != w {
		t.Errorf("f: refused %q, want %q", c.Refused, w)
	}
}

func TestApplyLinkErrorText(t *testing.T) {
	cause := &os.LinkError{Op: "symlinkat", Old: "target-from-the-guest", New: tempPrefix + "00", Err: fs.ErrPermission}
	err := hostError("make a symbolic link in", "d", linkError(cause))
	if strings.Contains(err.Error(), "target-from-the-guest") || strings.Contains(err.Error(), tempPrefix) ||
		!errors.Is(err, fs.ErrPermission) {
		t.Errorf("error %q", err)
	}
}

func TestApplyRequestErrors(t *testing.T) {
	sum := "sha256:" + sha("x")
	many := make([]string, MaxApplyPaths+1)
	for i := range many {
		many[i] = "p"
	}
	bad := []ApplyRequest{
		{Paths: many},
		{Expect: make([]Expect, MaxApplyPaths+1)},
		{Paths: []string{"/abs"}},
		{Paths: []string{"a/../b"}},
		{Paths: []string{""}},
		{Paths: []string{"a\x00b"}},
		{Expect: []Expect{{Path: "a/"}}},
		{Expect: []Expect{{Path: "a"}, {Path: "a"}}},
		{Expect: []Expect{{Path: "a", OldDigest: "sha256:XYZ"}}},
		{Expect: []Expect{{Path: "a", NewDigest: strings.ToUpper(sum)}}},
		{Expect: []Expect{{Path: "a", NewDigest: "md5:00"}}},
	}
	for i, req := range bad {
		if err := CheckApplyRequest(req); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%d: CheckApplyRequest = %v", i, err)
		}
	}
	good := ApplyRequest{Paths: []string{".", "a/", "b/c"}, Expect: []Expect{
		{Path: "a", OldDigest: DigestAbsent, NewDigest: sum}, {Path: "b", OldDigest: "dir", NewDigest: "other"},
	}}
	if err := CheckApplyRequest(good); err != nil {
		t.Errorf("CheckApplyRequest: %v", err)
	}

	needUnix(t)
	h := newHost(t).file("a", "a\n", 0o644)
	u := newUpper().file("a", "b\n", 0o644).file("big", strings.Repeat("x", 100), 0o644)
	d := compare(t, h, u, CompareOptions{})
	ctx := context.Background()
	if _, err := Apply(ctx, nil, h.root, nil, ApplyRequest{}, ApplyOptions{}); err == nil {
		t.Error("Apply with no diff")
	}
	if _, err := Apply(ctx, d, nil, nil, ApplyRequest{}, ApplyOptions{}); err == nil {
		t.Error("Apply with no root")
	}
	if _, err := Apply(ctx, d, h.root, nil, bad[2], ApplyOptions{}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("bad request: %v", err)
	}
	_, err := Apply(ctx, d, h.root, nil, ApplyRequest{Paths: []string{"a", "nothing\x1b"}}, ApplyOptions{})
	if !errors.Is(err, ErrNoChange) || strings.ContainsRune(err.Error(), 0x1b) {
		t.Errorf("no change: %v", err)
	}
	_, err = Apply(ctx, d, h.root, &fetcher{u: u}, ApplyRequest{}, ApplyOptions{MaxBytes: 50})
	if err == nil || !strings.Contains(err.Error(), "more than 50") {
		t.Errorf("size limit: %v", err)
	}
	if h.read("a") != "a\n" {
		t.Error("a failed request changed the host")
	}
	d = compare(t, h, u, CompareOptions{Truncated: true})
	if _, err := Apply(ctx, d, h.root, &fetcher{u: u}, ApplyRequest{Paths: []string{"."}}, ApplyOptions{}); !errors.Is(err, ErrTruncated) {
		t.Errorf("truncated: %v", err)
	}
	if _, err := Apply(ctx, d, h.root, &fetcher{u: u}, ApplyRequest{Paths: []string{"a"}}, ApplyOptions{}); err != nil {
		t.Errorf("truncated with a path: %v", err)
	}
	// Files to write, but no fetcher.
	h = newHost(t)
	d = compare(t, h, u, CompareOptions{})
	res, err := Apply(ctx, d, h.root, nil, ApplyRequest{}, ApplyOptions{})
	if err == nil || res == nil || res.Applied != 0 {
		t.Errorf("no fetcher: %v, %+v", err, res)
	}
}

func TestApplyCancel(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("a", "a\n", 0o644)
	u := newUpper().file("a", "b\n", 0o644)
	d := compare(t, h, u, CompareOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Cancel in phase 2. Phase 1 gives no result when the context ends.
	f := fetchHook{&fetcher{u: u}, cancel}
	res, err := Apply(ctx, d, h.root, f, ApplyRequest{}, applyOpts(nil))
	if !errors.Is(err, context.Canceled) || res == nil {
		t.Fatalf("Apply = %v, %v", res, err)
	}
	checkItems(t, res, map[string]string{"a": "write skipped"})
	if h.read("a") != "a\n" {
		t.Error("a cancelled apply wrote a file")
	}
	// The context ended before the call.
	if _, err := Apply(ctx, d, h.root, &fetcher{u: u}, ApplyRequest{}, applyOpts(nil)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Apply = %v", err)
	}
	if h.read("a") != "a\n" {
		t.Error("a cancelled apply wrote a file")
	}
}

// fuzzApplyTree makes the host and the upper layer of FuzzApplyRequest.
func fuzzApplyTree(t testing.TB) (*host, *upper) {
	h := newHost(t).
		file("a.txt", "a\n", 0o644).
		file("b.txt", "b\n", 0o644).
		file("d/x", "x\n", 0o644).file("d/sub/y", "y\n", 0o644).
		file("o/h", "h\n", 0o644).
		file("t", "a file\n", 0o644).
		file(".git/config", "config\n", 0o644).
		file("Case.txt", "case\n", 0o644).
		mkdir("m", 0o755).
		link("hl", "a.txt")
	u := newUpper().
		file("a.txt", "a2\n", 0o644).
		file("b.txt", "b\n", 0o755).
		whiteout("d").
		opaque("o", 0o755).file("o/n", "n\n", 0o644).
		dir("t", 0o700).file("t/in", "in\n", 0o4755).
		file(".git/config", "evil\n", 0o644).dir(".git", 0o755).
		file("CASE.txt", "CASE\n", 0o644).
		dir("m", 0o700).dir("m/new", 0o755).file("m/new/f", "f\n", 0o600).
		link("hl", "b.txt").link("out", "../outside").
		file("new.txt", "new\n", 0o644).
		setSince("b.txt", past)
	return h, u
}

func FuzzApplyRequest(f *testing.F) {
	for _, s := range []string{
		`{}`,
		`{"dry_run":true}`,
		`{"overwrite":true}`,
		`{"paths":["d"],"overwrite":true}`,
		`{"paths":["m/new/f","t/in"]}`,
		`{"paths":["o"],"discard":true}`,
		`{"paths":["d/x"],"discard":true}`,
		`{"paths":["a.txt"],"expect":[{"path":"a.txt","old_digest":"absent"}]}`,
		`{"paths":["."],"overwrite":true,"expect":[{"path":"new.txt","new_digest":"dir"}]}`,
		`{"paths":["../x"]}`,
	} {
		f.Add([]byte(s), false)
		f.Add([]byte(s), true)
	}
	f.Fuzz(func(t *testing.T, data []byte, fold bool) {
		needUnix(t)
		var req ApplyRequest
		if json.Unmarshal(data, &req) != nil {
			return
		}
		h, u := fuzzApplyTree(t)
		outside := filepath.Join(filepath.Dir(h.dir), "outside")
		if err := os.WriteFile(outside, []byte("sentinel"), 0o644); err != nil {
			t.Fatal(err)
		}
		// A host that ignores case always has caseFold.
		setCaseFold(t, fold || foldsCase(t))
		before := snapshot(t, h.dir)
		st := &State{}
		d := compare(t, h, u, CompareOptions{State: st, Paths: nil})
		res, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, req, applyOpts(st))
		after := snapshot(t, h.dir)
		if b, _ := os.ReadFile(outside); string(b) != "sentinel" {
			t.Fatal("apply changed a file out of the workspace")
		}
		if after[".git/config"] != before[".git/config"] || after[".git"] != before[".git"] {
			t.Fatal("apply changed the .git folder")
		}
		noTemp(t, h.dir)
		if err != nil {
			if res != nil {
				t.Fatalf("phase 2 failed: %v", err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatal("a refused request changed the host")
			}
			return
		}
		checkCounts(t, res)
		if req.DryRun || req.Discard {
			if !reflect.DeepEqual(before, after) {
				t.Fatal("a dry run or a discard changed the host")
			}
		}
		if req.DryRun && (len(st.Applied) > 0 || len(st.Discarded) > 0) {
			t.Fatal("a dry run changed the state")
		}
		for _, it := range res.Items {
			if _, err := guestproto.CleanReviewPath(it.Path); err != nil {
				t.Fatalf("item path %q: %v", it.Path, err)
			}
			if it.Status == StatusApplied && it.Action == ActionWrite {
				if got := after[it.Path]; !strings.HasSuffix(got, fmt.Sprintf("%q", u.data[it.Path])) {
					t.Fatalf("%s: host %s, want %q", it.Path, got, u.data[it.Path])
				}
			}
			if it.Status == StatusApplied && strings.Contains(after[it.Path], "link ../") {
				t.Fatalf("%s: apply made a link out of the workspace", it.Path)
			}
		}
		for p, s := range after {
			if f := strings.Fields(s); (f[0] == "file" || f[0] == "dir") && f[1][0] != '0' {
				t.Fatalf("%s has a setuid, setgid or sticky bit: %s", p, s)
			}
		}
	})
}

// TestApplyTarEntryFormat checks that the helper fetcher writes entries as
// readGuestTar wants them, also for a file with a setuid bit.
func TestApplyTarEntryFormat(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	e := guestproto.ReviewEntry{Path: "s", Type: guestproto.ReviewFile, Mode: 0o4755, Size: 1, SHA256: sha("x")}
	if err := writeTarEntry(tw, e, "x"); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	err := readGuestTar(context.Background(), &buf, []guestproto.ReviewEntry{e}, 10, func(*guestproto.ReviewEntry, io.Reader) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
}
