//go:build linux

package overlay

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// childEnv tells the test binary that it runs as the child of
// TestRealOverlay. The value is the mode.
const childEnv = "SANDPIT_OVERLAY_TEST_CHILD"

// The modes of TestRealOverlay. Each mode runs in a child process with its
// own mount namespace, so no mount stays on the host.
const (
	// modeTrusted mounts as root with "trusted.overlay." attributes.
	modeTrusted = "trusted"
	// modeUserXattr mounts as root with the userxattr option, as the
	// gVisor helper does.
	modeUserXattr = "userxattr"
	// modeUserNS mounts in a new user namespace with the userxattr
	// option. Any user can do this on a recent kernel, so this mode also
	// runs as a user that is not root.
	modeUserNS = "userns"
)

// TestRealOverlay mounts real overlays and checks Walk, ReviewList,
// ReviewTar and Prune on their upper layers.
func TestRealOverlay(t *testing.T) {
	if mode := os.Getenv(childEnv); mode != "" {
		realCases(t, mode)
		return
	}
	for _, mode := range []string{modeTrusted, modeUserXattr, modeUserNS} {
		t.Run(mode, func(t *testing.T) {
			if mode != modeUserNS && os.Geteuid() != 0 {
				t.Skip("this mode needs root (CAP_SYS_ADMIN)")
			}
			runChild(t, "TestRealOverlay", mode)
		})
	}
}

// runChild runs the test name again in a child process with a new mount
// namespace (and a new user namespace for modeUserNS).
func runChild(t *testing.T, name, mode string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+name+"$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), childEnv+"="+mode)
	attr := &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS, Pdeathsig: syscall.SIGKILL}
	if mode == modeUserNS {
		attr.Cloneflags |= syscall.CLONE_NEWUSER
		attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Geteuid(), Size: 1}}
		attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getegid(), Size: 1}}
		attr.GidMappingsEnableSetgroups = false
	}
	cmd.SysProcAttr = attr
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Skipf("start the child in a new namespace: %v", err)
	}
	text := string(out)
	switch {
	case err == nil && strings.Contains(text, "--- PASS: "+name):
		t.Logf("child output:\n%s", text)
	case err == nil && strings.Contains(text, "--- SKIP: "+name):
		t.Skipf("the child skipped:\n%s", text)
	default:
		t.Fatalf("the child failed: %v\n%s", err, text)
	}
}

// realOverlay is a test overlay with its folders.
type realOverlay struct {
	t                          *testing.T
	userXattr                  bool
	lower, upper, work, merged *tree
}

func newRealOverlay(t *testing.T, userXattr bool, name string) *realOverlay {
	t.Helper()
	base := filepath.Join(t.TempDir(), name)
	return &realOverlay{
		t: t, userXattr: userXattr,
		lower:  newTree(t, filepath.Join(base, "lower")),
		upper:  newTree(t, filepath.Join(base, "upper")),
		work:   newTree(t, filepath.Join(base, "work")),
		merged: newTree(t, filepath.Join(base, "merged")),
	}
}

// mount mounts the overlay with MountOptions. It skips the test when the
// kernel refuses the mount.
func (o *realOverlay) mount() {
	o.t.Helper()
	fd, err := unix.Open(o.lower.root, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		o.t.Fatal(err)
	}
	defer unix.Close(fd)
	opts := MountOptions(fd, o.upper.root, o.work.root, o.userXattr)
	if err := unix.Mount("overlay", o.merged.root, "overlay", unix.MS_NODEV|unix.MS_NOSUID, opts); err != nil {
		o.t.Skipf("mount overlayfs with %q: %v", opts, err)
	}
	o.t.Cleanup(func() { _ = unix.Unmount(o.merged.root, unix.MNT_DETACH) })
}

func (o *realOverlay) unmount() {
	o.t.Helper()
	if err := unix.Unmount(o.merged.root, 0); err != nil {
		o.t.Fatal(err)
	}
}

// review lists the upper layer.
func (o *realOverlay) review() map[string]guestproto.ReviewEntry {
	o.t.Helper()
	m, order, trunc := reviewAll(o.t, o.upper.root, ReviewOptions{UserXattr: o.userXattr})
	if trunc {
		o.t.Fatal("truncated")
	}
	checkOrder(o.t, order)
	return m
}

func realCases(t *testing.T, mode string) {
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		t.Skipf("make the mounts private: %v", err)
	}
	unix.Umask(0o022)
	userXattr := mode != modeTrusted
	probe := newRealOverlay(t, userXattr, "probe")
	probe.mount()
	probe.unmount()

	t.Run("changes", func(t *testing.T) {
		o := newRealOverlay(t, userXattr, "changes")
		o.lower.file("keep", "keep", 0o644)
		o.lower.file("gone", "gone", 0o644)
		o.lower.file("edit", "old", 0o644)
		o.lower.file("exec", "#!/bin/sh\n", 0o644)
		o.lower.dir("tree", 0o755)
		o.lower.file("tree/a", "a", 0o644)
		o.lower.file("tree/b", "b", 0o644)
		o.lower.dir("deep", 0o755)
		o.lower.dir("deep/er", 0o755)
		o.lower.file("deep/er/f", "f", 0o644)
		o.lower.dir("move", 0o755)
		o.mount()
		m := o.merged
		must(t, os.Remove(m.path("gone")))
		must(t, os.WriteFile(m.path("edit"), []byte("new"), 0o644))
		must(t, unix.Chmod(m.path("exec"), 0o4755))
		must(t, os.RemoveAll(m.path("tree")))
		must(t, os.Mkdir(m.path("tree"), 0o750))
		must(t, os.WriteFile(m.path("tree/n"), []byte("n"), 0o600))
		must(t, os.WriteFile(m.path("deep/er/f"), []byte("f2"), 0o644))
		must(t, os.Symlink("../outside", m.path("link")))
		must(t, unix.Mkfifo(m.path("fifo"), 0o644))
		must(t, os.WriteFile(m.path("added"), []byte("added"), 0o640))
		// redirect_dir=nofollow: a lower folder cannot be renamed.
		if err := os.Rename(m.path("move"), m.path("moved")); !errors.Is(err, unix.EXDEV) {
			t.Errorf("rename of a lower folder: %v, want EXDEV", err)
		}
		got := o.review()
		want := map[string]struct {
			typ    string
			mode   uint32
			sha    string
			opaque bool
			link   string
		}{
			"added":     {"file", 0o640, sum("added"), false, ""},
			"deep":      {"dir", 0o755, "", false, ""},
			"deep/er":   {"dir", 0o755, "", false, ""},
			"deep/er/f": {"file", 0o644, sum("f2"), false, ""},
			"edit":      {"file", 0o644, sum("new"), false, ""},
			"exec":      {"file", 0o4755, sum("#!/bin/sh\n"), false, ""},
			"fifo":      {"other", 0o644, "", false, ""},
			"gone":      {"whiteout", 0, "", false, ""},
			"link":      {"symlink", 0o777, "", false, "../outside"},
			"tree":      {"dir", 0o750, "", true, ""},
			"tree/n":    {"file", 0o600, sum("n"), false, ""},
		}
		for p, w := range want {
			e, ok := got[p]
			if !ok {
				t.Errorf("%s is not in the list", p)
				continue
			}
			if e.Type != w.typ || e.Mode&0o7777 != w.mode || e.SHA256 != w.sha || e.Opaque != w.opaque || e.Link != w.link || e.Redirect || e.RawName {
				t.Errorf("%s: %+v, want %+v", p, e, w)
			}
			if e.Since <= 0 {
				t.Errorf("%s: no time", p)
			}
		}
		for p := range got {
			if _, ok := want[p]; !ok {
				t.Errorf("%s is in the list", p)
			}
		}
		// The overlay keeps the lower layer as it was.
		if o.lower.read("edit") != "old" || !o.lower.exists("gone") || !o.lower.exists("tree/a") {
			t.Error("the lower layer changed")
		}

		var buf bytes.Buffer
		if err := ReviewTar(context.Background(), o.upper.root, []string{"edit", "tree", "tree/n", "link", "exec"}, userXattr, &buf); err != nil {
			t.Fatal(err)
		}
		entries := readTar(t, buf.Bytes())
		if len(entries) != 5 || entries[0].data != "new" || entries[1].hdr.Name != "tree/" || entries[2].data != "n" ||
			entries[3].hdr.Linkname != "../outside" || entries[4].hdr.Mode != 0o4755 {
			t.Errorf("ReviewTar entries: %+v", entries)
		}
		if err := ReviewTar(context.Background(), o.upper.root, []string{"gone"}, userXattr, &buf); err == nil {
			t.Error("ReviewTar sent a whiteout")
		}
	})

	t.Run("prune", func(t *testing.T) {
		o := newRealOverlay(t, userXattr, "prune")
		o.lower.file("applied", "old", 0o644)
		o.lower.file("changed", "old", 0o644)
		o.lower.file("deleted", "x", 0o644)
		o.lower.file("discarded", "host", 0o644)
		o.lower.dir("d", 0o755)
		o.lower.file("d/old", "old", 0o644)
		o.mount()
		m := o.merged
		must(t, os.WriteFile(m.path("applied"), []byte("guest"), 0o644))
		must(t, os.WriteFile(m.path("changed"), []byte("guest"), 0o644))
		must(t, os.Remove(m.path("deleted")))
		must(t, os.WriteFile(m.path("discarded"), []byte("guest"), 0o644))
		must(t, os.RemoveAll(m.path("d")))
		must(t, os.Mkdir(m.path("d"), 0o755))
		must(t, os.WriteFile(m.path("d/new"), []byte("new"), 0o644))
		list := o.review()
		if !list["d"].Opaque {
			t.Fatal("d is not opaque")
		}
		o.unmount()

		// The user applies "applied", "deleted" and all of d to the host.
		// In the sandbox, "changed" changes again after the diff.
		o.lower.file("applied", "guest", 0o644)
		must(t, os.Remove(o.lower.path("deleted")))
		must(t, os.Remove(o.lower.path("d/old")))
		o.lower.file("d/new", "new", 0o644)
		o.upper.file("changed", "guest2", 0o644)
		items := []guestproto.ReviewPrune{
			{Path: "applied", Type: "file", SHA256: sum("guest")},
			{Path: "changed", Type: "file", SHA256: sum("guest")},
			{Path: "deleted", Type: "whiteout"},
			{Path: "discarded", Type: "file", SHA256: sum("guest")},
			{Path: "d/new", Type: "file", SHA256: sum("new")},
		}
		n, err := Prune(o.upper.root, openPath(t, o.lower.root), items, userXattr)
		if err != nil {
			t.Fatal(err)
		}
		// applied, deleted, discarded, d/new and the folder d.
		if n != 5 {
			t.Errorf("Prune removed %d entries, want 5", n)
		}
		after := o.review()
		if len(after) != 1 || after["changed"].SHA256 != sum("guest2") {
			t.Errorf("the upper layer after the prune: %+v", after)
		}
		// The sandbox sees the host versions again.
		o.mount()
		for p, want := range map[string]string{"applied": "guest", "changed": "guest2", "discarded": "host", "d/new": "new"} {
			if got := m.read(p); got != want {
				t.Errorf("%s = %q after the prune, want %q", p, got, want)
			}
		}
		if m.exists("deleted") || m.exists("d/old") {
			t.Error("a deleted file came back")
		}
	})

	t.Run("mount in the upper layer", func(t *testing.T) {
		tr := newTree(t, filepath.Join(t.TempDir(), "upper"))
		tr.file("a", "a", 0o644)
		tr.dir("m", 0o755)
		if err := unix.Mount("tmpfs", tr.path("m"), "tmpfs", 0, "size=1m"); err != nil {
			t.Skipf("mount tmpfs: %v", err)
		}
		defer unix.Unmount(tr.path("m"), unix.MNT_DETACH)
		tr.file("m/x", "x", 0o644)
		_, err := Walk(context.Background(), tr.root, WalkOptions{UserXattr: userXattr}, func(Entry, func() (*os.File, error)) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "another file system") {
			t.Errorf("Walk across a mount: %v", err)
		}
		if err := ReviewTar(context.Background(), tr.root, []string{"m/x"}, userXattr, &bytes.Buffer{}); err == nil {
			t.Error("ReviewTar read across a mount")
		}
		low := newTree(t, filepath.Join(t.TempDir(), "lower"))
		n, err := Prune(tr.root, openPath(t, low.root), []guestproto.ReviewPrune{{Path: "m/x", Type: "file", SHA256: sum("x")}}, userXattr)
		if err != nil || n != 0 || !tr.exists("m/x") {
			t.Errorf("Prune across a mount: %d, %v", n, err)
		}
	})

	// A Btrfs subvolume in the workspace has another device number, but it is
	// no mount: overlayfs shows its files. A tmpfs gives the same number
	// here, on each file system of the host.
	t.Run("other device in the lower layer", func(t *testing.T) {
		up := newTree(t, filepath.Join(t.TempDir(), "upper"))
		low := newTree(t, filepath.Join(t.TempDir(), "lower"))
		low.dir("sub", 0o755)
		if err := unix.Mount("tmpfs", low.path("sub"), "tmpfs", 0, "size=1m"); err != nil {
			t.Skipf("mount tmpfs: %v", err)
		}
		defer unix.Unmount(low.path("sub"), unix.MNT_DETACH)
		low.file("sub/old", "old", 0o644)
		opaque := xattrPrefix(userXattr) + "opaque"
		up.dir("sub", 0o755)
		up.xattr("sub", opaque, "y")
		up.file("sub/new", "new", 0o644)
		up.file("sub/keep", "keep", 0o644)
		n := prune(t, up, low, userXattr, guestproto.ReviewPrune{Path: "sub/new", Type: "file", SHA256: sum("new")})
		if n != 0 || !hasAttr(t, up.path("sub"), opaque) {
			t.Errorf("removed %d: the deleted sub/old can show again", n)
		}
	})

	t.Run("path with separators", func(t *testing.T) {
		o := newRealOverlay(t, userXattr, `odd,name:with\chars`)
		o.lower.file("f", "f", 0o644)
		o.mount()
		must(t, os.WriteFile(o.merged.path("f"), []byte("g"), 0o644))
		if got := o.review(); got["f"].SHA256 != sum("g") {
			t.Errorf("list: %+v", got)
		}
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
