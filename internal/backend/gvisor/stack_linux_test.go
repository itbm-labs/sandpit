package gvisor

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/unpack"
	"github.com/itbm-labs/sandpit/internal/userns"
)

var (
	_ backend.RootfsStacker   = (*driver)(nil)
	_ templates.StackUnpacker = (*driver)(nil)
)

// layerFile writes a layer with the entries. A name with a final "/" is a
// folder. Each entry belongs to the guest ID uid.
func layerFile(t *testing.T, uid int, names ...string) string {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, n := range names {
		h := &tar.Header{Name: n, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(n)), Uid: uid, Gid: uid}
		if strings.HasSuffix(n, "/") {
			h.Typeflag, h.Mode, h.Size = tar.TypeDir, 0o755, 0
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := w.Write([]byte(n)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "layer.tar")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestUnpackStack unpacks into two folders with the real sandpit-vmm, with
// root and with a rootless plan. The tests of package vmm check the files of
// more images.
func TestUnpackStack(t *testing.T) {
	if testing.Short() {
		t.Skip("this test builds sandpit-vmm")
	}
	vmm, _ := testBinaries(t)
	d := testDriver(t)
	d.opts.VMMPath = vmm
	plans := map[string]userns.Plan{}
	if os.Geteuid() == 0 {
		old := writeMappings
		writeMappings = directMappings
		t.Cleanup(func() { writeMappings = old })
		plans["root"] = userns.Plan{}
		plans["rootless"] = userns.Plan{Rootless: true, HostUID: 0, HostGID: 0,
			SubUID: userns.Range{Start: 200000, Count: 65536}, SubGID: userns.Range{Start: 300000, Count: 65536}}
	} else {
		plan, err := userns.NewPlan()
		if err != nil {
			t.Skipf("no rootless plan for this user: %v", err)
		}
		plans["rootless"] = plan
	}
	for name, plan := range plans {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			// The guest root of a rootless plan must reach the folders.
			for p := base; p != "/" && p != os.TempDir(); p = filepath.Dir(p) {
				if err := os.Chmod(p, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			dir := func(name string) string {
				p := filepath.Join(base, name)
				if err := os.Mkdir(p, 0o755); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = d.RemoveTree(context.WithoutCancel(t.Context()), p) })
				return p
			}
			low, top := dir("low"), dir("top")
			folders := []unpack.Folder{
				{Dir: low, Layers: []string{layerFile(t, 0, "etc/", "etc/a", "etc/b")}},
				{Dir: top, Layers: []string{layerFile(t, 1000, "etc/.wh.a", "home/", "home/x")}},
			}
			if err := d.unpackStack(t.Context(), plan, folders, dir("work")); err != nil {
				t.Fatal(err)
			}
			var st unix.Stat_t
			if err := unix.Lstat(filepath.Join(top, "etc/a"), &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFCHR || st.Rdev != 0 {
				t.Errorf("the whiteout is %+v, %v", st, err)
			}
			for p, guest := range map[string]int{low: 0, top: 0, top + "/etc": 0, top + "/home/x": 1000} {
				if err := unix.Lstat(p, &st); err != nil || int(st.Uid) != hostIDOfGuest(t, plan, guest) {
					t.Errorf("%s has the owner %d, %v; want the guest ID %d", p, st.Uid, err, guest)
				}
			}

			// The errors keep their kind through the command.
			err := d.unpackStack(t.Context(), plan, []unpack.Folder{{Dir: low}, {Dir: dir("bad"), Layers: []string{layerFile(t, 0, "../x")}}}, dir("work2"))
			if err == nil || errors.Is(err, unpack.ErrNoStack) || !strings.Contains(err.Error(), `".."`) || strings.Contains(err.Error(), "sandpit-vmm") {
				t.Errorf("a bad layer gives %v", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := d.unpackStack(ctx, plan, folders, dir("work3")); !errors.Is(err, context.Canceled) {
				t.Errorf("the end of the context gives %v", err)
			}
		})
	}
}

// TestUnpackDiskFull checks that the error of a full disk keeps its kind
// through sandpit-vmm. The user then gets the advice for a full disk, and
// not for the network.
func TestUnpackDiskFull(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("this test mounts a tmpfs, and that needs root")
	}
	if testing.Short() {
		t.Skip("this test builds sandpit-vmm")
	}
	vmm, _ := testBinaries(t)
	d := testDriver(t)
	d.opts.VMMPath = vmm
	old := writeMappings
	writeMappings = directMappings
	t.Cleanup(func() { writeMappings = old })
	disk := t.TempDir()
	if err := unix.Mount("tmpfs", disk, "tmpfs", 0, "size=1m,mode=0755"); err != nil {
		t.Skipf("no tmpfs: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(disk, unix.MNT_DETACH) })
	// The guest root of a rootless plan must reach the folders.
	for p := disk; p != "/" && p != os.TempDir(); p = filepath.Dir(p) {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	names := make([]string, 2000)
	for i := range names {
		names[i] = fmt.Sprintf("file%d", i)
	}
	blob := layerFile(t, 0, names...)
	dir := func(name string) string {
		p := filepath.Join(disk, name)
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, plan := range map[string]userns.Plan{
		"root": {},
		"rootless": {Rootless: true, SubUID: userns.Range{Start: 200000, Count: 65536},
			SubGID: userns.Range{Start: 300000, Count: 65536}},
	} {
		t.Run(name, func(t *testing.T) {
			top := dir(name)
			errs := map[string]error{
				"several folders": d.unpackStack(t.Context(), plan, []unpack.Folder{{Dir: top, Layers: []string{blob}}}, dir(name+"-work")),
			}
			if err := d.RemoveTree(t.Context(), top); err != nil {
				t.Fatal(err)
			}
			errs["one folder"] = d.unpack(t.Context(), plan, []string{blob}, dir(name+"-one"))
			if err := d.RemoveTree(t.Context(), filepath.Join(disk, name+"-one")); err != nil {
				t.Fatal(err)
			}
			for what, err := range errs {
				if !errors.Is(err, syscall.ENOSPC) || errors.Is(err, unpack.ErrNoStack) || !strings.Contains(err.Error(), "no space left") {
					t.Errorf("%s: %v", what, err)
				}
			}
		})
	}
}

// TestUnpackStackNoHelper checks that a host that cannot unpack into
// several folders gives unpack.ErrNoStack, so that the store uses one
// folder.
func TestUnpackStackNoHelper(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("this test starts the program with the plan of root")
	}
	d := testDriver(t)
	dir := t.TempDir()
	folders := []unpack.Folder{{Dir: filepath.Join(dir, "a"), Layers: []string{"/layer"}}}
	script := func(text string) string {
		p := filepath.Join(t.TempDir(), "sandpit-vmm")
		// As the real program, the script waits for the driver first.
		if err := os.WriteFile(p, []byte("#!/bin/sh\nread -r _ <&3\n"+text+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, c := range []struct {
		name, vmm, work string
		noStack         bool
		want            string
	}{
		{"no program", filepath.Join(dir, "missing"), "/work", true, "missing"},
		{"no mount", script("echo 'sandpit-vmm: mount overlayfs: no' >&2; exit 3"), "/work", true, "mount overlayfs: no"},
		{"an old program", script("echo 'sandpit-vmm: unknown command' >&2; exit 2"), "/work", true, "unknown command"},
		{"a full disk", script("echo 'sandpit-vmm: write x: no space left on device' >&2; exit 5"), "/work", false, "write x: no space left on device"},
		{"a bad layer", script("echo 'sandpit-vmm: bad\tlayer' >&2; exit 1"), "/work", false, "bad layer"},
		{"a path with a comma", script("exit 0"), "/a,b", true, "comma"},
	} {
		d.opts.VMMPath = c.vmm
		err := d.unpackStack(t.Context(), userns.Plan{}, folders, c.work)
		if err == nil || errors.Is(err, unpack.ErrNoStack) != c.noStack || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
