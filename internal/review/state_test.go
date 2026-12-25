package review

import (
	"context"
	"encoding/json"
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
