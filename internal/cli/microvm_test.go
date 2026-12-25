package cli

import (
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestInspectMemory checks the Memory row of inspect: shown when the
// daemon gives memory_usage_bytes, absent otherwise.
func TestInspectMemory(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("w")
	mem := int64(300 << 20)
	h.srv.AddSandbox(api.Sandbox{Name: "mem", Agent: "claude", Workspace: &ws, Mode: api.Direct, State: api.SandboxStateRunning, MemoryUsageBytes: &mem})
	h.srv.AddSandbox(api.Sandbox{Name: "nomem", Agent: "claude", Workspace: &ws, Mode: api.Direct, State: api.SandboxStateStopped})
	h.mustRun(0, "inspect", "mem")
	if !strings.Contains(h.out(), "Memory:") || !strings.Contains(h.out(), "300.0 MiB in use") {
		t.Errorf("inspect has no memory row:\n%s", h.out())
	}
	if strings.Contains(h.out(), "Memory stops:") {
		t.Errorf("inspect tells about killed processes:\n%s", h.out())
	}
	h.srv.AddSandbox(api.Sandbox{Name: "killed", Agent: "claude", Workspace: &ws, Mode: api.Direct, State: api.SandboxStateRunning,
		MemoryKill: &api.MemoryKill{Reason: "memory-limit", Count: 2, At: time.Now().Add(-3 * time.Minute)}})
	h.mustRun(0, "inspect", "killed")
	if !strings.Contains(h.out(), "the kernel of the host stopped 2 processes because of the memory limit, the last one 3 minutes ago") {
		t.Errorf("inspect does not tell about killed processes:\n%s", h.out())
	}
	h.mustRun(0, "inspect", "nomem")
	if strings.Contains(h.out(), "Memory:") {
		t.Errorf("inspect has a memory row with no value:\n%s", h.out())
	}
}

// TestDoctorLibkrun checks the doctor lines of the libkrun backend and of
// /dev/kvm.
func TestDoctorLibkrun(t *testing.T) {
	h := newHarness(t)
	host := newFakeHost(t)
	h.probes = host.probes(t)
	microvm, gvisor := api.BackendInfoKindMicrovm, api.BackendInfoKindGvisor
	reason := "/dev/kvm does not exist, so this host cannot run microVMs"

	// Not the default backend: an info line with a hint, and no failure.
	h.srv.Lock()
	h.srv.Info.DefaultBackend = "gvisor"
	h.srv.Info.Backends = []api.BackendInfo{
		{Name: "gvisor", Kind: &gvisor, Available: true},
		{Name: "libkrun", Kind: &microvm, Reason: &reason},
	}
	h.srv.Unlock()
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"info  backend libkrun  not available: " + reason,
		"Hint: The backend auto selects this microVM backend when it works.",
		"info  /dev/kvm         present and usable. The libkrun backend uses it.",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}
	if strings.Contains(strings.ToLower(h.out()), "phase") {
		t.Errorf("the doctor output names a phase:\n%s", h.out())
	}

	// The default backend fails.
	h.srv.Lock()
	h.srv.Info.DefaultBackend = "libkrun"
	h.srv.Unlock()
	if code := h.run("doctor"); code != 1 {
		t.Errorf("doctor with a default backend that does not work: exit %d", code)
	}
	for _, want := range []string{
		"fail  backend libkrun  not available: " + reason,
		"Hint: Correct the problems, or use another backend: sandpit settings set backend auto",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}

	// An available backend shows its files and the reasons of its
	// limited features.
	h.srv.Lock()
	h.srv.Info.Backends = []api.BackendInfo{{Name: "libkrun", Kind: &microvm, Available: true, Limited: &[]string{"helper-jail"},
		Details: &map[string]string{
			"libkrun":   "/usr/lib/sandpit/libkrun.so.1",
			"libkrunfw": "/usr/lib/sandpit/libkrunfw.so.5",
			"landlock":  "not available: only seccomp restricts the helper of a sandbox",
		}}}
	h.srv.Unlock()
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"warn  backend libkrun  available; these features work only partly: helper-jail",
		"Hint: Landlock: not available: only seccomp restricts the helper of a sandbox.",
		"ok    libkrun          /usr/lib/sandpit/libkrun.so.1; guest kernel /usr/lib/sandpit/libkrunfw.so.5",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}

	// /dev/kvm is missing, or this user cannot open it.
	host.mu.Lock()
	delete(host.stats, "/dev/kvm")
	host.mu.Unlock()
	h.probes = host.probes(t)
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"info  /dev/kvm         not present. The gVisor backend does not need it; the libkrun backend needs it.",
		"Hint: To use the libkrun backend, turn on hardware virtualisation",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}
	host.mu.Lock()
	host.stats["/dev/kvm"] = true
	host.mu.Unlock()
	p := host.probes(t)
	p.openRW = func(string) error { return fs.ErrPermission }
	h.probes = p
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"info  /dev/kvm         present, but this user cannot open it. The libkrun backend needs it.",
		"Hint: Add the user to the kvm group: sudo usermod -aG kvm user",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}
}

// TestIsMicroVM checks the kind of a backend of an earlier daemon, which
// gives no kind.
func TestIsMicroVM(t *testing.T) {
	gvisor := api.BackendInfoKindGvisor
	for _, tc := range []struct {
		b    api.BackendInfo
		want bool
	}{
		{api.BackendInfo{Name: "libkrun"}, true},
		{api.BackendInfo{Name: "vz"}, true},
		{api.BackendInfo{Name: "gvisor"}, false},
		{api.BackendInfo{Name: "libkrun", Kind: &gvisor}, false},
	} {
		if got := isMicroVM(tc.b); got != tc.want {
			t.Errorf("isMicroVM(%+v) = %v", tc.b, got)
		}
	}
}

// TestDoctorDefaultBackendMissing checks the doctor line of a default
// backend that the daemon does not have, for example the setting vz on
// Linux.
func TestDoctorDefaultBackendMissing(t *testing.T) {
	h := newHarness(t)
	h.probes = newFakeHost(t).probes(t)
	gvisor := api.BackendInfoKindGvisor
	h.srv.Lock()
	h.srv.Info.DefaultBackend = "vz"
	h.srv.Info.Backends = []api.BackendInfo{{Name: "gvisor", Kind: &gvisor, Available: true}}
	h.srv.Unlock()
	if code := h.run("doctor"); code != 1 {
		t.Errorf("doctor with a default backend that the daemon does not have: exit %d", code)
	}
	for _, want := range []string{
		"fail  default backend",
		"the daemon has no backend vz on this host",
		"Hint: Run: sandpit settings set backend auto.",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}

	// A default backend of the daemon gets no extra line.
	h.srv.Lock()
	h.srv.Info.DefaultBackend = "gvisor"
	h.srv.Unlock()
	h.mustRun(0, "doctor")
	if strings.Contains(h.out(), "default backend") {
		t.Errorf("doctor output has a default backend line:\n%s", h.out())
	}
}

// TestDoctorMacOS checks that doctor on macOS does not do the checks of
// the Linux backends. A Mac has no runsc, no ID helpers, no subordinate
// IDs and no /dev/kvm, so these checks would always fail there.
func TestDoctorMacOS(t *testing.T) {
	h := newHarness(t)
	host := newFakeHost(t)
	host.mu.Lock()
	host.files = map[string]string{}
	host.stats = map[string]bool{"/usr/bin/git": true}
	host.mu.Unlock()

	// The same host gives failures with the checks of Linux: the fake
	// daemon has the gVisor backend.
	h.probes = host.probes(t)
	if code := h.run("doctor"); code != 1 {
		t.Errorf("linux checks on a host with no runsc: exit %d\n%s", code, h.out())
	}

	microvm := api.BackendInfoKindMicrovm
	h.srv.Lock()
	h.srv.Info.DefaultBackend = "vz"
	h.srv.Info.Backends = []api.BackendInfo{{Name: "vz", Kind: &microvm, Available: true}}
	h.srv.Unlock()

	h.probes = host.probes(t)
	h.probes.goos = "darwin"
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"info  host",
		"macOS: the daemon has only the vz backend.",
		"ok    daemon",
		"ok    backend vz",
		"Hint: The daemon cannot use the login keychain.",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}
	for _, name := range []string{"runsc", "newuidmap", "newgidmap", "subuid", "subgid", "user namespaces", "apparmor", "/dev/kvm"} {
		if strings.Contains(h.out(), "  "+name+" ") {
			t.Errorf("doctor on macOS has the Linux check %q:\n%s", name, h.out())
		}
	}
	if strings.Contains(h.out(), "gnome-keyring") {
		t.Errorf("doctor on macOS gives the Linux secret store hint:\n%s", h.out())
	}
}
