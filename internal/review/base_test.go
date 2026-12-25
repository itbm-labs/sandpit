package review

import (
	"bytes"
	"context"
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// saves is the content store of a test.
type saves map[string]string

func (s saves) save(sum string, data []byte) bool {
	s[sum] = string(data)
	return true
}

// watch is a sandbox of a test whose upper layer the daemon scans.
type watch struct {
	t     *testing.T
	h     *host
	st    *State
	saves saves
}

// newWatch gives a sandbox that starts now. The host files of h are older.
func newWatch(t *testing.T, h *host) *watch {
	t.Helper()
	needUnix(t)
	settle()
	return &watch{t: t, h: h, st: &State{ScannedAt: time.Now()}, saves: saves{}}
}

// settle waits until the change time of a new host write is after each
// time.Now before it, also with baseSlack.
func settle() { time.Sleep(baseSlack + 30*time.Millisecond) }

// scan records the list of u, as a scan that starts now.
func (w *watch) scan(u *upper) bool {
	w.t.Helper()
	settle()
	return w.scanAt(u, time.Now(), false)
}

func (w *watch) scanAt(u *upper, at time.Time, truncated bool) bool {
	w.t.Helper()
	before := w.st.Rev()
	changed, err := w.st.Record(context.Background(), u.entries, RecordOptions{
		Root: w.h.root, Started: at, Truncated: truncated, Skip: []string{"shadow"}, Save: w.saves.save,
	})
	if err != nil {
		w.t.Fatalf("Record: %v", err)
	}
	if changed != (w.st.Rev() != before) {
		w.t.Errorf("Record tells changed %v, the revision went from %d to %d", changed, before, w.st.Rev())
	}
	for p, b := range w.st.Base {
		if err := CheckBase(b); err != nil {
			w.t.Errorf("the record of %s: %v", p, err)
		}
	}
	return changed
}

// conflicts gives the conflict reasons of the diff of u by path. A change
// with no conflict has "".
func (w *watch) conflicts(u *upper) map[string]string {
	w.t.Helper()
	d := compare(w.t, w.h, u, CompareOptions{State: w.st, Skip: []string{"shadow"}})
	m := map[string]string{}
	for _, c := range d.Changes {
		m[c.Path] = c.Conflict
	}
	return m
}

func (w *watch) want(what string, u *upper, want map[string]string) {
	w.t.Helper()
	if got := w.conflicts(u); !reflect.DeepEqual(got, want) {
		w.t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

// The sandbox writes a file two times with a new file and a rename, and the
// host changes the file between the writes. The upper entry then has a birth
// time after the host change. The base record still finds the conflict.
func TestBaseAgentWritesAgain(t *testing.T) {
	h := newHost(t).file("m.txt", "a\nb\nc\nd\n", 0o644)
	w := newWatch(t, h)
	u := newUpper().file("m.txt", "a\nB\nc\nd\n", 0o644)
	w.scan(u)
	w.want("before the host change", u, map[string]string{"m.txt": ""})
	settle()
	h.file("m.txt", "HOST\nb\nc\nd\n", 0o644)
	// Since of the new upper entry is after the host change.
	u = newUpper().file("m.txt", "a\nB\nC\nd\n", 0o644)
	w.scan(u)
	w.want("after the second write", u, map[string]string{"m.txt": conflictHostChanged})
	if b := w.st.Base["m.txt"]; b.Digest != "sha256:"+sha("a\nb\nc\nd\n") || !b.Saved || w.saves[sha("a\nb\nc\nd\n")] == "" {
		t.Errorf("the record %+v", b)
	}
	// The host takes its change back.
	h.file("m.txt", "a\nb\nc\nd\n", 0o644)
	w.want("after the host undid its change", u, map[string]string{"m.txt": ""})
}

// Between two scans, nobody knows if the host or the sandbox was first.
func TestBaseHostChangeBetweenScans(t *testing.T) {
	h := newHost(t).file("both", "1\n", 0o644).file("before", "1\n", 0o644).file("gone", "1\n", 0o644)
	w := newWatch(t, h)
	h.file("before", "2\n", 0o644)
	w.scan(newUpper())
	settle()
	h.file("both", "2\n", 0o644)
	u := newUpper().file("before", "g\n", 0o644).file("both", "g\n", 0o644).file("gone", "g\n", 0o644)
	w.scan(u)
	w.want("the first scan with the paths", u, map[string]string{"before": "", "both": conflictHostMaybe, "gone": ""})
	// More scans do not change it.
	w.scan(u)
	w.want("the next scan", u, map[string]string{"before": "", "both": conflictHostMaybe, "gone": ""})
	if err := os.Remove(filepath.Join(h.dir, "gone")); err != nil {
		t.Fatal(err)
	}
	w.want("the host removed a file", u, map[string]string{"before": "", "both": conflictHostMaybe, "gone": conflictHostGone})
}

func TestBaseModes(t *testing.T) {
	h := newHost(t).file("content", "1\n", 0o644).file("x", "1\n", 0o644).mkdir("d", 0o755).link("l", "a").link("l2", "a")
	w := newWatch(t, h)
	u := newUpper().file("content", "g\n", 0o644).file("x", "g\n", 0o755).dir("d", 0o700).link("l", "b").link("l2", "b")
	w.scan(u)
	w.want("no host change", u, map[string]string{"content": "", "x": "", "d": "", "l": "", "l2": ""})
	for p, mode := range map[string]os.FileMode{"content": 0o755, "x": 0o755, "d": 0o711} {
		if err := os.Chmod(filepath.Join(h.dir, p), mode); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(h.dir, "l")); err != nil {
		t.Fatal(err)
	}
	h.link("l", "c")
	// The mode of x is the mode that the sandbox wants, so apply reverts
	// nothing.
	w.want("host modes", u, map[string]string{"content": conflictHostChanged, "x": "", "d": conflictHostChanged, "l": conflictHostChanged, "l2": ""})
}

func TestBaseNewEntries(t *testing.T) {
	h := newHost(t).file("other", "o\n", 0o644)
	w := newWatch(t, h)
	u := newUpper().opaque("new", 0o755).dir("new/sub", 0o755).file("new/sub/f", "g\n", 0o644).file("top", "g\n", 0o644)
	w.scan(u)
	if len(w.st.Base) != 2 || !w.st.Base["new"].Made || w.st.Base["top"].Digest != DigestAbsent {
		t.Fatalf("the records %+v, want one for the new folder and one for the new file", w.st.Base)
	}
	w.want("new entries", u, map[string]string{"new": "", "new/sub": "", "new/sub/f": "", "top": ""})
	h.file("top", "h\n", 0o644).file("new/sub/f", "h\n", 0o644).file("new/sub/host", "h\n", 0o644)
	// The host has new files at the same paths. The sandbox never saw
	// new/sub/host, so it did not remove it.
	w.want("new host entries", u, map[string]string{"new/sub/f": conflictHostNew, "top": conflictHostNew})
}

// The sandbox made a folder, and apply copied it. A file that the host then
// adds to the folder is not a removal of the sandbox. A file that apply
// copied, and that the sandbox then removes, is.
func TestBaseFolderAfterApply(t *testing.T) {
	h := newHost(t)
	w := newWatch(t, h)
	u := newUpper().opaque("new", 0o755).file("new/a", "a\n", 0o644).file("new/b", "b\n", 0o644)
	w.scan(u)
	if _, err := Apply(context.Background(), compare(t, h, u, CompareOptions{State: w.st}), h.root, &fetcher{u: u}, ApplyRequest{},
		ApplyOptions{State: w.st, Save: w.saves.save}); err != nil {
		t.Fatal(err)
	}
	if b := w.st.Base["new/a"]; !b.Saved || w.saves[sha("a\n")] != "a\n" {
		t.Errorf("apply did not keep the content of new/a: %+v", b)
	}
	settle()
	h.file("new/host", "h\n", 0o644).file("new/deep/host", "h\n", 0o644)
	w.scan(u)
	w.want("after the apply", u, map[string]string{})
	u = newUpper().opaque("new", 0o755).file("new/a", "a2\n", 0o644).file("new/c", "c\n", 0o644)
	w.scan(u)
	w.want("the sandbox goes on", u, map[string]string{"new/a": "", "new/b": "", "new/c": ""})
	h.file("new/b", "host\n", 0o644).file("new/a", "host\n", 0o644)
	w.want("the host changes both", u, map[string]string{"new/a": conflictAfterApply, "new/b": conflictAfterApply, "new/c": ""})

	// After a new start, the folder can hide nothing: the sandbox sees the
	// host files in it.
	u = newUpper().dir("new", 0o755).file("new/a", "a2\n", 0o644)
	w.scan(u)
	if w.st.Base["new"].Made {
		t.Error("a folder that is not opaque has Made")
	}
	settle()
	u.file("new/host", "g\n", 0o644)
	w.scan(u)
	w.want("a host file of the folder", u, map[string]string{"new/a": conflictAfterApply, "new/host": ""})
}

func TestBaseRemovedFolder(t *testing.T) {
	h := newHost(t).file("d/keep", "1\n", 0o644).file("d/edited", "1\n", 0o644).file("d/late", "1\n", 0o644).
		file("e/x", "1\n", 0o644).file("e/y", "1\n", 0o644)
	w := newWatch(t, h)
	// The sandbox writes in d, the host changes d/edited, and then the
	// sandbox removes d and e.
	u := newUpper().dir("d", 0o755).file("d/keep", "g\n", 0o644)
	w.scan(u)
	settle()
	h.file("d/edited", "2\n", 0o644)
	w.scan(u)
	u = newUpper().whiteout("d").opaque("e", 0o755).file("e/y", "g\n", 0o644)
	w.scan(u)
	want := map[string]string{"d": "", "d/keep": "", "d/edited": "", "d/late": "", "e/x": "", "e/y": ""}
	w.want("after the removal", u, want)
	if _, ok := w.st.Base["d/keep"]; !ok {
		t.Error("the record of a path under a removed folder is gone")
	}
	settle()
	h.file("d/late", "2\n", 0o644).file("d/new", "2\n", 0o644).file("e/x", "2\n", 0o644)
	want["d/late"], want["d/new"], want["e/x"] = conflictHostChanged, conflictHostChanged, conflictHostChanged
	w.want("host changes after the removal", u, want)
}

// The host puts another folder in the place of a folder with "mv src src.old"
// and "mv src.new src". The files in it keep their old change times.
func TestBaseFolderSwap(t *testing.T) {
	if !hostChangeTime {
		t.Skip("the host files have no change time")
	}
	h := newHost(t)
	for _, d := range []string{"src", "src.new", "hidden", "hidden.new", "deep/in/src", "deep/in.new/src"} {
		h.file(d+"/f", d+"\n", 0o644).file(d+"/sub/g", d+"\n", 0o644)
	}
	h.file("same/f", "1\n", 0o644)
	w := newWatch(t, h)
	u := newUpper().dir("same", 0o755).file("same/f", "g\n", 0o644).whiteout("hidden")
	w.scan(u)
	settle()
	swap := func(dir, by string) {
		t.Helper()
		for _, m := range [][2]string{{dir, dir + ".old"}, {by, dir}} {
			if err := os.Rename(filepath.Join(h.dir, m[0]), filepath.Join(h.dir, m[1])); err != nil {
				t.Fatal(err)
			}
		}
	}
	swap("src", "src.new")
	swap("hidden", "hidden.new")
	swap("deep/in", "deep/in.new")
	// The sandbox wrote these files before the swap or after it.
	u.dir("src", 0o755).file("src/f", "g\n", 0o644).dir("src/sub", 0o755).file("src/sub/g", "g\n", 0o644).
		dir("deep", 0o755).dir("deep/in", 0o755).dir("deep/in/src", 0o755).file("deep/in/src/f", "g\n", 0o644)
	want := map[string]string{
		"same/f": "", "src/f": conflictHostMaybe, "src/sub/g": conflictHostMaybe, "deep/in/src/f": conflictHostMaybe,
		"hidden": "", "hidden/f": conflictHostChanged, "hidden/sub": conflictHostChanged, "hidden/sub/g": conflictHostChanged,
	}
	w.scan(u)
	w.want("after the swap", u, want)
	// The next first writes in the folders start from the new host files.
	u.dir("deep/in/src/sub", 0o755).file("deep/in/src/sub/g", "g\n", 0o644)
	want["deep/in/src/sub/g"] = ""
	w.scan(u)
	w.want("a write after the next scan", u, want)
}

// A build makes its folder again and again, with new names each time. The
// records of the old names must not stay for ever.
func TestBaseOpaqueFolderGrowth(t *testing.T) {
	h := newHost(t).file("dist/app", "1\n", 0o644).file("dist/late", "1\n", 0o644)
	w := newWatch(t, h)
	for i := range 5 {
		w.scan(newUpper().opaque("dist", 0o755).file("dist/app", "g\n", 0o644).file("dist/app-"+string(rune('a'+i)), "g\n", 0o644))
	}
	if got := baseKeys(w.st); !slices.Equal(got, []string{"dist", "dist/app", "dist/app-e"}) {
		t.Errorf("the records %q", got)
	}
	// The record stays when the host has an entry at the path now.
	h.file("dist/app-e", "host\n", 0o644)
	u := newUpper().opaque("dist", 0o755).file("dist/app", "g\n", 0o644)
	w.scan(u)
	if got := baseKeys(w.st); !slices.Equal(got, []string{"dist", "dist/app", "dist/app-e"}) {
		t.Errorf("the records with a new host file %q", got)
	}
	want := map[string]string{"dist/app": "", "dist/late": "", "dist/app-e": conflictHostNew}
	w.want("a new host file", u, want)
	// A dropped record hides no conflict.
	h.file("dist/app-a", "host\n", 0o644)
	u.file("dist/app-a", "g\n", 0o644)
	want["dist/app-a"] = conflictHostChanged
	w.want("a host file at an old name", u, want)
}

// After the limit of the records, a change with no record is in conflict when
// the host changed the file after the last scan that had all records.
func TestBaseLimit(t *testing.T) {
	h := newHost(t).file("a", "1\n", 0o644).file("b", "1\n", 0o644).file("c", "1\n", 0o644)
	w := newWatch(t, h)
	at := w.st.ScannedAt
	u := newUpper().file("a", "g\n", 0o644).file("b", "g\n", 0o644).file("c", "g\n", 0o644)
	record := func(limit int64) bool {
		t.Helper()
		settle()
		changed, err := w.st.Record(context.Background(), u.entries, RecordOptions{Root: h.root, Started: time.Now(), maxBytes: limit})
		if err != nil {
			t.Fatal(err)
		}
		return changed
	}
	warned := func() bool {
		t.Helper()
		return strings.Contains(strings.Join(compare(t, h, u, CompareOptions{State: w.st}).Warnings, "\n"), "does not know the host version of each one")
	}
	if !record(2 * recordBytes("a")) {
		t.Error("the scan changed nothing")
	}
	if got := baseKeys(w.st); !slices.Equal(got, []string{"a", "b"}) || !w.st.Unrecorded.Equal(at) {
		t.Fatalf("the records %q, no room since %v, want %v", got, w.st.Unrecorded, at)
	}
	w.want("no host change", u, map[string]string{"a": "", "b": "", "c": ""})
	if !warned() {
		t.Error("the diff has no warning")
	}
	settle()
	h.file("c", "2\n", 0o644)
	// The time of the first path with no record stays.
	if record(2*recordBytes("a")) || !w.st.Unrecorded.Equal(at) {
		t.Errorf("a second scan: no room since %v, want %v", w.st.Unrecorded, at)
	}
	w.want("a host change", u, map[string]string{"a": "", "b": "", "c": conflictHostMaybe})
	// The sandbox removed an entry, so there is room again.
	u.without("b")
	if !record(3*recordBytes("a")) || !w.st.Unrecorded.IsZero() {
		t.Errorf("with room: no room since %v", w.st.Unrecorded)
	}
	if got := baseKeys(w.st); !slices.Equal(got, []string{"a", "c"}) || warned() {
		t.Errorf("the records %q", got)
	}
}

func TestRecordBytes(t *testing.T) {
	big := Base{Type: TypeSymlink, Digest: "sha256:" + sha("a"), Mode: 0o7777, Size: 1 << 62, Time: 1 << 62, After: 1 << 62, Changed: true, Hides: true,
		Made: true, Saved: true, Guest: "sha256:" + sha("b"), GuestMode: 0o7777, GuestSize: 1 << 62, GuestSaved: true}
	for _, p := range []string{"a", "a/b c", "\x01\x7f<>&\"\\", "\u2028\u00e9\U0001f600", "\xff\xfe"} {
		data, err := json.Marshal(map[string]Base{p: big})
		if err != nil {
			t.Fatal(err)
		}
		if n := recordBytes(p); int64(len(data)) > n {
			t.Errorf("the record of %q has %d bytes, the bound is %d", p, len(data), n)
		}
	}
}

// A start prunes the upper entries of applied changes. When the sandbox
// writes such a path again, its base is the host version of that time.
func TestBaseAfterPrune(t *testing.T) {
	h := newHost(t).file("f", "1\n", 0o644)
	w := newWatch(t, h)
	u := newUpper().file("f", "g\n", 0o644)
	w.scan(u)
	runApply(t, h, u, ApplyRequest{}, w.st)
	settle()
	h.file("f", "g\nhost\n", 0o644)
	settle()
	// The start: the list has no f.
	w.scan(newUpper())
	if len(w.st.Applied) != 0 || len(w.st.Base) != 0 {
		t.Errorf("records of a pruned path: %+v, %+v", w.st.Applied, w.st.Base)
	}
	u = newUpper().file("f", "g\nhost\nagent\n", 0o644)
	w.scan(u)
	w.want("after the start", u, map[string]string{"f": ""})
}

func TestBaseLists(t *testing.T) {
	h := newHost(t).file("a", "1\n", 0o644).file("b", "1\n", 0o644)
	w := newWatch(t, h)
	u := newUpper().file("a", "g\n", 0o644).file("b", "g\n", 0o644).file("shadow/x", "g\n", 0o644).dir("shadow", 0o755).
		dir(".git", 0o755).file(".git/HEAD", "x", 0o644).
		add(guestproto.ReviewEntry{Path: "raw?", Type: guestproto.ReviewDirectory, RawName: true}).file("raw?/f", "x", 0o644)
	if !w.scan(u) {
		t.Error("the first scan changed nothing")
	}
	if got := baseKeys(w.st); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("the records %q", got)
	}
	at := w.st.ScannedAt
	if w.scanAt(u, at.Add(time.Second), false) || !w.st.ScannedAt.Equal(at.Add(time.Second)) {
		t.Errorf("a scan with no change: the time %v", w.st.ScannedAt)
	}
	// A truncated list and an old list remove nothing.
	one := newUpper().file("a", "g\n", 0o644).file("c", "g\n", 0o644)
	w.scanAt(one, at.Add(2*time.Second), true)
	w.scanAt(one, at, false)
	if got := baseKeys(w.st); !slices.Equal(got, []string{"a", "b", "c"}) || !w.st.ScannedAt.Equal(at.Add(time.Second)) {
		t.Errorf("the records %q at %v", got, w.st.ScannedAt)
	}
	w.scanAt(one, at.Add(3*time.Second), false)
	if got := baseKeys(w.st); !slices.Equal(got, []string{"a", "c"}) {
		t.Errorf("the records %q", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := w.st.Record(ctx, u.entries, RecordOptions{Root: h.root}); err == nil {
		t.Error("Record with a cancelled context worked")
	}
	if _, err := w.st.Record(context.Background(), nil, RecordOptions{}); err == nil {
		t.Error("Record with no workspace worked")
	}
}

func baseKeys(s *State) []string {
	var out []string
	for p := range s.Base {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// A state file from before the base records has no record and the time of
// the create.
func TestBaseOldState(t *testing.T) {
	h := newHost(t).file("old", "1\n", 0o644).file("applied", "g1\n", 0o644).file("applied2", "host\n", 0o644)
	w := newWatch(t, h)
	h.file("late", "1\n", 0o644)
	w.st.Applied = map[string]Record{
		"applied":  {Type: guestproto.ReviewFile, Guest: "sha256:" + sha("g1\n"), Host: "sha256:" + sha("g1\n")},
		"applied2": {Type: guestproto.ReviewFile, Guest: "sha256:" + sha("g1\n"), Host: "sha256:" + sha("g1\n")},
	}
	u := newUpper().file("old", "g\n", 0o644).file("late", "g\n", 0o644).file("applied", "g2\n", 0o644).file("applied2", "g2\n", 0o644)
	w.scan(u)
	w.want("an old state", u, map[string]string{"old": "", "late": conflictHostMaybe, "applied": "", "applied2": conflictAfterApply})
}

// When the host and the sandbox get the same version, it is the new base.
func TestBaseConverge(t *testing.T) {
	h := newHost(t).file("f", "1\n", 0o644).file("del", "1\n", 0o644)
	w := newWatch(t, h)
	u := newUpper().file("f", "2\n", 0o644).whiteout("del")
	w.scan(u)
	settle()
	h.file("f", "2\n", 0o644)
	if err := os.Remove(filepath.Join(h.dir, "del")); err != nil {
		t.Fatal(err)
	}
	d := compare(t, h, u, CompareOptions{State: w.st})
	if len(d.Changes) != 0 || d.Hidden != 2 {
		t.Fatalf("%d changes, %d hidden", len(d.Changes), d.Hidden)
	}
	before := w.st.Rev()
	w.st.Observe(d, time.Now())
	if w.st.Rev() == before {
		t.Error("Observe did not change the revision")
	}
	if b := w.st.Base["f"]; b.Digest != "sha256:"+sha("2\n") || b.Saved {
		t.Errorf("the base of f: %+v", b)
	}
	u = newUpper().file("f", "3\n", 0o644).file("del", "3\n", 0o644)
	w.want("the next change", u, map[string]string{"f": "", "del": ""})
	h.file("del", "h\n", 0o644)
	w.want("a new host file", u, map[string]string{"f": "", "del": conflictHostNew})
	// An Observe of an old diff does not replace a newer record.
	b := w.st.Base["f"]
	b.Digest = "sha256:" + sha("new\n")
	w.st.Base["f"] = b
	w.st.Observe(d, time.Now())
	if w.st.Base["f"] != b {
		t.Errorf("Observe replaced a newer record: %+v", w.st.Base["f"])
	}
}

func TestBaseHostEditedNote(t *testing.T) {
	h := newHost(t).file("before", "1\n", 0o644).file("while", "1\n", 0o644)
	w := newWatch(t, h)
	started := time.Now()
	settle()
	h.file("while", "2\n", 0o644)
	w.scan(newUpper())
	u := newUpper().file("before", "g\n", 0o644).file("while", "g\n", 0o644)
	w.scan(u)
	d := compare(t, h, u, CompareOptions{State: w.st, Started: started})
	for p, want := range map[string]bool{"before": false, "while": true} {
		c := byPath(d)[p]
		if got := slices.Contains(c.Notes, NoteHostEdited); got != want || c.Conflict != "" {
			t.Errorf("%s: the notes %q, conflict %q", p, c.Notes, c.Conflict)
		}
	}
	// Apply tells it too.
	for _, dry := range []bool{true, false} {
		res, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{DryRun: dry}, ApplyOptions{State: w.st})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Items) != 2 || res.Applied != 2 || res.Items[0].Reason != "" || res.Items[1].Reason != reasonHostEdited {
			t.Errorf("dry run %v: %+v", dry, res)
		}
	}
	u = newUpper().file("before", "g2\n", 0o644).file("while", "g2\n", 0o644)
	d = compare(t, h, u, CompareOptions{State: w.st, Started: started})
	if c := byPath(d)["while"]; slices.Contains(c.Notes, NoteHostEdited) {
		t.Errorf("the note stays after an apply: %q", c.Notes)
	}
}

func TestBaseSave(t *testing.T) {
	h := newHost(t).file("text", "text\n", 0o644).file("bin", "a\x00b", 0o644).
		file("large", strings.Repeat("x", int(MaxBaseFileBytes)+1), 0o644).file("limit", strings.Repeat("y", int(MaxBaseFileBytes)), 0o644).
		file("secret", "s", 0o644)
	w := newWatch(t, h)
	u := newUpper()
	for _, p := range []string{"text", "bin", "large", "limit", "secret"} {
		u.file(p, "g\n", 0o644)
	}
	refuse := sha("s")
	if _, err := w.st.Record(context.Background(), u.entries, RecordOptions{Root: h.root, Started: time.Now(),
		Save: func(sum string, data []byte) bool { return sum != refuse && w.saves.save(sum, data) }}); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{"text": true, "bin": false, "large": false, "limit": true, "secret": false} {
		b := w.st.Base[p]
		if b.Saved != want || !strings.HasPrefix(b.Digest, "sha256:") {
			t.Errorf("%s: %+v, want saved %v", p, b, want)
		}
	}
	if uses := w.st.Contents(); len(w.saves) != 2 || len(uses) != 2 || !uses[sha("text\n")] {
		t.Errorf("%d saved files", len(w.saves))
	}
	// The limit of one sandbox.
	w.st.Base["huge"] = Base{Type: TypeFile, Digest: "sha256:" + sha("huge"), Size: MaxBaseBytes, Saved: true}
	h.file("more", "more\n", 0o644)
	w.scanAt(newUpper().file("more", "g\n", 0o644), time.Now(), true)
	if b := w.st.Base["more"]; b.Saved || b.Digest == "" {
		t.Errorf("after the limit: %+v", b)
	}
}

// A host file that nobody hashed counts as the same while its size and its
// change time are the same.
func TestBaseNoDigest(t *testing.T) {
	h := newHost(t).file("f", "1\n", 0o644)
	w := newWatch(t, h)
	u := newUpper().file("f", "g\n", 0o644)
	w.scan(u)
	b := w.st.Base["f"]
	b.Digest = ""
	w.st.Base["f"] = b
	w.want("no host change", u, map[string]string{"f": ""})
	settle()
	h.file("f", "2\n", 0o644)
	w.want("a host change", u, map[string]string{"f": conflictHostChanged})
}

func TestBaseJSON(t *testing.T) {
	st := &State{ScannedAt: time.Unix(5, 6).UTC(), Boot: time.Unix(7, 0).UTC(), Base: map[string]Base{
		"a": {Type: TypeFile, Digest: "sha256:" + sha("a"), Mode: 0o644, Size: 1, Time: 2, After: 3, Changed: true, Hides: true, Made: true, Saved: true},
	}}
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var got State
	if err := json.Unmarshal(data, &got); err != nil || !reflect.DeepEqual(&got, st) {
		t.Errorf("round trip: %+v, %v", got, err)
	}
	c := st.Clone()
	c.Base["b"] = Base{}
	if len(st.Base) != 1 {
		t.Error("Clone shares the base records")
	}
	for _, b := range []Base{{Type: "x"}, {Digest: "sha256:x"}, {Size: -1}} {
		if CheckBase(b) == nil {
			t.Errorf("CheckBase accepted %+v", b)
		}
	}
}

func TestComparePaths(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	name := func() string {
		var b strings.Builder
		for range 1 + rnd.Intn(3) {
			if b.Len() > 0 {
				b.WriteByte('/')
			}
			for range 1 + rnd.Intn(3) {
				b.WriteByte("a!~z.\xff"[rnd.Intn(6)])
			}
		}
		return b.String()
	}
	for range 5000 {
		a, b := name(), name()
		if got, want := comparePaths(a, b), strings.Compare(pathKey(a), pathKey(b)); got != want {
			t.Fatalf("comparePaths(%q, %q) = %d, want %d", a, b, got, want)
		}
	}
}

// FuzzRecord records lists of a hostile guest. Record must give no error for
// a checked list, must never change the host, and must give Compare a record
// for each change that apply can do.
func FuzzRecord(f *testing.F) {
	h := newHost(f)
	h.file("a", "host a\n", 0o644).file("d/x", "x\n", 0o644).file("d/y", "y\n", 0o755).mkdir("e", 0o755)
	if !testingWindows() {
		h.link("l", "a")
	}
	before := snapshot(f, h.dir)
	f.Add([]byte("\x00\x00a\x00guest a\n\x01\x20d\n\x00\x01d/z\x00z\n\x03\x00e\n"), []byte("\x03\x00d\n"))
	f.Add([]byte("\x01\x20n\n\x00\x00n/f\x00x\n"), []byte("\x01\x00n\n\x00\x00n/f\x00y\n"))
	f.Fuzz(func(t *testing.T, one, two []byte) {
		st := &State{ScannedAt: time.Now()}
		for i, data := range [][]byte{one, two} {
			u := fuzzEntries(data)
			for _, e := range u.entries {
				if guestproto.CheckReviewEntry(e) != nil {
					return
				}
			}
			if _, err := st.Record(context.Background(), u.entries, RecordOptions{Root: h.root, Started: time.Now(), Save: saves{}.save}); err != nil {
				t.Fatalf("list %d: %v", i, err)
			}
			for p, b := range st.Base {
				if err := CheckBase(b); err != nil {
					t.Fatalf("the record of %q: %v", p, err)
				}
			}
			d, err := Compare(context.Background(), u.entries, CompareOptions{Root: h.root, State: st})
			if err != nil {
				return
			}
			for _, c := range d.Changes {
				if _, _, ok := st.base(c.Path); !ok && c.Refused == "" {
					t.Fatalf("no record for the change %q", c.Path)
				}
			}
			st.Observe(d, time.Now())
		}
		if after := snapshot(t, h.dir); !reflect.DeepEqual(after, before) {
			t.Fatal("Record changed the host")
		}
	})
}

func TestIsBinary(t *testing.T) {
	if isBinary(nil) || isBinary(bytes.Repeat([]byte("a"), BinaryProbeBytes+1)) || !isBinary([]byte("\x00")) ||
		isBinary(append(bytes.Repeat([]byte("a"), BinaryProbeBytes), 0)) {
		t.Error("isBinary does not find a NUL byte in the first bytes, and only there")
	}
}
