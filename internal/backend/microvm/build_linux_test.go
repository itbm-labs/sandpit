package microvm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

const layerType = "application/vnd.oci.image.layer.v1.tar+gzip"

// testLayers writes a layer file for each content, and returns the layers
// and the hex SHA-256 of all their bytes, which the fake guest writes at
// the start of the disk.
func testLayers(t *testing.T, contents ...string) ([]templates.Layer, string) {
	t.Helper()
	dir := t.TempDir()
	h := sha256.New()
	var layers []templates.Layer
	for i, c := range contents {
		p := filepath.Join(dir, "layer"+strconv.Itoa(i))
		if err := os.WriteFile(p, []byte(c), 0o444); err != nil {
			t.Fatal(err)
		}
		h.Write([]byte(c))
		sum := sha256.Sum256([]byte(c))
		layers = append(layers, templates.Layer{Path: p, Digest: "sha256:" + hex.EncodeToString(sum[:]), MediaType: layerType, Size: int64(len(c))})
	}
	return layers, hex.EncodeToString(h.Sum(nil))
}

// testTarget makes a sparse target disk of size bytes, as the template
// store does.
func testTarget(t *testing.T, size int64) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "base.ext4")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	return p
}

// helpersIn returns the PIDs of the processes whose command line has dir.
func helpersIn(t *testing.T, dir string) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(strings.TrimSuffix(string(cmdline), "\x00"), "\x00")
		if len(args) == 4 && strings.HasPrefix(args[3], dir+"/") && isHelper(pid, args[3]) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// checkBuildCleanup checks that a disk build left no work folder and no
// helper.
func checkBuildCleanup(t *testing.T, d *driver) {
	t.Helper()
	base := filepath.Join(d.opts.Paths.RuntimeDir, buildDirName)
	if entries, _ := os.ReadDir(base); len(entries) != 0 {
		t.Errorf("the disk build left the work folders %v", entries)
	}
	if pids := helpersIn(t, base); len(pids) != 0 {
		t.Errorf("the builder helpers %v still run", pids)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.builds) != 0 || len(d.children) != 0 {
		t.Errorf("the driver keeps the builds %v and the children %v", d.builds, d.children)
	}
}

func TestBuildDisk(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeBuild)
	d := testDriver(t)
	// The second layer is larger than one write to the guest.
	layers, sum := testLayers(t, "first layer", strings.Repeat("second layer ", copyChunk/4))
	dst := testTarget(t, 64<<20)
	before, err := os.Lstat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.BuildDisk(context.Background(), layers, dst); err != nil {
		t.Fatal(err)
	}
	after, err := os.Lstat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if after.Size() != before.Size() || !os.SameFile(before, after) {
		t.Errorf("BuildDisk changed or replaced the disk: size %d, same file %v", after.Size(), os.SameFile(before, after))
	}
	got := make([]byte, len(sum))
	f, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.ReadAt(got, 0); err != nil || string(got) != sum {
		t.Errorf("the disk starts with %q, %v; want the hash %q of the layers", got, err, sum)
	}
	if blocks := after.Sys().(*syscall.Stat_t).Blocks * 512; blocks > 1<<20 {
		t.Errorf("the disk is not sparse after the build: %d bytes allocated", blocks)
	}
	checkBuildCleanup(t, d)

	// A second build of the same driver works.
	dst2 := testTarget(t, 64<<20)
	if err := d.BuildDisk(context.Background(), layers[:1], dst2); err != nil {
		t.Fatal(err)
	}
	checkBuildCleanup(t, d)
}

// A layers disk gets the base disk below it, read-only. The fake helper
// checks the disks and the boot configuration of the VM.
func TestBuildLayersDisk(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeBuild)
	d := testDriver(t)
	layers, sum := testLayers(t, "third layer")
	base, dst := testTarget(t, 64<<20), testTarget(t, 64<<20)
	if err := os.Chmod(base, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := d.BuildLayersDisk(context.Background(), base, layers, dst); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{dst: sum, base: strings.Repeat("\x00", len(sum))} {
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len(want))
		if _, err := f.ReadAt(got, 0); err != nil || string(got) != want {
			t.Errorf("%s starts with %q, %v; want %q", p, got, err, want)
		}
		f.Close()
	}
	checkBuildCleanup(t, d)

	for name, base := range map[string]string{"no base": "", "a missing base": filepath.Join(t.TempDir(), "x.ext4"), "a folder": t.TempDir()} {
		if err := d.BuildLayersDisk(context.Background(), base, layers, testTarget(t, 64<<20)); err == nil || !strings.Contains(err.Error(), "base disk") {
			t.Errorf("%s: got %v, want an error of the base disk", name, err)
		}
	}
	// One file cannot be the base disk and the new disk.
	if err := d.BuildLayersDisk(context.Background(), dst, layers, dst); err == nil {
		t.Error("a build of a disk above itself worked")
	}
	checkBuildCleanup(t, d)
}

func TestBuildDiskGuestError(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeBuildFail)
	d := testDriver(t)
	layers, _ := testLayers(t, "layer")
	err := d.BuildDisk(context.Background(), layers, testTarget(t, 64<<20))
	if err == nil || !strings.Contains(err.Error(), "the builder VM could not build the disk: unpack:  [2Jbad  layer   end") {
		t.Fatalf("BuildDisk = %v", err)
	}
	for _, bad := range []string{"\x1b", "\x07", "\x00", "\u202e"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("the error has the guest character %q: %q", bad, err)
		}
	}
	// The error has the cleaned end of the log of the builder VM.
	if !strings.Contains(err.Error(), "console: fake guest ready") {
		t.Errorf("the error has no log tail: %q", err)
	}
	checkBuildCleanup(t, d)
}

// TestBuildDiskFull checks that a build that fails on a full disk of the
// host has the error of a full disk: the guest cannot tell the reason.
func TestBuildDiskFull(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeBuildFail)
	d := testDriver(t)
	layers, _ := testLayers(t, "layer")
	old := hostFree
	t.Cleanup(func() { hostFree = old })
	for free, full := range map[int64]bool{0: true, minFreeAfterBuild - 1: true, minFreeAfterBuild: false} {
		hostFree = func(string) (int64, error) { return free, nil }
		err := d.BuildDisk(context.Background(), layers, testTarget(t, 64<<20))
		if err == nil || errors.Is(err, syscall.ENOSPC) != full || !strings.Contains(err.Error(), "the builder VM could not build the disk") {
			t.Errorf("BuildDisk with %d free bytes = %v", free, err)
		}
	}
	hostFree = func(string) (int64, error) { return 0, errors.New("not known") }
	if err := d.BuildDisk(context.Background(), layers, testTarget(t, 64<<20)); err == nil || errors.Is(err, syscall.ENOSPC) {
		t.Errorf("BuildDisk with an unknown free space = %v", err)
	}
	checkBuildCleanup(t, d)
}

// TestBuildDiskEarlyOK checks that BuildDisk refuses an OK answer of the
// guest before the last layer byte.
func TestBuildDiskEarlyOK(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeBuildEarly)
	d := testDriver(t)
	// The second layer is larger than the stream window of the guest.
	layers, _ := testLayers(t, "first layer", strings.Repeat("x", 4<<20))
	err := d.BuildDisk(context.Background(), layers, testTarget(t, 64<<20))
	if err == nil || !strings.Contains(err.Error(), "told that the disk is ready after") {
		t.Fatalf("BuildDisk = %v", err)
	}
	checkBuildCleanup(t, d)
}

func TestBuildDiskNoFeature(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeBuildNoDisk)
	d := testDriver(t)
	layers, _ := testLayers(t, "layer")
	err := d.BuildDisk(context.Background(), layers, testTarget(t, 64<<20))
	if err == nil || !strings.Contains(err.Error(), "cannot build disks") {
		t.Fatalf("BuildDisk = %v", err)
	}
	checkBuildCleanup(t, d)
}

func TestBuildDiskAbort(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeAbort)
	d := testDriver(t)
	layers, _ := testLayers(t, "layer")
	err := d.BuildDisk(context.Background(), layers, testTarget(t, 64<<20))
	if err == nil || !strings.Contains(err.Error(), "start the builder VM") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("BuildDisk = %v", err)
	}
	if strings.Contains(err.Error(), "\x1b") {
		t.Errorf("the error has an escape character: %q", err)
	}
	checkBuildCleanup(t, d)
}

func TestBuildDiskCancel(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeIdle)
	d := testDriver(t)
	layers, _ := testLayers(t, "layer")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := d.BuildDisk(ctx, layers, testTarget(t, 64<<20))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("BuildDisk = %v", err)
	}
	checkBuildCleanup(t, d)
}

func TestBuildDiskBadTarget(t *testing.T) {
	d := testDriver(t)
	layers, _ := testLayers(t, "layer")
	dir := t.TempDir()
	odd := filepath.Join(dir, "odd")
	if err := os.WriteFile(odd, make([]byte, 1000), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(testTarget(t, 1<<20), link); err != nil {
		t.Fatal(err)
	}
	for _, dst := range []string{"", "base.ext4", "/", dir + "/../x", filepath.Join(dir, "none"), odd, empty, link, dir} {
		if err := d.BuildDisk(context.Background(), layers, dst); err == nil {
			t.Errorf("BuildDisk(%q) worked", dst)
		}
	}
	if _, err := os.Lstat(filepath.Join(d.opts.Paths.RuntimeDir, buildDirName)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("BuildDisk with a bad target made a work folder: %v", err)
	}
}

func TestBuildDiskBadLayers(t *testing.T) {
	d := testDriver(t)
	dst := testTarget(t, 1<<20)
	good, _ := testLayers(t, "layer")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(good[0].Path, link); err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		change func([]templates.Layer) []templates.Layer
		want   string
	}{
		"none":       {func([]templates.Layer) []templates.Layer { return nil }, "no layers"},
		"size":       {func(l []templates.Layer) []templates.Layer { l[0].Size++; return l }, "not a regular file of 6 bytes"},
		"negative":   {func(l []templates.Layer) []templates.Layer { l[0].Size = -1; return l }, "negative size"},
		"media type": {func(l []templates.Layer) []templates.Layer { l[0].MediaType = ""; return l }, "no media type"},
		"link":       {func(l []templates.Layer) []templates.Layer { l[0].Path = link; return l }, "layer 1"},
		"folder":     {func(l []templates.Layer) []templates.Layer { l[0].Path = t.TempDir(); return l }, "not a regular file"},
		"many": {func(l []templates.Layer) []templates.Layer {
			for len(l) <= maxBuildLayers {
				l = append(l, l[0])
			}
			return l
		}, "at most 256"},
	} {
		layers := tt.change(append([]templates.Layer(nil), good...))
		if err := d.BuildDisk(context.Background(), layers, dst); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: BuildDisk = %v, want %q", name, err, tt.want)
		}
	}
}

// TestSweepBuildDirs checks that a new disk build removes the work folders
// of builder VMs that no longer run, and keeps the others.
func TestSweepBuildDirs(t *testing.T) {
	d := testDriver(t)
	base := filepath.Join(d.opts.Paths.RuntimeDir, buildDirName)
	mk := func(id string, pid int) string {
		run := filepath.Join(base, id, "run")
		if err := os.MkdirAll(run, 0o700); err != nil {
			t.Fatal(err)
		}
		if pid > 0 {
			if err := os.WriteFile(filepath.Join(run, vmmconf.PIDFile), []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return run
	}
	stale := mk("aaaaaaaaaaaa", os.Getpid()) // Not a helper.
	nopid := mk("bbbbbbbbbbbb", 0)
	mine := mk("cccccccccccc", 0)
	junk := mk("not an id", 0)
	if err := os.WriteFile(filepath.Join(base, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	live := mk("dddddddddddd", 0)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, helperCommand, "--config", filepath.Join(live, vmmconf.ConfigFile))
	cmd.Env = append(os.Environ(), envFakeMode+"="+modeIdle)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if err := os.WriteFile(filepath.Join(live, vmmconf.PIDFile), []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Directly after the start, the kernel can still show an empty command
	// line. A real helper writes its own PID file, so it has its command
	// line before the file exists.
	liveCfg := filepath.Join(live, vmmconf.ConfigFile)
	for deadline := time.Now().Add(10 * time.Second); !isHelper(cmd.Process.Pid, liveCfg); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("isHelper does not find the fake helper")
		}
	}
	d.mu.Lock()
	d.builds["cccccccccccc"] = true
	d.mu.Unlock()

	id, work, err := d.newBuildDir()
	if err != nil {
		t.Fatal(err)
	}
	if !vmmconf.ValidID(id) || work != filepath.Join(base, id) {
		t.Errorf("newBuildDir = %q, %q", id, work)
	}
	for _, p := range []string{filepath.Dir(stale), filepath.Dir(nopid), filepath.Dir(junk), filepath.Join(base, "file")} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the stale entry %s stays: %v", p, err)
		}
	}
	for _, p := range []string{mine, live, work} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("the folder %s of a running build is gone: %v", p, err)
		}
	}
	d.removeBuildDir(id, work)
	if _, err := os.Lstat(work); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("removeBuildDir left %s: %v", work, err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.builds[id] {
		t.Errorf("removeBuildDir kept the ID %s", id)
	}
}
