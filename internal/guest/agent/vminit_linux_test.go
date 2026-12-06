package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm/sandpit/internal/guestproto"
	"github.com/itbm/sandpit/internal/vmm/vmmconf"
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
	mu       sync.Mutex
	calls    []string
	boot     string
	root     string
	mounted  map[string]bool
	mkfsErr  error
	mountErr map[string]error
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
			return r.mountErr[r.rel(target)]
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
	// The disks: vda is the base disk, vdb the new read-write disk.
	writeTestFile(t, filepath.Join(boot, "dev/vda"), "", 0o644)
	if err := os.WriteFile(filepath.Join(boot, "dev/vdb"), make([]byte, 128<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	sysBlock := fakeSysfs(t, map[string]string{"vda": "sandpit-base\n", "vdb": "sandpit-rw\n", "vdc": "other\n"})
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
// disk. This guest agent cannot export a layer, so stage 0 then fails, and
// it mounts nothing more.
func TestStage0Export(t *testing.T) {
	bc := guestproto.BootConfig{Mode: guestproto.BootModeExport, RWSerial: guestproto.DiskSerialRW}
	v := newFakeVM(t, bc, guestproto.Config{})
	if err := os.Remove(filepath.Join(v.boot, bootConfigFile)); err != nil {
		t.Fatal(err)
	}
	r, err := v.s.stage0()
	if err == nil || err.Error() != "this guest agent cannot boot an export VM" || r != nil {
		t.Fatalf("got %+v, %v", r, err)
	}
	want := []string{
		"mount proc proc B/proc nosuid,nodev,noexec -",
		"mount sysfs sysfs B/sys nosuid,nodev,noexec -",
		"mount devtmpfs devtmpfs B/dev nosuid mode=0755",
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

// The real network bridge of this guest agent returns an error.
func TestStartNetBridgeStub(t *testing.T) {
	err := startNetBridge(guestproto.NetConfig{MAC: "02:00:00:00:00:01", Transport: guestproto.NetTransportVsock})
	if err == nil {
		t.Fatal("no error")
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
	Mode     string `json:"mode"` // "build", "sandbox" or "again"
	Boot     string `json:"boot"`
	SysBlock string `json:"sys_block"`
	Layer    string `json:"layer,omitempty"`
	RWDev    string `json:"rw_dev,omitempty"`
}

// TestStage0Loop runs stage 0 as root with loop devices, ext4 and overlay,
// in child processes with their own mount namespace (unshare -m). The first
// child builds a base disk as a builder VM does. The second child boots a
// sandbox on the base disk and a new read-write disk, switches its root and
// checks the result. The third child boots the same disks again.
func TestStage0Loop(t *testing.T) {
	if spec := os.Getenv(stage0ChildEnv); spec != "" {
		runStage0Child(spec)
		return
	}
	if os.Geteuid() != 0 {
		t.Skip("loop devices, mounts and pivot_root need root")
	}
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("no unshare program")
	}
	losetup, err := exec.LookPath("losetup")
	if err != nil {
		t.Skip("no losetup program")
	}
	// SANDPIT_TEST_MKE2FS can give the static mke2fs of the guest tools.
	// Else the test uses the mke2fs of the release, or the one of the host.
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
	baseImg, rwImg := filepath.Join(dir, "base.img"), filepath.Join(dir, "rw.img")
	for _, p := range []string{baseImg, rwImg} {
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(256 << 20); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	attach := func(img string, ro bool) string {
		args := []string{"--find", "--show"}
		if ro {
			args = append(args, "--read-only")
		}
		out, err := exec.Command(losetup, append(args, img)...).CombinedOutput()
		if err != nil {
			t.Skipf("loop devices do not work here: losetup: %v: %s", err, out)
		}
		dev := strings.TrimSpace(string(out))
		t.Cleanup(func() { _ = exec.Command(losetup, "-d", dev).Run() })
		return dev
	}
	// makeBoot makes a boot share with a boot configuration.
	makeBoot := func(name string, bc guestproto.BootConfig) string {
		boot := filepath.Join(dir, name)
		for _, d := range guestproto.BootShareDirs() {
			if err := os.MkdirAll(filepath.Join(boot, d), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		data, _ := json.Marshal(bc)
		writeTestFile(t, filepath.Join(boot, guestproto.BootConfigPath), string(data), 0o644)
		prog, err := os.ReadFile(mke2fs)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(boot, guestproto.BootMke2fsPath), string(prog), 0o755)
		return boot
	}
	sysBlock := func(name string, serials map[string]string) string {
		d := filepath.Join(dir, name)
		for dev, sn := range serials {
			writeTestFile(t, filepath.Join(d, filepath.Base(dev), "serial"), sn+"\n", 0o444)
		}
		return d
	}
	runChild := func(job stage0Child) string {
		t.Helper()
		data, _ := json.Marshal(job)
		cmd := exec.Command(unshare, "--mount", "--propagation", "private", "--",
			os.Args[0], "-test.run=^TestStage0Loop$", "-test.count=1")
		cmd.Env = append(os.Environ(), stage0ChildEnv+"="+string(data))
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "STAGE0-CHILD-OK") {
			t.Fatalf("the %s child: %v\n%s", job.Mode, err, out)
		}
		return string(out)
	}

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
		Layer:    layerPath,
	})
	t.Logf("build child:\n%s", out)
	_ = exec.Command(losetup, "-d", baseDev).Run()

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
		layer, err := os.ReadFile(job.Layer)
		if err != nil {
			fail("%v", err)
		}
		layers := []guestproto.Layer{{MediaType: "application/vnd.oci.image.layer.v1.tar+gzip", Size: int64(len(layer))}}
		if err := unpackStream(context.Background(), layers, bytes.NewReader(layer), r.build.dir, 1<<30); err != nil {
			fail("unpack: %v", err)
		}
		if err := r.build.finish(); err != nil {
			fail("finish: %v", err)
		}
		if err := os.WriteFile(filepath.Join(r.build.dir, "x"), nil, 0o644); !errors.Is(err, unix.EROFS) {
			fail("the built disk is not read-only: %v", err)
		}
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
