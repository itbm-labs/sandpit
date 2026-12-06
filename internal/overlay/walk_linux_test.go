//go:build linux

package overlay

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestWalkOrderAndTypes(t *testing.T) {
	tr := newTree(t, t.TempDir())
	tr.dir("b", 0o750)
	tr.file("b/z", "zz", 0o640)
	tr.dir("b/a", 0o755)
	tr.file("b/a/x", "", 0o600)
	tr.file("a-c", "data", 0o4755)
	tr.file("a", "hello", 0o644)
	tr.link("l", "../outside")
	tr.whiteout("w")
	tr.fifo("p")
	tr.dir("a.d", 0o1777)

	list, trunc := walkAll(t, tr.root, WalkOptions{})
	if trunc {
		t.Fatal("truncated")
	}
	want := []string{"a", "a-c", "a.d", "b", "b/a", "b/a/x", "b/z", "l", "p", "w"}
	if got := paths(list); !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %q, want %q", got, want)
	}
	byPath := map[string]Entry{}
	for _, e := range list {
		byPath[e.Path] = e
	}
	for p, want := range map[string]struct {
		typ  EntryType
		perm uint32
	}{
		"a": {TypeFile, 0o644}, "a-c": {TypeFile, 0o4755}, "a.d": {TypeDir, 0o1777}, "b": {TypeDir, 0o750},
		"b/a/x": {TypeFile, 0o600}, "l": {TypeSymlink, 0o777}, "w": {TypeWhiteout, 0}, "p": {TypeOther, 0o644},
	} {
		e := byPath[p]
		if e.Type != want.typ || e.Perm() != want.perm {
			t.Errorf("%s: type %s perm %o, want %s %o", p, e.Type, e.Perm(), want.typ, want.perm)
		}
		if e.Ino == 0 || e.ModTime.IsZero() || e.ChangeTime.IsZero() || e.RawName || e.Opaque || e.Redirect || e.Metacopy {
			t.Errorf("%s: %+v", p, e)
		}
	}
	if e := byPath["a"]; e.Size != 5 || e.UID != os.Geteuid() || e.Nlink != 1 {
		t.Errorf("a: %+v", e)
	}
	if e := byPath["l"]; e.Link != "../outside" {
		t.Errorf("l: link %q", e.Link)
	}
	if e := byPath["w"]; e.Rdev != 0 || e.Mode&unix.S_IFMT != unix.S_IFCHR {
		t.Errorf("w: %+v", e)
	}
}

// Walk never follows a symbolic link: not at an entry, and not to a folder
// in the upper layer or outside it.
func TestWalkNeverFollowsLinks(t *testing.T) {
	base := t.TempDir()
	out := newTree(t, filepath.Join(base, "outside"))
	out.file("sentinel", "secret", 0o644)
	tr := newTree(t, filepath.Join(base, "upper"))
	tr.dir("d", 0o755)
	tr.file("d/f", "x", 0o644)
	tr.link("in", "d")
	tr.link("out", out.root)
	tr.link("rel", "../outside")
	tr.link("self", ".")
	list, _ := walkAll(t, tr.root, WalkOptions{})
	want := []string{"d", "d/f", "in", "out", "rel", "self"}
	if got := paths(list); !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %q, want %q", got, want)
	}
}

func TestWalkOpaque(t *testing.T) {
	for _, userXattr := range prefixes() {
		t.Run(modeName(userXattr), func(t *testing.T) {
			own, other := xattrPrefix(userXattr), xattrPrefix(!userXattr)
			tr := newTree(t, t.TempDir())
			for _, d := range []string{"y", "x", "yes", "empty", "other"} {
				tr.dir(d, 0o755)
			}
			tr.xattr("y", own+"opaque", "y")
			tr.xattr("x", own+"opaque", "x")
			tr.xattr("yes", own+"opaque", "yes")
			tr.xattr("empty", own+"opaque", "")
			if os.Geteuid() == 0 {
				// The other prefix never counts.
				tr.xattr("other", other+"opaque", "y")
			}
			list, _ := walkAll(t, tr.root, WalkOptions{UserXattr: userXattr})
			for _, e := range list {
				if e.Opaque != (e.Path == "y") {
					t.Errorf("%s: opaque %v", e.Path, e.Opaque)
				}
			}
			m, _, _ := reviewAll(t, tr.root, ReviewOptions{UserXattr: userXattr})
			if !m["y"].Opaque || m["x"].Opaque || m["other"].Opaque {
				t.Errorf("review entries: %+v", m)
			}
		})
	}
}

func TestWalkXattrWhiteout(t *testing.T) {
	for _, userXattr := range prefixes() {
		t.Run(modeName(userXattr), func(t *testing.T) {
			own, other := xattrPrefix(userXattr), xattrPrefix(!userXattr)
			tr := newTree(t, t.TempDir())
			tr.dir("d", 0o755)
			tr.xattr("d", own+"opaque", "x")
			tr.file("d/wh", "", 0o644)
			tr.xattr("d/wh", own+"whiteout", "")
			tr.file("d/big", "data", 0o644)
			tr.xattr("d/big", own+"whiteout", "")
			tr.file("d/plain", "", 0o644)
			tr.file("d/other", "", 0o644)
			if os.Geteuid() == 0 {
				tr.xattr("d/other", other+"whiteout", "")
			}
			list, _ := walkAll(t, tr.root, WalkOptions{UserXattr: userXattr})
			types := map[string]EntryType{}
			for _, e := range list {
				types[e.Path] = e.Type
			}
			want := map[string]EntryType{"d": TypeDir, "d/wh": TypeWhiteout, "d/big": TypeFile, "d/plain": TypeFile, "d/other": TypeFile}
			if !reflect.DeepEqual(types, want) {
				t.Fatalf("types = %v, want %v", types, want)
			}
			m, _, _ := reviewAll(t, tr.root, ReviewOptions{UserXattr: userXattr})
			if m["d"].Opaque || m["d/wh"].Type != "whiteout" || m["d/wh"].Size != 0 || m["d/wh"].SHA256 != "" {
				t.Fatalf("review entries: %+v", m)
			}
		})
	}
}

func TestWalkRedirectAndMetacopy(t *testing.T) {
	for _, userXattr := range prefixes() {
		t.Run(modeName(userXattr), func(t *testing.T) {
			own := xattrPrefix(userXattr)
			tr := newTree(t, t.TempDir())
			tr.dir("d", 0o755)
			tr.xattr("d", own+"redirect", "/other")
			tr.file("m", "abc", 0o644)
			tr.xattr("m", own+"metacopy", "")
			tr.file("r", "abc", 0o644)
			tr.xattr("r", own+"redirect", "/x")
			list, _ := walkAll(t, tr.root, WalkOptions{UserXattr: userXattr})
			got := map[string][2]bool{}
			for _, e := range list {
				got[e.Path] = [2]bool{e.Redirect, e.Metacopy}
			}
			want := map[string][2]bool{"d": {true, false}, "m": {false, true}, "r": {true, false}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
			m, _, _ := reviewAll(t, tr.root, ReviewOptions{UserXattr: userXattr})
			for _, p := range []string{"d", "m", "r"} {
				if !m[p].Redirect {
					t.Errorf("%s: no redirect in the review entry", p)
				}
			}
		})
	}
}

func TestWalkExcludeAndSkip(t *testing.T) {
	tr := newTree(t, t.TempDir())
	tr.dir("home", 0o755)
	tr.dir("home/agent", 0o755)
	tr.dir("home/agent/.cache", 0o755)
	tr.file("home/agent/.cache/x", "x", 0o644)
	tr.file("home/agent/keep", "k", 0o644)
	tr.dir("skip", 0o755)
	tr.file("skip/a", "a", 0o644)
	tr.dir("t", 0o755)
	tr.file("t/a", "a", 0o644)
	tr.file("t/b", "b", 0o644)
	tr.file("t/c", "c", 0o644)
	tr.file("z", "z", 0o644)

	var got []string
	_, err := Walk(context.Background(), tr.root, WalkOptions{Exclude: []string{"/home/agent/.cache", "z/", "../../t/c"}},
		func(e Entry, _ func() (*os.File, error)) error {
			got = append(got, e.Path)
			switch e.Path {
			case "skip", "t/a":
				return fs.SkipDir
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"home", "home/agent", "home/agent/keep", "skip", "t", "t/a"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %q, want %q", got, want)
	}
	got = nil
	trunc, err := Walk(context.Background(), tr.root, WalkOptions{}, func(e Entry, _ func() (*os.File, error)) error {
		got = append(got, e.Path)
		if e.Path == "home/agent" {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil || trunc || !reflect.DeepEqual(got, []string{"home", "home/agent"}) {
		t.Fatalf("SkipAll: %q, %v, %v", got, trunc, err)
	}
	for _, bad := range []string{"", "/", "a/.."} {
		if _, err := Walk(context.Background(), tr.root, WalkOptions{Exclude: []string{bad}}, nil); err == nil {
			t.Errorf("the exclusion %q was taken", bad)
		}
	}
	stop := errors.New("stop")
	if _, err := Walk(context.Background(), tr.root, WalkOptions{}, func(Entry, func() (*os.File, error)) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("the error of fn: %v", err)
	}
}

func TestWalkTruncated(t *testing.T) {
	tr := newTree(t, t.TempDir())
	for _, n := range []string{"e", "d", "c", "b", "a"} {
		tr.file(n, n, 0o644)
	}
	for max, want := range map[int][]string{
		1: {"a"}, 3: {"a", "b", "c"}, 4: {"a", "b", "c", "d"},
	} {
		list, trunc := walkAll(t, tr.root, WalkOptions{MaxEntries: max})
		if got := paths(list); !trunc || !reflect.DeepEqual(got, want) {
			t.Errorf("max %d: %q, truncated %v", max, got, trunc)
		}
	}
	for _, max := range []int{0, -1, 5, 6} {
		if list, trunc := walkAll(t, tr.root, WalkOptions{MaxEntries: max}); trunc || len(list) != 5 {
			t.Errorf("max %d: %d entries, truncated %v", max, len(list), trunc)
		}
	}
	// The limit counts the entries of all folders.
	tr.dir("a.d", 0o755)
	tr.file("a.d/x", "x", 0o644)
	tr.file("a.d/y", "y", 0o644)
	list, trunc := walkAll(t, tr.root, WalkOptions{MaxEntries: 4})
	if got := paths(list); !trunc || !reflect.DeepEqual(got, []string{"a", "a.d", "a.d/x", "a.d/y"}) {
		t.Errorf("nested: %q, truncated %v", got, trunc)
	}
	m, _, trunc := reviewAll(t, tr.root, ReviewOptions{MaxEntries: 2})
	if !trunc || len(m) != 2 {
		t.Errorf("ReviewList: %d entries, truncated %v", len(m), trunc)
	}
}

func TestWalkRawNames(t *testing.T) {
	tr := newTree(t, t.TempDir())
	tr.dir("bad\xff", 0o755)
	tr.file("bad\xff/child", "c", 0o644)
	tr.file(`back\slash`, "b", 0o644)
	tr.file("ok-é", "o", 0o644)
	tr.link("link", "target\xfe")
	tr.link("blink", `a\b`)
	tr.link("okl", "é/../x")
	list, _ := walkAll(t, tr.root, WalkOptions{})
	raw := map[string]bool{}
	for _, e := range list {
		raw[e.Path] = e.RawName
	}
	want := map[string]bool{`back\slash`: true, "bad\xff": true, "bad\xff/child": true, "blink": true, "link": true, "ok-é": false, "okl": false}
	if !reflect.DeepEqual(raw, want) {
		t.Fatalf("raw names: %v", raw)
	}
	m, order, _ := reviewAll(t, tr.root, ReviewOptions{})
	wantOrder := []string{"back?slash", "bad?", "bad?/child", "blink", "link", "ok-é", "okl"}
	if !reflect.DeepEqual(order, wantOrder) {
		t.Fatalf("review paths = %q, want %q", order, wantOrder)
	}
	if e := m["link"]; e.Link != "target?" || !e.RawName {
		t.Fatalf("link: %+v", e)
	}
	// A backslash in a link target also makes the entry raw, so that
	// apply never makes a link with the changed target.
	if e := m["blink"]; e.Link != "a?b" || !e.RawName {
		t.Fatalf("blink: %+v", e)
	}
	if e := m["okl"]; e.Link != "é/../x" || e.RawName {
		t.Fatalf("okl: %+v", e)
	}
	if e := m["bad?/child"]; !e.RawName || e.SHA256 != sum("c") {
		t.Fatalf("child: %+v", e)
	}
	if m["ok-é"].RawName {
		t.Fatal("a UTF-8 name is raw")
	}
}

func TestWalkOpenFunc(t *testing.T) {
	tr := newTree(t, t.TempDir())
	tr.file("f", "content", 0o644)
	tr.dir("d", 0o755)
	tr.link("l", "f")
	var later func() (*os.File, error)
	_, err := Walk(context.Background(), tr.root, WalkOptions{}, func(e Entry, open func() (*os.File, error)) error {
		f, err := open()
		switch e.Type {
		case TypeFile:
			if err != nil {
				return err
			}
			b, _ := io.ReadAll(f)
			f.Close()
			if string(b) != "content" {
				t.Errorf("read %q", b)
			}
			later = open
		default:
			if err == nil {
				f.Close()
				t.Errorf("open of %s worked", e.Path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if f, err := later(); err == nil {
		f.Close()
		t.Fatal("open worked after the walk function returned")
	}
	// An entry that changed after the stat is refused.
	_, err = Walk(context.Background(), tr.root, WalkOptions{}, func(e Entry, open func() (*os.File, error)) error {
		if e.Path != "f" {
			return nil
		}
		// A rename keeps the old inode, so the new file gets another one.
		if err := os.Rename(tr.path("f"), tr.path("f.old")); err != nil {
			return err
		}
		tr.file("f", "new", 0o644)
		if f, err := open(); err == nil {
			f.Close()
			t.Error("open of a replaced file worked")
		} else if !errors.Is(err, errChanged) {
			t.Errorf("open of a replaced file: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWalkLongPath(t *testing.T) {
	root := t.TempDir()
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	name := strings.Repeat("n", 250)
	for range MaxPath/251 + 1 {
		if err := unix.Mkdirat(fd, name, 0o755); err != nil {
			t.Fatal(err)
		}
		next, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		unix.Close(fd)
		if err != nil {
			t.Fatal(err)
		}
		fd = next
	}
	unix.Close(fd)
	_, err = Walk(context.Background(), root, WalkOptions{}, func(Entry, func() (*os.File, error)) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "more than 4096 bytes") {
		t.Fatalf("Walk of a deep tree: %v", err)
	}
	t.Cleanup(func() { removeDeep(root, name) })
}

// removeDeep removes the deep tree of TestWalkLongPath, which is too deep
// for os.RemoveAll with full paths.
func removeDeep(root, name string) {
	var fds []int
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	for err == nil {
		fds = append(fds, fd)
		fd, err = unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	}
	for i := len(fds) - 1; i >= 0; i-- {
		if i > 0 {
			_ = unix.Unlinkat(fds[i-1], name, unix.AT_REMOVEDIR)
		}
		unix.Close(fds[i])
	}
}

func TestWalkContext(t *testing.T) {
	tr := newTree(t, t.TempDir())
	tr.file("a", "a", 0o644)
	tr.file("b", "b", 0o644)
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	_, err := Walk(ctx, tr.root, WalkOptions{}, func(Entry, func() (*os.File, error)) error {
		n++
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || n != 1 {
		t.Fatalf("Walk after cancel: %d entries, %v", n, err)
	}
	if _, err := Walk(context.Background(), filepath.Join(tr.root, "missing"), WalkOptions{}, nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Walk of a missing folder: %v", err)
	}
}

func TestReviewList(t *testing.T) {
	tr := newTree(t, t.TempDir())
	tr.file("a", "hello", 0o4755)
	tr.dir("d", 0o700)
	tr.file("d/e", "", 0o600)
	tr.link("l", "a")
	tr.whiteout("w")
	tr.fifo("p")
	m, order, trunc := reviewAll(t, tr.root, ReviewOptions{})
	if trunc || !reflect.DeepEqual(order, []string{"a", "d", "d/e", "l", "p", "w"}) {
		t.Fatalf("order %q, truncated %v", order, trunc)
	}
	if e := m["a"]; e.Type != "file" || e.Mode != 0o4755 || e.Size != 5 || e.SHA256 != sum("hello") || e.Since <= 0 {
		t.Errorf("a: %+v", e)
	}
	if e := m["d/e"]; e.SHA256 != sum("") || e.Size != 0 || e.Mode != 0o600 {
		t.Errorf("d/e: %+v", e)
	}
	if e := m["d"]; e.Type != "dir" || e.Mode != 0o700 || e.Size != 0 || e.SHA256 != "" {
		t.Errorf("d: %+v", e)
	}
	if e := m["l"]; e.Type != "symlink" || e.Link != "a" || e.Size != 0 {
		t.Errorf("l: %+v", e)
	}
	if m["w"].Type != "whiteout" || m["p"].Type != "other" {
		t.Errorf("w %+v, p %+v", m["w"], m["p"])
	}
}

func TestReviewListHashBudget(t *testing.T) {
	tr := newTree(t, t.TempDir())
	tr.file("a", strings.Repeat("a", 10), 0o644)
	tr.file("b", strings.Repeat("b", 20), 0o644)
	tr.file("c", strings.Repeat("c", 30), 0o644)
	tr.file("d", strings.Repeat("d", 5), 0o644)
	tr.file("e", "", 0o644)
	for _, tc := range []struct {
		budget int64
		hashed string
	}{
		{0, "abcde"}, {25, "ade"}, {15, "ade"}, {14, "ae"}, {10, "ae"}, {9, "de"}, {-1, ""}, {60, "abce"}, {65, "abcde"},
	} {
		m, _, _ := reviewAll(t, tr.root, ReviewOptions{HashBudget: tc.budget})
		got := ""
		for _, p := range []string{"a", "b", "c", "d", "e"} {
			if m[p].SHA256 != "" {
				if m[p].SHA256 != sum(tr.read(p)) {
					t.Errorf("budget %d: %s has a wrong SHA-256", tc.budget, p)
				}
				got += p
			}
		}
		if got != tc.hashed {
			t.Errorf("budget %d: hashed %q, want %q", tc.budget, got, tc.hashed)
		}
	}
}
