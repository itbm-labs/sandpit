//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestHelperJailed checks the jail of a running helper: it has no
// capabilities but CAP_KILL, and seccomp and no_new_privs are on. The jail
// of a microVM helper is different, so the test is for gVisor only.
func TestHelperJailed(t *testing.T) {
	requireBackend(t, backendGVisor)
	d := Shared(t)
	sb := d.CreateShell(t, "")
	data, err := os.ReadFile(filepath.Join(d.Paths.SandboxRuntimeDir(sb.Id), "helper.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid := strings.TrimSpace(string(data))
	status := readFile(t, "/proc/"+pid+"/status")
	fields := map[string]string{}
	for _, line := range strings.Split(status, "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			fields[k] = strings.TrimSpace(v)
		}
	}
	if fields["Seccomp"] != "2" || fields["NoNewPrivs"] != "1" {
		t.Errorf("helper %s: Seccomp %q, NoNewPrivs %q, want 2 and 1", pid, fields["Seccomp"], fields["NoNewPrivs"])
	}
	const capKill = 1 << 5
	for _, k := range []string{"CapEff", "CapPrm", "CapInh", "CapAmb"} {
		v, err := strconv.ParseUint(fields[k], 16, 64)
		if err != nil || v&^capKill != 0 {
			t.Errorf("helper %s: %s = %q, want no capability but CAP_KILL", pid, k, fields[k])
		}
	}
	if IsRoot() {
		if v, err := strconv.ParseUint(fields["CapBnd"], 16, 64); err != nil || v&^capKill != 0 {
			t.Errorf("helper %s: CapBnd = %q, want no capability but CAP_KILL", pid, fields["CapBnd"])
		}
	}
}

// TestRootModeLimits checks, as root, that the sandbox shows file-ownership
// as a limited feature, and that the removal of a sandbox whose helper was
// killed leaves no cgroup of runsc. It is for gVisor only.
func TestRootModeLimits(t *testing.T) {
	requireBackend(t, backendGVisor)
	if !IsRoot() {
		t.Skip("needs a daemon that runs as root")
	}
	d := Shared(t)
	if b := gvisorBackend(t, d); !slices.Contains(strList(b.Limited), "file-ownership") {
		t.Errorf("the limited features of the backend are %v, want file-ownership", strList(b.Limited))
	}
	sb := d.CreateShell(t, "")
	if got := strList(d.Inspect(t, sb.Name).Limited); !slices.Contains(got, "file-ownership") {
		t.Errorf("the limited features of the sandbox are %v, want file-ownership", got)
	}
	if !strings.HasPrefix(backendDetail(gvisorBackend(t, d), "resource_limits"), "enforced") {
		t.Skip("runsc applies no cgroups on this host")
	}
	cgroups := func() []string {
		var out []string
		for _, pattern := range []string{"/sys/fs/cgroup/sandpit/" + sb.Id, "/sys/fs/cgroup/*/sandpit/" + sb.Id} {
			m, _ := filepath.Glob(pattern)
			out = append(out, m...)
		}
		return out
	}
	if len(cgroups()) == 0 {
		t.Fatalf("a running sandbox has no cgroup /sandpit/%s", sb.Id)
	}
	// Kill the helper: runsc then cannot remove its cgroups.
	data, err := os.ReadFile(filepath.Join(d.Paths.SandboxRuntimeDir(sb.Id), "helper.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if left := waitNoProcesses(d.Paths.SandboxRuntimeDir(sb.Id)+"/", processTimeout); len(left) > 0 {
		t.Fatalf("processes of the killed sandbox are left:\n%s", formatProcs(left))
	}
	if len(cgroups()) == 0 {
		t.Log("runsc removed its cgroups after the kill")
	}
	if r := d.Run(t, "rm", "-f", sb.Name); r.Code != 0 {
		t.Fatalf("rm after a kill: %s", r)
	}
	Poll(t, 10*time.Second, "the cgroups of a killed sandbox go", func() error {
		if left := cgroups(); len(left) > 0 {
			return &os.PathError{Op: "cgroup left", Path: strings.Join(left, " "), Err: syscall.EEXIST}
		}
		return nil
	})
}
