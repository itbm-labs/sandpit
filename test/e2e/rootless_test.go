//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The tests in this file check the behaviour that differs between a daemon
// with root and a rootless daemon. They run in both modes. They check the
// gVisor backend only (see requireBackend).

// removeTree removes dir. Rootless, files that guest root made belong to
// subordinate IDs of the user, and the user cannot remove them. When the
// daemon could not remove a sandbox (after a failure), its disk stays with
// such files. Then removeTree removes dir again in a new user namespace in
// which the user is root and its subordinate IDs are mapped, as the daemon
// does. This needs unshare of util-linux 2.38 or later.
func removeTree(dir string) error {
	err := os.RemoveAll(dir)
	if err == nil || suite.root {
		return err
	}
	plan, perr := userns.NewPlan()
	if perr != nil {
		return errors.Join(err, perr)
	}
	ids := func(r userns.Range) string { return fmt.Sprintf("1:%d:%d", r.Start, r.Count) }
	ctx, cancel := context.WithTimeout(context.Background(), processTimeout)
	defer cancel()
	out, uerr := exec.CommandContext(ctx, "unshare", "--map-root-user",
		"--map-users="+ids(plan.SubUID), "--map-groups="+ids(plan.SubGID), "rm", "-rf", "--", dir).CombinedOutput()
	if uerr != nil {
		return errors.Join(err, fmt.Errorf("remove it in a user namespace: %w: %s", uerr, bytes.TrimSpace(out)))
	}
	return nil
}

// featureResourceLimits is the limited feature of a sandbox whose CPU,
// memory and process limits runsc does not apply.
const featureResourceLimits = "resource-limits"

// gvisorBackend returns the gVisor backend in the system information of
// the daemon.
func gvisorBackend(t testing.TB, d *Daemon) api.BackendInfo {
	t.Helper()
	info, err := d.Client().SystemInfo(Context(t))
	if err != nil {
		t.Fatalf("system info: %v", err)
	}
	for _, b := range info.Backends {
		if b.Name == "gvisor" {
			return b
		}
	}
	t.Fatalf("the daemon has no gvisor backend: %+v", info.Backends)
	return api.BackendInfo{}
}

// backendDetail returns a detail of the backend check, or "".
func backendDetail(b api.BackendInfo, key string) string {
	if b.Details == nil {
		return ""
	}
	return (*b.Details)[key]
}

// strList returns the items of an optional list.
func strList(p *[]string) []string {
	if p == nil {
		return nil
	}
	return *p
}

// subStart returns the first ID of a "start:count" detail.
func subStart(t testing.TB, v string) int {
	t.Helper()
	start, _, ok := strings.Cut(v, ":")
	n, err := strconv.Atoi(start)
	if !ok || err != nil {
		t.Fatalf("bad subordinate ID range %q", v)
	}
	return n
}

// TestResourceLimitsReported checks that Sandpit tells the user when runsc
// does not apply the CPU, memory and process limits. A rootless daemon
// cannot apply them, so doctor, create and inspect must tell. When the
// daemon applies them, the test checks the memory limit in the guest.
func TestResourceLimitsReported(t *testing.T) {
	requireBackend(t, backendGVisor)
	d := Shared(t)
	b := gvisorBackend(t, d)
	limits := backendDetail(b, "resource_limits")
	enforced := strings.HasPrefix(limits, "enforced")
	if !enforced && !strings.HasPrefix(limits, "not enforced") {
		t.Fatalf("the backend detail resource_limits is %q, want enforced or not enforced", limits)
	}
	// Rootless, only a systemd user scope can apply the limits.
	if !IsRoot() && enforced && !strings.Contains(limits, "systemd user scope") {
		t.Errorf("a rootless daemon says that runsc applies the resource limits: %q", limits)
	}
	if got := slices.Contains(strList(b.Limited), featureResourceLimits); got == enforced {
		t.Errorf("resource_limits is %q, but the limited features of the backend are %v", limits, strList(b.Limited))
	}

	r := d.MustRun(t, "doctor")
	line := regexp.MustCompile(`(?m)^warn\s+resource limits\s+not enforced on the gvisor backend`)
	if line.MatchString(r.Stdout) == enforced {
		t.Errorf("resource_limits is %q, but the doctor output does not agree:\n%s", limits, r.Stdout)
	}

	// The CLI shows the warning one time for each user. Delete its record, so
	// that this create is the first one.
	if err := os.Remove(d.Paths.CLIShownFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	name := UniqueName("limits")
	r = d.Run(t, "create", "shell", "--mode", "mountless", "--template", Template(), "--name", name,
		"--cpus", "1", "--memory", "256MiB")
	if r.Code != 0 {
		t.Fatalf("create: %s", r)
	}
	d.CleanupSandbox(t, name)
	warned := regexp.MustCompile(`(?m)^Warning: these features work only partly on the gvisor backend: .*\b` + featureResourceLimits + `\b`)
	if warned.MatchString(r.Stderr) == enforced {
		t.Errorf("resource_limits is %q, but the create warning does not agree: %s", limits, r)
	}

	sb := d.Inspect(t, name)
	if got := slices.Contains(strList(sb.Limited), featureResourceLimits); got == enforced {
		t.Errorf("resource_limits is %q, but the limited features of the sandbox are %v", limits, strList(sb.Limited))
	}
	// The sandbox keeps the limits that the user gave.
	if sb.Resources.Cpus == nil || *sb.Resources.Cpus != 1 || sb.Resources.MemoryBytes == nil || *sb.Resources.MemoryBytes != 256<<20 {
		t.Errorf("resources %+v, want 1 CPU and 256 MiB", sb.Resources)
	}
	out := d.MustRun(t, "inspect", name).Stdout
	row := regexp.MustCompile(`(?m)^Limited:\s+.*\b` + featureResourceLimits + `\b`)
	if row.MatchString(out) == enforced {
		t.Errorf("resource_limits is %q, but the Limited row of inspect does not agree:\n%s", limits, out)
	}
	// When the daemon says that the limits apply: with root, the guest has
	// the memory limit as its total memory. Rootless, each process of the
	// sandbox is in a systemd scope with the limits.
	switch {
	case enforced && IsRoot():
		if mem := d.Sh(t, name, "grep MemTotal /proc/meminfo"); !regexp.MustCompile(`^MemTotal:\s+262144 kB\n$`).MatchString(mem) {
			t.Errorf("the guest has %q with a memory limit of 256 MiB", mem)
		}
	case enforced:
		procs := processesWith(d.Paths.SandboxRuntimeDir(sb.Id))
		if len(procs) == 0 {
			t.Fatal("no process of the sandbox")
		}
		for _, p := range procs {
			data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", p.pid))
			if err != nil {
				continue // The process ended.
			}
			cg := strings.TrimSpace(strings.TrimPrefix(string(data), "0::"))
			if !strings.Contains(cg, "/sandpit-"+sb.Id+"-") {
				t.Errorf("process %d (%s) is in the cgroup %s, not in the scope of the sandbox", p.pid, p.cmdline, cg)
				continue
			}
			if mem, _ := os.ReadFile(filepath.Join("/sys/fs/cgroup", cg, "memory.max")); strings.TrimSpace(string(mem)) != "268435456" {
				t.Errorf("the scope %s has memory.max %q, want 268435456", cg, mem)
			}
		}
	}
}

// TestGuestRootFilesOnHost checks the host owner of a workspace file that
// guest root makes. With root, it is root. Rootless, guest root is the
// first subordinate ID of the user.
func TestGuestRootFilesOnHost(t *testing.T) {
	requireBackend(t, backendGVisor)
	d := Shared(t)
	wantUID, wantGID := 0, 0
	if !IsRoot() {
		b := gvisorBackend(t, d)
		wantUID, wantGID = subStart(t, backendDetail(b, "subuid")), subStart(t, backendDetail(b, "subgid"))
	}
	ws := NewWorkspace(t)
	sb := d.CreateShell(t, ws)
	r := d.Run(t, "exec", "--user", "root", sb.Name, "--", "sh", "-c", "id -u && echo root > "+ws+"/by-root")
	if r.Code != 0 || r.Stdout != "0\n" {
		t.Fatalf("write a file as guest root: %s", r)
	}
	if uid, gid := fileOwner(t, filepath.Join(ws, "by-root")); uid != wantUID || gid != wantGID {
		t.Errorf("a file of guest root belongs to %d:%d on the host, want %d:%d", uid, gid, wantUID, wantGID)
	}
	if got := readFile(t, filepath.Join(ws, "by-root")); got != "root\n" {
		t.Errorf("host read %q", got)
	}
	// The agent sees the file of root as a file of root.
	if out := d.Sh(t, sb.Name, "stat -c %u:%g "+ws+"/by-root"); out != "0:0\n" {
		t.Errorf("the guest sees the owner %q, want 0:0", out)
	}

	// The cleanup of the tests can remove a folder of guest root. Rootless,
	// this needs unshare, which AppArmor can block for the test binaries.
	if !suite.root {
		if err := exec.Command("unshare", "--map-root-user", "true").Run(); err != nil {
			t.Logf("unshare cannot make a user namespace (%v), so the test does not check removeTree", err)
			return
		}
	}
	dir := filepath.Join(ws, "root-dir")
	r = d.Run(t, "exec", "--user", "root", sb.Name, "--", "sh", "-c", "mkdir -m 0700 "+dir+" && echo x > "+dir+"/f")
	if r.Code != 0 {
		t.Fatalf("make a folder as guest root: %s", r)
	}
	if err := removeTree(dir); err != nil {
		t.Errorf("remove a folder of guest root: %v", err)
	}
	if err := mustNotExist(dir); err != nil {
		t.Error(err)
	}
}

// TestDiskLimitCountsHiddenFolders checks that the disk limit counts the
// files in folders that the daemon cannot read: a folder of the agent with
// mode 0, and a folder of guest root with mode 0700. A rootless daemon
// cannot read these folders itself. The daemon stops a running sandbox
// whose disk uses more than its limit. The sandbox then starts with a
// margin, so that the user can delete the files, and sandpit rm removes the
// disk.
func TestDiskLimitCountsHiddenFolders(t *testing.T) {
	requireBackend(t, backendGVisor)
	d := Shared(t)
	sb := d.CreateShell(t, "", "--disk", "64MiB")
	// Each folder holds 40 MiB, so the limit sees the disk as too large
	// only when it counts both folders.
	const (
		size  = 40 << 20
		limit = 64 << 20
	)
	d.Sh(t, sb.Name, fmt.Sprintf("mkdir hidden && head -c %d /dev/urandom > hidden/data && chmod 0 hidden", size))
	r := d.Run(t, "exec", "--user", "root", sb.Name, "--", "sh", "-c",
		fmt.Sprintf("mkdir -m 0700 /root/hidden && head -c %d /dev/urandom > /root/hidden/data", size))
	if r.Code != 0 {
		// The daemon can stop the sandbox at its limit during the write.
		if got := d.Inspect(t, sb.Name); got.Error == nil || !strings.Contains(*got.Error, "more than its limit") {
			t.Fatalf("write a file as guest root: %s", r)
		}
	}

	// The disk check of the daemon stops the sandbox. It checks every 30
	// seconds.
	Poll(t, 2*time.Minute, "the daemon stops the sandbox above its disk limit", func() error {
		got, err := d.get(sb.Name)
		if err != nil {
			return err
		}
		if got.State != api.SandboxStateStopped || got.Error == nil || !strings.Contains(*got.Error, "more than its limit of 64 MiB") {
			return fmt.Errorf("state %s, error %v", got.State, got.Error)
		}
		return nil
	})
	got := d.Inspect(t, sb.Name)
	if got.StopReason == nil || *got.StopReason != "disk-limit" {
		t.Errorf("the stop reason is %v, want disk-limit", got.StopReason)
	}
	if got.DiskUsageBytes == nil || *got.DiskUsageBytes <= limit {
		t.Errorf("the disk usage is %v bytes, want more than %d", got.DiskUsageBytes, limit)
	}

	// The user can start the sandbox again and rescue the work.
	r = d.MustRun(t, "start", sb.Name)
	if !strings.Contains(r.Stderr, "uses more than its limit of 64 MiB") {
		t.Errorf("a start above the disk limit has no warning: %s", r)
	}
	got = d.Inspect(t, sb.Name)
	if got.State != api.SandboxStateRunning || got.DiskStopBytes == nil || *got.DiskStopBytes <= *got.DiskUsageBytes {
		t.Errorf("after the start: state %s, disk stop %v", got.State, got.DiskStopBytes)
	}
	r = d.Run(t, "exec", "--user", "root", sb.Name, "--", "sh", "-c", "wc -c < /root/hidden/data && rm -r /root/hidden")
	if r.Code != 0 {
		t.Errorf("rescue the files of a sandbox above its limit: %s", r)
	}
	Poll(t, 2*time.Minute, "the disk limit applies again", func() error {
		got, err := d.get(sb.Name)
		if err != nil {
			return err
		}
		if got.State != api.SandboxStateRunning || got.DiskStopBytes != nil {
			return fmt.Errorf("state %s, disk stop %v", got.State, got.DiskStopBytes)
		}
		return nil
	})
	d.MustRun(t, "stop", sb.Name)

	// rm removes the disk, also the folders that the host user cannot read.
	d.MustRun(t, "rm", sb.Name)
	Poll(t, 30*time.Second, "the folders of the sandbox are removed", func() error {
		return errors.Join(mustNotExist(d.Paths.SandboxDataDir(sb.Id)), mustNotExist(d.Paths.SandboxRuntimeDir(sb.Id)))
	})
}
