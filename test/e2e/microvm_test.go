//go:build e2e && linux

package e2e

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests in this file are for the libkrun backend. They run only when
// SANDPIT_E2E_BACKEND is libkrun (or microvm on Linux). A host with no
// /dev/kvm skips the whole run, or fails at the start of the run when
// SANDPIT_E2E_REQUIRE=1 (see setup in main_test.go). The e2e-libkrun job
// of .github/workflows/ci.yml runs them. The file is for Linux only: the
// tests read the /proc files of the helper, and libkrun runs only on
// Linux.

const (
	// microVMDiskLimit is the disk limit of TestMicroVMDiskLimit. The
	// read-write disk of the sandbox has this size.
	microVMDiskLimit = 256 << 20
	// diskCheckWait is longer than the interval of the disk check of the
	// manager (30 seconds). A gVisor sandbox above its limit stops in that
	// time. A microVM sandbox has no disk check, and continues to run.
	diskCheckWait = 40 * time.Second
	// freePageTimeout limits the wait for the guest memory to go back to
	// the host.
	freePageTimeout = 60 * time.Second
	// krunRootCaps are the capabilities that the libkrun helper of a root
	// daemon keeps (see internal/vmm/jail_krun_linux.go). virtio-fs needs
	// them to give guest files the owner that the guest asks for.
	krunRootCaps = 1<<unix.CAP_CHOWN | 1<<unix.CAP_DAC_OVERRIDE | 1<<unix.CAP_FOWNER |
		1<<unix.CAP_FSETID | 1<<unix.CAP_SETGID | 1<<unix.CAP_SETUID
)

// helperPID returns the PID of the helper of a running sandbox, from
// helper.pid in its runtime folder.
func helperPID(t testing.TB, d *Daemon, id string) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(d.Paths.SandboxRuntimeDir(id), vmmconf.PIDFile))
	if err != nil {
		t.Fatalf("read the helper PID of sandbox %s: %v", id, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		t.Fatalf("the helper PID file of sandbox %s is not valid: %q", id, data)
	}
	return pid
}

// procStatus returns the fields of /proc/PID/status, without the spaces
// around the values.
func procStatus(t testing.TB, pid int) map[string]string {
	t.Helper()
	fields := map[string]string{}
	for _, line := range strings.Split(readFile(t, "/proc/"+strconv.Itoa(pid)+"/status"), "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			fields[k] = strings.TrimSpace(v)
		}
	}
	return fields
}

// rssBytes returns the resident memory of the process pid (VmRSS).
func rssBytes(pid int) (int64, error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(data)) {
		v, ok := strings.CutPrefix(line, "VmRSS:")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) != 2 || f[1] != "kB" {
			return 0, fmt.Errorf("bad VmRSS line %q", strings.TrimSpace(line))
		}
		kb, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			return 0, err
		}
		return kb << 10, nil
	}
	return 0, errors.New("the process has no VmRSS")
}

// vmmConfig reads vmm.json, the configuration of the helper, from the
// runtime folder of a running sandbox.
func vmmConfig(t testing.TB, d *Daemon, id string) vmmconf.Config {
	t.Helper()
	var c vmmconf.Config
	data := readFile(t, filepath.Join(d.Paths.SandboxRuntimeDir(id), vmmconf.ConfigFile))
	if err := json.Unmarshal([]byte(data), &c); err != nil {
		t.Fatalf("read vmm.json of sandbox %s: %v", id, err)
	}
	if c.Kind != vmmconf.KindLibkrun || c.VM == nil {
		t.Fatalf("vmm.json of sandbox %s is not a libkrun configuration: kind %q", id, c.Kind)
	}
	return c
}

// openFlags returns the flags of the first file descriptor of the process
// pid that refers to the file path. ok is false when the process does not
// have the file open.
func openFlags(pid int, path string) (flags int, ok bool, err error) {
	dir := "/proc/" + strconv.Itoa(pid)
	entries, err := os.ReadDir(dir + "/fd")
	if err != nil {
		return 0, false, err
	}
	for _, e := range entries {
		if target, err := os.Readlink(dir + "/fd/" + e.Name()); err != nil || target != path {
			continue
		}
		data, err := os.ReadFile(dir + "/fdinfo/" + e.Name())
		if err != nil {
			return 0, false, err
		}
		for line := range strings.Lines(string(data)) {
			if v, ok := strings.CutPrefix(line, "flags:"); ok {
				n, err := strconv.ParseInt(strings.TrimSpace(v), 8, 64)
				return int(n), err == nil, err
			}
		}
		return 0, false, fmt.Errorf("%s/fdinfo/%s has no flags", dir, e.Name())
	}
	return 0, false, nil
}

// baseDisks returns the files in the folder of the base disks of the
// daemon: the disks and the temporary files of disk builds.
func baseDisks(t testing.TB, d *Daemon) []string {
	t.Helper()
	entries, err := os.ReadDir(d.Paths.TemplateDisksDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, filepath.Join(d.Paths.TemplateDisksDir(), e.Name()))
	}
	return out
}

// templateByDigest returns the template with the digest from sandpit
// template ls.
func templateByDigest(t testing.TB, d *Daemon, digest string) api.Template {
	t.Helper()
	r := d.MustRun(t, "--format", "json", "template", "ls")
	var list []api.Template
	if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil {
		t.Fatalf("read the output of template ls: %v\n%s", err, r)
	}
	for _, tpl := range list {
		if tpl.Digest == digest {
			return tpl
		}
	}
	t.Fatalf("template ls has no template with the digest %s:\n%s", digest, r.Stdout)
	return api.Template{}
}

// realPath returns p with no symbolic links. The kernel shows the open
// files of a process with their real paths.
func realPath(t testing.TB, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// netDevices returns the names of the network interfaces in the file
// /proc/<pid>/net/dev.
func netDevices(data string) []string {
	var out []string
	sc := bufio.NewScanner(strings.NewReader(data))
	for sc.Scan() {
		name, _, ok := strings.Cut(sc.Text(), ":")
		if name = strings.TrimSpace(name); ok && name != "" && !strings.Contains(name, "|") {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// TestMicroVMHelpers checks the helpers of the microVM tests on the test
// process. It needs no backend, so it runs also when the other tests
// skip.
func TestMicroVMHelpers(t *testing.T) {
	pid := os.Getpid()
	if n, err := rssBytes(pid); err != nil || n <= 0 {
		t.Errorf("rssBytes(%d) = %d, %v; want a positive value", pid, n, err)
	}
	if fields := procStatus(t, pid); fields["Pid"] != strconv.Itoa(pid) || fields["Seccomp"] == "" {
		t.Errorf("procStatus(%d) has no Pid %d or no Seccomp: %v", pid, pid, fields)
	}

	// openFlags finds a file that the process has open, with its access
	// mode, and tells when the process does not have a file open.
	ro := filepath.Join(t.TempDir(), "ro")
	if err := os.WriteFile(ro, []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	ro = realPath(t, ro)
	if _, open, err := openFlags(pid, ro); err != nil || open {
		t.Errorf("openFlags of a file that is not open: open %v, %v", open, err)
	}
	f, err := os.Open(ro)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	flags, open, err := openFlags(pid, ro)
	if err != nil || !open || flags&unix.O_ACCMODE != unix.O_RDONLY {
		t.Errorf("openFlags of a file open for reading: flags %#o, open %v, %v", flags, open, err)
	}

	const dev = `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
  eth0:    1296      16    0    0    0     0          0         0     1296      16    0    0    0     0       0          0
    lo:       0       0    0    0    0     0          0         0        0       0    0    0    0     0       0          0
`
	if got := netDevices(dev); !slices.Equal(got, []string{"eth0", "lo"}) {
		t.Errorf("netDevices = %v, want [eth0 lo]", got)
	}
	if got := netDevices(readFile(t, "/proc/self/net/dev")); !slices.Contains(got, "lo") {
		t.Errorf("netDevices of /proc/self/net/dev = %v, want lo in the list", got)
	}
}

// TestMicroVMOwnKernel checks that the sandbox runs on its own guest
// kernel: the kernel release and the boot ID differ from the host, and
// the kernel has the file systems of the Sandpit kernel configuration.
func TestMicroVMOwnKernel(t *testing.T) {
	requireBackend(t, backendLibkrun)
	d := Shared(t)
	sb := d.CreateShell(t, "")

	host := strings.TrimSpace(readFile(t, "/proc/sys/kernel/osrelease"))
	guest := strings.TrimSpace(d.Sh(t, sb.Name, "uname -r"))
	t.Logf("host kernel %s, guest kernel %s", host, guest)
	if guest == "" || guest == host {
		t.Errorf("the guest kernel release is %q, and the host kernel release is %q: want a different kernel", guest, host)
	}
	if v := pinnedKernel(); v != "" && !strings.HasPrefix(guest, v) {
		// microvm.kernel_path can select another libkrunfw, so this is not
		// a failure.
		t.Logf("the guest kernel is not the pinned kernel %s of packaging/guest/VERSIONS", v)
	}
	hostBoot := strings.TrimSpace(readFile(t, "/proc/sys/kernel/random/boot_id"))
	if guestBoot := strings.TrimSpace(d.Sh(t, sb.Name, "cat /proc/sys/kernel/random/boot_id")); guestBoot == hostBoot {
		t.Errorf("the guest has the boot ID of the host: %s", guestBoot)
	}

	// The file systems of packaging/guest/sandpit.config. Stage 0 needs
	// ext4, overlay and virtiofs, and the guest has only cgroup v2.
	var have []string
	for line := range strings.Lines(d.Sh(t, sb.Name, "cat /proc/filesystems")) {
		if f := strings.Fields(line); len(f) > 0 {
			have = append(have, f[len(f)-1])
		}
	}
	for _, fs := range []string{"ext4", "overlay", "virtiofs", "cgroup2"} {
		if !slices.Contains(have, fs) {
			t.Errorf("the guest kernel has no %s file system: %v", fs, have)
		}
	}
	if r := d.Exec(t, sb.Name, "test", "-f", "/sys/fs/cgroup/cgroup.controllers"); r.Code != 0 {
		t.Errorf("the guest has no cgroup v2 file system at /sys/fs/cgroup: %s", r)
	}
}

// pinnedKernel returns KERNEL_VERSION from packaging/guest/VERSIONS, or ""
// when the test cannot read it.
func pinnedKernel() string {
	data, err := os.ReadFile(filepath.Join(packageDir(), "..", "..", "packaging", "guest", "VERSIONS"))
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(data)) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "KERNEL_VERSION="); ok {
			return v
		}
	}
	return ""
}

// TestMicroVMDiskLimit checks the disk limit of a microVM: the read-write
// disk has the size of the limit, a full disk gives ENOSPC in the guest,
// and the sandbox continues to run. The gVisor backend stops a sandbox
// above its limit instead (TestDiskLimitCountsHiddenFolders).
func TestMicroVMDiskLimit(t *testing.T) {
	requireBackend(t, backendLibkrun)
	d := Shared(t)
	sb := d.CreateShell(t, "", "--disk", "256MiB")

	img := filepath.Join(d.Paths.SandboxDataDir(sb.Id), "disk.img")
	fi, err := os.Stat(img)
	if err != nil {
		t.Fatalf("the read-write disk of the sandbox: %v", err)
	}
	if fi.Size() != microVMDiskLimit {
		t.Errorf("the read-write disk has %d bytes, want the disk limit %d", fi.Size(), microVMDiskLimit)
	}

	// Fill the disk. dd stops at ENOSPC.
	r := d.Exec(t, sb.Name, "sh", "-c", "dd if=/dev/zero of=/var/tmp/sandpit-fill bs=1M 2>&1")
	if r.Code == 0 || !strings.Contains(r.Stdout+r.Stderr, "No space left on device") {
		t.Fatalf("dd until the disk is full: want ENOSPC: %s", r)
	}
	if out := d.Sh(t, sb.Name, "df -k / 2>&1 || true"); out != "" {
		t.Logf("the root file system of the full sandbox:\n%s", out)
	}

	// The sandbox continues to run after the disk check interval of the
	// manager.
	deadline := time.Now().Add(diskCheckWait)
	for {
		got := d.Inspect(t, sb.Name)
		if got.State != api.SandboxStateRunning {
			msg := ""
			if got.Error != nil {
				msg = ": " + *got.Error
			}
			t.Fatalf("the sandbox with a full disk is %s%s, want running", got.State, msg)
		}
		if time.Now().After(deadline) {
			if got.DiskUsageBytes == nil {
				t.Errorf("the running sandbox has no disk_usage_bytes")
			} else {
				t.Logf("disk_usage_bytes %d with a full disk; the limit is %d", *got.DiskUsageBytes, microVMDiskLimit)
				// st_blocks also counts the blocks of the host file system
				// for the file, so the value can be a little more than the
				// limit.
				if *got.DiskUsageBytes > microVMDiskLimit+microVMDiskLimit/20 {
					t.Errorf("disk_usage_bytes %d is more than the disk limit %d", *got.DiskUsageBytes, microVMDiskLimit)
				}
			}
			break
		}
		time.Sleep(5 * time.Second)
	}

	// After the removal of the file, the guest can write again.
	if out := d.Sh(t, sb.Name, "rm -f /var/tmp/sandpit-fill && sync && echo ok > /var/tmp/sandpit-after && cat /var/tmp/sandpit-after"); out != "ok\n" {
		t.Errorf("a write after the removal of the file: %q", out)
	}
	if fi, err := os.Stat(img); err != nil || fi.Size() != microVMDiskLimit {
		t.Errorf("the read-write disk changed its size: %v, %v", fi, err)
	}
}

// TestMicroVMBaseDiskShared checks the base disk of a template: two
// sandboxes use one read-only disk, each sandbox has its own read-write
// disk, and the disk goes away with the template.
func TestMicroVMBaseDiskShared(t *testing.T) {
	requireBackend(t, backendLibkrun)
	// A daemon of its own: the test removes the template.
	d := NewDaemon(t)
	a := d.CreateShell(t, "")
	b := d.CreateShell(t, "")
	if a.Template.Digest == nil || b.Template.Digest == nil || *a.Template.Digest != *b.Template.Digest {
		t.Fatalf("the two sandboxes do not have the same template digest: %+v, %+v", a.Template, b.Template)
	}
	digest := *a.Template.Digest
	hexDigest, ok := strings.CutPrefix(digest, "sha256:")
	if !ok {
		t.Fatalf("the template digest %q is not a SHA-256 digest", digest)
	}
	disk := filepath.Join(d.Paths.TemplateDisksDir(), hexDigest+".ext4")

	// One base disk, mode 0444, for the two sandboxes.
	if got := baseDisks(t, d); !slices.Equal(got, []string{disk}) {
		t.Fatalf("the folder of the base disks has %v, want only %s", got, disk)
	}
	fi, err := os.Stat(disk)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o444 {
		t.Errorf("the base disk has the mode %v, want 0444", fi.Mode().Perm())
	}
	modTime := fi.ModTime()
	tpl := templateByDigest(t, d, digest)
	if tpl.BaseDiskBytes == nil || *tpl.BaseDiskBytes <= 0 {
		t.Errorf("template ls gives no base_disk_bytes for the template: %+v", tpl)
	} else {
		t.Logf("base_disk_bytes %d, apparent size %d", *tpl.BaseDiskBytes, fi.Size())
	}

	// Each helper opens the base disk read-only and its own read-write
	// disk.
	for _, sb := range []api.Sandbox{a, b} {
		c := vmmConfig(t, d, sb.Id)
		rw := filepath.Join(d.Paths.SandboxDataDir(sb.Id), "disk.img")
		want := []string{guestproto.DiskSerialBase + " " + realPath(t, disk) + " ro", guestproto.DiskSerialRW + " " + realPath(t, rw) + " rw"}
		var got []string
		for _, dk := range c.VM.Disks {
			mode := "rw"
			if dk.ReadOnly {
				mode = "ro"
			}
			got = append(got, dk.ID+" "+realPath(t, dk.Path)+" "+mode)
		}
		if !slices.Equal(got, want) {
			t.Errorf("the disks of sandbox %s are %q, want %q", sb.Name, got, want)
		}
		pid := helperPID(t, d, sb.Id)
		flags, open, err := openFlags(pid, realPath(t, disk))
		switch {
		case err != nil:
			t.Errorf("the open files of the helper %d of sandbox %s: %v", pid, sb.Name, err)
		case !open:
			t.Errorf("the helper %d of sandbox %s does not have the base disk open", pid, sb.Name)
		case flags&unix.O_ACCMODE != unix.O_RDONLY:
			t.Errorf("the helper %d of sandbox %s has the base disk open with the flags %#o, want read-only", pid, sb.Name, flags)
		}
	}

	// A file that one sandbox writes is on its own read-write disk only.
	d.Sh(t, a.Name, "echo a > /var/tmp/sandpit-base && sync")
	if r := d.Exec(t, b.Name, "test", "-e", "/var/tmp/sandpit-base"); r.Code == 0 {
		t.Errorf("sandbox %s sees a file that sandbox %s wrote", b.Name, a.Name)
	}
	if fi, err := os.Stat(disk); err != nil || !fi.ModTime().Equal(modTime) {
		t.Errorf("the base disk changed while the sandboxes ran: %v, %v", fi, err)
	}

	// A template that a sandbox uses stays.
	if r := d.Run(t, "template", "rm", tpl.Id); r.Code == 0 {
		t.Errorf("template rm of a template that two sandboxes use: %s", r)
	}
	if _, err := os.Stat(disk); err != nil {
		t.Fatalf("the base disk of a template in use: %v", err)
	}

	// After the removal of the sandboxes and of the template, the base
	// disk is gone.
	d.MustRun(t, "rm", "-f", a.Name, b.Name)
	Poll(t, 30*time.Second, "template rm after the removal of the sandboxes", func() error {
		if r := d.Run(t, "template", "rm", tpl.Id); r.Code != 0 {
			return errors.New(r.String())
		}
		return nil
	})
	Poll(t, 30*time.Second, "the base disk goes with the template", func() error {
		if left := baseDisks(t, d); len(left) > 0 {
			return fmt.Errorf("the folder of the base disks has %v", left)
		}
		return nil
	})
}

// TestMicroVMNoTSI checks that the TSI network of libkrun is off: the guest
// has one network card, eth0 on virtio-net, with the route to the gateway,
// and a connection from the guest goes to the gateway, which refuses it
// and records it.
func TestMicroVMNoTSI(t *testing.T) {
	requireBackend(t, backendLibkrun)
	d := Shared(t)
	sb := d.CreateShell(t, "")

	// With TSI, the guest would have no network card. Virtual interfaces
	// such as lo have no device in sysfs, so the script lists only the
	// network cards, with their drivers.
	t.Logf("the network interfaces of the guest: %s", strings.Fields(d.Sh(t, sb.Name, "ls /sys/class/net")))
	cards := d.Sh(t, sb.Name, `for n in /sys/class/net/*; do
		if [ -e "$n/device" ]; then echo "${n##*/} $(basename "$(readlink "$n/device/driver")")"; fi
	done`)
	if got := strings.TrimSpace(cards); got != "eth0 virtio_net" {
		t.Errorf("the network cards of the guest are %q, want only eth0 with the driver virtio_net", got)
	}
	if out := d.Sh(t, sb.Name, "ip addr show dev eth0"); !strings.Contains(out, "192.168.127.2/30") {
		t.Errorf("eth0 does not have the guest address 192.168.127.2/30:\n%s", out)
	}
	if out := d.Sh(t, sb.Name, "ip route"); !strings.Contains(out, "default via 192.168.127.1 dev eth0") {
		t.Errorf("the default route of the guest does not go to the gateway on eth0:\n%s", out)
	}

	// No rule allows 1.1.1.1. The gateway refuses the connection, and the
	// policy log has a record of it.
	if out := d.Raw(t, sb.Name, "1.1.1.1", "7777", "hello\n"); out != "" {
		t.Errorf("a connection to 1.1.1.1:7777 gave an answer: %q", out)
	}
	d.waitRecord(t, sb.Name, recordMatch{Host: "1.1.1.1", Decision: "deny", Port: 7777})
}

// TestMicroVMHelperJail checks the jail of a running libkrun helper:
// seccomp and no_new_privs are on, the helper has no capabilities (a root
// daemon: only those of virtio-fs), and it is in a network namespace of its
// own with only the loopback interface.
func TestMicroVMHelperJail(t *testing.T) {
	requireBackend(t, backendLibkrun)
	d := Shared(t)
	// The workspace is a read-write share, so the jail has a share rule.
	sb := d.CreateShell(t, NewWorkspace(t))
	pid := helperPID(t, d, sb.Id)

	fields := procStatus(t, pid)
	if fields["Seccomp"] != "2" || fields["NoNewPrivs"] != "1" {
		t.Errorf("helper %d: Seccomp %q, NoNewPrivs %q, want 2 and 1", pid, fields["Seccomp"], fields["NoNewPrivs"])
	}
	var allowed uint64
	if IsRoot() {
		allowed = krunRootCaps
	}
	sets := []string{"CapEff", "CapPrm", "CapInh", "CapAmb"}
	if IsRoot() {
		// A rootless helper cannot change its bounding set. The bounding
		// set matters only for execve, which seccomp refuses.
		sets = append(sets, "CapBnd")
	}
	for _, k := range sets {
		v, err := strconv.ParseUint(fields[k], 16, 64)
		if err != nil || v&^allowed != 0 {
			t.Errorf("helper %d: %s = %q, want no capability but %#x", pid, k, fields[k], allowed)
		}
	}

	// The namespaces of the helper. A rootless helper also has a user
	// namespace of its own.
	nsOf := func(p, ns string) string {
		l, err := os.Readlink("/proc/" + p + "/ns/" + ns)
		if err != nil {
			t.Errorf("the %s namespace of process %s: %v", ns, p, err)
		}
		return l
	}
	hp := strconv.Itoa(pid)
	if h, self := nsOf(hp, "net"), nsOf("self", "net"); h == "" || h == self {
		t.Errorf("the helper %d is in the network namespace of the test (%s)", pid, h)
	}
	if h, self := nsOf(hp, "user"), nsOf("self", "user"); !IsRoot() && (h == "" || h == self) {
		t.Errorf("the rootless helper %d is in the user namespace of the test (%s)", pid, h)
	}
	if got := netDevices(readFile(t, "/proc/"+hp+"/net/dev")); !slices.Equal(got, []string{"lo"}) {
		t.Errorf("the network namespace of the helper %d has the interfaces %v, want only lo", pid, got)
	}

	if limited := strList(d.Inspect(t, sb.Name).Limited); slices.Contains(limited, "helper-jail") {
		t.Logf("the kernel of the host has no Landlock, so only seccomp restricts the helper (limited: %v)", limited)
	}
}

// TestMicroVMDaemonRestart checks that a microVM continues to run without
// the daemon, that a new daemon takes control of it without a new boot,
// and that a stop and a start boot a new VM on the same read-write disk.
func TestMicroVMDaemonRestart(t *testing.T) {
	requireBackend(t, backendLibkrun)
	d := NewDaemon(t)
	sb := d.CreateShell(t, "")
	bootID := func() string {
		t.Helper()
		return strings.TrimSpace(d.Sh(t, sb.Name, "cat /proc/sys/kernel/random/boot_id"))
	}
	boot := bootID()
	pid := helperPID(t, d, sb.Id)
	d.Sh(t, sb.Name, "echo disk > /var/tmp/sandpit-marker && sync")

	// A crash of the daemon does not stop the VM.
	d.Kill(t)
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the helper %d ended with the daemon: %v", pid, err)
	}
	d.Start(t)
	got := d.WaitState(t, sb.Name, api.SandboxStateRunning, stateTimeout)
	if got.Backend != backendLibkrun {
		t.Errorf("the sandbox has the backend %q after the restart", got.Backend)
	}
	if now := helperPID(t, d, sb.Id); now != pid {
		t.Errorf("the helper is %d after the restart, was %d", now, pid)
	}
	if now := bootID(); now != boot {
		t.Errorf("the VM booted again during the restart of the daemon: boot ID %s, was %s", now, boot)
	}
	if s := got.AgentSession; s == nil || !s.Running {
		t.Errorf("the agent session does not run after the restart: %+v", s)
	}

	// The new daemon controls the VM: a stop powers it off.
	d.MustRun(t, "stop", "-t", "10", sb.Name)
	d.WaitState(t, sb.Name, api.SandboxStateStopped, stateTimeout)
	if left := waitNoProcesses(d.Paths.SandboxRuntimeDir(sb.Id)+"/", processTimeout); len(left) > 0 {
		t.Fatalf("processes are left after a stop:\n%s", formatProcs(left))
	}
	// A start boots a new VM. The files on the read-write disk stay, so
	// the guest did not make a new file system.
	d.MustRun(t, "start", sb.Name)
	d.WaitState(t, sb.Name, api.SandboxStateRunning, stateTimeout)
	if now := bootID(); now == boot {
		t.Errorf("a start after a stop did not boot a new VM: boot ID %s", now)
	}
	if out := d.Sh(t, sb.Name, "cat /var/tmp/sandpit-marker"); out != "disk\n" {
		t.Errorf("the file on the read-write disk after a stop and a start: %q", out)
	}
}

// TestMicroVMFreePageReporting logs how much guest memory goes back to the
// host after the guest frees it. libkrun gives the guest a virtio balloon
// with free page reporting, and the guest kernel has PAGE_REPORTING. The
// result depends on the host, so the test only logs it.
func TestMicroVMFreePageReporting(t *testing.T) {
	requireBackend(t, backendLibkrun)
	d := Shared(t)
	sb := d.CreateShell(t, "", "--memory", "1GiB")
	pid := helperPID(t, d, sb.Id)

	r := d.Exec(t, sb.Name, "sh", "-c", "ls /sys/bus/virtio/drivers/virtio_balloon/ 2>&1; cat /sys/module/page_reporting/parameters/page_reporting_order 2>&1")
	t.Logf("the virtio balloon driver and the page reporting order of the guest:\n%s", r.Stdout+r.Stderr)

	rss := func(what string) int64 {
		t.Helper()
		n, err := rssBytes(pid)
		if err != nil {
			t.Fatalf("the memory of the helper %d: %v", pid, err)
		}
		reported := "none"
		if m := d.Inspect(t, sb.Name).MemoryUsageBytes; m != nil {
			reported = strconv.FormatInt(*m, 10)
		}
		t.Logf("%s: VmRSS of the helper %d bytes; memory_usage_bytes %s", what, n, reported)
		return n
	}
	rss("idle")
	// 384 MiB in /dev/shm, a tmpfs in the memory of the guest.
	d.Sh(t, sb.Name, "dd if=/dev/zero of=/dev/shm/sandpit-fpr bs=1M count=384 2>/dev/null")
	full := rss("with 384 MiB in /dev/shm")
	d.Sh(t, sb.Name, "rm /dev/shm/sandpit-fpr")
	start := time.Now()
	var last int64
	err := PollErr(freePageTimeout, func() error {
		n, err := rssBytes(pid)
		if err != nil {
			return err
		}
		last = n
		if n > full-192<<20 {
			return fmt.Errorf("VmRSS %d bytes", n)
		}
		return nil
	})
	if err != nil {
		t.Logf("the memory of the helper did not go down by 192 MiB in %v (%v); free page reporting does not work on this host, or it is slow", freePageTimeout, err)
	} else {
		t.Logf("free page reporting gave back %d bytes in %v", full-last, time.Since(start).Round(100*time.Millisecond))
	}
	rss("at the end")
}
