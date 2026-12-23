//go:build linux

package overlay

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// pruneTrees makes an upper and a lower folder.
func pruneTrees(t *testing.T) (upper, lower *tree) {
	base := t.TempDir()
	return newTree(t, filepath.Join(base, "upper")), newTree(t, filepath.Join(base, "lower"))
}

func prune(t *testing.T, upper, lower *tree, userXattr bool, list ...guestproto.ReviewPrune) int {
	t.Helper()
	n, err := Prune(upper.root, openPath(t, lower.root), list, userXattr)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	return n
}

func hasAttr(t *testing.T, p, name string) bool {
	t.Helper()
	_, err := unix.Lgetxattr(p, name, nil)
	return err == nil
}

// Prune removes an entry only when it is still the same.
func TestPruneChangedEntry(t *testing.T) {
	up, low := pruneTrees(t)
	own := xattrPrefix(true)
	up.file("same", "a", 0o644)
	up.file("changed", "b2", 0o644)
	up.file("nosum", "c", 0o644)
	up.link("lsame", "t")
	up.link("ldiff", "t2")
	up.whiteout("wh")
	up.file("whfile", "x", 0o644)
	up.fifo("fifo")
	up.dir("isdir", 0o755)
	up.file("xwh", "", 0o644)
	up.xattr("xwh", own+"whiteout", "")
	up.file("mc", "m", 0o644)
	up.xattr("mc", own+"metacopy", "")
	up.link("ltype", "a")
	n := prune(t, up, low, true,
		guestproto.ReviewPrune{Path: "same", Type: "file", SHA256: sum("a")},
		guestproto.ReviewPrune{Path: "changed", Type: "file", SHA256: sum("b")},
		guestproto.ReviewPrune{Path: "nosum", Type: "file"},
		guestproto.ReviewPrune{Path: "lsame", Type: "symlink", Link: "t"},
		guestproto.ReviewPrune{Path: "ldiff", Type: "symlink", Link: "t"},
		guestproto.ReviewPrune{Path: "wh", Type: "whiteout"},
		guestproto.ReviewPrune{Path: "whfile", Type: "whiteout"},
		guestproto.ReviewPrune{Path: "fifo", Type: "other"},
		guestproto.ReviewPrune{Path: "isdir", Type: "file", SHA256: sum("")},
		guestproto.ReviewPrune{Path: "xwh", Type: "whiteout"},
		guestproto.ReviewPrune{Path: "mc", Type: "file", SHA256: sum("m")},
		guestproto.ReviewPrune{Path: "ltype", Type: "file", SHA256: sum("a")},
		guestproto.ReviewPrune{Path: "missing", Type: "file", SHA256: sum("a")},
		guestproto.ReviewPrune{Path: "missing/deeper", Type: "whiteout"},
	)
	removed := []string{"same", "lsame", "wh", "fifo", "xwh"}
	kept := []string{"changed", "nosum", "ldiff", "whfile", "isdir", "mc", "ltype"}
	if n != len(removed) {
		t.Errorf("Prune removed %d entries, want %d", n, len(removed))
	}
	for _, p := range removed {
		if up.exists(p) {
			t.Errorf("%s was not removed", p)
		}
	}
	for _, p := range kept {
		if !up.exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
	if up.read("changed") != "b2" {
		t.Error("the changed file changed")
	}
}

// Prune removes a folder that it made empty, when the lower folder has the
// same permission bits. It also removes the parents that become empty.
func TestPruneFolders(t *testing.T) {
	up, low := pruneTrees(t)
	low.dir("a", 0o755)
	low.dir("a/b", 0o755)
	low.dir("perm", 0o755)
	low.dir("full", 0o755)
	up.dir("a", 0o755)
	up.dir("a/b", 0o755)
	up.file("a/b/f", "f", 0o644)
	up.dir("perm", 0o700)
	up.file("perm/f", "f", 0o644)
	up.dir("nolower", 0o755)
	up.file("nolower/f", "f", 0o644)
	up.dir("full", 0o755)
	up.file("full/f", "f", 0o644)
	up.file("full/keep", "k", 0o644)
	up.dir("item", 0o755)
	up.dir("itemfull", 0o755)
	up.file("itemfull/k", "k", 0o644)
	up.dir("emptyalready", 0o755)
	low.dir("emptyalready", 0o755)
	f := guestproto.ReviewPrune{Type: "file", SHA256: sum("f")}
	item := func(p string) guestproto.ReviewPrune { f.Path = p; return f }
	n := prune(t, up, low, true,
		item("a/b/f"), item("perm/f"), item("nolower/f"), item("full/f"),
		guestproto.ReviewPrune{Path: "item", Type: "dir"},
		guestproto.ReviewPrune{Path: "itemfull", Type: "dir"},
	)
	// a/b/f, a/b, a, perm/f, nolower/f, full/f and item.
	if n != 7 {
		t.Errorf("Prune removed %d entries, want 7", n)
	}
	for _, p := range []string{"a", "perm/f", "nolower/f", "full/f", "item"} {
		if up.exists(p) {
			t.Errorf("%s was not removed", p)
		}
	}
	for _, p := range []string{"perm", "nolower", "full/keep", "itemfull/k", "emptyalready"} {
		if !up.exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
}

func TestPruneOpaque(t *testing.T) {
	for _, userXattr := range prefixes() {
		t.Run(modeName(userXattr), func(t *testing.T) {
			own := xattrPrefix(userXattr)
			opaque := func(tr *tree, p string) { tr.xattr(p, own+"opaque", "y") }
			newF := guestproto.ReviewPrune{Path: "d/new", Type: "file", SHA256: sum("new")}

			t.Run("all applied", func(t *testing.T) {
				up, low := pruneTrees(t)
				low.dir("d", 0o755)
				low.file("d/new", "new", 0o644)
				up.dir("d", 0o755)
				opaque(up, "d")
				up.file("d/new", "new", 0o644)
				if n := prune(t, up, low, userXattr, newF); n != 2 || up.exists("d") {
					t.Fatalf("removed %d, d exists %v", n, up.exists("d"))
				}
			})
			t.Run("deletions not applied", func(t *testing.T) {
				up, low := pruneTrees(t)
				low.dir("d", 0o755)
				low.file("d/old", "old", 0o644)
				low.file("d/new", "new", 0o644)
				up.dir("d", 0o755)
				opaque(up, "d")
				up.file("d/new", "new", 0o644)
				if n := prune(t, up, low, userXattr, newF); n != 0 {
					t.Fatalf("removed %d", n)
				}
				if !up.exists("d/new") || !hasAttr(t, up.path("d"), own+"opaque") {
					t.Fatal("the opaque folder changed")
				}
			})
			t.Run("nested", func(t *testing.T) {
				up, low := pruneTrees(t)
				low.dir("d", 0o755)
				low.dir("d/sub", 0o755)
				low.file("d/sub/f", "f", 0o644)
				low.file("d/w", "w", 0o644)
				up.dir("d", 0o755)
				opaque(up, "d")
				up.dir("d/sub", 0o755)
				up.file("d/sub/f", "f", 0o644)
				up.whiteout("d/w")
				n := prune(t, up, low, userXattr, guestproto.ReviewPrune{Path: "d/sub/f", Type: "file", SHA256: sum("f")})
				if n != 2 || up.exists("d/sub") || !isWhiteoutAt(t, up.path("d/w")) || hasAttr(t, up.path("d"), own+"opaque") {
					t.Fatalf("removed %d; sub %v", n, up.exists("d/sub"))
				}
			})
			t.Run("nested not covered", func(t *testing.T) {
				up, low := pruneTrees(t)
				low.dir("d", 0o755)
				low.dir("d/sub", 0o755)
				low.file("d/sub/f", "f", 0o644)
				low.file("d/sub/g", "g", 0o644)
				up.dir("d", 0o755)
				opaque(up, "d")
				up.dir("d/sub", 0o755)
				up.file("d/sub/f", "f", 0o644)
				n := prune(t, up, low, userXattr, guestproto.ReviewPrune{Path: "d/sub/f", Type: "file", SHA256: sum("f")})
				if n != 0 || !hasAttr(t, up.path("d"), own+"opaque") {
					t.Fatalf("removed %d", n)
				}
			})
			t.Run("no lower folder", func(t *testing.T) {
				up, low := pruneTrees(t)
				up.dir("d", 0o755)
				opaque(up, "d")
				up.file("d/x", "x", 0o644)
				up.dir("other", 0o755)
				opaque(up, "other")
				prune(t, up, low, userXattr, guestproto.ReviewPrune{Path: "d/x", Type: "file", SHA256: sum("other")})
				if hasAttr(t, up.path("d"), own+"opaque") {
					t.Error("the opaque attribute that hides nothing stays")
				}
				if !hasAttr(t, up.path("other"), own+"opaque") {
					t.Error("Prune changed a folder that is not on the path of an item")
				}
			})
			t.Run("redirect", func(t *testing.T) {
				up, low := pruneTrees(t)
				up.dir("d", 0o755)
				opaque(up, "d")
				up.xattr("d", own+"redirect", "/x")
				up.file("d/new", "new", 0o644)
				if n := prune(t, up, low, userXattr, newF); n != 0 || !hasAttr(t, up.path("d"), own+"opaque") {
					t.Fatalf("removed %d", n)
				}
			})
		})
	}
}

// An opaque attribute with the other prefix is not obeyed and not changed.
func TestPruneOtherPrefix(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("trusted attributes need root")
	}
	for _, userXattr := range []bool{false, true} {
		up, low := pruneTrees(t)
		other := xattrPrefix(!userXattr) + "opaque"
		low.dir("d", 0o755)
		low.file("d/old", "old", 0o644)
		up.dir("d", 0o755)
		up.xattr("d", other, "y")
		up.file("d/new", "new", 0o644)
		up.file("d/keep", "keep", 0o644)
		n := prune(t, up, low, userXattr, guestproto.ReviewPrune{Path: "d/new", Type: "file", SHA256: sum("new")})
		if n != 1 || !hasAttr(t, up.path("d"), other) {
			t.Errorf("%s: removed %d", modeName(userXattr), n)
		}
	}
}

// Prune never follows a symbolic link on the path of an item.
func TestPruneNeverFollowsLinks(t *testing.T) {
	up, low := pruneTrees(t)
	out := newTree(t, filepath.Join(filepath.Dir(up.root), "outside"))
	out.file("f", "f", 0o644)
	up.dir("d", 0o755)
	up.file("d/f", "f", 0o644)
	up.link("in", "d")
	up.link("out", out.root)
	f := guestproto.ReviewPrune{Type: "file", SHA256: sum("f")}
	f1, f2 := f, f
	f1.Path, f2.Path = "in/f", "out/f"
	if n := prune(t, up, low, true, f1, f2); n != 0 {
		t.Fatalf("removed %d", n)
	}
	if !up.exists("d/f") || !out.exists("f") {
		t.Fatal("Prune removed a file behind a link")
	}
}

func TestPruneRefuses(t *testing.T) {
	up, low := pruneTrees(t)
	up.file("a", "a", 0o644)
	up.dir("d", 0o755)
	up.xattr("d", xattrPrefix(true)+"opaque", "y")
	good := guestproto.ReviewPrune{Path: "a", Type: "file", SHA256: sum("a")}
	for _, list := range [][]guestproto.ReviewPrune{
		{good, {Path: "../a", Type: "file"}},
		{good, {Path: "a", Type: "bad"}},
		{good, {Path: "l", Type: "symlink"}},
		make([]guestproto.ReviewPrune, guestproto.MaxReviewPrune+1),
	} {
		if _, err := Prune(up.root, openPath(t, low.root), list, true); err == nil {
			t.Error("Prune took a bad list")
		}
	}
	if _, err := Prune(up.root, -1, []guestproto.ReviewPrune{good}, true); err == nil {
		t.Error("Prune worked with no lower layer")
	}
	if n, err := Prune(up.root, -1, nil, true); n != 0 || err != nil {
		t.Errorf("an empty list: %d, %v", n, err)
	}
	if !up.exists("a") || !hasAttr(t, up.path("d"), xattrPrefix(true)+"opaque") {
		t.Fatal("Prune changed the upper layer")
	}
	if _, err := Prune(filepath.Join(up.root, "missing"), openPath(t, low.root), []guestproto.ReviewPrune{good}, true); err == nil {
		t.Error("Prune of a missing folder worked")
	}
}

// Prune keeps an opaque attribute when the lower folder has more entries
// than the cover budget, also when the upper folder covers all of them.
func TestPruneCoverBudget(t *testing.T) {
	saved := maxCoverEntries
	t.Cleanup(func() { maxCoverEntries = saved })
	own := xattrPrefix(true)
	for _, tc := range []struct {
		budget int
		clear  bool
	}{{2, false}, {3, true}} {
		maxCoverEntries = tc.budget
		up, low := pruneTrees(t)
		low.dir("d", 0o755)
		up.dir("d", 0o755)
		up.xattr("d", own+"opaque", "y")
		for _, n := range []string{"a", "b", "c"} {
			low.file("d/"+n, "old", 0o644)
			up.file("d/"+n, n, 0o644)
		}
		n := prune(t, up, low, true, guestproto.ReviewPrune{Path: "d/a", Type: "file", SHA256: sum("a")})
		if cleared := !hasAttr(t, up.path("d"), own+"opaque"); cleared != tc.clear {
			t.Errorf("budget %d: opaque attribute removed %v, want %v", tc.budget, cleared, tc.clear)
		}
		// The item goes only when the folder is no longer opaque.
		if want := map[bool]int{false: 0, true: 1}[tc.clear]; n != want {
			t.Errorf("budget %d: removed %d, want %d", tc.budget, n, want)
		}
	}
}
