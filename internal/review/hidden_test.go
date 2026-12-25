package review

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// hiddenWatch is a sandbox that removed the folder gone and replaced the
// folder src.
func hiddenWatch(t *testing.T) (*host, *watch, *upper) {
	t.Helper()
	h := newHost(t)
	for _, p := range []string{"gone/a", "gone/sub/b", "src/login.js", "src/kept", "a.txt"} {
		h.file(p, p+"\n", 0o644)
	}
	w := newWatch(t, h)
	u := newUpper().whiteout("gone").opaque("src", 0o755).file("src/kept", "new\n", 0o644).file("a.txt", "new\n", 0o644)
	w.scan(u)
	w.want("before", u, map[string]string{"gone": "", "gone/a": "", "gone/sub": "", "gone/sub/b": "", "src/login.js": "", "src/kept": "", "a.txt": ""})
	return h, w, u
}

// conflictPaths gives the paths of the changes that are in conflict.
func (w *watch) conflictPaths(u *upper) []string {
	var out []string
	for p, c := range w.conflicts(u) {
		if c != "" {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// A restore of a checkpoint after an apply writes the files that the sandbox
// removed again. They are the files that the sandbox knew, so the change that
// waits again has no conflict.
func TestUndoHidden(t *testing.T) {
	changed := []string{"gone/a", "gone/sub/b", "src/login.js", "src/kept", "a.txt"}
	// apply does the work of an apply of u, and restore writes the files of
	// before again.
	apply := func(h *host, w *watch) {
		if err := os.RemoveAll(h.dir + "/gone"); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(h.dir + "/src/login.js"); err != nil {
			t.Fatal(err)
		}
		h.file("src/kept", "new\n", 0o644).file("a.txt", "new\n", 0o644)
		file := func() Record {
			return Record{Type: guestproto.ReviewFile, Guest: "sha256:" + sha("new\n"), Host: "sha256:" + sha("new\n")}
		}
		w.st.Applied = map[string]Record{
			"gone": {Type: guestproto.ReviewWhiteout, Guest: DigestAbsent, Host: DigestAbsent},
			"src":  {Type: guestproto.ReviewDirectory, Guest: "dir", Host: "dir"}, "src/kept": file(), "a.txt": file(),
		}
		settle()
	}
	restore := func(h *host, w *watch, was *State) int {
		for _, p := range changed {
			h.file(p, p+"\n", 0o644)
		}
		st, n, err := w.st.Undo(t.Context(), h.root, changed, was)
		if err != nil {
			t.Fatal(err)
		}
		w.st = st
		return n
	}

	h, w, u := hiddenWatch(t)
	was := w.st.Clone()
	if was.CheckHidden(t.Context(), h.root) {
		t.Errorf("CheckHidden found a change of the host: %+v", was.Base)
	}
	apply(h, w)
	if n := restore(h, w, was); n == 0 {
		t.Error("Undo changed no record")
	}
	if got := w.conflictPaths(u); len(got) != 0 {
		t.Errorf("after the restore, %q are in conflict", got)
	}
	// A later change of the host is in conflict again.
	settle()
	settle()
	h.file("src/login.js", "host\n", 0o644)
	if got := w.conflictPaths(u); !slices.Equal(got, []string{"src/login.js"}) {
		t.Errorf("after a change of the host, %q are in conflict", got)
	}

	// The host changed a file under the removed folder before the checkpoint,
	// and the user applied over it. The conflict comes back.
	h, w, u = hiddenWatch(t)
	settle()
	h.file("gone/a", "gone/a\n", 0o644)
	was = w.st.Clone()
	if !was.CheckHidden(t.Context(), h.root) || !was.Base["gone"].Stale || was.Base["src"].Stale {
		t.Errorf("CheckHidden gives %+v", was.Base)
	}
	apply(h, w)
	restore(h, w, was)
	if got := w.conflictPaths(u); !slices.Contains(got, "gone/a") || slices.Contains(got, "src/login.js") {
		t.Errorf("after a restore of a changed file, %q are in conflict", got)
	}

	// A file that the restore did not write stays in conflict.
	h, w, u = hiddenWatch(t)
	was = w.st.Clone()
	apply(h, w)
	h.file("src/user", "x", 0o644)
	restore(h, w, was)
	if got := w.conflictPaths(u); !slices.Contains(got, "src/user") {
		t.Errorf("a new file of the user is not in conflict: %q", got)
	}
}

// The files of a fork with a folder of its own have new times. Only a file
// that the host changed before the copy is in conflict.
func TestRehost(t *testing.T) {
	h, w, u := hiddenWatch(t)
	h.file("secret.env", "host\n", 0o600)
	settle()
	w.st.ScannedAt = time.Now()
	u.file("secret.env", "new\n", 0o600)
	w.scan(u)
	from := w.st

	copyHost := func() *watch {
		dst := newHost(t)
		for _, p := range []string{"gone/a", "gone/sub/b", "src/login.js", "src/kept", "a.txt"} {
			dst.file(p, p+"\n", 0o644)
		}
		return &watch{t: t, h: dst, st: from.Clone(), saves: w.saves}
	}
	f := copyHost()
	if len(f.conflictPaths(u)) == 0 {
		t.Error("the test does not show the conflicts of a copy")
	}
	f.st.CheckHidden(t.Context(), h.root)
	f.st.Rehost(t.Context(), f.h.root, func(p string) bool { return p == "secret.env" })
	if got := f.conflictPaths(u); len(got) != 0 {
		t.Errorf("in the copy, %q are in conflict", got)
	}
	if from.Base["secret.env"].Digest == DigestAbsent {
		t.Error("Rehost changed the state of the source")
	}
	settle()
	settle()
	f.h.file("gone/a", "later\n", 0o644)
	if got := f.conflictPaths(u); !slices.Contains(got, "gone/a") || slices.Contains(got, "src/login.js") {
		t.Errorf("after a change in the copy, %q are in conflict", got)
	}

	settle()
	h.file("src/login.js", "host\n", 0o644)
	f = copyHost()
	f.st.CheckHidden(t.Context(), h.root)
	f.st.Rehost(t.Context(), f.h.root, func(string) bool { return false })
	if got := f.conflictPaths(u); !slices.Equal(got, []string{"secret.env", "src/login.js"}) {
		t.Errorf("in a copy of a changed host, %q are in conflict", got)
	}
}
