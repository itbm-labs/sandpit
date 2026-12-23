//go:build unix

package orgpolicy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testRule trusts root and the user of the test, so that tests can make
// bundles as root and as another user.
func testRule() ownerRule { return ownerRule{uid: os.Getuid()} }

func TestOwnerRuleUnix(t *testing.T) {
	needSafeTemp(t)
	k := newTestKey(t)
	cases := []struct {
		name  string
		setup func(t *testing.T, dir string) string // returns the folder to check
		want  string                                // "" for no error; PARENT is the folder above the bundle
	}{
		{"valid", func(t *testing.T, dir string) string { return dir }, ""},
		{"folder writable by group", func(t *testing.T, dir string) string {
			chmod(t, dir, 0o775)
			return dir
		}, "can write to the folder"},
		{"folder writable by others with sticky bit", func(t *testing.T, dir string) string {
			chmod(t, dir, 0o1777)
			return dir
		}, "can write to the folder"},
		{"keys folder writable by others", func(t *testing.T, dir string) string {
			chmod(t, filepath.Join(dir, KeysDir), 0o757)
			return dir
		}, "can write to the folder"},
		{"policy file writable by group", func(t *testing.T, dir string) string {
			chmod(t, filepath.Join(dir, PolicyFile), 0o664)
			return dir
		}, "can write to the file " + PolicyFile},
		{"key file writable by others", func(t *testing.T, dir string) string {
			chmod(t, filepath.Join(dir, KeysDir, "keya.pub"), 0o646)
			return dir
		}, "can write to the file keya.pub"},
		{"parent writable by others", func(t *testing.T, dir string) string {
			chmod(t, filepath.Dir(dir), 0o777)
			return dir
		}, "can write to the folder PARENT "},
		{"parent writable by others with sticky bit", func(t *testing.T, dir string) string {
			chmod(t, filepath.Dir(dir), 0o1777)
			return dir
		}, ""},
		{"policy file is a link", func(t *testing.T, dir string) string {
			target := filepath.Join(dir, "real.yaml")
			if err := os.Rename(filepath.Join(dir, PolicyFile), target); err != nil {
				t.Fatal(err)
			}
			symlink(t, target, filepath.Join(dir, PolicyFile))
			return dir
		}, PolicyFile + " is not a regular file"},
		{"keys folder is a link", func(t *testing.T, dir string) string {
			target := filepath.Join(dir, "realkeys")
			if err := os.Rename(filepath.Join(dir, KeysDir), target); err != nil {
				t.Fatal(err)
			}
			symlink(t, target, filepath.Join(dir, KeysDir))
			return dir
		}, "is not a folder"},
		{"folder through a link in a safe folder", func(t *testing.T, dir string) string {
			link := filepath.Join(filepath.Dir(dir), "link")
			symlink(t, dir, link)
			return link
		}, ""},
		{"folder through a link in a folder that others can change", func(t *testing.T, dir string) string {
			open := filepath.Join(filepath.Dir(dir), "open")
			mkdir(t, open, 0o755)
			link := filepath.Join(open, "link")
			symlink(t, dir, link)
			chmod(t, open, 0o777)
			return link
		}, "can write to the folder PARENT/open "},
		{"folder through a relative link to a link", func(t *testing.T, dir string) string {
			base := filepath.Dir(dir)
			symlink(t, dir, filepath.Join(base, "second"))
			symlink(t, "second", filepath.Join(base, "first"))
			return filepath.Join(base, "first")
		}, ""},
		{"folder through a link with ..", func(t *testing.T, dir string) string {
			sub := filepath.Join(filepath.Dir(dir), "sub")
			mkdir(t, sub, 0o755)
			symlink(t, "../"+filepath.Base(dir), filepath.Join(sub, "link"))
			return filepath.Join(sub, "link")
		}, ""},
		{"link loop", func(t *testing.T, dir string) string {
			base := filepath.Dir(dir)
			symlink(t, "loop2", filepath.Join(base, "loop1"))
			symlink(t, "loop1", filepath.Join(base, "loop2"))
			return filepath.Join(base, "loop1")
		}, "symbolic links"},
		{"folder is a file", func(t *testing.T, dir string) string {
			return filepath.Join(dir, PolicyFile)
		}, "is not a folder"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The errors have real paths. On macOS, /tmp is a link to
			// /private/tmp.
			dir, err := filepath.EvalSymlinks(bundleDir(t, k, minimalDoc))
			if err != nil {
				t.Fatal(err)
			}
			check := c.setup(t, dir)
			want := strings.ReplaceAll(c.want, "PARENT", filepath.Dir(dir))
			err = checkOwner(check, testRule())
			if want == "" {
				if err != nil {
					t.Fatalf("checkOwner: %v", err)
				}
				if _, st := load(check, testNow, testRule()); st.State != StateActive {
					t.Fatalf("load: %+v", st)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("checkOwner: %v; want %q", err, want)
			}
			if _, st := load(check, testNow, testRule()); st.State != StateInvalid || !strings.Contains(st.Error, want) {
				t.Fatalf("load: %+v; want an invalid state with %q", st, want)
			}
		})
	}
}

// TestCheckOwnerAsRoot runs the production rule. As root, the files of the
// test belong to root, so they pass. As another user, they fail.
func TestCheckOwnerProductionRule(t *testing.T) {
	needSafeTemp(t)
	k := newTestKey(t)
	dir := bundleDir(t, k, minimalDoc)
	err := CheckOwner(dir)
	_, st := Load(dir, testNow)
	if os.Getuid() == 0 {
		if err != nil {
			t.Fatalf("CheckOwner as root: %v", err)
		}
		if st.State != StateActive {
			t.Fatalf("Load as root: %+v", st)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), "must belong to root") {
		t.Fatalf("CheckOwner as user %d: %v; want an owner error", os.Getuid(), err)
	}
	if st.State != StateInvalid || !strings.Contains(st.Error, "must belong to root") {
		t.Fatalf("Load as user %d: %+v", os.Getuid(), st)
	}
}

// TestOwnerOtherUserAsRoot gives the parts of a bundle to another user.
// Only root can do this.
func TestOwnerOtherUserAsRoot(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root to change the owner of a file")
	}
	needSafeTemp(t)
	k := newTestKey(t)
	const nobody = 65534
	for _, part := range []string{"", KeysDir, PolicyFile, SignatureFile, filepath.Join(KeysDir, "keya.pub"), ".."} {
		t.Run("part "+part, func(t *testing.T) {
			dir := bundleDir(t, k, minimalDoc)
			p := filepath.Join(dir, part)
			if err := os.Lchown(p, nobody, nobody); err != nil {
				t.Fatal(err)
			}
			err := CheckOwner(dir)
			if err == nil || !strings.Contains(err.Error(), "belongs to user 65534") {
				t.Fatalf("CheckOwner: %v", err)
			}
			if _, st := Load(dir, testNow); st.State != StateInvalid {
				t.Fatalf("Load: %+v", st)
			}
		})
	}
	t.Run("link of another user", func(t *testing.T) {
		dir := bundleDir(t, k, minimalDoc)
		link := filepath.Join(filepath.Dir(dir), "link")
		symlink(t, dir, link)
		if err := os.Lchown(link, nobody, nobody); err != nil {
			t.Fatal(err)
		}
		if err := CheckOwner(link); err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("CheckOwner: %v", err)
		}
	})
	// A link of root that points to a link of another user in a folder
	// with the sticky bit: the other user can replace the second link.
	t.Run("link of another user in the target of a link", func(t *testing.T) {
		dir := bundleDir(t, k, minimalDoc)
		base := filepath.Dir(dir)
		sticky := filepath.Join(base, "sticky")
		mkdir(t, sticky, 0o1777)
		realSticky, err := filepath.EvalSymlinks(sticky)
		if err != nil {
			t.Fatal(err)
		}
		inner := filepath.Join(realSticky, "inner")
		symlink(t, dir, inner)
		if err := os.Lchown(inner, nobody, nobody); err != nil {
			t.Fatal(err)
		}
		outer := filepath.Join(base, "outer")
		symlink(t, "sticky/inner", outer)
		want := "the symbolic link " + inner + " belongs to user 65534"
		if err := CheckOwner(outer); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("CheckOwner: %v; want %q", err, want)
		}
		if _, st := Load(outer, testNow); st.State != StateInvalid || !strings.Contains(st.Error, want) {
			t.Fatalf("Load: %+v", st)
		}
	})
}

// TestOwnerTestUserRule checks that the rule of the test user trusts root
// and that user only.
func TestOwnerTestUserRule(t *testing.T) {
	r := ownerRule{uid: 1000}
	for uid, want := range map[uint32]bool{0: true, 1000: true, 1001: false, 65534: false} {
		if got := r.trusted(uid); got != want {
			t.Errorf("trusted(%d) = %v", uid, got)
		}
	}
	for uid, want := range map[uint32]bool{0: true, 1000: false} {
		if got := rootOnly.trusted(uid); got != want {
			t.Errorf("rootOnly.trusted(%d) = %v", uid, got)
		}
	}
}

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if mode&0o1000 != 0 {
		mode = mode&0o777 | os.ModeSticky
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Mkdir(path, mode); err != nil {
		t.Fatal(err)
	}
	chmod(t, path, mode)
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
