//go:build e2e

package e2e

import (
	"context"
	"fmt"
	goruntime "runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of the confinement of a kit workload: resources@1,
// privileged@1, guest-pid@1 and fuse@1.

// Capability numbers of Linux.
const (
	capSysModule = 16
	capSysRawio  = 17
	capSysAdmin  = 21
)

// dockerCaps is the bounding set that Docker gives a container. The
// bounding set of a kit workload has no capability outside it.
const dockerCaps uint64 = 0xa80425fb

// confineScript writes the lines of the confinement of the process that
// runs it: the CapBnd and Seccomp lines of /proc/self/status, the command
// line of PID 1, and whether /dev/fuse is there.
const confineScript = `grep -E '^(CapBnd|Seccomp):' /proc/self/status
echo "pid1: $(tr '\0' ' ' < /proc/1/cmdline)"
if [ -c /dev/fuse ]; then echo "fuse: yes"; else echo "fuse: no"; fi
`

// confineStatus is the confinement of a process in a sandbox.
type confineStatus struct {
	capBnd  uint64
	seccomp string
	pid1    string
	fuse    bool
	// status are the CapBnd and Seccomp lines.
	status string
}

// has tells that the bounding set has the capability n.
func (s confineStatus) has(n int) bool { return s.capBnd&(1<<n) != 0 }

// parseConfine parses the output of confineScript.
func parseConfine(t *testing.T, out string) confineStatus {
	t.Helper()
	var s confineStatus
	seen := 0
	for line := range strings.Lines(out) {
		key, val, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		switch key {
		case "CapBnd":
			n, err := strconv.ParseUint(val, 16, 64)
			if err != nil {
				t.Fatalf("CapBnd %q: %v", val, err)
			}
			s.capBnd = n
			s.status += line
			seen++
		case "Seccomp":
			s.seccomp = val
			s.status += line
			seen++
		case "pid1":
			s.pid1 = val
		case "fuse":
			s.fuse = val == "yes"
		}
	}
	if seen != 2 {
		t.Fatalf("the confinement output has no CapBnd or no Seccomp line:\n%s", out)
	}
	return s
}

// TestKitConfine checks the confinement of a kit workload: the bounding
// set of capabilities, the seccomp filter, the PID namespace and the
// devices, for an exec and for a startup hook. It also checks that
// resources@1 sets the resources of the sandbox.
func TestKitConfine(t *testing.T) {
	d := NewDaemon(t)
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()
	c := d.Client()

	// The startup hook writes its confinement to a file.
	hook := lifecycleRequest(t, spec.Lifecycle{Startup: []spec.StartupHook{{
		Command: spec.CommandLine{"/bin/sh", "-c", "grep -E '^(CapBnd|Seccomp):' /proc/self/status > /var/tmp/hook.status"},
	}}})
	tests := []struct {
		name  string
		caps  []spec.Capability
		grant bool
		check func(t *testing.T, s confineStatus)
	}{
		{"default", nil, false, func(t *testing.T, s confineStatus) {
			if s.capBnd&^dockerCaps != 0 || s.has(capSysAdmin) {
				t.Errorf("CapBnd %016x has capabilities outside %016x", s.capBnd, dockerCaps)
			}
			if s.seccomp != "2" {
				t.Errorf("Seccomp %q, want 2", s.seccomp)
			}
			if !strings.HasPrefix(s.pid1, "sandpit-confine") {
				t.Errorf("PID 1 is %q, want the holder of a new PID namespace", s.pid1)
			}
			if s.fuse {
				t.Error("/dev/fuse is there without fuse@1")
			}
		}},
		{"privileged", []spec.Capability{e2eCap(t, "privileged@1", false)}, true, func(t *testing.T, s confineStatus) {
			for _, n := range []int{capSysAdmin, capSysModule, capSysRawio} {
				if !s.has(n) {
					t.Errorf("CapBnd %016x has no capability %d", s.capBnd, n)
				}
			}
			if s.seccomp != "0" {
				t.Errorf("Seccomp %q, want 0", s.seccomp)
			}
		}},
		{"guest PID and FUSE", []spec.Capability{e2eCap(t, "guest-pid@1", false), e2eCap(t, "fuse@1", false)}, true, func(t *testing.T, s confineStatus) {
			if !s.has(capSysAdmin) || s.has(capSysModule) {
				t.Errorf("CapBnd %016x; want CAP_SYS_ADMIN and no CAP_SYS_MODULE", s.capBnd)
			}
			if s.seccomp != "2" {
				t.Errorf("Seccomp %q, want 2", s.seccomp)
			}
			if s.pid1 == "" || strings.HasPrefix(s.pid1, "sandpit-confine") {
				t.Errorf("PID 1 is %q, want the init of the guest", s.pid1)
			}
			if !s.fuse {
				t.Error("/dev/fuse is not there with fuse@1")
			}
		}},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k := e2eKit{version: fmt.Sprintf("1.0.%d", i), caps: append([]spec.Capability{hook}, tt.caps...)}
			refs := []api.KitRefArgs{{Ref: newRuntimeKit(t, d, k, nil, nil)}}
			if tt.grant {
				if _, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
					t.Fatalf("PutKitGrant: %v", err)
				}
			}
			name := UniqueName("kitconf")
			if err := createKitSandbox(ctx, t, d, name, "", true, refs...); err != nil {
				t.Fatalf("create: %v", err)
			}
			d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)

			s := parseConfine(t, d.Sh(t, name, confineScript))
			t.Logf("CapBnd %016x, Seccomp %s, PID 1 %q, FUSE %v", s.capBnd, s.seccomp, s.pid1, s.fuse)
			tt.check(t, s)
			// The startup hook had the same confinement as the exec.
			if got := d.Sh(t, name, "cat /var/tmp/hook.status"); got != s.status {
				t.Errorf("the startup hook had\n%s\nthe exec has\n%s", got, s.status)
			}
			// A restart confines the workload again.
			d.MustRun(t, "stop", name)
			d.MustRun(t, "start", name)
			d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
			if again := parseConfine(t, d.Sh(t, name, confineScript)); again != s {
				t.Errorf("after a restart %+v, want %+v", again, s)
			}
		})
	}

	t.Run("resources", func(t *testing.T) {
		resources := func(r spec.Resources) spec.Capability {
			cp, err := spec.CapabilityWithConfig(e2eCap(t, "resources@1", false), r)
			if err != nil {
				t.Fatal(err)
			}
			return *cp
		}
		ref := newRuntimeKit(t, d, e2eKit{version: "2.0.0", caps: []spec.Capability{resources(spec.Resources{CPU: 1, Memory: "320m"})}}, nil, nil)
		name := UniqueName("kitres")
		if err := createKitSandbox(ctx, t, d, name, "", false, api.KitRefArgs{Ref: ref}); err != nil {
			t.Fatalf("create: %v", err)
		}
		sb := d.Inspect(t, name)
		if zeroIfNil(sb.Resources.Cpus) != 1 || zeroIfNil(sb.Resources.MemoryBytes) != 320<<20 {
			t.Errorf("resources: %d CPUs, %d bytes of memory; want 1 and %d", zeroIfNil(sb.Resources.Cpus), zeroIfNil(sb.Resources.MemoryBytes), 320<<20)
		}

		// A required request that the host cannot meet stops the create.
		many := newRuntimeKit(t, d, e2eKit{version: "2.0.1", caps: []spec.Capability{resources(spec.Resources{CPU: float64(goruntime.NumCPU() + 1)})}}, nil, nil)
		err := createKitSandbox(ctx, t, d, UniqueName("kitmany"), "", false, api.KitRefArgs{Ref: many})
		e := wantClientErr(t, err, client.CodeUnavailable, client.ReasonKitCapabilityUnsupported)
		if !strings.Contains(e.Message, "CPUs") {
			t.Errorf("message %q", e.Message)
		}
	})
}
