package review

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// versions gives the host versions of the sandbox with the upper layer u.
func (w *watch) versions(u *upper, o HostVersionsOptions) ([]HostVersion, bool) {
	w.t.Helper()
	o.Root = w.h.root
	if o.MaxFiles == 0 {
		o.MaxFiles, o.MaxBytes = 100, guestproto.MaxReviewSyncBytes
	}
	// A scan has no SHA-256.
	list := slices.Clone(u.entries)
	for i := range list {
		list[i].SHA256 = ""
	}
	out, more, err := w.st.HostVersions(context.Background(), list, o)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, v := range out {
		if err := guestproto.CheckReviewSync(v.Item); err != nil {
			w.t.Errorf("the item of %s: %v", v.Item.Path, err)
		}
	}
	return out, more
}

// without gives u without the entry p.
func (u *upper) without(p string) *upper {
	u.entries = slices.DeleteFunc(u.entries, func(e guestproto.ReviewEntry) bool { return e.Path == p })
	return u
}

// versionText gives the path and the content of each version, or "-" for a
// removal.
func versionText(list []HostVersion) map[string]string {
	m := map[string]string{}
	for _, v := range list {
		m[v.Item.Path] = string(v.Data)
		if v.Item.Remove {
			m[v.Item.Path] = "-"
		}
	}
	return m
}

func (w *watch) wantVersions(what string, u *upper, want map[string]string) []HostVersion {
	w.t.Helper()
	list, _ := w.versions(u, HostVersionsOptions{})
	if got := versionText(list); !reflect.DeepEqual(got, want) {
		w.t.Errorf("%s: %q, want %q", what, got, want)
	}
	return list
}

func TestHostVersions(t *testing.T) {
	h := newHost(t).file("a", "1\n", 0o644).file("m", "1\n2\n3\n", 0o644).file("gone", "1\n", 0o644).file("other", "1\n", 0o644).file("mode", "1\n", 0o644)
	w := newWatch(t, h)
	started := time.Now()
	u := newUpper().file("a", "g\n", 0o644).file("m", "1\n2\nG\n", 0o644).whiteout("gone").file("other", "g\n", 0o644).file("mode", "g\n", 0o644).
		dir("d", 0o755).file("d/new", "n\n", 0o600).link("l", "a")
	w.scan(u)
	h.file("m", "H\n2\n3\n", 0o644)
	w.wantVersions("before the apply", u, map[string]string{})
	if r := w.apply(u, ApplyRequest{Paths: []string{"a", "m", "gone", "mode", "d", "l"}, Merge: true}); r.Conflicts != 0 || r.Applied != 7 {
		t.Fatalf("apply %+v", r)
	}
	// The sandbox does not have the result of the merge.
	list := w.wantVersions("after the apply", u, map[string]string{"m": "H\n2\nG\n"})
	if len(list) != 1 || list[0].Item.Have != sha("1\n2\nG\n") || list[0].Item.Mode != 0o644 {
		t.Fatalf("the item %+v", list)
	}
	w.st.TakeHost(list[0], time.Now(), w.saves.save)
	u.without("m").file("m", "H\n2\nG\n", 0o644)
	w.wantVersions("after the sandbox took the merge", u, map[string]string{})
	if b := w.st.Base["m"]; b.Guest != "" || b.Digest != "sha256:"+sha("H\n2\nG\n") || !b.Saved || b.Changed {
		t.Errorf("the record %+v", b)
	}
	w.want("the diff after the merge", u, map[string]string{"other": ""})
	// The merge is no edit of the user.
	u.without("m").file("m", "H\n2\nG2\n", 0o644)
	if d := compare(t, h, u, CompareOptions{State: w.st, Paths: []string{"m"}, Started: started}); len(d.Changes) != 1 || len(d.Changes[0].Notes) != 0 {
		t.Errorf("the notes after the merge: %+v", d.Changes)
	}
	u.without("m").file("m", "H\n2\nG\n", 0o644)

	// The host changes files of the apply, and one that the user did not
	// apply.
	settle()
	h.file("a", "host\n", 0o644).file("gone", "back\n", 0o600).file("other", "host\n", 0o644)
	if err := os.Chmod(filepath.Join(h.dir, "mode"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(h.dir, "d", "new")); err != nil {
		t.Fatal(err)
	}
	list = w.wantVersions("after the host changes", u, map[string]string{"a": "host\n", "gone": "back\n", "mode": "g\n", "d/new": "-"})
	for _, v := range list {
		want := guestproto.ReviewSync{Path: v.Item.Path, Time: v.Item.Time}
		switch v.Item.Path {
		case "a":
			want.Have, want.SHA256, want.Size, want.Mode = sha("g\n"), sha("host\n"), 5, 0o644
		case "gone":
			want.SHA256, want.Size, want.Mode = sha("back\n"), 5, 0o600
		case "mode":
			want.Have, want.SHA256, want.Size, want.Mode = sha("g\n"), sha("g\n"), 2, 0o755
		case "d/new":
			want.Have, want.Remove = sha("n\n"), true
		}
		if v.Item != want || v.Item.Remove != (v.Item.Time == 0) {
			t.Errorf("the item %+v, want %+v", v.Item, want)
		}
		w.st.TakeHost(v, time.Now(), w.saves.save)
	}
	taken := newUpper().file("a", "host\n", 0o644).file("m", "H\n2\nG\n", 0o644).file("gone", "back\n", 0o600).file("other", "g\n", 0o644).file("mode", "g\n", 0o755).
		dir("d", 0o755).link("l", "a")
	w.scan(taken)
	w.want("the diff after the host versions", taken, map[string]string{"other": conflictHostChanged})
	if _, ok := w.st.Applied["d/new"]; ok {
		t.Error("the record of the removed file stays")
	}
	// The next start removes the entries that the sandbox took.
	prune := map[string]string{}
	for _, p := range w.st.PruneList() {
		prune[p.Path] = p.SHA256
	}
	if want := map[string]string{"a": sha("host\n"), "d": "", "gone": sha("back\n"), "l": "", "m": sha("H\n2\nG\n"), "mode": sha("g\n")}; !reflect.DeepEqual(prune, want) {
		t.Errorf("the prune list %q, want %q", prune, want)
	}
	// The sandbox goes on from the host version: no conflict, but a note.
	taken.without("a").file("a", "host\ng2\n", 0o644)
	d := compare(t, h, taken, CompareOptions{State: w.st, Paths: []string{"a"}})
	if len(d.Changes) != 1 || d.Changes[0].Conflict != "" {
		t.Errorf("the next change of the sandbox: %+v", d.Changes)
	}
	// A change of the host after it is in conflict.
	settle()
	h.file("a", "host2\n", 0o644)
	w.want("the host changes the file again", taken, map[string]string{"a": conflictAfterApply, "other": conflictHostChanged})
}

func TestHostVersionsLimits(t *testing.T) {
	h := newHost(t)
	for i := range 4 {
		h.file(fmt.Sprint("f", i), "1\n", 0o644)
	}
	w := newWatch(t, h)
	u := newUpper()
	for i := range 4 {
		u.file(fmt.Sprint("f", i), "g\n", 0o644)
	}
	w.scan(u)
	w.apply(u, ApplyRequest{})
	h.file("f0", "0\n", 0o644).file("f1", "11\n", 0o644).file("f2", "2\n", 0o644)
	if err := os.Truncate(filepath.Join(h.dir, "f3"), guestproto.MaxReviewSyncBytes+1); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		files int
		bytes int64
		want  map[string]string
		more  bool
	}{
		{10, 100, map[string]string{"f0": "0\n", "f1": "11\n", "f2": "2\n"}, false},
		{2, 100, map[string]string{"f0": "0\n", "f1": "11\n"}, true},
		{3, 100, map[string]string{"f0": "0\n", "f1": "11\n", "f2": "2\n"}, true},
		{10, 5, map[string]string{"f0": "0\n", "f1": "11\n"}, true},
	} {
		list, more := w.versions(u, HostVersionsOptions{MaxFiles: c.files, MaxBytes: c.bytes})
		if got := versionText(list); !reflect.DeepEqual(got, c.want) || more != c.more {
			t.Errorf("%d files, %d bytes: %q %v, want %q %v", c.files, c.bytes, got, more, c.want, c.more)
		}
	}
	// The caller tells which versions it knows.
	seen := map[string]HostKey{}
	note := func(p string, k HostKey) { seen[p] = k }
	known := func(p string, k HostKey) bool { return seen[p] == k }
	list, _ := w.versions(u, HostVersionsOptions{Same: note, Seen: known})
	if _, ok := seen["f3"]; !ok || len(seen) != 1 {
		t.Errorf("the paths with no version to send: %v", seen)
	}
	for _, v := range list {
		note(v.Item.Path, v.Key)
	}
	if list, _ := w.versions(u, HostVersionsOptions{Same: note, Seen: known}); len(list) != 0 {
		t.Errorf("known versions again: %q", versionText(list))
	}
	settle()
	h.file("f1", "22\n", 0o644)
	u.without("f2").file("f2", "g\n", 0o644)
	u.entries[len(u.entries)-1].Since++
	if list, _ := w.versions(u, HostVersionsOptions{Same: note, Seen: known}); !reflect.DeepEqual(versionText(list), map[string]string{"f1": "22\n", "f2": "2\n"}) {
		t.Errorf("after new writes: %q", versionText(list))
	}
}

// HostVersions follows no link of the host, and it gives nothing for an entry
// that is not the applied one.
func TestHostVersionsSkips(t *testing.T) {
	h := newHost(t).file("a", "1\n", 0o644).file("dir/f", "1\n", 0o644).file("real/f", "secret\n", 0o644).file("w", "1\n", 0o644).file("x", "1\n", 0o644).file("sub/f", "1\n", 0o644)
	w := newWatch(t, h)
	u := newUpper().file("a", "g\n", 0o644).dir("dir", 0o755).file("dir/f", "g\n", 0o644).file("w", "g\n", 0o644).file("x", "g\n", 0o644).dir("sub", 0o755).file("sub/f", "g\n", 0o644)
	w.scan(u)
	w.apply(u, ApplyRequest{})
	for _, p := range []string{"a", "dir", "sub"} {
		if err := os.RemoveAll(filepath.Join(h.dir, p)); err != nil {
			t.Fatal(err)
		}
	}
	h.link("a", "real/f").link("dir", "real").file("w", "host\n", 0o644).file("x", "host\n", 0o644)
	// The sandbox removed w after the apply, and the user discarded x.
	u.without("w").whiteout("w")
	w.st.Discarded = map[string]Record{"x": w.st.Applied["x"]}
	w.wantVersions("links, a removed folder, another type and a discarded path", u, map[string]string{})

	// An empty workspace can be a volume that is not there now.
	h = newHost(t).file("a", "1\n", 0o644).file("b", "1\n", 0o644)
	w = newWatch(t, h)
	u = newUpper().file("a", "g\n", 0o644).file("b", "g\n", 0o644)
	w.scan(u)
	w.apply(u, ApplyRequest{})
	if err := os.Remove(filepath.Join(h.dir, "a")); err != nil {
		t.Fatal(err)
	}
	w.wantVersions("one removed file", u, map[string]string{"a": "-"})
	if err := os.Remove(filepath.Join(h.dir, "b")); err != nil {
		t.Fatal(err)
	}
	w.wantVersions("an empty workspace", u, map[string]string{})
}
