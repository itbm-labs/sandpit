package microvm

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

const testID = "0123456789ab"

// testDriver returns a driver with short folders (for the socket paths),
// the test binary as sandpit-vmm and sandpit-init, and fake libraries and
// guest tools.
func testDriver(t *testing.T) *driver {
	t.Helper()
	base, err := os.MkdirTemp("", "mvm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(base, "lib")
	tools := filepath.Join(lib, "guest", runtime.GOARCH)
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{filepath.Join(lib, libkrunName), filepath.Join(lib, libkrunfwName), filepath.Join(tools, "mke2fs")} {
		if err := os.WriteFile(f, []byte("fake "+filepath.Base(f)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := paths.Paths{
		ConfigDir:  filepath.Join(base, "config"),
		DataDir:    filepath.Join(base, "data"),
		StateDir:   filepath.Join(base, "state"),
		RuntimeDir: filepath.Join(base, "run"),
	}
	d, err := newDriver(Options{Paths: p, VMMPath: exe, InitPath: exe, LibDir: lib})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// shortTimeouts makes the timeouts of the driver short for a test.
func shortTimeouts(t *testing.T) {
	t.Helper()
	old := []time.Duration{startTimeout, powerOffTimeout, killTimeout, buildStopTimeout, unlockTimeout}
	startTimeout, powerOffTimeout, killTimeout, buildStopTimeout, unlockTimeout = 10*time.Second, 2*time.Second, 5*time.Second, 2*time.Second, 100*time.Millisecond
	t.Cleanup(func() {
		startTimeout, powerOffTimeout, killTimeout, buildStopTimeout, unlockTimeout = old[0], old[1], old[2], old[3], old[4]
	})
}

// testSpec returns a spec with a workspace, a read-only mount in the
// workspace, a shadow folder and Docker.
func testSpec(t *testing.T, d *driver) *backend.Spec {
	t.Helper()
	ws := t.TempDir()
	ro := t.TempDir()
	baseDisk := filepath.Join(t.TempDir(), "base.ext4")
	if err := os.WriteFile(baseDisk, make([]byte, 4096), 0o444); err != nil {
		t.Fatal(err)
	}
	data, run, err := d.dirs(testID)
	if err != nil {
		t.Fatal(err)
	}
	return &backend.Spec{
		ID:   testID,
		Name: "test-box",
		Image: backend.Image{
			Ref:      "example.com/image:1",
			Digest:   "sha256:" + strings.Repeat("ab", 32),
			BaseDisk: baseDisk,
			Env:      []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8"},
		},
		Mounts: []backend.Mount{
			{Source: ws, Destination: "/home/me/app"},
			{Source: ro, Destination: "/home/me/app/data", ReadOnly: true},
		},
		Shadows:   []backend.Shadow{{GuestPath: "/home/me/app/node_modules", HostDir: filepath.Join(data, "shadow", "0")}},
		Resources: backend.Resources{CPUs: 2, MemoryBytes: 1 << 30, DiskBytes: 1 << 30},
		Guest: guestproto.Config{
			AgentUser: "agent", AgentUID: 1000, AgentGID: 1000, AgentHome: "/home/agent",
			Workdir: "/home/me/app", AgentCommand: []string{"sh"},
			Env: map[string]string{"HTTPS_PROXY": "http://gateway.sandpit.internal:3128"},
		},
		CACertPEM:  []byte("-----BEGIN CERTIFICATE-----\nfake\n-----END CERTIFICATE-----\n"),
		DataDir:    data,
		RuntimeDir: run,
		Docker:     true,
	}
}

// killLeftover kills the fake helper of the test sandbox at the end of a
// test, if it still runs.
func killLeftover(t *testing.T, d *driver) {
	t.Cleanup(func() {
		if st, err := d.Status(context.Background(), testID); err == nil && st.State == backend.StateRunning {
			killHelper(st.HelperPID)
		}
	})
}

func TestPrepareSparse(t *testing.T) {
	d := testDriver(t)
	spec := testSpec(t, d)
	if err := d.Prepare(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(spec.DataDir, diskFile)
	fi, err := os.Lstat(disk)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() != 1<<30 || fi.Mode().Perm() != 0o600 || !fi.Mode().IsRegular() {
		t.Fatalf("disk.img: size %d, mode %v", fi.Size(), fi.Mode())
	}
	if blocks := fi.Sys().(*syscall.Stat_t).Blocks * 512; blocks > 1<<20 {
		t.Errorf("disk.img is not sparse: %d bytes allocated", blocks)
	}
	if n, err := d.DiskUsage(context.Background(), testID); err != nil || n > 1<<20 {
		t.Errorf("DiskUsage = %d, %v", n, err)
	}
	if fi, err := os.Lstat(filepath.Join(spec.DataDir, vmmconf.GuestFilesDir)); err != nil || !fi.IsDir() {
		t.Errorf("no guest-files folder: %v", err)
	}
	// Prepare again keeps the data of the disk. It makes the disk larger,
	// and never smaller.
	f, err := os.OpenFile(disk, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("data"), 1<<20); err != nil {
		t.Fatal(err)
	}
	f.Close()
	spec.Resources.DiskBytes = 2 << 30
	if err := d.Prepare(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 4)
	f, err = os.Open(disk)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.ReadAt(got, 1<<20); err != nil || string(got) != "data" {
		t.Errorf("Prepare changed the disk: %q, %v", got, err)
	}
	if fi, _ := f.Stat(); fi.Size() != 2<<30 {
		t.Errorf("Prepare with a larger disk limit: the disk has %d bytes", fi.Size())
	}
	spec.Resources.DiskBytes = 1 << 30
	if err := d.Prepare(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if fi, _ := f.Stat(); fi.Size() != 2<<30 {
		t.Errorf("Prepare with a smaller disk limit: the disk has %d bytes", fi.Size())
	}
	if n, err := d.DiskUsage(context.Background(), testID); err != nil || n < 4096 {
		t.Errorf("DiskUsage after a write = %d, %v", n, err)
	}
}

func TestPrepareRefusesLink(t *testing.T) {
	d := testDriver(t)
	spec := testSpec(t, d)
	if err := os.MkdirAll(spec.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(spec.DataDir, diskFile)); err != nil {
		t.Fatal(err)
	}
	if err := d.Prepare(context.Background(), spec); err == nil {
		t.Fatal("Prepare took a link as the disk")
	}
	if data, _ := os.ReadFile(target); string(data) != "keep" {
		t.Errorf("Prepare changed the target of the link: %q", data)
	}
	if _, err := d.DiskUsage(context.Background(), testID); err == nil {
		t.Error("DiskUsage measured a link")
	}
}

func TestDiskBytes(t *testing.T) {
	def := int64(config.Defaults().Resources.Disk)
	for _, tt := range []struct{ in, want int64 }{
		{0, def},
		{-1, def},
		{10, minDiskBytes},
		{100<<20 + 1, 100 << 20},
		{1 << 30, 1 << 30},
	} {
		if got := diskBytes(tt.in); got != tt.want {
			t.Errorf("diskBytes(%d) = %d, want %d", tt.in, got, tt.want)
		}
	}
}

func TestCheckSpec(t *testing.T) {
	d := testDriver(t)
	tests := []struct {
		name   string
		change func(*backend.Spec)
		want   string
	}{
		{"ok", func(*backend.Spec) {}, ""},
		{"bad id", func(s *backend.Spec) { s.ID = "x" }, "bad sandbox ID"},
		{"bad name", func(s *backend.Spec) { s.Name = "a b" }, "bad sandbox name"},
		{"proc", func(s *backend.Spec) { s.Mounts[0].Destination = "/proc/x" }, "system path /proc"},
		{"over run", func(s *backend.Spec) { s.Mounts[0].Destination = "/run" }, "system path /run/sandpit"},
		{"ssh agent", func(s *backend.Spec) { s.Mounts[0].Destination = "/run/sandpit-ssh" }, "system path /run/sandpit-ssh"},
		{"in ssh agent", func(s *backend.Spec) { s.Mounts[0].Destination = "/run/sandpit-ssh/x" }, "system path /run/sandpit-ssh"},
		{"browser", func(s *backend.Spec) { s.Mounts[0].Destination = "/run/sandpit-browser" }, "system path /run/sandpit-browser"},
		{"in browser", func(s *backend.Spec) { s.Mounts[0].Destination = "/run/sandpit-browser/x" }, "system path /run/sandpit-browser"},
		{"review", func(s *backend.Spec) { s.Mounts[0].Destination = "/run/sandpit-review" }, "system path /run/sandpit-review"},
		{"review lower", func(s *backend.Spec) { s.Mounts[0].Destination = "/run/sandpit-review/lower" }, "system path /run/sandpit-review"},
		{"kit", func(s *backend.Spec) { s.Mounts[0].Destination = "/run/sandpit-kit" }, "system path /run/sandpit-kit"},
		{"in kit", func(s *backend.Spec) { s.Mounts[0].Destination = "/run/sandpit-kit/x" }, "system path /run/sandpit-kit"},
		{"next to kit", func(s *backend.Spec) { s.Mounts[1].Destination = "/run/sandpit-kits" }, ""},
		{"next to run sandpit", func(s *backend.Spec) { s.Mounts[1].Destination = "/run/sandpit-other" }, ""},
		{"guest dir", func(s *backend.Spec) { s.Mounts[0].Destination = "/.sandpit" }, "system path /.sandpit"},
		{"hosts", func(s *backend.Spec) { s.Mounts[0].Destination = "/etc/hosts" }, "system path /etc/hosts"},
		{"root", func(s *backend.Spec) { s.Mounts[0].Destination = "/" }, "destination cannot be /"},
		{"relative", func(s *backend.Spec) { s.Mounts[0].Destination = "home" }, "absolute paths"},
		{"docker", func(s *backend.Spec) { s.Mounts[0].Destination = "/var/lib" }, "Docker folder"},
		{"docker itself", func(s *backend.Spec) { s.Mounts[0].Destination = "/var/lib/docker" }, "Docker folder"},
		{"no docker", func(s *backend.Spec) { s.Mounts[0].Destination = "/var/lib"; s.Docker = false }, ""},
		{"in docker", func(s *backend.Spec) { s.Mounts[0].Destination = "/var/lib/docker/x" }, ""},
		{"same path", func(s *backend.Spec) { s.Mounts[1].Destination = "/home/me/app" }, "same guest path"},
		{"shadow on mount", func(s *backend.Spec) { s.Shadows[0].GuestPath = "/home/me/app/data" }, "same guest path"},
		{"shadow dev", func(s *backend.Spec) { s.Shadows[0].GuestPath = "/dev/shm" }, "system path /dev"},
		{"shadow browser", func(s *backend.Spec) { s.Shadows[0].GuestPath = "/run/sandpit-browser" }, "system path /run/sandpit-browser"},
		{"shadow review", func(s *backend.Spec) { s.Shadows[0].GuestPath = "/run/sandpit-review/upper" }, "system path /run/sandpit-review"},
		{"shadow kit", func(s *backend.Spec) { s.Shadows[0].GuestPath = "/run/sandpit-kit" }, "system path /run/sandpit-kit"},
		{"shadow in kit", func(s *backend.Spec) { s.Shadows[0].GuestPath = "/run/sandpit-kit/x" }, "system path /run/sandpit-kit"},
		{"shadow docker", func(s *backend.Spec) { s.Shadows[0].GuestPath = "/var/lib" }, "Docker folder"},
		{"shadow no docker", func(s *backend.Spec) { s.Shadows[0].GuestPath = "/var/lib"; s.Docker = false }, ""},
		{"shadow relative", func(s *backend.Spec) { s.Shadows[0].GuestPath = "x/y" }, "bad guest path"},
		{"shadow folder number", func(s *backend.Spec) { s.Shadows[0].Index = guestproto.MaxBootShadows }, "bad folder number"},
		{"shadow folder twice", func(s *backend.Spec) {
			s.Shadows = append(s.Shadows, backend.Shadow{GuestPath: "/home/me/app/web/dist"})
		}, "bad folder number"},
		{"many shadows", func(s *backend.Spec) {
			s.Shadows = make([]backend.Shadow, guestproto.MaxBootShadows+1)
		}, "shadow folders"},
		{"data dir", func(s *backend.Spec) { s.DataDir = "/tmp/elsewhere" }, "data folder"},
		{"review", reviewSpec, ""},
		{"review with prune list", func(s *backend.Spec) {
			reviewSpec(s)
			s.ReviewPrune = testPrune()
		}, ""},
		{"review read-write", func(s *backend.Spec) {
			reviewSpec(s)
			s.Mounts[0].ReadOnly = false
		}, "must be read-only"},
		{"review second mount", func(s *backend.Spec) { s.Mounts[1].Review = true }, "only the first mount"},
		{"review over docker", func(s *backend.Spec) {
			reviewSpec(s)
			s.Mounts[0].Destination = "/var/lib"
		}, "Docker folder"},
		{"review on review dir", func(s *backend.Spec) {
			reviewSpec(s)
			s.Mounts[0].Destination = "/run/sandpit-review/lower"
		}, "system path /run/sandpit-review"},
		{"prune list without review", func(s *backend.Spec) { s.ReviewPrune = testPrune() }, "no review overlay"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := testSpec(t, d)
			tt.change(spec)
			_, _, err := d.checkSpec(spec)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("checkSpec: %v", err)
				}
				// The guest takes the boot configuration of a spec that
				// the driver takes.
				if err := bootConfig(spec).Validate(); err != nil {
					t.Fatalf("the guest refuses the boot configuration: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("checkSpec = %v, want %q", err, tt.want)
			}
		})
	}
}

// TestBootShare checks the files of the boot share, and that the driver
// replaces wrong entries without following links.
func TestBootShare(t *testing.T) {
	d := testDriver(t)
	spec := testSpec(t, d)
	dir := filepath.Join(t.TempDir(), "guest-files")
	if err := os.MkdirAll(filepath.Join(dir, "proc"), 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A link in place of a folder and of a file, and a file in a folder
	// that must be empty.
	if err := os.Symlink(filepath.Dir(victim), filepath.Join(dir, "dev")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dir, "vm.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "proc", "stale"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mke2fs, err := d.findMke2fs()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSandboxShare(dir, spec, bootConfig(spec), mke2fs); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(victim); string(data) != "keep" {
		t.Errorf("the boot share wrote through a link: %q", data)
	}

	data, err := os.ReadFile(filepath.Join(dir, "vm.json"))
	if err != nil {
		t.Fatal(err)
	}
	boot, err := guestproto.ParseBootConfig(data)
	if err != nil {
		t.Fatalf("the guest refuses vm.json: %v", err)
	}
	if boot.Mode != guestproto.BootModeSandbox || boot.BaseSerial != guestproto.DiskSerialBase || boot.RWSerial != guestproto.DiskSerialRW {
		t.Errorf("vm.json mode and disks: %+v", boot)
	}
	if len(boot.Shares) != 2 || boot.Shares[0] != (guestproto.Share{Tag: "m0", Path: "/home/me/app"}) ||
		boot.Shares[1] != (guestproto.Share{Tag: "m1", Path: "/home/me/app/data", ReadOnly: true}) {
		t.Errorf("vm.json shares: %+v", boot.Shares)
	}
	if len(boot.Shadows) != 1 || boot.Shadows[0] != (guestproto.Shadow{Index: 0, GuestPath: "/home/me/app/node_modules"}) {
		t.Errorf("vm.json shadows: %+v", boot.Shadows)
	}
	if boot.DockerDir != "/var/lib/docker" {
		t.Errorf("vm.json docker_dir = %q", boot.DockerDir)
	}
	if want := (guestproto.NetConfig{MAC: guestMAC, Address: "192.168.127.2/30", Gateway: "192.168.127.1", MTU: 1500}); boot.Net != want {
		t.Errorf("vm.json net = %+v, want %+v", boot.Net, want)
	}
	if strings.Join(boot.Env, "|") != "PATH=/usr/local/bin:/usr/bin:/bin|LANG=C.UTF-8" {
		t.Errorf("vm.json env = %q", boot.Env)
	}

	data, err = os.ReadFile(filepath.Join(dir, vmmconf.GuestConfigFile))
	if err != nil {
		t.Fatal(err)
	}
	var g guestproto.Config
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatal(err)
	}
	if !g.Docker || len(g.DockerArgs) != 0 || g.DockerSNAT || g.DockerLegacyIPTables || g.DockerAnnounce {
		t.Errorf("config.json Docker settings: docker %v, args %q, snat %v, legacy %v", g.Docker, g.DockerArgs, g.DockerSNAT, g.DockerLegacyIPTables)
	}
	if g.SandboxID != testID || g.Name != "test-box" || g.Hostname != "test-box" || g.Env["HTTPS_PROXY"] == "" {
		t.Errorf("config.json: %+v", g)
	}
	for name, want := range map[string]string{
		vmmconf.CACertFile:     string(spec.CACertPEM),
		vmmconf.ResolvConfFile: "nameserver 192.168.127.1\n",
		"bin/mke2fs":           "fake mke2fs",
	} {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
	if hosts, _ := os.ReadFile(filepath.Join(dir, vmmconf.HostsFile)); !strings.Contains(string(hosts), "192.168.127.2\ttest-box\n") ||
		!strings.Contains(string(hosts), "192.168.127.1\tgateway.sandpit.internal registry.sandpit.internal\n") {
		t.Errorf("hosts = %q", hosts)
	}
	if fi, err := os.Stat(filepath.Join(dir, "bin", "mke2fs")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("bin/mke2fs: %v, %v", fi, err)
	}
	for _, name := range guestproto.BootShareDirs() {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !fi.IsDir() {
			t.Errorf("%s is not a folder: %v", name, err)
			continue
		}
		if entries, _ := os.ReadDir(filepath.Join(dir, name)); len(entries) != 0 {
			t.Errorf("%s is not empty: %v", name, entries)
		}
	}
}

// TestMakeMountPoints checks the mount points of the nested share and of
// the shadow folder in the workspace.
func TestMakeMountPoints(t *testing.T) {
	d := testDriver(t)
	spec := testSpec(t, d)
	spec.Shadows[0].GuestPath = "/home/me/app/web/node_modules"
	if err := makeMountPoints(spec); err != nil {
		t.Fatal(err)
	}
	ws := spec.Mounts[0].Source
	for _, p := range []string{"data", "web/node_modules"} {
		if fi, err := os.Lstat(filepath.Join(ws, p)); err != nil || !fi.IsDir() {
			t.Errorf("no mount point %s: %v", p, err)
		}
	}
	// The mount point of a shadow file is a file. An existing file stays.
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec.Shadows[0].File = true
	for name, want := range map[string]string{".env": "SECRET", "conf/new.env": ""} {
		spec.Shadows[0].GuestPath = "/home/me/app/" + name
		if err := makeMountPoints(spec); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(filepath.Join(ws, name)); err != nil || string(b) != want {
			t.Errorf("the mount point %s = %q, %v; want %q", name, b, err, want)
		}
	}
	spec.Shadows[0].GuestPath = "/home/me/app/web"
	if err := makeMountPoints(spec); err == nil || !strings.Contains(err.Error(), "is a folder, not a file") {
		t.Errorf("makeMountPoints of a shadow file on a folder = %v", err)
	}
	spec.Shadows[0].File = false
	// A link on the path of a mount point is refused, also when it
	// points into the workspace.
	if err := os.Mkdir(filepath.Join(ws, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(ws, "lnk")); err != nil {
		t.Fatal(err)
	}
	spec.Shadows[0].GuestPath = "/home/me/app/lnk/node_modules"
	if err := makeMountPoints(spec); err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Fatalf("makeMountPoints with a link = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(ws, "real", "node_modules")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("makeMountPoints made a folder through a link: %v", err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(ws, "out")); err != nil {
		t.Fatal(err)
	}
	spec.Shadows[0].GuestPath = "/home/me/app/out/x"
	if err := makeMountPoints(spec); err == nil {
		t.Fatal("makeMountPoints followed a link out of the workspace")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("makeMountPoints wrote out of the workspace: %v", entries)
	}
}

// reviewSpec makes the workspace of a test spec the lower layer of the
// review overlay, as the sandbox manager does in review mode.
func reviewSpec(s *backend.Spec) {
	s.Mounts[0].ReadOnly = true
	s.Mounts[0].Review = true
}

// testPrune returns a prune list with each entry type that has data.
func testPrune() []guestproto.ReviewPrune {
	return []guestproto.ReviewPrune{
		{Path: "src/main.go", Type: guestproto.ReviewFile, SHA256: strings.Repeat("ab", 32)},
		{Path: "lnk", Type: guestproto.ReviewSymlink, Link: "src/main.go"},
		{Path: "old", Type: guestproto.ReviewWhiteout},
		{Path: "src", Type: guestproto.ReviewDirectory},
	}
}

// readBootShare reads vm.json and config.json of a boot share.
func readBootShare(t *testing.T, dir string) (*guestproto.BootConfig, guestproto.Config) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "vm.json"))
	if err != nil {
		t.Fatal(err)
	}
	boot, err := guestproto.ParseBootConfig(data)
	if err != nil {
		t.Fatalf("the guest refuses vm.json: %v", err)
	}
	data, err = os.ReadFile(filepath.Join(dir, vmmconf.GuestConfigFile))
	if err != nil {
		t.Fatal(err)
	}
	var g guestproto.Config
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatal(err)
	}
	return boot, g
}

// TestBootShareReview checks the boot share of a sandbox in review mode:
// the review share, BootReview, Config.Review and the prune list.
func TestBootShareReview(t *testing.T) {
	d := testDriver(t)
	mke2fs, err := d.findMke2fs()
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(t, d)
	reviewSpec(spec)
	spec.ReviewPrune = testPrune()
	// The driver sets Config.Review from the review mount, whatever the
	// spec has.
	spec.Guest.Review = &guestproto.ReviewConfig{Path: "/elsewhere", Upper: "/tmp/upper", UserXattr: true}
	dir := filepath.Join(t.TempDir(), "guest-files")
	if err := writeSandboxShare(dir, spec, bootConfig(spec), mke2fs); err != nil {
		t.Fatal(err)
	}
	boot, g := readBootShare(t, dir)
	wantShares := []guestproto.Share{
		{Tag: "m0", Path: guestproto.ReviewLowerDir, ReadOnly: true},
		{Tag: "m1", Path: "/home/me/app/data", ReadOnly: true},
	}
	if !slices.Equal(boot.Shares, wantShares) {
		t.Errorf("vm.json shares: %+v, want %+v", boot.Shares, wantShares)
	}
	if boot.Review == nil || *boot.Review != (guestproto.BootReview{Share: "m0", Path: "/home/me/app"}) {
		t.Errorf("vm.json review: %+v", boot.Review)
	}
	if len(boot.Shadows) != 1 || boot.Shadows[0].GuestPath != "/home/me/app/node_modules" {
		t.Errorf("vm.json shadows: %+v", boot.Shadows)
	}
	if g.Review == nil || *g.Review != (guestproto.ReviewConfig{Path: "/home/me/app", Upper: guestproto.ReviewUpperDir}) {
		t.Errorf("config.json review: %+v", g.Review)
	}
	got, err := guestproto.ReadReviewPrune(filepath.Join(dir, guestproto.ReviewPruneName))
	if err != nil || !slices.Equal(got, spec.ReviewPrune) {
		t.Errorf("the prune list: %+v, %v; want %+v", got, err, spec.ReviewPrune)
	}

	// With no prune items, the list is an empty JSON array.
	spec.ReviewPrune = nil
	if err := writeSandboxShare(dir, spec, bootConfig(spec), mke2fs); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, guestproto.ReviewPruneName)); err != nil || string(data) != "[]" {
		t.Errorf("the empty prune list: %q, %v", data, err)
	}

	// A prune list that the guest would refuse stops the start.
	spec.ReviewPrune = []guestproto.ReviewPrune{{Path: "../x", Type: guestproto.ReviewFile}}
	if err := writeSandboxShare(dir, spec, bootConfig(spec), mke2fs); err == nil || !strings.Contains(err.Error(), "prune list") {
		t.Errorf("a bad prune list: %v", err)
	}

	// A sandbox that is not in review mode has no prune list and no
	// Config.Review.
	spec = testSpec(t, d)
	spec.Guest.Review = &guestproto.ReviewConfig{Path: "/home/me/app", Upper: guestproto.ReviewUpperDir}
	dir = filepath.Join(t.TempDir(), "guest-files")
	if err := writeSandboxShare(dir, spec, bootConfig(spec), mke2fs); err != nil {
		t.Fatal(err)
	}
	boot, g = readBootShare(t, dir)
	if boot.Review != nil || g.Review != nil {
		t.Errorf("review settings in direct mode: boot %+v, guest %+v", boot.Review, g.Review)
	}
	if _, err := os.Lstat(filepath.Join(dir, guestproto.ReviewPruneName)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a prune list in direct mode: %v", err)
	}
}

// In review mode, the driver never writes to the host workspace: stage 0
// makes the mount points in the merged view of the overlay.
func TestMakeMountPointsReview(t *testing.T) {
	d := testDriver(t)
	spec := testSpec(t, d)
	reviewSpec(spec)
	spec.Shadows[0].GuestPath = "/home/me/app/web/node_modules"
	if err := makeMountPoints(spec); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(spec.Mounts[0].Source); err != nil || len(entries) != 0 {
		t.Errorf("makeMountPoints wrote to the host workspace of a review sandbox: %v, %v", entries, err)
	}
	// A shadow folder in another share still gets its mount point there.
	spec.Shadows[0].GuestPath = "/home/me/app/data/cache"
	if err := makeMountPoints(spec); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(filepath.Join(spec.Mounts[1].Source, "cache")); err != nil || !fi.IsDir() {
		t.Errorf("no mount point in the nested share: %v", err)
	}
}

// TestStartReview starts a sandbox in review mode with the fake helper. The
// share of the workspace is read-only for the VMM too.
func TestStartReview(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeSandbox)
	d := testDriver(t)
	killLeftover(t, d)
	spec := testSpec(t, d)
	reviewSpec(spec)
	spec.ReviewPrune = testPrune()
	ctx := context.Background()
	if err := d.Prepare(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	cfg, err := vmmconf.Load(filepath.Join(spec.RuntimeDir, vmmconf.ConfigFile))
	if err != nil {
		t.Fatal(err)
	}
	if sh := cfg.VM.Shares; len(sh) != 2 || sh[0].Tag != "m0" || sh[0].Path != spec.Mounts[0].Source || !sh[0].ReadOnly {
		t.Errorf("vmm.json shares: %+v", sh)
	}
	bootDir := filepath.Join(spec.DataDir, vmmconf.GuestFilesDir)
	boot, g := readBootShare(t, bootDir)
	if boot.Review == nil || g.Review == nil {
		t.Errorf("no review settings: boot %+v, guest %+v", boot.Review, g.Review)
	}
	if got, err := guestproto.ReadReviewPrune(filepath.Join(bootDir, guestproto.ReviewPruneName)); err != nil || len(got) != len(spec.ReviewPrune) {
		t.Errorf("the prune list: %+v, %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(spec.Mounts[0].Source, "node_modules")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Start made a mount point in the host workspace of a review sandbox: %v", err)
	}
	if err := d.Stop(ctx, testID, 5*time.Second); err != nil {
		t.Fatal(err)
	}
}

// TestLifecycle starts, checks, stops and starts again a sandbox with the
// fake helper, and removes it.
func TestLifecycle(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeSandbox)
	d := testDriver(t)
	killLeftover(t, d)
	spec := testSpec(t, d)
	ctx := context.Background()
	if err := d.Prepare(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	st, err := d.Status(ctx, testID)
	if err != nil || st.State != backend.StateRunning || st.HelperPID <= 1 || st.LimitsApplied == nil || !*st.LimitsApplied {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	if err := d.Start(ctx, spec); err == nil || !strings.Contains(err.Error(), "already runs") {
		t.Errorf("a second Start = %v", err)
	}
	if err := d.Remove(ctx, testID); err == nil {
		t.Error("Remove of a running sandbox worked")
	}

	cfg, err := vmmconf.Load(filepath.Join(spec.RuntimeDir, vmmconf.ConfigFile))
	if err != nil {
		t.Fatal(err)
	}
	vm := cfg.VM
	if cfg.Kind != vmmconf.KindLibkrun || vm.CPUs != 2 || vm.MemoryMiB != 1024 || vm.MAC != guestMAC ||
		vm.BootDir != filepath.Join(spec.DataDir, vmmconf.GuestFilesDir) || cfg.Hostname != "test-box" {
		t.Errorf("vmm.json: %+v, vm %+v", cfg, vm)
	}
	if len(vm.Disks) != 2 || vm.Disks[0].Path != spec.Image.BaseDisk || !vm.Disks[0].ReadOnly ||
		vm.Disks[1].Path != filepath.Join(spec.DataDir, diskFile) || vm.Disks[1].ReadOnly {
		t.Errorf("vmm.json disks: %+v", vm.Disks)
	}
	if len(vm.Shares) != 2 || vm.Shares[0].Path != spec.Mounts[0].Source || vm.Shares[1].Path != spec.Mounts[1].Source || !vm.Shares[1].ReadOnly {
		t.Errorf("vmm.json shares: %+v", vm.Shares)
	}
	if !strings.HasSuffix(vm.Libkrun, libkrunName) || !strings.HasSuffix(vm.Libkrunfw, libkrunfwName) {
		t.Errorf("vmm.json libraries: %q, %q", vm.Libkrun, vm.Libkrunfw)
	}
	if fi, err := os.Lstat(filepath.Join(spec.Mounts[0].Source, "node_modules")); err != nil || !fi.IsDir() {
		t.Errorf("Start did not make the mount point of the shadow folder: %v", err)
	}

	conn, err := d.DialGuest(ctx, testID)
	if err != nil {
		t.Fatal(err)
	}
	c, hello, err := guestproto.NewClient(conn)
	if err != nil || hello.Agent != "fake" {
		t.Fatalf("guest hello = %+v, %v", hello, err)
	}
	c.Close()
	hc, err := d.DialHelper(ctx, testID)
	if err != nil {
		t.Fatal(err)
	}
	sess, h, err := helperproto.Client(hc)
	if err != nil || h.Backend != vmmconf.KindLibkrun {
		t.Fatalf("helper hello = %+v, %v", h, err)
	}
	sess.Close()

	pid := st.HelperPID
	if err := d.Stop(ctx, testID, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if st, _ := d.Status(ctx, testID); st.State != backend.StateStopped {
		t.Errorf("Status after Stop = %+v", st)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		t.Errorf("the helper %d still runs after Stop", pid)
	}
	for _, f := range []string{vmmconf.PIDFile, vmmconf.SocketFile, vmmconf.GuestDir + "/" + vmmconf.AgentSocket} {
		if _, err := os.Lstat(filepath.Join(spec.RuntimeDir, f)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s stays after Stop: %v", f, err)
		}
	}
	if _, err := d.DialGuest(ctx, testID); !errors.Is(err, backend.ErrNotRunning) {
		t.Errorf("DialGuest after Stop = %v", err)
	}
	// Stop of a stopped sandbox works.
	if err := d.Stop(ctx, testID, time.Second); err != nil {
		t.Errorf("Stop of a stopped sandbox: %v", err)
	}

	// A start after a stop uses the same disk.
	if err := d.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := d.Stop(ctx, testID, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := d.Remove(ctx, testID); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{spec.DataDir, spec.RuntimeDir} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s stays after Remove: %v", p, err)
		}
	}
}

// TestStopKills checks that Stop kills a helper whose guest does not power
// off.
func TestStopKills(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeHang)
	d := testDriver(t)
	killLeftover(t, d)
	spec := testSpec(t, d)
	ctx := context.Background()
	if err := d.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	st, _ := d.Status(ctx, testID)
	start := time.Now()
	if err := d.Stop(ctx, testID, time.Second); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 20*time.Second {
		t.Errorf("Stop took %v", time.Since(start))
	}
	if err := syscall.Kill(st.HelperPID, 0); err == nil {
		t.Errorf("the helper %d still runs after Stop", st.HelperPID)
	}
	if st, _ := d.Status(ctx, testID); st.State != backend.StateStopped {
		t.Errorf("Status after Stop = %+v", st)
	}
}

// TestLostRuntimeFolder checks that the driver finds and stops a helper when
// the system removed its runtime folder. The PID is then in the lock file.
func TestLostRuntimeFolder(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeSandbox)
	d := testDriver(t)
	killLeftover(t, d)
	spec := testSpec(t, d)
	ctx := context.Background()
	if err := d.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	st, _ := d.Status(ctx, testID)
	if st.State != backend.StateRunning || st.Unreachable {
		t.Fatalf("Status = %+v", st)
	}
	pid := []byte(strconv.Itoa(st.HelperPID) + "\n")
	if err := os.WriteFile(filepath.Join(spec.DataDir, vmmconf.LockFile), pid, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(spec.RuntimeDir); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.Status(ctx, testID); got.State != backend.StateRunning || got.HelperPID != st.HelperPID || !got.Unreachable {
		t.Errorf("Status with no runtime folder = %+v", got)
	}
	if err := d.Start(ctx, spec); err == nil {
		t.Error("a second helper started for the same sandbox")
	}
	if err := d.Stop(ctx, testID, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(st.HelperPID, 0); err == nil {
		t.Errorf("the helper %d still runs after Stop", st.HelperPID)
	}
	if got, _ := d.Status(ctx, testID); got.State != backend.StateStopped {
		t.Errorf("Status after Stop = %+v", got)
	}
}

// TestOtherRuntimeFolder checks a daemon that has another runtime folder
// than the daemon that started the helper: the default folder of macOS
// changed, or XDG_RUNTIME_DIR did. The new daemon uses the helper that runs,
// and it never starts a second one on the same disk.
func TestOtherRuntimeFolder(t *testing.T) {
	for _, tt := range []struct {
		name string
		env  []string
		// earlier tells that the old folder is the default folder of an
		// earlier version. A helper of that version has no lock.
		earlier bool
		// open lets other users write to the old folder.
		open bool
	}{
		{name: "another XDG_RUNTIME_DIR"},
		{name: "earlier version", env: []string{envFakeNoLock + "=1"}, earlier: true},
		{name: "folder that is not safe", open: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			shortTimeouts(t)
			setMode(t, modeSandbox, tt.env...)
			d := testDriver(t)
			killLeftover(t, d)
			spec := testSpec(t, d)
			ctx := t.Context()
			if err := d.Start(ctx, spec); err != nil {
				t.Fatal(err)
			}
			st, _ := d.Status(ctx, testID)

			opts := d.opts
			opts.Paths.RuntimeDir = filepath.Join(filepath.Dir(opts.Paths.RuntimeDir), "run2")
			if tt.earlier {
				opts.Paths.Earlier = []string{d.opts.Paths.RuntimeDir}
			}
			if tt.open {
				if err := os.Chmod(d.opts.Paths.RuntimeDir, 0o777); err != nil {
					t.Fatal(err)
				}
			}
			d2, err := newDriver(opts)
			if err != nil {
				t.Fatal(err)
			}
			got, err := d2.Status(ctx, testID)
			if err != nil || got.State != backend.StateRunning || got.HelperPID != st.HelperPID || got.Unreachable != tt.open {
				t.Fatalf("Status = %+v, %v; want the helper %d", got, err, st.HelperPID)
			}
			spec2 := *spec
			_, spec2.RuntimeDir, _ = d2.dirs(testID)
			if err := d2.Start(ctx, &spec2); err == nil {
				t.Error("a second helper started for the same disk")
			}
			if err := d2.Remove(ctx, testID); err == nil {
				t.Error("Remove deleted the disk of a running VM")
			}
			if _, err := os.Stat(filepath.Join(spec.DataDir, diskFile)); err != nil {
				t.Fatal(err)
			}
			for name, dial := range map[string]func(context.Context, string) (net.Conn, error){"DialHelper": d2.DialHelper, "DialGuest": d2.DialGuest} {
				conn, err := dial(ctx, testID)
				if err == nil {
					conn.Close()
				}
				if (err != nil) != tt.open {
					t.Errorf("%s: %v", name, err)
				}
			}
			if err := d2.Stop(ctx, testID, time.Second); err != nil {
				t.Fatal(err)
			}
			if isHelper(st.HelperPID, filepath.Join(spec.RuntimeDir, vmmconf.ConfigFile)) {
				t.Errorf("the helper %d still runs after Stop", st.HelperPID)
			}
			if got, _ := d2.Status(ctx, testID); got.State != backend.StateStopped {
				t.Errorf("Status after Stop = %+v", got)
			}
			// The next start uses the new folder.
			if err := d2.Start(ctx, &spec2); err != nil {
				t.Fatal(err)
			}
			if got, _ := d2.Status(ctx, testID); got.State != backend.StateRunning || got.Unreachable {
				t.Errorf("Status after the next start = %+v", got)
			}
			if err := d2.Stop(ctx, testID, time.Second); err != nil {
				t.Fatal(err)
			}
			if err := d2.Remove(ctx, testID); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(spec.RuntimeDir); tt.earlier && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Remove leaves the earlier runtime folder: %v", err)
			}
		})
	}
}

// TestLockedDisk checks that the driver does not touch the files of a
// sandbox while a process that it does not know has the lock.
func TestLockedDisk(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeSandbox)
	d := testDriver(t)
	killLeftover(t, d)
	spec := testSpec(t, d)
	ctx := t.Context()
	if err := d.Prepare(ctx, spec); err != nil {
		t.Fatal(err)
	}
	lock, err := vmmconf.LockData(spec.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	var locked *vmmconf.LockedError
	if err := d.Start(ctx, spec); !errors.As(err, &locked) || locked.PID != os.Getpid() {
		t.Errorf("Start = %v", err)
	}
	if _, err := os.Stat(filepath.Join(spec.DataDir, vmmconf.GuestFilesDir, "vm.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Start changed the boot share: %v", err)
	}
	if err := d.Remove(ctx, testID); !errors.As(err, &locked) {
		t.Errorf("Remove = %v", err)
	}
	if _, err := os.Stat(filepath.Join(spec.DataDir, diskFile)); err != nil {
		t.Errorf("Remove deleted the disk: %v", err)
	}
	// The other process ends while Start waits.
	unlockTimeout = 10 * time.Second
	time.AfterFunc(100*time.Millisecond, func() { lock.Close() })
	if err := d.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := d.Stop(ctx, testID, time.Second); err != nil {
		t.Fatal(err)
	}
}

// TestStopAfterShutdown checks that Stop waits for the power off when the
// guest agent already took a shutdown from the manager and does not answer
// any more. A kill at that time can cut the last writes of the guest.
func TestStopAfterShutdown(t *testing.T) {
	shortTimeouts(t)
	mark := filepath.Join(t.TempDir(), "off")
	setMode(t, modeSlowOff, envFakeOffFile+"="+mark)
	d := testDriver(t)
	killLeftover(t, d)
	spec := testSpec(t, d)
	ctx := context.Background()
	if err := d.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	conn, err := d.DialGuest(ctx, testID)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err := guestproto.NewClient(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call(guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: 100}); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if err := d.Stop(ctx, testID, time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Errorf("Stop killed the helper before the VM powered off: %v", err)
	}
	if st, _ := d.Status(ctx, testID); st.State != backend.StateStopped {
		t.Errorf("Status after Stop = %+v", st)
	}
}

// timeoutGuest is a guest agent that keeps the timeouts of the shutdown
// requests.
type timeoutGuest chan int

func (g timeoutGuest) Serve(req guestproto.Request, st net.Conn) {
	defer st.Close()
	if req.Op == guestproto.OpShutdown {
		g <- req.TimeoutMS
	}
	_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Version: guestproto.Version, Agent: "fake"})
}

// TestShutdownTimeoutZero checks that a stop timeout of 0 reaches the guest
// agent, and does not become a default timeout.
func TestShutdownTimeoutZero(t *testing.T) {
	shortTimeouts(t)
	d := testDriver(t)
	run := d.opts.Paths.SandboxRuntimeDir(testID)
	sock := agentSocket(run)
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	g := make(timeoutGuest, 1)
	go func() {
		if conn, err := ln.Accept(); err == nil {
			_ = guestproto.Serve(conn, g)
		}
	}()
	if err := d.shutdownGuest(context.Background(), run, 0); err != nil {
		t.Fatal(err)
	}
	if ms := <-g; ms != 1 {
		t.Errorf("the guest agent got a timeout of %d ms, want 1", ms)
	}
}

// TestConnEnded checks that connEnded knows each error of a connection that
// the other side closes at once, and no other error.
func TestConnEnded(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	for range 2000 {
		conn, err := net.Dial("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := guestproto.NewClient(conn); !connEnded(err) {
			t.Fatalf("connEnded(%v) = false", err)
		}
	}
	for _, err := range []error{nil, errors.New("guest protocol version 1, want 2")} {
		if connEnded(err) {
			t.Errorf("connEnded(%v) = true", err)
		}
	}
}

// TestRecover checks that a new driver (a restart of the daemon) finds
// and stops a helper that an earlier driver started.
func TestRecover(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeSandbox)
	d := testDriver(t)
	killLeftover(t, d)
	spec := testSpec(t, d)
	ctx := context.Background()
	if err := d.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	st1, _ := d.Status(ctx, testID)
	d.mu.Lock()
	c := d.children[testID]
	d.mu.Unlock()
	d2, err := newDriver(d.opts)
	if err != nil {
		t.Fatal(err)
	}
	st2, err := d2.Status(ctx, testID)
	if err != nil || st2.State != backend.StateRunning || st2.HelperPID != st1.HelperPID {
		t.Fatalf("Status of a new driver = %+v, %v; want the helper %d", st2, err, st1.HelperPID)
	}
	conn, err := d2.DialGuest(ctx, testID)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if err := d2.Stop(ctx, testID, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if st, _ := d2.Status(ctx, testID); st.State != backend.StateStopped {
		t.Errorf("Status after Stop = %+v", st)
	}
	// The first driver is the parent of the helper, so it knows the end of
	// the helper when its Wait returns. The new driver sees the ended process
	// before that.
	select {
	case <-c.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the first driver does not know that the helper ended")
	}
	if st, _ := d.Status(ctx, testID); st.State != backend.StateStopped {
		t.Errorf("Status of the first driver after Stop = %+v", st)
	}
}

// TestWrongBackend checks that Start refuses a helper whose hello tells
// another kind of helper, and kills it.
func TestWrongBackend(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeWrongBackend)
	d := testDriver(t)
	killLeftover(t, d)
	spec := testSpec(t, d)
	start := time.Now()
	err := d.Start(context.Background(), spec)
	if err == nil || !strings.Contains(err.Error(), `"gvisor" helper, not a libkrun helper`) {
		t.Fatalf("Start = %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("Start waited %v for a wrong helper", time.Since(start))
	}
	if st, _ := d.Status(context.Background(), testID); st.State != backend.StateStopped {
		t.Errorf("the wrong helper still runs: %+v", st)
	}
}

// TestHelperAbort checks that a helper that aborts (as libkrun does on a
// Rust panic) is a failed start with the cleaned end of the log.
func TestHelperAbort(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeAbort)
	d := testDriver(t)
	spec := testSpec(t, d)
	err := d.Start(context.Background(), spec)
	if err == nil {
		t.Fatal("Start with a helper that aborts worked")
	}
	msg := err.Error()
	if !strings.Contains(msg, "the helper stopped: exit status 134") || !strings.Contains(msg, "boom") || !strings.Contains(msg, "evil") {
		t.Errorf("Start = %q", msg)
	}
	for _, bad := range []string{"\x1b", "\x07", "\x00", "\u202e"} {
		if strings.Contains(msg, bad) {
			t.Errorf("the error has the guest character %q: %q", bad, msg)
		}
	}
}

// A template with a layers disk gives the VM a third disk, read-only.
func TestStartLayersDisk(t *testing.T) {
	shortTimeouts(t)
	setMode(t, modeSandbox)
	d := testDriver(t)
	killLeftover(t, d)
	spec := testSpec(t, d)
	spec.Image.LayersDisk = filepath.Join(t.TempDir(), "layers.ext4")
	ctx := context.Background()
	if err := d.Prepare(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(ctx, spec); err == nil || !strings.Contains(err.Error(), "the layers disk") {
		t.Fatalf("Start with a missing layers disk = %v", err)
	}
	if err := os.WriteFile(spec.Image.LayersDisk, make([]byte, 4096), 0o444); err != nil {
		t.Fatal(err)
	}
	// The fake helper checks the serial and the mode of the disk.
	if err := d.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	cfg, err := vmmconf.Load(filepath.Join(spec.RuntimeDir, vmmconf.ConfigFile))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(cfg.VM.Disks); n != 3 || cfg.VM.Disks[2].Path != spec.Image.LayersDisk || !cfg.VM.Disks[2].ReadOnly {
		t.Errorf("vmm.json disks: %+v", cfg.VM.Disks)
	}
	if err := d.Stop(ctx, testID, time.Second); err != nil {
		t.Fatal(err)
	}
}

// libkrun has only 11 devices on x86-64, and a layers disk uses one.
func TestStacksDisks(t *testing.T) {
	for _, tc := range []struct {
		kind, arch string
		mounts     int
		want       bool
	}{
		{vmmconf.KindLibkrun, "amd64", 0, true},
		{vmmconf.KindLibkrun, "amd64", 2, true},
		{vmmconf.KindLibkrun, "amd64", 3, false},
		{vmmconf.KindLibkrun, "arm64", 20, true},
		{vmmconf.KindVZ, "arm64", 20, true},
		{vmmconf.KindOpenVMM, "amd64", 20, true},
	} {
		if got := stacksDisks(tc.kind, tc.arch, tc.mounts); got != tc.want {
			t.Errorf("%s on %s with %d mounts: %v, want %v", tc.kind, tc.arch, tc.mounts, got, tc.want)
		}
	}
}

func TestStartNoBaseDisk(t *testing.T) {
	d := testDriver(t)
	spec := testSpec(t, d)
	spec.Image.BaseDisk = ""
	if err := d.Start(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "no base disk") {
		t.Errorf("Start with no base disk = %v", err)
	}
	spec.Image.BaseDisk = filepath.Join(t.TempDir(), "none.ext4")
	if err := d.Start(context.Background(), spec); err == nil {
		t.Error("Start with a missing base disk worked")
	}
}

func TestStartFileMount(t *testing.T) {
	d := testDriver(t)
	spec := testSpec(t, d)
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	spec.Mounts[1].Source = f
	if err := d.Start(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "only folders") {
		t.Errorf("Start with a file mount = %v", err)
	}
}

func TestStartMissingTools(t *testing.T) {
	d := testDriver(t)
	spec := testSpec(t, d)
	d.opts.Mke2fsPath = filepath.Join(t.TempDir(), "none")
	if err := d.Start(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "mke2fs") {
		t.Errorf("Start with no mke2fs = %v", err)
	}
	d.opts.Mke2fsPath = ""
	d.settings = func() config.Settings {
		s := config.Defaults()
		s.MicroVM.LibkrunPath = filepath.Join(t.TempDir(), "libkrun.so.1")
		return s
	}
	if err := d.Start(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "microvm.libkrun_path") {
		t.Errorf("Start with no libkrun = %v", err)
	}
}

func TestUnpackLayersRefused(t *testing.T) {
	d := testDriver(t)
	if err := d.UnpackLayers(context.Background(), []string{"/x"}, "/y"); err == nil {
		t.Error("UnpackLayers worked")
	}
}

func TestInterfaces(t *testing.T) {
	drv, err := New(testDriver(t).opts)
	if err != nil {
		t.Fatal(err)
	}
	if drv.Name() != "libkrun" {
		t.Errorf("Name = %q", drv.Name())
	}
	if di, ok := drv.(backend.DiskImager); !ok || !di.UsesBaseDisk() {
		t.Error("the driver is not a DiskImager")
	}
	if ds, ok := drv.(backend.DiskStacker); !ok || !ds.StacksDisks(1) {
		t.Error("the driver is not a DiskStacker")
	}
	if _, ok := drv.(templates.LayersDiskBuilder); !ok {
		t.Error("the driver is not a LayersDiskBuilder")
	}
	if g, ok := drv.(backend.DiskGrower); !ok || !g.GrowsDisk() {
		t.Error("the driver is not a DiskGrower")
	}
	if dl, ok := drv.(backend.DeviceDiskLimit); !ok || !dl.DeviceDiskLimit() {
		t.Error("the driver is not a DeviceDiskLimit")
	}
	if _, err := New(Options{}); err == nil {
		t.Error("New with no folders worked")
	}
}

func TestCleanLogTail(t *testing.T) {
	in := "\nthe end of /run/vmm.log:\nconsole: ok\n\x1b[31mred\x1b[0m\n\n  \x00\nbad \xff byte\u2028x"
	got := cleanLogTail(in)
	want := "\nthe end of /run/vmm.log:\nconsole: ok\n[31mred [0m\nbad   byte x"
	if got != want {
		t.Errorf("cleanLogTail = %q, want %q", got, want)
	}
	if cleanLogTail("") != "" {
		t.Error("cleanLogTail of nothing is not empty")
	}
}

func FuzzCleanLogTail(f *testing.F) {
	for _, s := range []string{"", "\nthe end of x:\nline", "\x1b[2J\x07\u202e\xff\xfe", strings.Repeat("a", 2000) + "\n\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := cleanLogTail(s)
		if !utf8.ValidString(got) {
			t.Fatalf("cleanLogTail(%q) is not valid UTF-8", s)
		}
		for _, line := range strings.Split(strings.TrimPrefix(got, "\n"), "\n") {
			if got != "" && line == "" {
				t.Fatalf("cleanLogTail(%q) has an empty line", s)
			}
			if len(line) > maxLogLine+3 {
				t.Fatalf("cleanLogTail(%q) has a line of %d bytes", s, len(line))
			}
			for _, r := range line {
				if r < 0x20 || r == 0x7f || r == '\u2028' || r == '\u2029' || r == '\u202e' {
					t.Fatalf("cleanLogTail(%q) has the character %q", s, r)
				}
			}
		}
		if len(got) > len(s)+len(s)/maxLogLine*4+4 {
			t.Fatalf("cleanLogTail made %d bytes of %d", len(got), len(s))
		}
	})
}

// TestRemoveKeepsData checks that a remove that cannot remove the runtime
// folder keeps the data folder: with it, the next start of the daemon finds
// the sandbox.
func TestRemoveKeepsData(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can remove each folder")
	}
	d := testDriver(t)
	spec := testSpec(t, d)
	stuck := filepath.Join(spec.RuntimeDir, "stuck")
	for _, p := range []string{spec.DataDir, filepath.Join(stuck, "folder")} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(stuck, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stuck, 0o700) })
	if err := d.Remove(context.Background(), testID); err == nil {
		t.Error("the remove gives no error")
	}
	if _, err := os.Stat(spec.DataDir); err != nil {
		t.Errorf("the data folder went first: %v", err)
	}
	if err := os.Chmod(stuck, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := d.Remove(context.Background(), testID); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(spec.DataDir); err == nil {
		t.Error("the data folder stays")
	}
}
