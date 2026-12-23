package agent

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// exportBootConfig is the boot configuration of an export VM.
func exportBootConfig() guestproto.BootConfig {
	return guestproto.BootConfig{Mode: guestproto.BootModeExport, RWSerial: guestproto.DiskSerialRW}
}

// writeExt4Magic writes the ext4 magic number into the fake disk p.
func writeExt4Magic(t *testing.T, p string) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte{0x53, 0xef}, ext4MagicOffset); err != nil {
		t.Fatal(err)
	}
}

// The plan of an export VM with an ext4 disk: a staging tmpfs, and the
// disk read-only on /mnt/source with nosuid, nodev and noexec. Stage 0
// makes no file system and does not change the root.
func TestStage0ExportPlan(t *testing.T) {
	v := newFakeVM(t, exportBootConfig(), guestproto.Config{})
	writeExt4Magic(t, filepath.Join(v.boot, "dev/vdb"))
	r, err := v.s.stage0()
	if err != nil {
		t.Fatalf("stage 0: %v\n%s", err, v.log.String())
	}
	if r.export == nil || r.export.dir != filepath.Join(v.boot, "mnt/source") || r.build != nil || r.env != nil || r.net != (guestproto.NetConfig{}) {
		t.Fatalf("result %+v", r)
	}
	want := []string{
		"mount proc proc B/proc nosuid,nodev,noexec -",
		"mount sysfs sysfs B/sys nosuid,nodev,noexec -",
		"mount devtmpfs devtmpfs B/dev nosuid mode=0755",
		"mount tmpfs tmpfs B/mnt nosuid,nodev mode=0700",
		"mount ext4 B/dev/vdb B/mnt/source ro,nosuid,nodev,noexec -",
	}
	if !slices.Equal(v.rec.calls, want) {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(v.rec.calls, "\n"), strings.Join(want, "\n"))
	}
	fi, err := os.Stat(r.export.dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Errorf("the mount point: %v, %v", fi, err)
	}
	// The fake mount mounts nothing, so the disk has no upper layer.
	if upper, err := r.export.upper(); upper != "" || err != nil {
		t.Errorf("upper = %q, %v", upper, err)
	}
	if err := os.MkdirAll(filepath.Join(r.export.dir, "upper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if upper, err := r.export.upper(); upper != filepath.Join(r.export.dir, "upper") || err != nil {
		t.Errorf("upper = %q, %v", upper, err)
	}
}

// Stage 0 never mounts a disk with data that is not ext4, and it gives the
// errors of the mounts.
func TestStage0ExportErrors(t *testing.T) {
	v := newFakeVM(t, exportBootConfig(), guestproto.Config{})
	writeTestFile(t, filepath.Join(v.boot, "dev/vdb"), "old data", 0o644)
	if r, err := v.s.stage0(); err == nil || !strings.Contains(err.Error(), "no ext4 file system") || r != nil {
		t.Errorf("a disk with other data: %+v, %v", r, err)
	}
	if slices.ContainsFunc(v.rec.calls, func(c string) bool { return strings.Contains(c, "B/mnt") }) {
		t.Errorf("stage 0 mounted the staging tmpfs: %q", v.rec.calls)
	}

	v = newFakeVM(t, exportBootConfig(), guestproto.Config{})
	writeExt4Magic(t, filepath.Join(v.boot, "dev/vdb"))
	v.rec.mountErr = map[string]error{"B/mnt/source": unix.EINVAL}
	if _, err := v.s.stage0(); err == nil || !strings.Contains(err.Error(), "mount ext4 on") {
		t.Errorf("a mount error: %v", err)
	}

	// A disk that is not there.
	v = newFakeVM(t, guestproto.BootConfig{Mode: guestproto.BootModeExport, RWSerial: "other-serial"}, guestproto.Config{})
	if _, err := v.s.stage0(); err == nil || !strings.Contains(err.Error(), "no disk has the serial") {
		t.Errorf("no disk: %v", err)
	}
}

// stage0ExportEnv tells a child process of TestStage0ExportLoop its job.
const stage0ExportEnv = "SANDPIT_TEST_STAGE0_EXPORT_CHILD"

// stage0ExportJob is the job of a child process of TestStage0ExportLoop.
type stage0ExportJob struct {
	Mode     string `json:"mode"` // "prepare" or "export"
	Dir      string `json:"dir"`
	Dev      string `json:"dev"`
	SysBlock string `json:"sys_block,omitempty"`
	Boot     string `json:"boot,omitempty"`
}

// TestStage0ExportLoop runs stage 0 of an export VM as root with a loop
// device and a real ext4 file system. A first child process makes the
// changes of a sandbox with a real overlay on the disk. A second child
// runs stage 0 of the export VM and the layer export, and checks the
// layer. Each child has its own mount namespace (unshare -m). The export
// must not change the disk image.
func TestStage0ExportLoop(t *testing.T) {
	if spec := os.Getenv(stage0ExportEnv); spec != "" {
		runStage0ExportChild(t, spec)
		return
	}
	if os.Geteuid() != 0 {
		t.Skip("loop devices and mounts need root")
	}
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("no unshare program")
	}
	losetup, err := exec.LookPath("losetup")
	if err != nil {
		t.Skip("no losetup program")
	}
	mke2fs := os.Getenv("SANDPIT_TEST_MKE2FS")
	if mke2fs == "" {
		mke2fs = filepath.Join("/usr/lib/sandpit/guest", runtime.GOARCH, "mke2fs")
	}
	if _, err := os.Stat(mke2fs); err != nil {
		if mke2fs, err = exec.LookPath("mke2fs"); err != nil {
			t.Skip("no mke2fs program")
		}
	}
	dir := t.TempDir()
	img := filepath.Join(dir, "rw.img")
	f, err := os.Create(img)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(64 << 20); err != nil {
		t.Fatal(err)
	}
	f.Close()
	// The file system of a sandbox disk, with a journal, as stage 0 of a
	// sandbox makes it.
	if out, err := exec.Command(mke2fs, "-q", "-F", "-t", "ext4", "-m", "0", "-L", "sandpit-rw", img).CombinedOutput(); err != nil {
		t.Fatalf("mke2fs: %v: %s", err, out)
	}
	out, err := exec.Command(losetup, "--find", "--show", img).CombinedOutput()
	if err != nil {
		t.Skipf("loop devices do not work here: losetup: %v: %s", err, out)
	}
	dev := strings.TrimSpace(string(out))
	t.Cleanup(func() { _ = exec.Command(losetup, "-d", dev).Run() })

	// The lower layer: the files of the template.
	for p, body := range map[string]string{
		"lower/etc/passwd":         "root:x:0:0:root:/root:/bin/sh\n",
		"lower/etc/group":          "root:x:0:\n",
		"lower/opt/old/file":       "old",
		"lower/home/agent/.bashrc": "# bashrc\n",
	} {
		writeTestFile(t, filepath.Join(dir, p), body, 0o644)
	}
	runChild := func(job stage0ExportJob) string {
		t.Helper()
		data, _ := json.Marshal(job)
		cmd := exec.Command(unshare, "--mount", "--propagation", "private", "--",
			os.Args[0], "-test.run=^TestStage0ExportLoop$", "-test.count=1", "-test.v")
		cmd.Env = append(os.Environ(), stage0ExportEnv+"="+string(data))
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "STAGE0-EXPORT-CHILD-OK") {
			t.Fatalf("the %s child: %v\n%s", job.Mode, err, out)
		}
		return string(out)
	}
	t.Logf("prepare child:\n%s", runChild(stage0ExportJob{Mode: "prepare", Dir: dir, Dev: dev}))

	// The boot share and the sysfs folder of the export VM.
	boot := filepath.Join(dir, "boot")
	for _, d := range guestproto.BootShareDirs() {
		if err := os.MkdirAll(filepath.Join(boot, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bc, _ := json.Marshal(exportBootConfig())
	writeTestFile(t, filepath.Join(boot, guestproto.BootConfigPath), string(bc), 0o644)
	sysBlock := filepath.Join(dir, "sys")
	writeTestFile(t, filepath.Join(sysBlock, filepath.Base(dev), "serial"), guestproto.DiskSerialRW+"\n", 0o444)

	before := fileSHA256(t, img)
	t.Logf("export child:\n%s", runChild(stage0ExportJob{Mode: "export", Dir: dir, Dev: dev, SysBlock: sysBlock, Boot: boot}))
	if after := fileSHA256(t, img); after != before {
		t.Error("the export changed the disk image")
	}
}

// fileSHA256 returns the SHA-256 of the file p.
func fileSHA256(t *testing.T, p string) string {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// runStage0ExportChild runs in a child process of TestStage0ExportLoop, in
// its own mount namespace.
func runStage0ExportChild(t *testing.T, spec string) {
	var job stage0ExportJob
	if err := json.Unmarshal([]byte(spec), &job); err != nil {
		t.Fatal(err)
	}
	switch job.Mode {
	case "prepare":
		prepareExportDisk(t, job)
	case "export":
		checkExportDisk(t, job)
	default:
		t.Fatalf("unknown job %q", job.Mode)
	}
	if !t.Failed() {
		fmt.Println("STAGE0-EXPORT-CHILD-OK")
	}
}

// prepareExportDisk makes the changes of a sandbox on the disk, through a
// real overlay with the lower layer of the test, as stage 0 of a sandbox
// mounts it. It also writes the other folders of a sandbox disk.
func prepareExportDisk(t *testing.T, job stage0ExportJob) {
	rw, merged := filepath.Join(job.Dir, "rw"), filepath.Join(job.Dir, "merged")
	for _, d := range []string{rw, merged} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := unix.Mount(job.Dev, rw, "ext4", 0, ""); err != nil {
		t.Fatalf("mount the disk: %v", err)
	}
	upper, work := filepath.Join(rw, "upper"), filepath.Join(rw, "work")
	for _, d := range []string{upper, work} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	opts := "lowerdir=" + filepath.Join(job.Dir, "lower") + ",upperdir=" + upper + ",workdir=" + work
	if err := unix.Mount("overlay", merged, "overlay", 0, opts); err != nil {
		t.Fatalf("mount the overlay: %v", err)
	}
	m := func(p string) string { return filepath.Join(merged, p) }
	steps := []error{
		os.WriteFile(m("etc/new.conf"), []byte("new\n"), 0o644),
		os.Remove(m("etc/group")),
		os.RemoveAll(m("opt/old")),
		os.Mkdir(m("opt/old"), 0o755),
		os.WriteFile(m("opt/old/new"), []byte("in an opaque folder"), 0o644),
		os.Symlink("../etc/passwd", m("home/agent/passwd")),
		os.MkdirAll(m("home/agent/.cache/pip"), 0o755),
		os.WriteFile(m("home/agent/.cache/pip/wheel"), []byte("cache"), 0o644),
		os.WriteFile(m("home/agent/a"), []byte("hard"), 0o644),
		os.Link(m("home/agent/a"), m("home/agent/b")),
		os.Chown(m("home/agent/a"), 1000, 1000),
	}
	for i, err := range steps {
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	if err := unix.Unmount(merged, 0); err != nil {
		t.Fatal(err)
	}
	// The other folders of a sandbox disk are outside the upper layer.
	for p, body := range map[string]string{"review/upper/ws.txt": "review", "docker/x": "docker", "shadow/0/x": "shadow"} {
		writeTestFile(t, filepath.Join(rw, p), body, 0o644)
	}
	if err := unix.Unmount(rw, 0); err != nil {
		t.Fatal(err)
	}
}

// checkExportDisk runs stage 0 of the export VM on the disk, then the
// layer export, and checks the layer.
func checkExportDisk(t *testing.T, job stage0ExportJob) {
	log := &testWriter{}
	s := newVMBoot(newLogger(log), job.Boot)
	s.sysBlock = job.SysBlock
	r, err := s.stage0()
	if err != nil {
		t.Fatalf("stage 0: %v\n%s", err, log.String())
	}
	if r.export == nil {
		t.Fatalf("stage 0 gave no export target: %+v", r)
	}
	if err := os.WriteFile(filepath.Join(r.export.dir, "x"), nil, 0o644); !errors.Is(err, unix.EROFS) {
		t.Errorf("the disk is not read-only: %v", err)
	}
	g := startGuest(t, guestproto.Config{}, func(o *options) { o.export = r.export })
	entries, names, end, err := exportLayer(t, g, "/home/agent/.cache")
	if err != nil {
		t.Fatalf("export: %v, %+v\n%s", err, end, g.log.String())
	}
	fmt.Printf("layer: %q\n", names)
	for name, want := range map[string]layerEntry{
		"etc/new.conf":         {typ: tar.TypeReg, body: "new\n"},
		"etc/.wh.group":        {typ: tar.TypeReg},
		"opt/old/":             {typ: tar.TypeDir},
		"opt/old/.wh..wh..opq": {typ: tar.TypeReg},
		"opt/old/new":          {typ: tar.TypeReg, body: "in an opaque folder"},
		"home/agent/passwd":    {typ: tar.TypeSymlink, link: "../etc/passwd"},
		"home/agent/a":         {typ: tar.TypeReg, body: "hard", uid: 1000, gid: 1000},
		"home/agent/b":         {typ: tar.TypeLink, link: "home/agent/a", uid: 1000, gid: 1000},
	} {
		e, ok := entries[name]
		if !ok || e.typ != want.typ || e.body != want.body || e.link != want.link || e.uid != want.uid || e.gid != want.gid {
			t.Errorf("%s: %+v (%v), want %+v", name, e, ok, want)
		}
	}
	for _, name := range names {
		for _, bad := range []string{".cache", "review", "docker", "shadow", "work", ".bashrc"} {
			if strings.Contains(name, bad) {
				t.Errorf("the layer has %s", name)
			}
		}
	}
	if !bytes.Contains([]byte(log.String()), []byte("mounted the read-write disk read-only")) {
		t.Errorf("the log of stage 0:\n%s", log.String())
	}
}
