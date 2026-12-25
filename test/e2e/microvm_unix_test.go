//go:build e2e && unix

package e2e

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests in this file are for the microVM backends of Linux and macOS:
// libkrun and vz. They do not read the files of the helper process. The
// tests that do are in microvm_test.go, for Linux only.

const (
	// microVMDiskLimit is the disk limit of TestMicroVMDiskLimit. The
	// read-write disk of the sandbox has this size.
	microVMDiskLimit = 256 << 20
	// diskCheckWait is longer than the interval of the disk check of the
	// manager (30 seconds). A gVisor sandbox above its limit stops in that
	// time. A microVM sandbox has no disk check, and continues to run.
	diskCheckWait = 40 * time.Second
)

// TestMicroVMOwnKernel checks that the sandbox runs on its own guest
// kernel: the kernel release and the boot ID differ from a Linux host, and
// the kernel has the file systems of the Sandpit kernel configuration.
func TestMicroVMOwnKernel(t *testing.T) {
	requireBackend(t, backendLibkrun, backendVZ)
	d := Shared(t)
	sb := d.CreateShell(t, "")

	var host, hostBoot string
	if runtime.GOOS == "linux" {
		host = strings.TrimSpace(readFile(t, "/proc/sys/kernel/osrelease"))
		hostBoot = strings.TrimSpace(readFile(t, "/proc/sys/kernel/random/boot_id"))
	}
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
	if guestBoot := strings.TrimSpace(d.Sh(t, sb.Name, "cat /proc/sys/kernel/random/boot_id")); guestBoot == "" || guestBoot == hostBoot {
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
	requireBackend(t, backendLibkrun, backendVZ)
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
