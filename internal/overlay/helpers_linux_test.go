//go:build linux

package overlay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// tree makes test files under a root folder.
type tree struct {
	t    *testing.T
	root string
}

func newTree(t *testing.T, root string) *tree {
	t.Helper()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	return &tree{t: t, root: root}
}

func (tr *tree) path(rel string) string { return filepath.Join(tr.root, rel) }

// dir makes a folder. mode holds Unix permission bits (07777).
func (tr *tree) dir(rel string, mode uint32) {
	tr.t.Helper()
	if err := os.Mkdir(tr.path(rel), 0o700); err != nil {
		tr.t.Fatal(err)
	}
	if err := unix.Chmod(tr.path(rel), mode); err != nil {
		tr.t.Fatal(err)
	}
}

// file makes a regular file. mode holds Unix permission bits (07777).
func (tr *tree) file(rel, data string, mode uint32) {
	tr.t.Helper()
	if err := os.WriteFile(tr.path(rel), []byte(data), 0o600); err != nil {
		tr.t.Fatal(err)
	}
	if err := unix.Chmod(tr.path(rel), mode); err != nil {
		tr.t.Fatal(err)
	}
}

func (tr *tree) link(rel, target string) {
	tr.t.Helper()
	if err := os.Symlink(target, tr.path(rel)); err != nil {
		tr.t.Fatal(err)
	}
}

// whiteout makes a character device 0/0. Linux lets each user make one.
func (tr *tree) whiteout(rel string) {
	tr.t.Helper()
	if err := unix.Mknod(tr.path(rel), unix.S_IFCHR, 0); err != nil {
		tr.t.Skipf("make a whiteout: %v", err)
	}
}

func (tr *tree) fifo(rel string) {
	tr.t.Helper()
	if err := unix.Mkfifo(tr.path(rel), 0o644); err != nil {
		tr.t.Fatal(err)
	}
}

// xattr sets an extended attribute. It skips the test when the file system
// or the user cannot set it, for example a trusted attribute without root.
func (tr *tree) xattr(rel, name, value string) {
	tr.t.Helper()
	if err := unix.Lsetxattr(tr.path(rel), name, []byte(value), 0); err != nil {
		tr.t.Skipf("set the attribute %s: %v", name, err)
	}
}

func (tr *tree) read(rel string) string {
	tr.t.Helper()
	b, err := os.ReadFile(tr.path(rel))
	if err != nil {
		tr.t.Fatal(err)
	}
	return string(b)
}

func (tr *tree) exists(rel string) bool {
	_, err := os.Lstat(tr.path(rel))
	return err == nil
}

// prefixes gives the attribute prefixes to test as this user: both as root,
// only "user.overlay." otherwise.
func prefixes() []bool {
	if os.Geteuid() == 0 {
		return []bool{false, true}
	}
	return []bool{true}
}

func modeName(userXattr bool) string {
	if userXattr {
		return "userxattr"
	}
	return "trusted"
}

func sum(data string) string {
	h := sha256.Sum256([]byte(data))
	return hex.EncodeToString(h[:])
}

// walkAll walks the upper layer and returns the entries.
func walkAll(t *testing.T, upper string, o WalkOptions) ([]Entry, bool) {
	t.Helper()
	var list []Entry
	trunc, err := Walk(context.Background(), upper, o, func(e Entry, _ func() (*os.File, error)) error {
		list = append(list, e)
		return nil
	})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	return list, trunc
}

// reviewAll lists the upper layer with ReviewList and returns the entries
// by path.
func reviewAll(t *testing.T, upper string, o ReviewOptions) (map[string]guestproto.ReviewEntry, []string, bool) {
	t.Helper()
	m := map[string]guestproto.ReviewEntry{}
	var order []string
	trunc, err := ReviewList(context.Background(), upper, o, func(e guestproto.ReviewEntry) error {
		if _, dup := m[e.Path]; dup {
			t.Errorf("ReviewList gave %q twice", e.Path)
		}
		m[e.Path] = e
		order = append(order, e.Path)
		return nil
	})
	if err != nil {
		t.Fatalf("ReviewList: %v", err)
	}
	return m, order, trunc
}

func paths(list []Entry) []string {
	var out []string
	for _, e := range list {
		out = append(out, e.Path)
	}
	return out
}

// lessPath compares paths name by name, so that a folder comes before the
// entries in it and the entries of a folder are in byte order.
func lessPath(a, b string) bool {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	for i := 0; i < len(as) && i < len(bs); i++ {
		if as[i] != bs[i] {
			return as[i] < bs[i]
		}
	}
	return len(as) < len(bs)
}

// checkOrder checks that the paths are unique, in walk order, and that each
// parent comes before its entries.
func checkOrder(t *testing.T, list []string) {
	t.Helper()
	if !sort.SliceIsSorted(list, func(i, j int) bool { return lessPath(list[i], list[j]) }) {
		t.Fatalf("the paths are not in walk order: %q", list)
	}
	seen := map[string]bool{}
	for _, p := range list {
		if seen[p] {
			t.Fatalf("the path %q comes twice", p)
		}
		seen[p] = true
		if dir, _ := splitPath(p); dir != "" && !seen[dir] {
			t.Fatalf("the path %q comes before its folder", p)
		}
	}
}

// openPath opens a folder for Prune with O_PATH, as the helper does.
func openPath(t *testing.T, dir string) int {
	t.Helper()
	fd, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	return fd
}

// isWhiteoutAt tells if the entry is a character device 0/0.
func isWhiteoutAt(t *testing.T, p string) bool {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Lstat(p, &st); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return false
		}
		t.Fatal(err)
	}
	return st.Mode&unix.S_IFMT == unix.S_IFCHR && st.Rdev == 0
}
