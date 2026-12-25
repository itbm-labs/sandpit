package agent

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// The names of the boot share are the names that the daemon writes into
// the guest-files folder.
func TestBootFileNames(t *testing.T) {
	for _, tc := range [][2]string{
		{bootConfigFile, vmmconf.GuestConfigFile},
		{bootCAFile, vmmconf.CACertFile},
		{bootResolvFile, vmmconf.ResolvConfFile},
		{bootHostsFile, vmmconf.HostsFile},
		{bootConfigFile, filepath.Base(guestproto.ConfigPath)},
		{bootCAFile, filepath.Base(guestproto.CACertPath)},
	} {
		if tc[0] != tc[1] {
			t.Errorf("the boot file %q is %q for the daemon", tc[0], tc[1])
		}
	}
	if guestInterface != "eth0" {
		t.Errorf("the network card is %q", guestInterface)
	}
}

func TestIsVMBoot(t *testing.T) {
	root := t.TempDir()
	if isVMBoot(root) {
		t.Fatal("VM mode with no boot configuration")
	}
	writeTestFile(t, filepath.Join(root, guestproto.BootConfigPath), "{}", 0o644)
	if !isVMBoot(root) {
		t.Fatal("no VM mode with a boot configuration")
	}
	// In gVisor, the guest folder has the config: a /vm.json of the
	// template does not start the VM mode.
	writeTestFile(t, filepath.Join(root, guestproto.ConfigPath), "{}", 0o644)
	if isVMBoot(root) {
		t.Fatal("VM mode with the gVisor guest folder")
	}
}

// fakeSysfs makes a sysfs block folder with a serial for each disk name.
func fakeSysfs(t *testing.T, serials map[string]string) string {
	dir := t.TempDir()
	for name, sn := range serials {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if sn != "" {
			writeTestFile(t, filepath.Join(dir, name, "serial"), sn, 0o444)
		}
	}
	return dir
}

func TestScanDisks(t *testing.T) {
	dir := fakeSysfs(t, map[string]string{
		"vda":   "sandpit-base\n",
		"vdb":   "sandpit-rw",
		"vdc":   "other\n",
		"loop0": "", // no serial
		"Bad":   "sandpit-rw",
	})
	got, err := scanDisks(dir, []string{guestproto.DiskSerialBase, guestproto.DiskSerialRW})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[guestproto.DiskSerialBase] != "vda" || got[guestproto.DiskSerialRW] != "vdb" {
		t.Fatalf("got %v", got)
	}
	dup := fakeSysfs(t, map[string]string{"vda": "sandpit-rw", "vdb": "sandpit-rw\x00\n"})
	if _, err := scanDisks(dup, []string{guestproto.DiskSerialRW}); err == nil || !strings.Contains(err.Error(), "the same serial") {
		t.Fatalf("two disks with one serial: %v", err)
	}
	s := &vmBoot{log: newLogger(io.Discard), sysBlock: dir, diskWait: 100 * time.Millisecond}
	if _, err := s.findDisks([]string{"missing"}); err == nil || !strings.Contains(err.Error(), "no disk has the serial missing") {
		t.Fatalf("missing disk: %v", err)
	}
}

func TestProbeDisk(t *testing.T) {
	dir := t.TempDir()
	zero := filepath.Join(dir, "zero")
	if err := os.WriteFile(zero, make([]byte, 128<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	ext4 := make([]byte, 8192)
	ext4[ext4MagicOffset], ext4[ext4MagicOffset+1] = 0x53, 0xef
	ext4[100] = 1 // other superblock data
	extPath := filepath.Join(dir, "ext4")
	if err := os.WriteFile(extPath, ext4, 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]diskState{zero: diskEmpty, extPath: diskExt4, other: diskOther} {
		if got, err := probeDisk(p); err != nil || got != want {
			t.Errorf("%s: %v, %v; want %v", filepath.Base(p), got, err, want)
		}
	}
	if _, err := probeDisk(filepath.Join(dir, "missing")); err == nil {
		t.Error("no error for a missing disk")
	}
}

// sysRecorder is a fake vmSys. It records each call, with the boot share
// as "B" and the new root as "R".
type sysRecorder struct {
	mu      sync.Mutex
	calls   []string
	boot    string
	root    string
	mounted map[string]bool
	mkfsErr error
	// resizeErr is the error of a resize.
	resizeErr error
	// mountErr has the errors of mounts, by the target or by the options.
	mountErr map[string]error
	// rootFiles tells that vmSys.ownedByRoot answers yes.
	rootFiles bool
}

func (r *sysRecorder) rel(p string) string {
	for _, x := range []struct{ dir, name string }{{r.root, "R"}, {r.boot, "B"}} {
		if p == x.dir {
			return x.name
		}
		if strings.HasPrefix(p, x.dir+"/") {
			return x.name + p[len(x.dir):]
		}
	}
	return p
}

func (r *sysRecorder) add(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, fmt.Sprintf(format, args...))
}

func (r *sysRecorder) sys() vmSys {
	return vmSys{
		mount: func(source, target, fstype string, flags uintptr, data string) error {
			r.add("mount %s %s %s %s %s", dash(fstype), dash(r.rel(source)), r.rel(target), dash(flagNames(flags)), dash(r.relList(data)))
			return cmp.Or(r.mountErr[r.rel(target)], r.mountErr[data])
		},
		unmount: func(target string, flags int) error {
			r.add("unmount %s", r.rel(target))
			return nil
		},
		switchRoot: func(newRoot string) error {
			r.add("switch-root %s", r.rel(newRoot))
			return nil
		},
		run: func(_ time.Duration, prog string, args ...string) ([]byte, error) {
			for i := range args {
				args[i] = r.rel(args[i])
			}
			r.add("run %s %s", r.rel(prog), strings.Join(args, " "))
			return []byte("mke2fs output"), r.mkfsErr
		},
		mounted: func(p string) bool { return r.mounted[r.rel(p)] },
		chown: func(p string, uid, gid int) error {
			r.add("chown %s %d:%d", r.rel(p), uid, gid)
			return nil
		},
		ownedByRoot: func(fs.FileInfo) bool { return r.rootFiles },
		resize: func(dir string, blocks uint64) error {
			r.add("resize %s %d", r.rel(dir), blocks)
			return r.resizeErr
		},
	}
}

// relList changes the paths in a list of mount options.
func (r *sysRecorder) relList(data string) string {
	if data == "" {
		return ""
	}
	parts := strings.Split(data, ",")
	for i, p := range parts {
		if k, v, ok := strings.Cut(p, "="); ok {
			parts[i] = k + "=" + r.rel(v)
		}
	}
	return strings.Join(parts, ",")
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func flagNames(f uintptr) string {
	var out []string
	for _, x := range []struct {
		bit  uintptr
		name string
	}{
		{unix.MS_BIND, "bind"}, {unix.MS_REMOUNT, "remount"}, {unix.MS_RDONLY, "ro"}, {unix.MS_NOSUID, "nosuid"},
		{unix.MS_NODEV, "nodev"}, {unix.MS_NOEXEC, "noexec"}, {unix.MS_RELATIME, "relatime"},
	} {
		if f&x.bit != 0 {
			out = append(out, x.name)
			f &^= x.bit
		}
	}
	if f != 0 {
		out = append(out, fmt.Sprintf("%#x", f))
	}
	return strings.Join(out, ",")
}

// fakeVM is a boot share and a new root for stage 0 with a fake vmSys.
type fakeVM struct {
	boot, root string
	rec        *sysRecorder
	s          *vmBoot
	log        *testWriter
}

func newFakeVM(t *testing.T, bc guestproto.BootConfig, cfg guestproto.Config) *fakeVM {
	boot, root := t.TempDir(), t.TempDir()
	for _, d := range guestproto.BootShareDirs() {
		if err := os.Mkdir(filepath.Join(boot, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.Marshal(bc)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(boot, guestproto.BootConfigPath), string(data), 0o644)
	cdata, _ := json.Marshal(cfg)
	writeTestFile(t, filepath.Join(boot, bootConfigFile), string(cdata), 0o644)
	writeTestFile(t, filepath.Join(boot, bootCAFile), "CA PEM\n", 0o644)
	writeTestFile(t, filepath.Join(boot, bootResolvFile), "nameserver 192.168.127.1\n", 0o644)
	writeTestFile(t, filepath.Join(boot, bootHostsFile), "127.0.0.1\tlocalhost\n", 0o644)
	// The disks: vda is the base disk, vdb the new read-write disk, and vdd
	// the layers disk.
	writeTestFile(t, filepath.Join(boot, "dev/vda"), "", 0o644)
	writeTestFile(t, filepath.Join(boot, "dev/vdd"), "", 0o644)
	if err := os.WriteFile(filepath.Join(boot, "dev/vdb"), make([]byte, 128<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	sysBlock := fakeSysfs(t, map[string]string{"vda": "sandpit-base\n", "vdb": "sandpit-rw\n", "vdc": "other\n", "vdd": "sandpit-layers\n"})
	// The image: /etc/resolv.conf is a link into /run.
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../run/systemd/resolve/stub-resolv.conf", filepath.Join(root, "etc/resolv.conf")); err != nil {
		t.Fatal(err)
	}
	rec := &sysRecorder{boot: boot, root: root}
	log := &testWriter{}
	s := &vmBoot{log: newLogger(log), sys: rec.sys(), boot: boot, sysBlock: sysBlock, root: root, diskWait: 100 * time.Millisecond}
	return &fakeVM{boot: boot, root: root, rec: rec, s: s, log: log}
}

func sandboxBootConfig() guestproto.BootConfig {
	return guestproto.BootConfig{
		Mode:       guestproto.BootModeSandbox,
		BaseSerial: guestproto.DiskSerialBase,
		RWSerial:   guestproto.DiskSerialRW,
		// The workspace comes first, but it is deeper than the source.
		Shares: []guestproto.Share{
			{Tag: "m0", Path: "/home/me/src/app"},
			{Tag: "src", Path: "/run/sandbox/source", ReadOnly: true},
		},
		Shadows: []guestproto.Shadow{
			{Index: 1, GuestPath: "/home/me/src/app/a/b/deep"},
			{Index: 0, GuestPath: "/home/me/src/app/node_modules"},
		},
		Net:       guestproto.NetConfig{Address: "192.168.127.2/30", Gateway: "192.168.127.1", MTU: 1500},
		DockerDir: "/var/lib/docker",
		Env:       []string{"PATH=/usr/bin:/bin", "IMAGE=1"},
	}
}

// The mount plan of a sandbox on its first boot, against a fake sysfs.
func TestStage0SandboxPlan(t *testing.T) {
	v := newFakeVM(t, sandboxBootConfig(), guestproto.Config{AgentUser: "agent", AgentUID: 4321})
	r, err := v.s.stage0()
	if err != nil {
		t.Fatalf("stage 0: %v\n%s", err, v.log.String())
	}
	if r.build != nil || !slices.Equal(r.env, []string{"PATH=/usr/bin:/bin", "IMAGE=1"}) || r.net.Address != "192.168.127.2/30" {
		t.Fatalf("result %+v", r)
	}
	fi, err := os.Stat(filepath.Join(v.boot, "mnt/base"))
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	want := []string{
		"mount proc proc B/proc nosuid,nodev,noexec -",
		"mount sysfs sysfs B/sys nosuid,nodev,noexec -",
		"mount devtmpfs devtmpfs B/dev nosuid mode=0755",
		"run B/bin/mke2fs -q -F -t ext4 -m 0 -L sandpit-rw -E nodiscard,assume_storage_prezeroed=1 B/dev/vdb",
		"mount tmpfs tmpfs B/mnt nosuid,nodev mode=0700",
		"mount ext4 B/dev/vda B/mnt/base ro -",
		"mount ext4 B/dev/vdb B/mnt/rw - -",
		fmt.Sprintf("chown B/mnt/rw/upper %d:%d", st.Uid, st.Gid),
		"mount overlay overlay B/mnt/root - lowerdir=B/mnt/base,upperdir=B/mnt/rw/upper,workdir=B/mnt/rw/work",
		"switch-root B/mnt/root",
		"mount proc proc R/proc nosuid,nodev,noexec -",
		"mount sysfs sysfs R/sys nosuid,nodev,noexec -",
		"mount devtmpfs devtmpfs R/dev nosuid mode=0755",
		"mount devpts devpts R/dev/pts nosuid,noexec newinstance,ptmxmode=0666,mode=0620,gid=5",
		"mount tmpfs shm R/dev/shm nosuid,nodev mode=1777",
		"mount mqueue mqueue R/dev/mqueue nosuid,nodev,noexec -",
		"mount cgroup2 cgroup2 R/sys/fs/cgroup nosuid,nodev,noexec,relatime -",
		"mount tmpfs tmpfs R/run nosuid,nodev mode=0755",
		"mount ext4 R/dev/vdb R/.sandpit - -",
		"mount - R/.sandpit/docker R/var/lib/docker bind -",
		"mount virtiofs src R/run/sandbox/source ro -",
		"mount virtiofs m0 R/home/me/src/app - -",
		"chown R/.sandpit/shadow/0 4321:4321",
		"mount - R/.sandpit/shadow/0 R/home/me/src/app/node_modules bind -",
		"chown R/.sandpit/shadow/1 4321:4321",
		"mount - R/.sandpit/shadow/1 R/home/me/src/app/a/b/deep bind -",
		"unmount R/.sandpit",
		"mount tmpfs tmpfs R/.sandpit nosuid,nodev,noexec mode=0755",
		"mount - - R/.sandpit remount,ro,nosuid,nodev,noexec -",
		"mount - R/.sandpit/resolv.conf R/etc/resolv.conf bind -",
		"mount - - R/etc/resolv.conf bind,remount,ro -",
		"mount - R/.sandpit/hosts R/etc/hosts bind -",
		"mount - - R/etc/hosts bind,remount,ro -",
	}
	if !slices.Equal(v.rec.calls, want) {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(v.rec.calls, "\n"), strings.Join(want, "\n"))
	}
	// The guest folder has the files of the boot share.
	for name, data := range map[string]string{bootConfigFile: `"agent_uid":4321`, bootCAFile: "CA PEM\n", bootResolvFile: "nameserver", bootHostsFile: "localhost"} {
		got, err := os.ReadFile(filepath.Join(v.root, guestproto.GuestDir, name))
		if err != nil || !strings.Contains(string(got), data) {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	// The link /etc/resolv.conf is now a file, so that a file can be bound
	// on it.
	for _, p := range []string{"etc/resolv.conf", "etc/hosts"} {
		fi, err := os.Lstat(filepath.Join(v.root, p))
		if err != nil || !fi.Mode().IsRegular() {
			t.Errorf("%s: %v, %v", p, fi, err)
		}
	}
	for _, p := range []string{"var/lib/docker", "home/me/src/app/node_modules", "run/sandbox/source", "dev/pts", "sys/fs/cgroup"} {
		if fi, err := os.Stat(filepath.Join(v.root, p)); err != nil || !fi.IsDir() {
			t.Errorf("no mount point %s: %v", p, err)
		}
	}
	for _, l := range [][2]string{{"fd", "/proc/self/fd"}, {"stdin", "/proc/self/fd/0"}, {"stdout", "/proc/self/fd/1"}, {"stderr", "/proc/self/fd/2"}} {
		if got, err := os.Readlink(filepath.Join(v.root, "dev", l[0])); err != nil || got != l[1] {
			t.Errorf("/dev/%s: %q, %v; want a link to %s", l[0], got, err, l[1])
		}
	}
}

// shadowFile gives the boot configuration one shadow file in the workspace.
func shadowFile(bc *guestproto.BootConfig) {
	bc.Shadows = []guestproto.Shadow{{Index: 0, GuestPath: "/home/me/src/app/.env", File: true}}
}

// Stage 0 binds a shadow file over a file of the share. When the share does
// not have the file, it makes an empty one.
func TestStage0ShadowFile(t *testing.T) {
	for _, exists := range []bool{true, false} {
		bc := sandboxBootConfig()
		shadowFile(&bc)
		v := newFakeVM(t, bc, guestproto.Config{AgentUser: "agent", AgentUID: 4321})
		ws := filepath.Join(v.root, "home/me/src/app")
		want := ""
		if exists {
			want = "SECRET=1"
			if err := os.MkdirAll(ws, 0o755); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, filepath.Join(ws, ".env"), want, 0o600)
		}
		if _, err := v.s.stage0(); err != nil {
			t.Fatalf("stage 0: %v\n%s", err, v.log.String())
		}
		i := slices.Index(v.rec.calls, "mount - R/.sandpit/shadow/0 R/home/me/src/app/.env bind -")
		if i < 1 || v.rec.calls[i-1] != "chown R/.sandpit/shadow/0 4321:4321" {
			t.Errorf("calls:\n%s", strings.Join(v.rec.calls, "\n"))
		}
		// The calls are fake, so the data is still in the folder of the disk.
		if fi, err := os.Lstat(filepath.Join(v.root, guestproto.GuestDir, "shadow/0")); err != nil || !fi.Mode().IsRegular() || fi.Size() != 0 {
			t.Errorf("the data of the shadow: %v, %v", fi, err)
		}
		if b, err := os.ReadFile(filepath.Join(ws, ".env")); err != nil || string(b) != want {
			t.Errorf("the mount point = %q, %v; want %q", b, err, want)
		}
	}
}

// The data of a shadow file on the disk is a folder: the boot stops with an
// error, and the folder stays.
func TestStage0ShadowDataType(t *testing.T) {
	bc := sandboxBootConfig()
	shadowFile(&bc)
	v := newFakeVM(t, bc, guestproto.Config{})
	if err := os.MkdirAll(filepath.Join(v.root, guestproto.GuestDir, "shadow/0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := v.s.stage0(); err == nil || !strings.Contains(err.Error(), "wrong type for its shadow") {
		t.Fatalf("stage 0 = %v", err)
	}
}

// With a layers disk, its upper folder is a second lower folder above the
// base disk, and it gives the owner of the root folder.
func TestStage0SandboxLayersPlan(t *testing.T) {
	bc := sandboxBootConfig()
	bc.LayersSerial = guestproto.DiskSerialLayers
	v := newFakeVM(t, bc, guestproto.Config{AgentUser: "agent", AgentUID: 4321})
	// The fake mount shows no files: make upper/ of the layers disk at the
	// mount.
	mount, layers := v.s.sys.mount, filepath.Join(v.boot, "mnt/layers")
	v.s.sys.mount = func(source, target, fstype string, flags uintptr, data string) error {
		if target == layers {
			if err := os.Mkdir(filepath.Join(layers, "upper"), 0o700); err != nil {
				t.Error(err)
			}
			if os.Geteuid() == 0 {
				if err := os.Chown(filepath.Join(layers, "upper"), 12, 34); err != nil {
					t.Error(err)
				}
			}
		}
		return mount(source, target, fstype, flags, strings.ReplaceAll(data, v.boot, "B"))
	}
	if _, err := v.s.stage0(); err != nil {
		t.Fatalf("stage 0: %v\n%s", err, v.log.String())
	}
	fi, err := os.Stat(filepath.Join(layers, "upper"))
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	want := []string{
		"mount tmpfs tmpfs B/mnt nosuid,nodev mode=0700",
		"mount ext4 B/dev/vda B/mnt/base ro -",
		"mount ext4 B/dev/vdd B/mnt/layers ro -",
		"mount ext4 B/dev/vdb B/mnt/rw - -",
		fmt.Sprintf("chown B/mnt/rw/upper %d:%d", st.Uid, st.Gid),
		"mount overlay overlay B/mnt/root - lowerdir=B/mnt/layers/upper:B/mnt/base,upperdir=B/mnt/rw/upper,workdir=B/mnt/rw/work",
		"switch-root B/mnt/root",
	}
	i := slices.Index(v.rec.calls, want[0])
	if i < 0 || len(v.rec.calls) < i+len(want) || !slices.Equal(v.rec.calls[i:i+len(want)], want) {
		t.Fatalf("calls:\n%s\nwant in them:\n%s", strings.Join(v.rec.calls, "\n"), strings.Join(want, "\n"))
	}
	if fi, err := os.Stat(filepath.Join(v.boot, "mnt/rw/upper")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("the upper folder: %v, %v; want the mode of the layers disk", fi, err)
	}
}

// A symbolic link in the workspace must not move a mount point: stage 0
// refuses a shadow folder or a share under a link or a file in a share.
func TestStage0MountPointInShare(t *testing.T) {
	for _, tc := range []struct {
		name string
		prep func(root string) error
		mod  func(*guestproto.BootConfig)
		want string
		// path is the guest path of the mount that stage 0 refuses.
		path string
	}{
		{"shadow on a link", func(root string) error {
			return os.Symlink("/etc", filepath.Join(root, "home/me/src/app/node_modules"))
		}, nil, "node_modules is a symbolic link or a file in the share /home/me/src/app", "/home/me/src/app/node_modules"},
		{"shadow under a relative link", func(root string) error {
			return os.Symlink("../../../../etc", filepath.Join(root, "home/me/src/app/a"))
		}, nil, "/a is a symbolic link or a file in the share /home/me/src/app", "/home/me/src/app/a/b/deep"},
		{"shadow on a file", func(root string) error {
			return os.WriteFile(filepath.Join(root, "home/me/src/app/node_modules"), nil, 0o644)
		}, nil, "node_modules is a symbolic link or a file", "/home/me/src/app/node_modules"},
		{"shadow file on a link", func(root string) error {
			return os.Symlink("/etc/passwd", filepath.Join(root, "home/me/src/app/.env"))
		}, shadowFile, "/.env is a symbolic link or a folder, not a file", "/home/me/src/app/.env"},
		{"shadow file on a folder", func(root string) error {
			return os.Mkdir(filepath.Join(root, "home/me/src/app/.env"), 0o755)
		}, shadowFile, "/.env is a symbolic link or a folder, not a file", "/home/me/src/app/.env"},
		{"shadow file under a link", func(root string) error {
			return os.Symlink("/etc", filepath.Join(root, "home/me/src/app/a"))
		}, func(bc *guestproto.BootConfig) {
			bc.Shadows = []guestproto.Shadow{{GuestPath: "/home/me/src/app/a/.env", File: true}}
		}, "/a is a symbolic link or a file in the share /home/me/src/app", "/home/me/src/app/a/.env"},
		{"share in a share on a link", func(root string) error {
			return os.Symlink("/usr", filepath.Join(root, "home/me/src/app/sub"))
		}, func(bc *guestproto.BootConfig) {
			bc.Shares = append(bc.Shares, guestproto.Share{Tag: "m1", Path: "/home/me/src/app/sub"})
		}, "sub is a symbolic link or a file in the share /home/me/src/app", "/home/me/src/app/sub"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bc := sandboxBootConfig()
			if tc.mod != nil {
				tc.mod(&bc)
			}
			v := newFakeVM(t, bc, guestproto.Config{})
			if err := os.MkdirAll(filepath.Join(v.root, "home/me/src/app"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := tc.prep(v.root); err != nil {
				t.Fatal(err)
			}
			_, err := v.s.stage0()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error with %q", err, tc.want)
			}
			// Stage 0 stops before the mount.
			for _, c := range v.rec.calls {
				if strings.Contains(c, " R"+tc.path+" ") {
					t.Fatalf("a mount on the refused path: %q", c)
				}
			}
		})
	}
	// A link in the template, out of the shares, is followed, as in the
	// gVisor backend: for example /home is a link to /var/home.
	bc := sandboxBootConfig()
	v := newFakeVM(t, bc, guestproto.Config{})
	if err := os.MkdirAll(filepath.Join(v.root, "var/home"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("var/home", filepath.Join(v.root, "home")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.s.stage0(); err != nil {
		t.Fatalf("a link in the template: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(v.root, "var/home/me/src/app/node_modules")); err != nil || !fi.IsDir() {
		t.Fatalf("no shadow mount point through the template link: %v", err)
	}
}

// On a later boot, stage 0 makes no file system, and it keeps the owners of
// the folders on the read-write disk.
func TestStage0SandboxSecondBoot(t *testing.T) {
	v := newFakeVM(t, sandboxBootConfig(), guestproto.Config{})
	sb := make([]byte, 8192)
	sb[ext4MagicOffset], sb[ext4MagicOffset+1] = 0x53, 0xef
	if err := os.WriteFile(filepath.Join(v.boot, "dev/vdb"), sb, 0o644); err != nil {
		t.Fatal(err)
	}
	// The kernel mounted /dev.
	v.rec.mounted = map[string]bool{"B/dev": true}
	// The folders of the first boot on the rw disk, as the fake temporary
	// mount of the disk on /.sandpit shows them.
	for _, d := range []string{".sandpit/shadow/0", ".sandpit/shadow/1", ".sandpit/docker"} {
		if err := os.MkdirAll(filepath.Join(v.root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The fake mount of the rw disk on /mnt/rw shows upper/.
	sys := v.rec.sys()
	mount := sys.mount
	sys.mount = func(source, target, fstype string, flags uintptr, data string) error {
		if target == filepath.Join(v.boot, "mnt/rw") {
			if err := os.MkdirAll(filepath.Join(target, "upper"), 0o755); err != nil {
				return err
			}
		}
		return mount(source, target, fstype, flags, data)
	}
	v.s.sys = sys
	if _, err := v.s.stage0(); err != nil {
		t.Fatalf("stage 0: %v\n%s", err, v.log.String())
	}
	for _, c := range v.rec.calls {
		if strings.HasPrefix(c, "run ") || strings.HasPrefix(c, "chown ") || strings.Contains(c, "devtmpfs B/dev") {
			t.Errorf("unexpected call %q", c)
		}
	}
}

// testExt4 returns the start of an ext4 file system of blocks blocks of
// 4 KiB: only the fields of the superblock that stage 0 reads.
func testExt4(blocks uint64) []byte {
	b := make([]byte, 8192)
	b[ext4MagicOffset], b[ext4MagicOffset+1] = 0x53, 0xef
	binary.LittleEndian.PutUint32(b[1024+0x04:], uint32(blocks))
	binary.LittleEndian.PutUint32(b[1024+0x18:], 2)
	binary.LittleEndian.PutUint32(b[1024+0x60:], 0x2c2)
	binary.LittleEndian.PutUint32(b[1024+0x150:], uint32(blocks>>32))
	return b
}

// When the disk is larger than its file system, stage 0 makes the file
// system larger. A failure does not stop the boot.
func TestStage0GrowDisk(t *testing.T) {
	for _, tc := range []struct {
		name   string
		blocks uint64
		size   int64
		err    error
		want   string
		log    string
	}{
		{"same size", 256, 1 << 20, nil, "", ""},
		{"larger", 256, 3<<20 + 512, nil, "resize B/mnt/rw 768", "from 256 to 768 blocks"},
		{"more than 32 bits", 1 << 32, 1<<44 + 8192, nil, "resize B/mnt/rw 4294967298", ""},
		{"failure", 256, 2 << 20, unix.EPERM, "resize B/mnt/rw 512", "cannot make the file system of the disk larger: operation not permitted"},
		{"bad superblock", 0, 2 << 20, nil, "", "the superblock is not valid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := newFakeVM(t, sandboxBootConfig(), guestproto.Config{})
			disk := filepath.Join(v.boot, "dev/vdb")
			if err := os.WriteFile(disk, testExt4(tc.blocks), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(disk, tc.size); err != nil {
				t.Skipf("the file system has no file of %d bytes: %v", tc.size, err)
			}
			v.rec.resizeErr = tc.err
			if _, err := v.s.stage0(); err != nil {
				t.Fatalf("stage 0: %v\n%s", err, v.log.String())
			}
			var got string
			for _, c := range v.rec.calls {
				if strings.HasPrefix(c, "resize ") {
					got += c
				}
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			if tc.log != "" && !strings.Contains(v.log.String(), tc.log) {
				t.Errorf("no %q in the log:\n%s", tc.log, v.log.String())
			}
		})
	}
}

// The real kernel makes a mounted ext4 file system larger. The test needs
// root, a loop device and mkfs.ext4.
func TestResizeExt4(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}
	dir := t.TempDir()
	img, mnt := filepath.Join(dir, "disk"), filepath.Join(dir, "mnt")
	if err := os.WriteFile(img, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(img, 256<<20); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("mkfs.ext4", "-q", "-F", "-m", "0", "-E", "nodiscard,assume_storage_prezeroed=1", img).CombinedOutput(); err != nil {
		t.Skipf("mkfs.ext4: %v: %s", err, out)
	}
	if err := os.Truncate(img, 1<<30); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(mnt, 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("losetup", "--show", "-f", img).CombinedOutput()
	if err != nil {
		t.Skipf("losetup: %v: %s", err, out)
	}
	dev := strings.TrimSpace(string(out))
	defer exec.Command("losetup", "-d", dev).Run()
	if err := unix.Mount(dev, mnt, "ext4", 0, ""); err != nil {
		t.Skipf("mount: %v", err)
	}
	defer unix.Unmount(mnt, 0)
	now, max, err := ext4Blocks(dev)
	if err != nil || now != 65536 || max != 262144 {
		t.Fatalf("ext4Blocks: %d, %d, %v", now, max, err)
	}
	if err := resizeExt4(mnt, max); err != nil {
		if errors.Is(err, unix.EPERM) {
			t.Skip("needs CAP_SYS_RESOURCE")
		}
		t.Fatal(err)
	}
	var st unix.Statfs_t
	if err := unix.Statfs(mnt, &st); err != nil {
		t.Fatal(err)
	}
	if n := st.Blocks * uint64(st.Bsize); n < 900<<20 {
		t.Errorf("the file system has %d bytes after the resize", n)
	}
}

// With ResetRoot, stage 0 removes upper/ and work/ of the read-write disk
// before it mounts the overlay, and keeps the other folders of the disk.
func TestStage0SandboxResetRoot(t *testing.T) {
	bc := sandboxBootConfig()
	bc.ResetRoot = true
	v := newFakeVM(t, bc, guestproto.Config{})
	sb := make([]byte, 8192)
	sb[ext4MagicOffset], sb[ext4MagicOffset+1] = 0x53, 0xef
	if err := os.WriteFile(filepath.Join(v.boot, "dev/vdb"), sb, 0o644); err != nil {
		t.Fatal(err)
	}
	v.rec.mounted = map[string]bool{"B/dev": true}
	for _, d := range []string{".sandpit/shadow/0", ".sandpit/shadow/1", ".sandpit/docker"} {
		if err := os.MkdirAll(filepath.Join(v.root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The fake mount of the rw disk on /mnt/rw shows the data of the
	// boots before the recreate.
	rw := filepath.Join(v.boot, "mnt/rw")
	sys := v.rec.sys()
	mount := sys.mount
	sys.mount = func(source, target, fstype string, flags uintptr, data string) error {
		if target == rw {
			for _, f := range []string{"upper/etc/changed", "work/work/old", "docker/volumes/keep", "shadow/0/keep"} {
				writeTestFile(t, filepath.Join(target, f), "old", 0o644)
			}
		}
		return mount(source, target, fstype, flags, data)
	}
	v.s.sys = sys
	if _, err := v.s.stage0(); err != nil {
		t.Fatalf("stage 0: %v\n%s", err, v.log.String())
	}
	for _, f := range []string{"upper/etc/changed", "work/work/old"} {
		if _, err := os.Lstat(filepath.Join(rw, f)); err == nil {
			t.Errorf("%s is still on the disk after the reset", f)
		}
	}
	for _, f := range []string{"docker/volumes/keep", "shadow/0/keep"} {
		if got := readTestFile(t, filepath.Join(rw, f)); got != "old" {
			t.Errorf("%s = %q after the reset", f, got)
		}
	}
	if fi, err := os.Stat(filepath.Join(rw, "upper")); err != nil || !fi.IsDir() {
		t.Errorf("no new upper folder: %v", err)
	}
	if !strings.Contains(v.log.String(), "removed the changes to the root file system") {
		t.Errorf("log:\n%s", v.log.String())
	}
}

func TestStage0SandboxErrors(t *testing.T) {
	t.Run("data on the read-write disk", func(t *testing.T) {
		v := newFakeVM(t, sandboxBootConfig(), guestproto.Config{})
		writeTestFile(t, filepath.Join(v.boot, "dev/vdb"), "data that is not ext4", 0o644)
		_, err := v.s.stage0()
		if err == nil || !strings.Contains(err.Error(), "has data but no ext4") {
			t.Fatalf("got %v", err)
		}
		for _, c := range v.rec.calls {
			if strings.HasPrefix(c, "run ") {
				t.Fatalf("mke2fs ran: %q", c)
			}
		}
	})
	t.Run("mke2fs fails", func(t *testing.T) {
		v := newFakeVM(t, sandboxBootConfig(), guestproto.Config{})
		v.rec.mkfsErr = errors.New("exit status 1")
		_, err := v.s.stage0()
		if err == nil || !strings.Contains(err.Error(), "mke2fs on vdb: exit status 1: mke2fs output") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("no disk", func(t *testing.T) {
		bc := sandboxBootConfig()
		bc.RWSerial = "missing"
		v := newFakeVM(t, bc, guestproto.Config{})
		if _, err := v.s.stage0(); err == nil || !strings.Contains(err.Error(), "no disk has the serial missing") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("bad boot configuration", func(t *testing.T) {
		v := newFakeVM(t, sandboxBootConfig(), guestproto.Config{})
		writeTestFile(t, filepath.Join(v.boot, guestproto.BootConfigPath), `{"mode":"sandbox"}`, 0o644)
		if _, err := v.s.stage0(); err == nil || !strings.Contains(err.Error(), "base_serial") {
			t.Fatalf("got %v", err)
		}
		if len(v.rec.calls) != 0 {
			t.Fatalf("calls before the check: %q", v.rec.calls)
		}
	})
	t.Run("bad config.json", func(t *testing.T) {
		v := newFakeVM(t, sandboxBootConfig(), guestproto.Config{})
		writeTestFile(t, filepath.Join(v.boot, bootConfigFile), "{", 0o644)
		if _, err := v.s.stage0(); err == nil || !strings.Contains(err.Error(), "config.json") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("failed mount", func(t *testing.T) {
		v := newFakeVM(t, sandboxBootConfig(), guestproto.Config{})
		v.rec.mountErr = map[string]error{"R/home/me/src/app": unix.ENODEV}
		if _, err := v.s.stage0(); err == nil || !strings.Contains(err.Error(), "mount virtiofs on "+v.root+"/home/me/src/app") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("old kernel", func(t *testing.T) {
		bc := sandboxBootConfig()
		for i := range bc.Shares {
			bc.Shares[i].AgentOwner = true
		}
		v := newFakeVM(t, bc, guestproto.Config{AgentUID: 4321, AgentGID: 5432})
		// A kernel without the patch refuses the options.
		v.rec.mountErr = map[string]error{"uid=4321,gid=5432": unix.EINVAL}
		if _, err := v.s.stage0(); err != nil {
			t.Fatal(err)
		}
		first := slices.Index(v.rec.calls, "mount virtiofs m0 R/home/me/src/app - uid=4321,gid=5432")
		if first < 0 || v.rec.calls[first+1] != "mount virtiofs m0 R/home/me/src/app - -" {
			t.Errorf("calls:\n%s", strings.Join(v.rec.calls, "\n"))
		}
		if !strings.Contains(v.log.String(), "cannot set the owner of the share /home/me/src/app") {
			t.Errorf("no log line:\n%s", v.log.String())
		}
	})
	t.Run("optional mount", func(t *testing.T) {
		v := newFakeVM(t, sandboxBootConfig(), guestproto.Config{})
		v.rec.mountErr = map[string]error{"R/sys/fs/cgroup": unix.ENODEV}
		if _, err := v.s.stage0(); err != nil {
			t.Fatalf("got %v", err)
		}
		if !strings.Contains(v.log.String(), "mount cgroup2 on") {
			t.Fatalf("no log line:\n%s", v.log.String())
		}
	})
}

// With an sbx@1 kit, the image user runs the workload, and not the agent
// user. The shares and the shadow folders must belong to it.
func TestStage0ImageUser(t *testing.T) {
	const passwd = "root:x:0:0:root:/root:/bin/sh\nnode:x:1200:1300:node:/home/node:/bin/bash\n"
	tests := []struct {
		name, user    string
		prepare       func(root string) error
		uid, gid, log string
	}{
		{name: "image user", user: "node", uid: "1200", gid: "1300"},
		{name: "with a group", user: "1200:staff", uid: "1200", gid: "50"},
		{name: "root", user: "root", uid: "0", gid: "0"},
		{name: "unknown user", user: "nobody-here", uid: "501", gid: "20", log: "is not a valid user of /etc/passwd; the shares belong to the agent user"},
		{name: "no user", uid: "501", gid: "20", log: "the image config of the kit has no user"},
		{name: "FIFO", user: "node", uid: "501", gid: "20", log: "/etc/passwd is not a regular file", prepare: func(root string) error {
			p := filepath.Join(root, "etc/passwd")
			return cmp.Or(os.Remove(p), unix.Mkfifo(p, 0o644))
		}},
		{name: "large file", user: "node", uid: "501", gid: "20", log: "/etc/group has more than", prepare: func(root string) error {
			return os.Truncate(filepath.Join(root, "etc/group"), maxAccountFile+1)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bc := sandboxBootConfig()
			bc.Shares[0].AgentOwner = true
			v := newFakeVM(t, bc, guestproto.Config{
				AgentUser: "agent", AgentUID: 501, AgentGID: 20,
				Kit: &guestproto.KitConfig{ImageUser: true, User: tc.user},
			})
			writeTestFile(t, filepath.Join(v.root, "etc/passwd"), passwd, 0o644)
			writeTestFile(t, filepath.Join(v.root, "etc/group"), "staff:x:50:node\n", 0o644)
			if tc.prepare != nil {
				if err := tc.prepare(v.root); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := v.s.stage0(); err != nil {
				t.Fatalf("stage 0: %v\n%s", err, v.log.String())
			}
			for _, want := range []string{
				"mount virtiofs m0 R/home/me/src/app - uid=" + tc.uid + ",gid=" + tc.gid,
				"chown R/.sandpit/shadow/0 " + tc.uid + ":" + tc.gid,
			} {
				if !slices.Contains(v.rec.calls, want) {
					t.Errorf("no call %q in:\n%s", want, strings.Join(v.rec.calls, "\n"))
				}
			}
			if log := v.log.String(); !strings.Contains(log, tc.log) || tc.log == "" && strings.Contains(log, "owner of the shares") {
				t.Errorf("log, want %q:\n%s", tc.log, log)
			}
		})
	}
	// A kit without sbx@1 runs as the agent user.
	bc := sandboxBootConfig()
	bc.Shares[0].AgentOwner = true
	v := newFakeVM(t, bc, guestproto.Config{AgentUser: "agent", AgentUID: 501, AgentGID: 20, Kit: &guestproto.KitConfig{User: "node"}})
	writeTestFile(t, filepath.Join(v.root, "etc/passwd"), passwd, 0o644)
	if _, err := v.s.stage0(); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(v.rec.calls, "mount virtiofs m0 R/home/me/src/app - uid=501,gid=20") {
		t.Errorf("calls:\n%s", strings.Join(v.rec.calls, "\n"))
	}
}

// reviewBootConfig is the boot configuration of a sandbox in review mode:
// the workspace is the review share m0, with a read-only share and a
// shadow folder in it.
func reviewBootConfig() guestproto.BootConfig {
	bc := sandboxBootConfig()
	bc.Shares = []guestproto.Share{
		{Tag: "m1", Path: "/home/me/src/app/data", ReadOnly: true},
		{Tag: "m0", Path: guestproto.ReviewLowerDir, ReadOnly: true},
		{Tag: "src", Path: "/run/sandbox/source", ReadOnly: true},
	}
	bc.Review = &guestproto.BootReview{Share: "m0", Path: "/home/me/src/app"}
	bc.Shadows = []guestproto.Shadow{{Index: 0, GuestPath: "/home/me/src/app/web/node_modules"}}
	return bc
}

// fdNumber matches the file descriptor of the lower layer in the mount
// options of the review overlay.
var fdNumber = regexp.MustCompile(`/proc/self/fd/[0-9]+`)

// reviewCalls returns the calls of the recorder with the file descriptor
// numbers replaced by N.
func reviewCalls(r *sysRecorder) []string {
	out := make([]string, len(r.calls))
	for i, c := range r.calls {
		out[i] = fdNumber.ReplaceAllString(c, "/proc/self/fd/N")
	}
	return out
}

// owner returns the UID and GID of a file.
func owner(t *testing.T, p string) (uint32, uint32) {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	return st.Uid, st.Gid
}

// The mount plan of a sandbox in review mode on its first boot: the review
// share first, the overlay at the depth of the workspace, the upper layer
// read-only at ReviewUpperDir, then the share in the workspace and the
// shadow folder in the merged view.
func TestStage0ReviewPlan(t *testing.T) {
	v := newFakeVM(t, reviewBootConfig(), guestproto.Config{AgentUser: "agent", AgentUID: 4321})
	if _, err := v.s.stage0(); err != nil {
		t.Fatalf("stage 0: %v\n%s", err, v.log.String())
	}
	luid, lgid := owner(t, filepath.Join(v.root, guestproto.ReviewLowerDir))
	wuid, wgid := owner(t, filepath.Join(v.root, "home/me/src/app"))
	calls := reviewCalls(v.rec)
	start := slices.Index(calls, "mount tmpfs tmpfs R/run nosuid,nodev mode=0755")
	end := slices.Index(calls, "mount tmpfs tmpfs R/.sandpit nosuid,nodev,noexec mode=0755")
	if start < 0 || end < start {
		t.Fatalf("calls:\n%s", strings.Join(calls, "\n"))
	}
	want := []string{
		"mount tmpfs tmpfs R/run nosuid,nodev mode=0755",
		"mount ext4 R/dev/vdb R/.sandpit - -",
		"mount - R/.sandpit/docker R/var/lib/docker bind -",
		"mount virtiofs m0 R/run/sandpit-review/lower ro -",
		"mount virtiofs src R/run/sandbox/source ro -",
		fmt.Sprintf("chown R/.sandpit/review/upper %d:%d", luid, lgid),
		"mount overlay overlay R/home/me/src/app nosuid,nodev lowerdir=/proc/self/fd/N,upperdir=R/.sandpit/review/upper," +
			"workdir=R/.sandpit/review/work,redirect_dir=nofollow,metacopy=off,index=off",
		"mount - R/.sandpit/review/upper R/run/sandpit-review/upper bind -",
		"mount - - R/run/sandpit-review/upper bind,remount,ro -",
		fmt.Sprintf("chown R/home/me/src/app/data %d:%d", wuid, wgid),
		"mount virtiofs m1 R/home/me/src/app/data ro -",
		"chown R/.sandpit/shadow/0 4321:4321",
		fmt.Sprintf("chown R/home/me/src/app/web %d:%d", wuid, wgid),
		fmt.Sprintf("chown R/home/me/src/app/web/node_modules %d:%d", wuid, wgid),
		"mount - R/.sandpit/shadow/0 R/home/me/src/app/web/node_modules bind -",
		"unmount R/.sandpit",
	}
	if got := calls[start:end]; !slices.Equal(got, want) {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Only root can see the layers. The new upper folder has the mode of
	// the root of the lower layer.
	fi, err := os.Stat(filepath.Join(v.root, guestproto.ReviewDir))
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("%s: %v, %v; want mode 0700", guestproto.ReviewDir, fi, err)
	}
	lower, err := os.Stat(filepath.Join(v.root, guestproto.ReviewLowerDir))
	if err != nil {
		t.Fatal(err)
	}
	upper, err := os.Stat(filepath.Join(v.root, ".sandpit/review/upper"))
	if err != nil || upper.Mode() != lower.Mode() {
		t.Errorf("upper: %v, %v; want the mode %v of the lower layer", upper, err, lower.Mode())
	}
	if work, err := os.Stat(filepath.Join(v.root, ".sandpit/review/work")); err != nil || work.Mode().Perm() != 0o700 {
		t.Errorf("work: %v, %v", work, err)
	}
	// The mount points are in the merged view, not in the lower layer.
	if entries, err := os.ReadDir(filepath.Join(v.root, guestproto.ReviewLowerDir)); err != nil || len(entries) != 0 {
		t.Errorf("stage 0 wrote to the lower layer: %v, %v", entries, err)
	}
	if strings.Contains(v.log.String(), "prune") {
		t.Errorf("a prune with no prune list:\n%s", v.log.String())
	}
}

// On a later boot, stage 0 keeps the upper folder and removes the entries
// of the prune list that did not change. A bad prune list does not stop
// the boot.
func TestStage0ReviewPrune(t *testing.T) {
	applied, changed := "applied\n", "changed in the sandbox\n"
	prep := func(t *testing.T, list string) *fakeVM {
		v := newFakeVM(t, reviewBootConfig(), guestproto.Config{})
		sb := make([]byte, 8192)
		sb[ext4MagicOffset], sb[ext4MagicOffset+1] = 0x53, 0xef
		if err := os.WriteFile(filepath.Join(v.boot, "dev/vdb"), sb, 0o644); err != nil {
			t.Fatal(err)
		}
		// The upper layer of the first boot, as the fake temporary mount
		// of the rw disk on /.sandpit shows it.
		upper := filepath.Join(v.root, ".sandpit/review/upper")
		writeTestFile(t, filepath.Join(upper, "gone.txt"), applied, 0o644)
		writeTestFile(t, filepath.Join(upper, "kept.txt"), changed, 0o644)
		writeTestFile(t, filepath.Join(v.boot, guestproto.ReviewPruneName), list, 0o644)
		return v
	}
	list, err := guestproto.MarshalReviewPrune([]guestproto.ReviewPrune{
		{Path: "gone.txt", Type: guestproto.ReviewFile, SHA256: sha256Hex(applied)},
		{Path: "kept.txt", Type: guestproto.ReviewFile, SHA256: sha256Hex("the version that apply copied\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("prune", func(t *testing.T) {
		v := prep(t, string(list))
		if _, err := v.s.stage0(); err != nil {
			t.Fatalf("stage 0: %v\n%s", err, v.log.String())
		}
		upper := filepath.Join(v.root, ".sandpit/review/upper")
		if _, err := os.Lstat(filepath.Join(upper, "gone.txt")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the applied file is still in the upper layer: %v", err)
		}
		if data, err := os.ReadFile(filepath.Join(upper, "kept.txt")); err != nil || string(data) != changed {
			t.Errorf("the changed file: %q, %v", data, err)
		}
		if !strings.Contains(v.log.String(), "pruned 1 of 2 entries of the review overlay") {
			t.Errorf("no prune log line:\n%s", v.log.String())
		}
		for _, c := range v.rec.calls {
			if strings.HasPrefix(c, "chown R/.sandpit/review/upper ") {
				t.Errorf("stage 0 changed the owner of the upper folder of the first boot: %q", c)
			}
		}
	})
	t.Run("bad list", func(t *testing.T) {
		v := prep(t, `[{"path":"../x","type":"file"}]`)
		if _, err := v.s.stage0(); err != nil {
			t.Fatalf("stage 0: %v\n%s", err, v.log.String())
		}
		if !strings.Contains(v.log.String(), "read the prune list of the review overlay") ||
			strings.Contains(v.log.String(), "../x") {
			t.Errorf("log:\n%s", v.log.String())
		}
		if _, err := os.Lstat(filepath.Join(v.root, ".sandpit/review/upper/gone.txt")); err != nil {
			t.Errorf("stage 0 pruned with a bad list: %v", err)
		}
	})
	t.Run("no list", func(t *testing.T) {
		v := prep(t, "")
		if err := os.Remove(filepath.Join(v.boot, guestproto.ReviewPruneName)); err != nil {
			t.Fatal(err)
		}
		if _, err := v.s.stage0(); err != nil {
			t.Fatalf("stage 0: %v\n%s", err, v.log.String())
		}
		if strings.Contains(v.log.String(), "prune") {
			t.Errorf("log:\n%s", v.log.String())
		}
	})
}

// The upper folder of a review sandbox of an earlier version belongs to
// root. With Share.AgentOwner, stage 0 gives it to the agent user at the
// next boot, so that the agent user can write to the root folder of the
// workspace.
func TestStage0ReviewUpperOwner(t *testing.T) {
	const chown = "chown R/.sandpit/review/upper 4321:5432"
	tests := []struct {
		name          string
		root          bool // the upper folder belongs to root
		owner, refuse bool // Share.AgentOwner; the kernel refuses uid= and gid=
		want          bool
	}{
		{"earlier version", true, true, false, true},
		{"the user changed the owner", false, true, false, false},
		{"old kernel", true, true, true, false},
		{"another backend", true, false, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bc := reviewBootConfig()
			for i := range bc.Shares {
				bc.Shares[i].AgentOwner = tc.owner
			}
			v := newFakeVM(t, bc, guestproto.Config{AgentUID: 4321, AgentGID: 5432})
			if tc.refuse {
				v.rec.mountErr = map[string]error{"uid=4321,gid=5432": unix.EINVAL}
			}
			sb := make([]byte, 8192)
			sb[ext4MagicOffset], sb[ext4MagicOffset+1] = 0x53, 0xef
			if err := os.WriteFile(filepath.Join(v.boot, "dev/vdb"), sb, 0o644); err != nil {
				t.Fatal(err)
			}
			upper := filepath.Join(v.root, ".sandpit/review/upper")
			if err := os.MkdirAll(upper, 0o755); err != nil {
				t.Fatal(err)
			}
			v.rec.rootFiles = tc.root
			if _, err := v.s.stage0(); err != nil {
				t.Fatalf("stage 0: %v\n%s", err, v.log.String())
			}
			if got := slices.Contains(v.rec.calls, chown); got != tc.want {
				t.Errorf("chown %v, want %v:\n%s", got, tc.want, strings.Join(v.rec.calls, "\n"))
			}
		})
	}
}

func TestStage0ReviewErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		prep func(v *fakeVM) error
		want string
	}{
		{"overlay mount fails", func(v *fakeVM) error {
			v.rec.mountErr = map[string]error{"R/home/me/src/app": unix.EINVAL}
			return nil
		}, "mount overlay on "},
		{"review folder is a link", func(v *fakeVM) error {
			if err := os.MkdirAll(filepath.Join(v.root, ".sandpit"), 0o755); err != nil {
				return err
			}
			return os.Symlink("/etc", filepath.Join(v.root, ".sandpit/review"))
		}, "on the read-write disk is not a folder"},
		{"upper folder is a file", func(v *fakeVM) error {
			if err := os.MkdirAll(filepath.Join(v.root, ".sandpit/review"), 0o755); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(v.root, ".sandpit/review/upper"), nil, 0o644)
		}, "on the read-write disk is not a folder"},
		{"shadow under a link in the merged view", func(v *fakeVM) error {
			if err := os.MkdirAll(filepath.Join(v.root, "home/me/src/app"), 0o755); err != nil {
				return err
			}
			return os.Symlink("/etc", filepath.Join(v.root, "home/me/src/app/web"))
		}, "web is a symbolic link or a file in the share /home/me/src/app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := newFakeVM(t, reviewBootConfig(), guestproto.Config{})
			if err := tc.prep(v); err != nil {
				t.Fatal(err)
			}
			_, err := v.s.stage0()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error with %q", err, tc.want)
			}
		})
	}
}

// The plan of a builder VM: a file system with no journal on its one disk,
// mounted on /mnt/target. The root does not change.
func TestStage0BuildPlan(t *testing.T) {
	bc := guestproto.BootConfig{Mode: guestproto.BootModeBuild, RWSerial: guestproto.DiskSerialBase}
	v := newFakeVM(t, bc, guestproto.Config{})
	r, err := v.s.stage0()
	if err != nil {
		t.Fatalf("stage 0: %v\n%s", err, v.log.String())
	}
	if r.build == nil || r.build.dir != filepath.Join(v.boot, "mnt/target") || r.env != nil || r.net != (guestproto.NetConfig{}) {
		t.Fatalf("result %+v", r)
	}
	if err := r.build.finish(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"mount proc proc B/proc nosuid,nodev,noexec -",
		"mount sysfs sysfs B/sys nosuid,nodev,noexec -",
		"mount devtmpfs devtmpfs B/dev nosuid mode=0755",
		"run B/bin/mke2fs -q -F -t ext4 -m 0 -L sandpit-base -E nodiscard,assume_storage_prezeroed=1 -O ^has_journal -i 8192 B/dev/vda",
		"mount tmpfs tmpfs B/mnt nosuid,nodev mode=0755",
		"mount ext4 B/dev/vda B/mnt/target - -",
		"mount - - B/mnt/target remount,ro -",
	}
	if !slices.Equal(v.rec.calls, want) {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(v.rec.calls, "\n"), strings.Join(want, "\n"))
	}
}

// The plan of a builder VM for a layers disk: the layers go into an overlay
// with the base disk below upper/ of the new disk. At the end, only upper/
// stays on the disk.
func TestStage0BuildLayersPlan(t *testing.T) {
	bc := guestproto.BootConfig{Mode: guestproto.BootModeBuild, BaseSerial: guestproto.DiskSerialBase, RWSerial: guestproto.DiskSerialRW}
	v := newFakeVM(t, bc, guestproto.Config{})
	r, err := v.s.stage0()
	if err != nil {
		t.Fatalf("stage 0: %v\n%s", err, v.log.String())
	}
	if r.build == nil || r.build.dir != filepath.Join(v.boot, "mnt/merged") {
		t.Fatalf("result %+v", r)
	}
	fi, err := os.Stat(filepath.Join(v.boot, "mnt/base"))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.build.finish(); err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	want := []string{
		"mount proc proc B/proc nosuid,nodev,noexec -",
		"mount sysfs sysfs B/sys nosuid,nodev,noexec -",
		"mount devtmpfs devtmpfs B/dev nosuid mode=0755",
		"run B/bin/mke2fs -q -F -t ext4 -m 0 -L sandpit-layers -E nodiscard,assume_storage_prezeroed=1 -O ^has_journal -i 8192 B/dev/vdb",
		"mount tmpfs tmpfs B/mnt nosuid,nodev mode=0755",
		"mount ext4 B/dev/vdb B/mnt/target - -",
		"mount ext4 B/dev/vda B/mnt/base ro -",
		fmt.Sprintf("chown B/mnt/target/upper %d:%d", st.Uid, st.Gid),
		"mount overlay overlay B/mnt/merged - lowerdir=B/mnt/base,upperdir=B/mnt/target/upper,workdir=B/mnt/target/work,redirect_dir=nofollow,metacopy=off,index=off",
		"unmount B/mnt/merged",
		"mount - - B/mnt/target remount,ro -",
	}
	if !slices.Equal(v.rec.calls, want) {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(v.rec.calls, "\n"), strings.Join(want, "\n"))
	}
	entries, err := os.ReadDir(filepath.Join(v.boot, "mnt/target"))
	if err != nil || len(entries) != 1 || entries[0].Name() != "upper" {
		t.Errorf("the layers disk has %v, %v; want only upper", entries, err)
	}
	// A failed mount ends the boot, so the daemon gets an error.
	for _, target := range []string{"B/mnt/base", "B/mnt/merged"} {
		v := newFakeVM(t, bc, guestproto.Config{})
		v.rec.mountErr = map[string]error{target: unix.EINVAL}
		if _, err := v.s.stage0(); err == nil || !errors.Is(err, unix.EINVAL) {
			t.Errorf("%s: got %v, want the error of the mount", target, err)
		}
	}
}

// A build disk that is not all zero gets a file system with no
// assumption about its contents.
func TestStage0BuildOldData(t *testing.T) {
	bc := guestproto.BootConfig{Mode: guestproto.BootModeBuild, RWSerial: guestproto.DiskSerialBase}
	v := newFakeVM(t, bc, guestproto.Config{})
	writeTestFile(t, filepath.Join(v.boot, "dev/vda"), "old data", 0o644)
	if _, err := v.s.stage0(); err != nil {
		t.Fatal(err)
	}
	want := "run B/bin/mke2fs -q -F -t ext4 -m 0 -L sandpit-base -E nodiscard -O ^has_journal -i 8192 B/dev/vda"
	if !slices.Contains(v.rec.calls, want) {
		t.Fatalf("calls:\n%s\nwant %q", strings.Join(v.rec.calls, "\n"), want)
	}
}

// Stage 0 of an export VM reads no guest configuration and finds its one
// disk. The disk of the test is all zero, so it has no file system: stage 0
// mounts only the staging tmpfs, and the layer has no entries. See
// vminit_export_linux_test.go for the other cases.
func TestStage0Export(t *testing.T) {
	bc := guestproto.BootConfig{Mode: guestproto.BootModeExport, RWSerial: guestproto.DiskSerialRW}
	v := newFakeVM(t, bc, guestproto.Config{})
	if err := os.Remove(filepath.Join(v.boot, bootConfigFile)); err != nil {
		t.Fatal(err)
	}
	r, err := v.s.stage0()
	if err != nil || r.export == nil || r.export.dir != filepath.Join(v.boot, "mnt/source") || r.build != nil || r.env != nil {
		t.Fatalf("got %+v, %v", r, err)
	}
	if upper, err := r.export.upper(); upper != "" || err != nil {
		t.Errorf("the empty disk has the upper layer %q, %v", upper, err)
	}
	want := []string{
		"mount proc proc B/proc nosuid,nodev,noexec -",
		"mount sysfs sysfs B/sys nosuid,nodev,noexec -",
		"mount devtmpfs devtmpfs B/dev nosuid mode=0755",
		"mount tmpfs tmpfs B/mnt nosuid,nodev mode=0700",
	}
	if !slices.Equal(v.rec.calls, want) {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(v.rec.calls, "\n"), strings.Join(want, "\n"))
	}
}

// A network card with the vsock transport goes to the network bridge, and
// not to configureNet. A bridge error does not stop the boot.
func TestBootVMNetworkTransport(t *testing.T) {
	for _, tc := range []struct {
		name      string
		transport string
		want      string
	}{
		{"virtio-net", "", "network"},
		{"vsock", guestproto.NetTransportVsock, "bridge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bc := sandboxBootConfig()
			bc.Net.MAC = "02:00:00:00:00:01"
			bc.Net.Transport = tc.transport
			v := newFakeVM(t, bc, guestproto.Config{})
			var called []string
			var gotNet guestproto.NetConfig
			code := bootVM(options{stderr: io.Discard}, v.s, vmHooks{
				listen: func() (net.Listener, error) { return nil, errors.New("no listener") },
				network: func(n guestproto.NetConfig) error {
					called, gotNet = append(called, "network"), n
					return nil
				},
				netBridge: func(n guestproto.NetConfig) error {
					called, gotNet = append(called, "bridge"), n
					return errors.New("no bridge")
				},
				setEnv:   func([]string) {},
				powerOff: func() {},
			})
			if code != 1 {
				t.Fatalf("bootVM returned %d", code)
			}
			if !slices.Equal(called, []string{tc.want}) || gotNet != bc.Net {
				t.Fatalf("called %q with %+v", called, gotNet)
			}
			if tc.want == "bridge" && !strings.Contains(v.log.String(), "configure the network: no bridge") {
				t.Fatalf("log:\n%s", v.log.String())
			}
		})
	}
}

func TestByDepth(t *testing.T) {
	in := []string{"/a/b/c", "/x", "/a/b", "/y", "/a/b/c/d"}
	got := byDepth(in, func(s string) string { return s })
	want := []string{"/x", "/y", "/a/b", "/a/b/c", "/a/b/c/d"}
	if !slices.Equal(got, want) || in[0] != "/a/b/c" {
		t.Fatalf("got %q (input %q)", got, in)
	}
}

func TestFileMountPoint(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "etc/resolv.conf")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", link); err != nil {
		t.Fatal(err)
	}
	if err := fileMountPoint(link); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || !fi.Mode().IsRegular() || fi.Size() != 0 {
		t.Fatalf("after: %v, %v", fi, err)
	}
	writeTestFile(t, link, "keep", 0o644)
	if err := fileMountPoint(link); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(link); string(got) != "keep" {
		t.Fatalf("a regular file changed: %q", got)
	}
	missing := filepath.Join(dir, "new/hosts")
	if err := fileMountPoint(missing); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(missing); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("new file: %v, %v", fi, err)
	}
	// A folder with files stays: stage 0 then fails with an error.
	full := filepath.Join(dir, "full")
	writeTestFile(t, filepath.Join(full, "x"), "x", 0o644)
	if err := fileMountPoint(full); err == nil {
		t.Fatal("no error for a folder with files")
	}
}

// bootVM runs stage 0 and the agent, and powers the VM off after the
// shutdown call. The answer of the call gets to the daemon first.
func TestBootVMShutdownPowersOff(t *testing.T) {
	v := newFakeVM(t, sandboxBootConfig(), guestproto.Config{AgentUser: "agent", AgentUID: 4321, Workdir: "/tmp"})
	writeTestFile(t, filepath.Join(v.root, "etc/passwd"), "root:x:0:0:root:/root:/bin/sh\n", 0o644)
	writeTestFile(t, filepath.Join(v.root, "etc/group"), "root:x:0:\n", 0o644)
	sockDir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sock := filepath.Join(sockDir, "agent.sock")
	var gotEnv []string
	var gotNet guestproto.NetConfig
	powered := make(chan struct{})
	var poweredOnce sync.Once
	agentLog := &testWriter{}
	done := make(chan int, 1)
	go func() {
		done <- bootVM(options{
			procRoot:   "/proc",
			dockerSock: filepath.Join(sockDir, "docker.sock"),
			dockerLog:  filepath.Join(sockDir, "dockerd.log"),
			stderr:     agentLog,
			imageEnv:   []string{"PATH=/usr/bin:/bin"},
		}, v.s, vmHooks{
			listen:   func() (net.Listener, error) { return net.Listen("unix", sock) },
			network:  func(n guestproto.NetConfig) error { gotNet = n; return nil },
			setEnv:   func(env []string) { gotEnv = env },
			powerOff: func() { poweredOnce.Do(func() { close(powered) }) },
		})
	}()
	var conn net.Conn
	for start := time.Now(); ; time.Sleep(20 * time.Millisecond) {
		if conn, err = net.Dial("unix", sock); err == nil {
			break
		}
		select {
		case code := <-done:
			t.Fatalf("bootVM ended with %d:\n%s%s", code, v.log.String(), agentLog.String())
		default:
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("the agent does not listen:\n%s%s", v.log.String(), agentLog.String())
		}
	}
	c, hello, err := guestproto.NewClient(conn)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if slices.Contains(hello.Features, guestproto.FeatureDiskBuild) {
		t.Fatalf("a sandbox lists %q", hello.Features)
	}
	if !slices.Equal(gotEnv, []string{"PATH=/usr/bin:/bin", "IMAGE=1"}) || gotNet.Gateway != "192.168.127.1" {
		t.Fatalf("env %q, net %+v", gotEnv, gotNet)
	}
	select {
	case <-powered:
		t.Fatal("the VM powered off before the shutdown")
	default:
	}
	resp, err := c.Call(guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: 2000})
	if err != nil || !resp.OK {
		t.Fatalf("shutdown: %+v, %v", resp, err)
	}
	select {
	case <-powered:
	case <-time.After(10 * time.Second):
		t.Fatalf("the VM did not power off:\n%s", agentLog.String())
	}
	if code := <-done; code != 0 {
		t.Fatalf("bootVM returned %d", code)
	}
}

// After an error of stage 0, the VM powers off.
func TestBootVMStage0ErrorPowersOff(t *testing.T) {
	v := newFakeVM(t, sandboxBootConfig(), guestproto.Config{})
	writeTestFile(t, filepath.Join(v.boot, guestproto.BootConfigPath), "{", 0o644)
	var powered, listened int
	code := bootVM(options{stderr: io.Discard}, v.s, vmHooks{
		listen:   func() (net.Listener, error) { listened++; return nil, errors.New("no") },
		network:  func(guestproto.NetConfig) error { return nil },
		setEnv:   func([]string) {},
		powerOff: func() { powered++ },
	})
	if code != 1 || powered != 1 || listened != 0 {
		t.Fatalf("code %d, power off %d, listen %d", code, powered, listened)
	}
	if !strings.Contains(v.log.String(), "stage 0: read the boot configuration") {
		t.Fatalf("log:\n%s", v.log.String())
	}
}

// The environment variable of the child processes of TestStage0Loop.
const stage0ChildEnv = "SANDPIT_TEST_STAGE0_CHILD"

// stage0Child is the job of a child process of TestStage0Loop.
type stage0Child struct {
	Mode     string `json:"mode"` // "build", "sandbox", "again", "review", "review-again" or "tree"
	Boot     string `json:"boot"`
	SysBlock string `json:"sys_block"`
	// Layers are the files of the layers for "build".
	Layers []string `json:"layers,omitempty"`
	RWDev  string   `json:"rw_dev,omitempty"`
}

// stage0Lab has the disks and the boot shares of the tests that run stage 0
// with loop devices.
type stage0Lab struct {
	t                        *testing.T
	dir                      string
	unshare, losetup, mke2fs string
}

// newStage0Lab returns the lab of the test t. In a child process, it runs
// the job of the child and does not return.
func newStage0Lab(t *testing.T) *stage0Lab {
	t.Helper()
	if spec := os.Getenv(stage0ChildEnv); spec != "" {
		runStage0Child(spec)
	}
	if os.Geteuid() != 0 {
		t.Skip("loop devices, mounts and pivot_root need root")
	}
	l := &stage0Lab{t: t, dir: t.TempDir()}
	var err error
	if l.unshare, err = exec.LookPath("unshare"); err != nil {
		t.Skip("no unshare program")
	}
	if l.losetup, err = exec.LookPath("losetup"); err != nil {
		t.Skip("no losetup program")
	}
	// SANDPIT_TEST_MKE2FS can give the static mke2fs of the guest tools.
	// Else the test uses the mke2fs of the release, or the one of the host.
	l.mke2fs = os.Getenv("SANDPIT_TEST_MKE2FS")
	if l.mke2fs == "" {
		l.mke2fs = filepath.Join("/usr/lib/sandpit/guest", runtime.GOARCH, "mke2fs")
	}
	if _, err := os.Stat(l.mke2fs); err != nil {
		if l.mke2fs, err = exec.LookPath("mke2fs"); err != nil {
			t.Skip("no mke2fs program")
		}
	}
	return l
}

// image makes a new sparse disk image.
func (l *stage0Lab) image(name string) string {
	l.t.Helper()
	p := filepath.Join(l.dir, name)
	f, err := os.Create(p)
	if err != nil {
		l.t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(256 << 20); err != nil {
		l.t.Fatal(err)
	}
	return p
}

// attach makes a loop device of a disk image.
func (l *stage0Lab) attach(img string, ro bool) string {
	l.t.Helper()
	args := []string{"--find", "--show"}
	if ro {
		args = append(args, "--read-only")
	}
	out, err := exec.Command(l.losetup, append(args, img)...).CombinedOutput()
	if err != nil {
		l.t.Skipf("loop devices do not work here: losetup: %v: %s", err, out)
	}
	dev := strings.TrimSpace(string(out))
	l.t.Cleanup(func() { l.detach(dev) })
	return dev
}

func (l *stage0Lab) detach(dev string) { _ = exec.Command(l.losetup, "-d", dev).Run() }

// makeBoot makes a boot share with a boot configuration.
func (l *stage0Lab) makeBoot(name string, bc guestproto.BootConfig) string {
	l.t.Helper()
	boot := filepath.Join(l.dir, name)
	for _, d := range guestproto.BootShareDirs() {
		if err := os.MkdirAll(filepath.Join(boot, d), 0o755); err != nil {
			l.t.Fatal(err)
		}
	}
	data, _ := json.Marshal(bc)
	writeTestFile(l.t, filepath.Join(boot, guestproto.BootConfigPath), string(data), 0o644)
	prog, err := os.ReadFile(l.mke2fs)
	if err != nil {
		l.t.Fatal(err)
	}
	writeTestFile(l.t, filepath.Join(boot, guestproto.BootMke2fsPath), string(prog), 0o755)
	return boot
}

// sysBlock makes a sysfs folder with the serials of the devices.
func (l *stage0Lab) sysBlock(name string, serials map[string]string) string {
	l.t.Helper()
	d := filepath.Join(l.dir, name)
	for dev, sn := range serials {
		writeTestFile(l.t, filepath.Join(d, filepath.Base(dev), "serial"), sn+"\n", 0o444)
	}
	return d
}

// runChild runs a job in a child process with its own mount namespace, and
// returns its output.
func (l *stage0Lab) runChild(job stage0Child) string {
	l.t.Helper()
	data, _ := json.Marshal(job)
	cmd := exec.Command(l.unshare, "--mount", "--propagation", "private", "--",
		os.Args[0], "-test.run=^"+l.t.Name()+"$", "-test.count=1")
	cmd.Env = append(os.Environ(), stage0ChildEnv+"="+string(data))
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "STAGE0-CHILD-OK") {
		l.t.Fatalf("the %s child: %v\n%s", job.Mode, err, out)
	}
	return string(out)
}

// TestStage0Loop runs stage 0 as root with loop devices, ext4 and overlay,
// in child processes with their own mount namespace (unshare -m). The first
// child builds a base disk as a builder VM does. The second child boots a
// sandbox on the base disk and a new read-write disk, switches its root and
// checks the result. The third child boots the same disks again. The
// fourth child boots a sandbox in review mode on another new read-write
// disk, and the fifth child boots it again with a prune list.
func TestStage0Loop(t *testing.T) {
	lab := newStage0Lab(t)
	dir, attach, makeBoot, sysBlock, runChild := lab.dir, lab.attach, lab.makeBoot, lab.sysBlock, lab.runChild
	baseImg, rwImg := lab.image("base.img"), lab.image("rw.img")

	// 1. Build the base disk.
	layer := makeTar(t, []tarEntry{
		{name: "etc/", typ: tar.TypeDir, mode: 0o755},
		{name: "etc/os-release", typ: tar.TypeReg, body: "ID=sandpit-test\n"},
		{name: "etc/resolv.conf", typ: tar.TypeSymlink, linkname: "../run/systemd/resolve/stub-resolv.conf"},
		{name: "srv/work/", typ: tar.TypeDir, mode: 0o755},
		{name: "srv/work/README", typ: tar.TypeReg, body: "workspace"},
		{name: "srv/source/", typ: tar.TypeDir, mode: 0o755},
		{name: "srv/source/file", typ: tar.TypeReg, body: "source"},
		{name: "var/lib/", typ: tar.TypeDir, mode: 0o755},
	})
	layerPath := filepath.Join(dir, "layer.tar")
	if err := os.WriteFile(layerPath, gzipBytes(t, layer), 0o644); err != nil {
		t.Fatal(err)
	}
	baseDev := attach(baseImg, false)
	out := runChild(stage0Child{
		Mode:     "build",
		Boot:     makeBoot("build-boot", guestproto.BootConfig{Mode: guestproto.BootModeBuild, RWSerial: guestproto.DiskSerialBase}),
		SysBlock: sysBlock("build-sys", map[string]string{baseDev: guestproto.DiskSerialBase}),
		Layers:   []string{layerPath},
	})
	t.Logf("build child:\n%s", out)
	lab.detach(baseDev)

	// 2. Boot a sandbox on the base disk, read-only, and a new rw disk.
	baseDev = attach(baseImg, true)
	rwDev := attach(rwImg, false)
	bc := guestproto.BootConfig{
		Mode:       guestproto.BootModeSandbox,
		BaseSerial: guestproto.DiskSerialBase,
		RWSerial:   guestproto.DiskSerialRW,
		Shares: []guestproto.Share{
			{Tag: "source", Path: "/run/sandbox/source", ReadOnly: true},
			{Tag: "work", Path: "/work"},
		},
		Shadows:   []guestproto.Shadow{{Index: 0, GuestPath: "/work/node_modules"}},
		DockerDir: "/var/lib/docker",
	}
	boot := makeBoot("boot", bc)
	cfg, _ := json.Marshal(guestproto.Config{AgentUser: "agent", AgentUID: 4321, AgentGID: 4322})
	writeTestFile(t, filepath.Join(boot, bootConfigFile), string(cfg), 0o644)
	writeTestFile(t, filepath.Join(boot, bootCAFile), "CA\n", 0o644)
	writeTestFile(t, filepath.Join(boot, bootResolvFile), "nameserver 192.168.127.1\n", 0o644)
	writeTestFile(t, filepath.Join(boot, bootHostsFile), "127.0.0.1\tlocalhost\n", 0o644)
	job := stage0Child{
		Mode:     "sandbox",
		Boot:     boot,
		SysBlock: sysBlock("sys", map[string]string{baseDev: guestproto.DiskSerialBase, rwDev: guestproto.DiskSerialRW}),
		RWDev:    filepath.Base(rwDev),
	}
	out = runChild(job)
	t.Logf("sandbox child:\n%s", out)
	if !strings.Contains(out, "making the file system of "+filepath.Base(rwDev)) {
		t.Fatal("stage 0 did not make the file system of the new disk")
	}
	if fi, err := os.Stat(rwImg); err == nil {
		st := fi.Sys().(*syscall.Stat_t)
		t.Logf("the rw image uses %d KiB of %d MiB", st.Blocks/2, fi.Size()>>20)
	}

	// 3. Boot again: the disk keeps its data.
	job.Mode = "again"
	out = runChild(job)
	t.Logf("second boot child:\n%s", out)
	if strings.Contains(out, "making the file system") {
		t.Fatal("stage 0 made a file system on the second boot")
	}

	// 4. Boot a sandbox in review mode on a new rw disk. The workspace is
	// an overlay with the read-only share as its lower layer.
	rw2Dev := attach(lab.image("rw2.img"), false)
	rbc := bc
	rbc.Shares = []guestproto.Share{
		{Tag: "source", Path: "/run/sandbox/source", ReadOnly: true},
		{Tag: "work", Path: guestproto.ReviewLowerDir, ReadOnly: true},
	}
	rbc.Review = &guestproto.BootReview{Share: "work", Path: "/work"}
	rboot := makeBoot("review-boot", rbc)
	for _, name := range []string{bootConfigFile, bootCAFile, bootResolvFile, bootHostsFile} {
		data, err := os.ReadFile(filepath.Join(boot, name))
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(rboot, name), string(data), 0o644)
	}
	rjob := stage0Child{
		Mode:     "review",
		Boot:     rboot,
		SysBlock: sysBlock("review-sys", map[string]string{baseDev: guestproto.DiskSerialBase, rw2Dev: guestproto.DiskSerialRW}),
		RWDev:    filepath.Base(rw2Dev),
	}
	out = runChild(rjob)
	t.Logf("review child:\n%s", out)

	// 5. Boot again with a prune list: apply copied new.txt to the host,
	// and README changed again after the copy.
	prune, err := guestproto.MarshalReviewPrune([]guestproto.ReviewPrune{
		{Path: "new.txt", Type: guestproto.ReviewFile, SHA256: sha256Hex("new\n")},
		{Path: "README", Type: guestproto.ReviewFile, SHA256: sha256Hex("an older version\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(rboot, guestproto.ReviewPruneName), string(prune), 0o644)
	rjob.Mode = "review-again"
	out = runChild(rjob)
	t.Logf("second review child:\n%s", out)
	if !strings.Contains(out, "pruned 1 of 2 entries of the review overlay") {
		t.Fatal("stage 0 did not prune the review overlay")
	}
}

// runStage0Child runs in a child process of TestStage0Loop. It ends the
// process: after the switch of the root, the test folders are gone.
func runStage0Child(spec string) {
	var job stage0Child
	fail := func(format string, args ...any) {
		fmt.Printf("STAGE0-CHILD-FAIL: "+format+"\n", args...)
		os.Exit(1)
	}
	if err := json.Unmarshal([]byte(spec), &job); err != nil {
		fail("%v", err)
	}
	s := newVMBoot(newLogger(os.Stdout), job.Boot)
	s.sysBlock = job.SysBlock
	s.diskWait = 2 * time.Second
	// The test host has no virtio-fs. A share is a bind of /srv/<tag> of
	// the base disk.
	mount := s.sys.mount
	s.sys.mount = func(source, target, fstype string, flags uintptr, data string) error {
		if fstype != "virtiofs" {
			return mount(source, target, fstype, flags, data)
		}
		if err := mount("/srv/"+source, target, "", unix.MS_BIND, ""); err != nil {
			return err
		}
		if flags&unix.MS_RDONLY != 0 {
			return mount("", target, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY, "")
		}
		return nil
	}
	r, err := s.stage0()
	if err != nil {
		fail("stage 0: %v", err)
	}
	if job.Mode == "build" {
		var blobs [][]byte
		for _, p := range job.Layers {
			blob, err := os.ReadFile(p)
			if err != nil {
				fail("%v", err)
			}
			blobs = append(blobs, blob)
		}
		layers := layersOf("application/vnd.oci.image.layer.v1.tar+gzip", blobs...)
		if err := unpackStream(context.Background(), layers, bytes.NewReader(slices.Concat(blobs...)), r.build.dir, 1<<30); err != nil {
			fail("unpack: %v", err)
		}
		if err := r.build.finish(); err != nil {
			fail("finish: %v", err)
		}
		target := filepath.Join(job.Boot, "mnt/target")
		if err := os.WriteFile(filepath.Join(target, "x"), nil, 0o644); !errors.Is(err, unix.EROFS) {
			fail("the built disk is not read-only: %v", err)
		}
		fmt.Println("STAGE0-CHILD-OK")
		os.Exit(0)
	}
	if job.Mode == "tree" {
		printStage0Tree(fail)
		fmt.Println("STAGE0-CHILD-OK")
		os.Exit(0)
	}
	check := func(ok bool, format string, args ...any) {
		if !ok {
			fail(format, args...)
		}
	}
	fsType := func(p string) int64 {
		var st unix.Statfs_t
		if err := unix.Statfs(p, &st); err != nil {
			fail("statfs %s: %v", p, err)
		}
		return st.Type
	}
	// The root is the overlay with the files of the base disk.
	data, err := os.ReadFile("/etc/os-release")
	check(err == nil && string(data) == "ID=sandpit-test\n", "os-release: %q %v", data, err)
	check(fsType("/") == unix.OVERLAYFS_SUPER_MAGIC, "/ is not an overlay")
	check(fsType("/run") == unix.TMPFS_MAGIC, "/run is not a tmpfs")
	check(fsType("/var/lib/docker") == unix.EXT4_SUPER_MAGIC, "/var/lib/docker is not on the ext4 disk")
	check(fsType(guestproto.GuestDir) == unix.TMPFS_MAGIC, "/.sandpit is not a tmpfs")
	check(fsType("/proc") == unix.PROC_SUPER_MAGIC, "/proc is not proc")
	_, err = os.Stat("/dev/fd/1")
	check(err == nil, "no /dev/fd: %v", err)
	_, err = os.Stat("/dev/stderr")
	check(err == nil, "no /dev/stderr: %v", err)
	_, err = os.Stat(filepath.Join(job.Boot, guestproto.BootConfigPath))
	check(err != nil, "the boot share is still in the mount tree")
	if job.Mode == "again" {
		data, err := os.ReadFile("/first-boot")
		check(err == nil && string(data) == "kept", "the file of the first boot: %q %v", data, err)
	} else {
		check(os.WriteFile("/first-boot", []byte("kept"), 0o644) == nil, "write to the root")
	}
	// /.sandpit is read-only and has the files.
	data, err = os.ReadFile(guestproto.ConfigPath)
	check(err == nil && strings.Contains(string(data), `"agent_uid":4321`), "config: %q %v", data, err)
	err = os.WriteFile(guestproto.GuestDir+"/x", nil, 0o644)
	check(errors.Is(err, unix.EROFS), "/.sandpit is not read-only: %v", err)
	data, err = os.ReadFile("/etc/resolv.conf")
	check(err == nil && string(data) == "nameserver 192.168.127.1\n", "resolv.conf: %q %v", data, err)
	err = os.WriteFile("/etc/resolv.conf", []byte("x"), 0o644)
	check(errors.Is(err, unix.EROFS), "/etc/resolv.conf is not read-only: %v", err)
	if strings.HasPrefix(job.Mode, "review") {
		checkReviewChild(job, check, fail)
		fmt.Println("STAGE0-CHILD-OK")
		os.Exit(0)
	}
	// The shares, in depth sequence: the source share in the /run tmpfs.
	data, err = os.ReadFile("/run/sandbox/source/file")
	check(err == nil && string(data) == "source", "source share: %q %v", data, err)
	err = os.WriteFile("/run/sandbox/source/x", nil, 0o644)
	check(errors.Is(err, unix.EROFS), "the source share is not read-only: %v", err)
	data, err = os.ReadFile("/work/README")
	check(err == nil && string(data) == "workspace", "workspace share: %q %v", data, err)
	// The shadow folder is on the rw disk and belongs to the agent user.
	check(fsType("/work/node_modules") == unix.EXT4_SUPER_MAGIC, "the shadow folder is not on the ext4 disk")
	fi, err := os.Stat("/work/node_modules")
	check(err == nil && fi.Sys().(*syscall.Stat_t).Uid == 4321 && fi.Sys().(*syscall.Stat_t).Gid == 4322, "shadow owner: %v", err)
	check(os.WriteFile("/var/lib/docker/probe", []byte("d"), 0o644) == nil, "write to the Docker folder")
	check(os.WriteFile("/work/node_modules/probe", []byte("s"), 0o644) == nil, "write to the shadow folder")
	if mi, err := os.ReadFile("/proc/self/mountinfo"); err == nil && !strings.Contains(string(mi), " - cgroup2 ") {
		fmt.Println("note: no cgroup2 mount on this host")
	}
	// The rw disk has the overlay upper folder and the data folders.
	check(os.Mkdir("/run/check", 0o755) == nil, "mkdir /run/check")
	if err := unix.Mount("/dev/"+job.RWDev, "/run/check", "ext4", 0, ""); err != nil {
		fail("mount the rw disk again: %v", err)
	}
	for p, want := range map[string]string{"upper/first-boot": "kept", "docker/probe": "d", "shadow/0/probe": "s"} {
		data, err := os.ReadFile(filepath.Join("/run/check", p))
		check(err == nil && string(data) == want, "%s on the rw disk: %q %v", p, data, err)
	}
	_ = unix.Unmount("/run/check", 0)
	fmt.Println("STAGE0-CHILD-OK")
	os.Exit(0)
}

// checkReviewChild checks a boot in review mode in a child process of
// TestStage0Loop, after the switch of the root.
func checkReviewChild(job stage0Child, check func(bool, string, ...any), fail func(string, ...any)) {
	fsType := func(p string) int64 {
		var st unix.Statfs_t
		if err := unix.Statfs(p, &st); err != nil {
			fail("statfs %s: %v", p, err)
		}
		return st.Type
	}
	read := func(p string) string {
		data, err := os.ReadFile(p)
		if err != nil {
			fail("%v", err)
		}
		return string(data)
	}
	// The workspace is the overlay. The lower layer and the view of the
	// upper layer are read-only, and only root can see them.
	check(fsType("/work") == unix.OVERLAYFS_SUPER_MAGIC, "/work is not an overlay")
	check(read(guestproto.ReviewLowerDir+"/README") == "workspace", "the lower layer has no README")
	err := os.WriteFile(guestproto.ReviewLowerDir+"/x", nil, 0o644)
	check(errors.Is(err, unix.EROFS), "the lower layer is not read-only: %v", err)
	err = os.WriteFile(guestproto.ReviewUpperDir+"/x", nil, 0o644)
	check(errors.Is(err, unix.EROFS), "the view of the upper layer is not read-only: %v", err)
	fi, err := os.Stat(guestproto.ReviewDir)
	check(err == nil && fi.Mode().Perm() == 0o700, "%s: %v %v", guestproto.ReviewDir, fi, err)
	data, err := os.ReadFile("/run/sandbox/source/file")
	check(err == nil && string(data) == "source", "source share: %q %v", data, err)
	// The shadow folder is on the rw disk. Its mount point is in the
	// upper layer, not in the share.
	check(fsType("/work/node_modules") == unix.EXT4_SUPER_MAGIC, "the shadow folder is not on the ext4 disk")
	_, err = os.Stat(guestproto.ReviewLowerDir + "/node_modules")
	check(errors.Is(err, os.ErrNotExist), "stage 0 made the mount point in the share: %v", err)
	list := func() map[string]guestproto.ReviewEntry {
		out := map[string]guestproto.ReviewEntry{}
		_, err := overlay.ReviewList(context.Background(), guestproto.ReviewUpperDir, overlay.ReviewOptions{},
			func(e guestproto.ReviewEntry) error {
				out[e.Path] = e
				return nil
			})
		if err != nil {
			fail("list the upper layer: %v", err)
		}
		return out
	}
	if job.Mode == "review" {
		check(read("/work/README") == "workspace", "the merged view has no README")
		check(os.WriteFile("/work/README", []byte("changed\n"), 0o644) == nil, "change README")
		check(os.WriteFile("/work/new.txt", []byte("new\n"), 0o644) == nil, "write new.txt")
		check(os.Mkdir("/work/sub", 0o755) == nil, "mkdir /work/sub")
		check(os.WriteFile("/work/sub/file", []byte("sub\n"), 0o644) == nil, "write sub/file")
		check(read(guestproto.ReviewUpperDir+"/README") == "changed\n", "the upper layer has no README")
		check(read(guestproto.ReviewLowerDir+"/README") == "workspace", "the change went to the lower layer")
		entries := list()
		check(entries["README"].SHA256 == sha256Hex("changed\n"), "README in the list: %+v", entries["README"])
		check(entries["new.txt"].Type == guestproto.ReviewFile, "new.txt in the list: %+v", entries["new.txt"])
		check(entries["sub/file"].Type == guestproto.ReviewFile, "sub/file in the list: %+v", entries["sub/file"])
		check(entries["node_modules"].Type == guestproto.ReviewDirectory, "node_modules in the list: %+v", entries["node_modules"])
		// The layers are on the rw disk.
		check(os.Mkdir("/run/check", 0o755) == nil, "mkdir /run/check")
		if err := unix.Mount("/dev/"+job.RWDev, "/run/check", "ext4", 0, ""); err != nil {
			fail("mount the rw disk again: %v", err)
		}
		data, err := os.ReadFile("/run/check/review/upper/new.txt")
		check(err == nil && string(data) == "new\n", "new.txt on the rw disk: %q %v", data, err)
		fi, err := os.Stat("/run/check/review/work")
		check(err == nil && fi.Mode().Perm() == 0o700, "the work folder: %v %v", fi, err)
		_ = unix.Unmount("/run/check", 0)
		return
	}
	// The second boot: stage 0 pruned new.txt and kept README.
	_, err = os.Stat("/work/new.txt")
	check(errors.Is(err, os.ErrNotExist), "new.txt is still in the merged view: %v", err)
	check(read("/work/README") == "changed\n", "the second boot lost the change of README")
	check(read("/work/sub/file") == "sub\n", "the second boot lost sub/file")
	check(os.Remove("/work/README") == nil, "remove README")
	entries := list()
	check(entries["README"].Type == guestproto.ReviewWhiteout, "README in the list: %+v", entries["README"])
	_, ok := entries["new.txt"]
	check(!ok, "new.txt is still in the upper layer")
}

func TestPowerOffCmd(t *testing.T) {
	for _, tt := range []struct {
		goarch string
		acpi   bool
		want   int
	}{
		{"amd64", false, unix.LINUX_REBOOT_CMD_RESTART},
		{"amd64", true, unix.LINUX_REBOOT_CMD_POWER_OFF},
		{"arm64", false, unix.LINUX_REBOOT_CMD_POWER_OFF},
		{"arm64", true, unix.LINUX_REBOOT_CMD_POWER_OFF},
	} {
		if got := powerOffCmd(tt.goarch, tt.acpi); got != tt.want {
			t.Errorf("powerOffCmd(%s, %v) = %#x, want %#x", tt.goarch, tt.acpi, got, tt.want)
		}
	}
}
