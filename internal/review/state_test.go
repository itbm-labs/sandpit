package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func TestPruneList(t *testing.T) {
	var nilState *State
	if nilState.PruneList() != nil {
		t.Error("PruneList of a nil state is not nil")
	}
	st := &State{
		Applied: map[string]Record{
			"b/file":   {Type: guestproto.ReviewFile, Guest: "sha256:" + sha("b"), Host: "sha256:" + sha("b")},
			"b":        {Type: guestproto.ReviewDirectory, Guest: "dir"},
			"a.link":   {Type: guestproto.ReviewSymlink, Guest: "sha256:" + sha("t"), Link: "t"},
			"gone":     {Type: guestproto.ReviewWhiteout, Guest: DigestAbsent, Host: DigestAbsent},
			"nohash":   {Type: guestproto.ReviewFile},
			"raw?":     {Type: guestproto.ReviewFile, Guest: "sha256:" + sha("r"), RawName: true},
			"../bad":   {Type: guestproto.ReviewFile, Guest: "sha256:" + sha("x")},
			"badsum":   {Type: guestproto.ReviewFile, Guest: "sha256:XYZ"},
			"nolink":   {Type: guestproto.ReviewSymlink},
			"both":     {Type: guestproto.ReviewFile, Guest: "sha256:" + sha("applied")},
			"b-c/file": {Type: guestproto.ReviewFile, Guest: "sha256:" + sha("c")},
		},
		Discarded: map[string]Record{
			"both": {Type: guestproto.ReviewFile, Guest: "sha256:" + sha("discarded")},
			"disc": {Type: guestproto.ReviewWhiteout, Guest: DigestAbsent},
		},
	}
	got := st.PruneList()
	want := []guestproto.ReviewPrune{
		{Path: "a.link", Type: guestproto.ReviewSymlink, Link: "t"},
		{Path: "b", Type: guestproto.ReviewDirectory},
		{Path: "b/file", Type: guestproto.ReviewFile, SHA256: sha("b")},
		{Path: "b-c/file", Type: guestproto.ReviewFile, SHA256: sha("c")},
		{Path: "both", Type: guestproto.ReviewFile, SHA256: sha("discarded")},
		{Path: "disc", Type: guestproto.ReviewWhiteout},
		{Path: "gone", Type: guestproto.ReviewWhiteout},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("PruneList:\n got %+v\nwant %+v", got, want)
	}
	if _, err := guestproto.MarshalReviewPrune(got); err != nil {
		t.Errorf("MarshalReviewPrune: %v", err)
	}
}

func TestPrunedState(t *testing.T) {
	at := time.Unix(1_700_000_000, 0).UTC()
	list := []guestproto.ReviewPrune{
		{Path: "a.link", Type: guestproto.ReviewSymlink, Link: "t"},
		{Path: "b", Type: guestproto.ReviewDirectory},
		{Path: "b/file", Type: guestproto.ReviewFile, SHA256: sha("b")},
		{Path: "gone", Type: guestproto.ReviewWhiteout},
	}
	bad := []guestproto.ReviewPrune{
		{Path: "../bad", Type: guestproto.ReviewWhiteout},
		{Path: "nohash", Type: guestproto.ReviewFile},
	}
	st := PrunedState(slices.Concat(bad, list), at)
	if got := st.PruneList(); !reflect.DeepEqual(got, list) {
		t.Errorf("PruneList:\n got %+v\nwant %+v", got, list)
	}
	if len(st.Applied) != 0 || !st.AppliedAt.Equal(at) {
		t.Errorf("state %+v", st)
	}
	for _, l := range [][]guestproto.ReviewPrune{nil, bad} {
		if st := PrunedState(l, at); !reflect.DeepEqual(st, &State{}) {
			t.Errorf("state of %+v: %+v", l, st)
		}
	}
}

func TestPruneListLimits(t *testing.T) {
	// The number of items.
	st := &State{Applied: map[string]Record{}}
	for i := 0; i < guestproto.MaxReviewPrune+10; i++ {
		st.Applied["f"+strconv.Itoa(i)] = Record{Type: guestproto.ReviewWhiteout}
	}
	if got := st.PruneList(); len(got) != guestproto.MaxReviewPrune {
		t.Errorf("PruneList gave %d items, want %d", len(got), guestproto.MaxReviewPrune)
	}

	// The size of the file.
	st = &State{Applied: map[string]Record{}}
	name := strings.Repeat("n", guestproto.MaxReviewName)
	dir := strings.Repeat(name+"/", 15)
	link := strings.Repeat("t", guestproto.MaxReviewPath)
	for i := 0; i < 1000; i++ {
		st.Applied[dir+strconv.Itoa(i)] = Record{Type: guestproto.ReviewSymlink, Link: link}
	}
	got := st.PruneList()
	if len(got) == 0 || len(got) == 1000 {
		t.Fatalf("PruneList gave %d items", len(got))
	}
	b, err := guestproto.MarshalReviewPrune(got)
	if err != nil {
		t.Fatalf("MarshalReviewPrune: %v", err)
	}
	if len(b) > guestproto.MaxReviewPruneFile {
		t.Errorf("the prune list has %d bytes", len(b))
	}
}

func TestObserve(t *testing.T) {
	needUnix(t)
	h := newHost(t).file("kept", "host", 0o644)
	u := newUpper().file("kept", "guest", 0o644).file("new", "n", 0o644)
	at := time.Date(2026, 12, 6, 10, 42, 0, 0, time.UTC)
	newState := func() *State {
		return &State{
			Applied:   map[string]Record{"kept": {Type: guestproto.ReviewFile}, "pruned": {Type: guestproto.ReviewFile}},
			Discarded: map[string]Record{"new": {Type: guestproto.ReviewFile}, "gone": {Type: guestproto.ReviewWhiteout}},
			Pending:   7,
		}
	}

	st := newState()
	d := compare(t, h, u, CompareOptions{State: st})
	st.Observe(d, at)
	if _, ok := st.Applied["pruned"]; ok {
		t.Error("Observe kept a record with no upper entry")
	}
	if _, ok := st.Discarded["gone"]; ok {
		t.Error("Observe kept a discard record with no upper entry")
	}
	if _, ok := st.Applied["kept"]; !ok {
		t.Error("Observe dropped a record with an upper entry")
	}
	if st.Pending != len(d.Changes) || !st.CheckedAt.Equal(at) {
		t.Errorf("Pending = %d, CheckedAt = %v", st.Pending, st.CheckedAt)
	}

	st = newState()
	d = compare(t, h, u, CompareOptions{State: st, Truncated: true, Paths: []string{"new"}})
	st.Observe(d, at)
	if len(st.Applied) != 2 || len(st.Discarded) != 2 {
		t.Error("Observe dropped records after a truncated list")
	}
	if st.Pending != 7 || !st.CheckedAt.IsZero() {
		t.Error("Observe changed Pending after a diff with a path filter")
	}

	var nilState *State
	nilState.Observe(d, at)
	st.Observe(nil, at)
}

// Folders is the part of Pending that is only folders with other changes in
// them, after a check and after an apply, with all changes and with a path
// filter.
func TestStateFolders(t *testing.T) {
	needUnix(t)
	at := time.Date(2026, 12, 6, 10, 42, 0, 0, time.UTC)
	u := newUpper().dir("a", 0o755).dir("a/b", 0o755).file("a/b/c.txt", "c\n", 0o644).file("a/d.txt", "d\n", 0o644).
		dir("empty", 0o755).dir("was-file", 0o755).file("top.txt", "t\n", 0o644)
	for _, filtered := range []bool{false, true} {
		h := newHost(t).file("was-file", "x", 0o644)
		st := &State{}
		st.Observe(compare(t, h, u, CompareOptions{State: st}), at)
		// The folders are a and a/b. The empty folder is a change that the
		// user sees. A folder that replaced a file is not only a folder.
		if st.Pending != 7 || st.Folders != 2 || st.Files() != 5 {
			t.Fatalf("after the check: %d changes, %d folders, %d files", st.Pending, st.Folders, st.Files())
		}
		o := CompareOptions{State: st}
		paths := []string{"a/b", "empty"}
		if filtered {
			o.Paths = paths
		}
		d := compare(t, h, u, o)
		if _, err := Apply(context.Background(), d, h.root, &fetcher{u: u}, ApplyRequest{Paths: paths}, applyOpts(st)); err != nil {
			t.Fatal(err)
		}
		left := &State{}
		left.Observe(compare(t, h, u, CompareOptions{State: st}), at)
		if st.Files() != left.Files() || st.Files() != 3 || st.Folders < 0 || st.Folders > st.Pending {
			t.Errorf("filtered %v: %d of %d changes are files after the apply, want %d", filtered, st.Files(), st.Pending, left.Files())
		}
	}
	if n := (*State)(nil).Files(); n != 0 {
		t.Errorf("a nil state has %d files", n)
	}
	// A state file of an older daemon has no number of folders.
	if n := (&State{Pending: 5}).Files(); n != 5 {
		t.Errorf("Files = %d, want 5", n)
	}
}

func TestStateJSON(t *testing.T) {
	at := time.Date(2026, 12, 6, 10, 42, 0, 0, time.UTC)
	st := &State{
		Applied:   map[string]Record{"a": {Type: guestproto.ReviewFile, Guest: "sha256:" + sha("a"), Host: "sha256:" + sha("a"), At: at}},
		Discarded: map[string]Record{"l": {Type: guestproto.ReviewSymlink, Link: "t", RawName: true}},
		Pending:   2,
		CheckedAt: at,
		AppliedAt: at,
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var back State
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(st, &back) {
		t.Errorf("round trip:\n got %+v\nwant %+v", back, st)
	}
	b, err = json.Marshal(&State{})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"pending":0}` {
		t.Errorf("empty state = %s", b)
	}

	c := st.Clone()
	c.Applied["b"] = Record{}
	c.Discarded["m"] = Record{}
	if len(st.Applied) != 1 || len(st.Discarded) != 1 {
		t.Error("Clone shares the maps")
	}
	var nilState *State
	if nilState.Clone() != nil {
		t.Error("Clone of nil is not nil")
	}
}

// TestUndo puts older host files back after an apply: the changes wait for
// an apply again, with no conflict, and the next start keeps them.
func TestUndo(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for p, s := range map[string]string{"sub/a": "old", "same": "x", "other": "changed by the user"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	digest := func(s string) string { sum := sha256.Sum256([]byte(s)); return "sha256:" + hex.EncodeToString(sum[:]) }
	file := func(s string) Record { return Record{Type: guestproto.ReviewFile, Guest: digest(s), Host: digest(s)} }
	st := &State{Applied: map[string]Record{
		"sub":   {Type: guestproto.ReviewDirectory, Guest: "dir", Host: "dir"},
		"sub/a": file("new"),
		"new/b": file("b"),
		"new":   {Type: guestproto.ReviewDirectory, Guest: "dir", Host: "dir"},
		"same":  file("x"),
		"other": file("applied"),
	}}
	st.Base = map[string]Base{"sub/a": {Type: TypeFile, Digest: digest("new")}, "new": {Type: TypeDir, Digest: "dir", Made: true}}
	was := &State{Base: map[string]Base{"new/b": {Digest: DigestAbsent, After: 7}}}
	got, n, err := st.Undo(t.Context(), root, []string{"sub/a", "new/b", "same"}, was)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("Undo changed %d records", n)
	}
	for p, want := range map[string]string{"sub": "dir", "sub/a": digest("old"), "new/b": DigestAbsent, "new": DigestAbsent, "same": digest("x"), "other": digest("applied")} {
		r := got.Applied[p]
		undone := p == "sub/a" || p == "new/b" || p == "new"
		if r.Host != want || r.Undone != undone {
			t.Errorf("%s: record %+v, want the host digest %s", p, r, want)
		}
	}
	for _, it := range got.PruneList() {
		if it.Path == "sub/a" || it.Path == "new/b" || it.Path == "new" {
			t.Errorf("the next start removes %s", it.Path)
		}
	}
	if st.Applied["sub/a"].Undone || st.Base["sub/a"].Digest != digest("new") {
		t.Error("Undo changed its receiver")
	}
	// The base is the record of before the apply, or the host version now.
	if b := got.Base["sub/a"]; b.Type != TypeFile || b.Digest != digest("old") || b.Size != 3 {
		t.Errorf("the base of a changed file is %+v", b)
	}
	if b := got.Base["new"]; b.Type != "" || b.Digest != DigestAbsent || !b.Made {
		t.Errorf("the base of a removed folder is %+v", b)
	}
	if b := got.Base["new/b"]; b != was.Base["new/b"] {
		t.Errorf("the base with a record of the older state is %+v", b)
	}
	if e := (guestproto.ReviewEntry{Path: "sub/a", Type: guestproto.ReviewFile}); got.Applied["sub/a"].syncable(&e) || !got.Applied["same"].syncable(&e) {
		t.Error("the host version of an undone change replaces the file of the sandbox, or no version does")
	}
	// The way back: the host has the applied version again.
	if err := os.WriteFile(filepath.Join(dir, "sub/a"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if back, n, err := got.Undo(t.Context(), root, []string{"sub/a"}, nil); err != nil || n != 1 || back.Applied["sub/a"].Undone || back.Base["sub/a"].Digest != digest("new") {
		t.Errorf("the way back gives %+v, %d, %v", back.Applied["sub/a"], n, err)
	}
	if got, n, err := (*State)(nil).Undo(t.Context(), root, []string{"a"}, nil); got != nil || n != 0 || err != nil {
		t.Errorf("Undo of no state gives %v, %d, %v", got, n, err)
	}
}
