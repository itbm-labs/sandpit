package gvisor

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// forEachPlan runs f with the plan of a daemon with root (only as root),
// and with a rootless plan through sandpit-vmm.
func forEachPlan(t *testing.T, f func(t *testing.T, d *driver)) {
	if os.Geteuid() == 0 {
		t.Run("root", func(t *testing.T) { f(t, testDriver(t)) })
	}
	t.Run("rootless", func(t *testing.T) {
		if testing.Short() {
			t.Skip("this test builds sandpit-vmm")
		}
		d := testDriver(t)
		if os.Geteuid() == 0 {
			plan := userns.Plan{Rootless: true, HostUID: 0, HostGID: 0,
				SubUID: userns.Range{Start: 200000, Count: 65536}, SubGID: userns.Range{Start: 300000, Count: 65536}}
			old := writeMappings
			writeMappings = directMappings
			t.Cleanup(func() { writeMappings = old })
			d.newPlan = func() (userns.Plan, error) { return plan, nil }
		} else if _, err := userns.NewPlan(); err != nil {
			t.Skipf("no rootless plan for this user: %v", err)
		}
		d.opts.VMMPath, _ = testBinaries(t)
		f(t, d)
	})
}

// diskState makes the disk state of the sandbox testID.
func diskState(t *testing.T, d *driver, text string) string {
	t.Helper()
	data, _, err := d.dirs(testID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{vmmconf.UpperDir, vmmconf.WorkDir, vmmconf.GuestFilesDir, vmmconf.DockerDir, vmmconf.ReviewDir + "/" + vmmconf.UpperDir,
		vmmconf.ReviewDir + "/" + vmmconf.WorkDir, vmmconf.ShadowDir + "/0"} {
		dir := filepath.Join(data, p)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "state"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(data, vmmconf.ShadowDir, "1"), []byte(text), 0o600); err != nil {
		t.Fatal(err) // A shadow file.
	}
	return data
}

func fileText(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(data)
}

func TestSnapshotAndPlace(t *testing.T) {
	forEachPlan(t, func(t *testing.T, d *driver) {
		ctx := t.Context()
		data := diskState(t, d, "first")
		dir := t.TempDir()
		snap, staged, old := filepath.Join(dir, "snap"), filepath.Join(dir, "staged"), filepath.Join(dir, "old")
		st, err := d.SnapshotDisk(ctx, testID, snap, backend.SnapshotOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if st.Bytes < 20 {
			t.Errorf("the copy has %d bytes", st.Bytes)
		}
		parts := []string{"upper", "docker", "review/upper", "shadow/0"}
		for _, p := range parts {
			if got := fileText(t, filepath.Join(snap, p, "state")); got != "first" {
				t.Errorf("%s of the snapshot has %q", p, got)
			}
		}
		for _, p := range []string{"work", "guest-files", "review/work"} {
			if _, err := os.Lstat(filepath.Join(snap, p)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the snapshot has %s: %v", p, err)
			}
		}
		if got := fileText(t, filepath.Join(snap, "shadow/1")); got != "first" {
			t.Errorf("the shadow file of the snapshot has %q", got)
		}
		if n, err := d.SnapshotUsage(ctx, snap); err != nil || n <= 0 {
			t.Errorf("SnapshotUsage = %d, %v", n, err)
		}
		diskState(t, d, "second")

		// Restore a copy of the snapshot, and keep the disk that was there.
		if _, err := d.CopySnapshot(ctx, snap, staged, backend.SnapshotOptions{}); err != nil {
			t.Fatal(err)
		}
		for range 2 { // The second call has nothing to do.
			if err := d.PlaceSnapshot(ctx, testID, staged, old); err != nil {
				t.Fatal(err)
			}
		}
		for _, p := range parts {
			if got := fileText(t, filepath.Join(data, p, "state")); got != "first" {
				t.Errorf("%s of the sandbox has %q after the restore", p, got)
			}
			if got := fileText(t, filepath.Join(old, p, "state")); got != "second" {
				t.Errorf("%s of the old disk has %q", p, got)
			}
		}

		if got := fileText(t, filepath.Join(data, "shadow/1")); got != "first" {
			t.Errorf("the shadow file has %q after the restore", got)
		}
		if got := fileText(t, filepath.Join(old, "shadow/1")); got != "second" {
			t.Errorf("the shadow file of the old disk has %q", got)
		}

		// Another sandbox gets the disk, and only one time.
		const other = "ba9876543210"
		if err := d.PlaceSnapshot(ctx, other, snap, ""); err != nil {
			t.Fatal(err)
		}
		if got := fileText(t, filepath.Join(d.opts.Paths.SandboxDataDir(other), "upper", "state")); got != "first" {
			t.Errorf("the other sandbox has %q", got)
		}
		if err := d.PlaceSnapshot(ctx, other, old, ""); err == nil {
			t.Error("a second disk for a sandbox gives no error")
		}
		if err := d.RemoveSnapshot(ctx, old); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(old); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the snapshot is still there: %v", err)
		}
	})
}

// TestPlaceSnapshotParts restores a snapshot that does not have each part of
// the sandbox: the other parts go to the old disk, also when the first call
// stops after some moves.
func TestPlaceSnapshotParts(t *testing.T) {
	forEachPlan(t, func(t *testing.T, d *driver) {
		ctx := t.Context()
		data := diskState(t, d, "now")
		dir := t.TempDir()
		staged, old := filepath.Join(dir, "staged"), filepath.Join(dir, "old")
		if err := os.MkdirAll(filepath.Join(staged, "upper"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(staged, "upper", "state"), []byte("then"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := d.PlaceSnapshot(ctx, testID, staged, ""); err == nil {
			t.Fatal("a snapshot over a disk gives no error")
		}
		if err := d.PlaceSnapshot(ctx, testID, staged, old); err != nil {
			t.Fatal(err)
		}
		check := func() {
			t.Helper()
			if got := fileText(t, filepath.Join(data, "upper", "state")); got != "then" {
				t.Errorf("the sandbox has the upper layer %q", got)
			}
			for _, p := range []string{"docker", "review/upper", "shadow/0"} {
				if _, err := os.Lstat(filepath.Join(data, p)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the sandbox still has %s: %v", p, err)
				}
				if got := fileText(t, filepath.Join(old, p, "state")); got != "now" {
					t.Errorf("the old disk has %q in %s", got, p)
				}
			}
		}
		check()
		// A stop after the move of the upper layer, before the move of
		// another part: the next call does not take the new upper layer for
		// a part of the old disk.
		if err := os.MkdirAll(filepath.Join(staged, "docker"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(old, "upper")); err != nil {
			t.Fatal(err)
		}
		if err := d.PlaceSnapshot(ctx, testID, staged, old); err != nil {
			t.Fatal(err)
		}
		if got := fileText(t, filepath.Join(data, "upper", "state")); got != "then" {
			t.Errorf("after the second call, the sandbox has the upper layer %q", got)
		}
		if fi, err := os.Lstat(filepath.Join(data, "docker")); err != nil || !fi.IsDir() {
			t.Errorf("after the second call, the sandbox has no Docker folder: %v", err)
		}
	})
}

func TestSnapshotLive(t *testing.T) {
	forEachPlan(t, func(t *testing.T, d *driver) {
		data := diskState(t, d, "first")
		snap := filepath.Join(t.TempDir(), "snap")
		var resumed int
		st, err := d.SnapshotDisk(t.Context(), testID, snap, backend.SnapshotOptions{LayersOnly: true, Pause: func(context.Context) (func(), error) {
			if err := os.WriteFile(filepath.Join(data, "upper/state"), []byte("in the pause"), 0o600); err != nil {
				return nil, err
			}
			return func() { resumed++ }, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		if resumed != 1 || st.Paused <= 0 {
			t.Errorf("resumed %d times, stats %+v", resumed, st)
		}
		if got := fileText(t, filepath.Join(snap, "upper/state")); got != "in the pause" {
			t.Errorf("the snapshot has %q", got)
		}
		if _, err := os.Lstat(filepath.Join(snap, "docker")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a snapshot of the layers has the Docker storage: %v", err)
		}

		// The guest does not answer: the copy fails with this error.
		bad := errors.New("no answer")
		_, err = d.SnapshotDisk(t.Context(), testID, snap+"2", backend.SnapshotOptions{Pause: func(context.Context) (func(), error) { return nil, bad }})
		if !errors.Is(err, bad) {
			t.Errorf("error %v, want %v", err, bad)
		}
		// The end of the request in the pause lets the guest continue.
		ctx, cancel := context.WithCancel(t.Context())
		resumed = 0
		_, err = d.SnapshotDisk(ctx, testID, snap+"3", backend.SnapshotOptions{Pause: func(context.Context) (func(), error) {
			cancel()
			return func() { resumed++ }, nil
		}})
		if !errors.Is(err, context.Canceled) || resumed != 1 {
			t.Errorf("error %v, resumed %d times", err, resumed)
		}
	})
}

func TestExportSnapshot(t *testing.T) {
	forEachPlan(t, func(t *testing.T, d *driver) {
		data := diskState(t, d, "first")
		if err := unix.Mknod(filepath.Join(data, "upper/gone"), unix.S_IFCHR, 0); errors.Is(err, unix.EPERM) {
			t.Skip("this kernel does not let a user make a whiteout")
		} else if err != nil {
			t.Fatal(err)
		}
		snap := filepath.Join(t.TempDir(), "snap")
		if _, err := d.SnapshotDisk(t.Context(), testID, snap, backend.SnapshotOptions{LayersOnly: true}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, "upper/state"), []byte("second"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			dir  string
			part backend.SnapshotPart
			want string
		}{{snap, backend.SnapshotRoot, "first"}, {"", backend.SnapshotRoot, "second"}, {snap, backend.SnapshotReview, "first"}} {
			var buf bytes.Buffer
			if _, err := d.ExportSnapshot(t.Context(), testID, c.dir, c.part, backend.ExportOptions{}, &buf); err != nil {
				t.Fatal(err)
			}
			got, _ := readLayer(t, buf.Bytes())
			if got["state"].data != c.want {
				t.Errorf("%q %s: the file has %q, want %q", c.dir, c.part, got["state"].data, c.want)
			}
			if _, ok := got[".wh.gone"]; ok != (c.part == backend.SnapshotRoot) {
				t.Errorf("%q %s: entries %v", c.dir, c.part, got)
			}
		}
		if _, err := d.ExportSnapshot(t.Context(), testID, snap, "other", backend.ExportOptions{}, io.Discard); !errors.Is(err, backend.ErrNoSnapshotPart) {
			t.Errorf("an unknown part: %v", err)
		}
	})
}

func TestSnapshotErrors(t *testing.T) {
	d := testDriver(t)
	dir := t.TempDir()
	if _, err := d.SnapshotDisk(t.Context(), testID, filepath.Join(dir, "s"), backend.SnapshotOptions{}); err == nil || !strings.Contains(err.Error(), "no disk") {
		t.Errorf("a snapshot with no disk: %v", err)
	}
	if _, err := d.SnapshotDisk(t.Context(), "../x", filepath.Join(dir, "s"), backend.SnapshotOptions{}); err == nil {
		t.Error("a snapshot of a bad ID gives no error")
	}
	for _, bad := range []string{"", "/", "rel", "/a/../b"} {
		if err := checkSnapshotDir(bad); err == nil {
			t.Errorf("checkSnapshotDir(%q) gives no error", bad)
		}
	}
	if err := checkSnapshotDir("/a/b"); err != nil {
		t.Error(err)
	}
}

// TestCopyControl gives bad messages to the reader of "sandpit-vmm
// disk-copy".
func TestCopyControl(t *testing.T) {
	for _, in := range []string{"no json\n", strings.Repeat("x", maxCopyMessage+1)} {
		c := &copyControl{}
		if _, err := c.Write([]byte(in)); err == nil {
			t.Errorf("the message %.10q gives no error", in)
		}
	}
	var done int64
	c := &copyControl{o: backend.SnapshotOptions{Progress: func(n int64) { done = n }}}
	for _, part := range []string{`{"do`, `ne":5}` + "\n" + `{"done":7,"cloned":true,"end":true}` + "\n"} {
		if _, err := c.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	if done != 5 || !c.ended || c.st.Bytes != 7 || !c.st.Cloned {
		t.Errorf("progress %d, control %+v", done, c)
	}
	if _, err := c.Write([]byte(`{"full":true}` + "\n")); err != nil || !c.full {
		t.Errorf("a full disk gives %v, control %+v", err, c)
	}
}
