package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// Doctor and system info tell about lost records of the policy log, and
// say nothing when no record is lost.
func TestDoctorNetworkLog(t *testing.T) {
	h := newHarness(t)
	h.probes = newFakeHost(t).probes(t)
	set := func(l *api.NetworkLogInfo) {
		h.srv.Lock()
		h.srv.Info.NetworkLog = l
		h.srv.Unlock()
	}
	for _, l := range []*api.NetworkLogInfo{nil, {}} {
		set(l)
		h.mustRun(0, "doctor")
		if strings.Contains(h.out(), "network log") {
			t.Errorf("doctor has a network log line:\n%s", h.out())
		}
		h.mustRun(0, "system", "info")
		if strings.Contains(h.out(), "Network log:") {
			t.Errorf("info has a network log line:\n%s", h.out())
		}
	}

	set(&api.NetworkLogInfo{Lost: 3, Failing: true, Error: ptr("no space left\x1b[31m on device")})
	h.mustRun(0, "doctor")
	for _, want := range []string{"warn  network log", "could not write 3 records", "no space left", "Records are lost until"} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor does not have %q:\n%s", want, h.out())
		}
	}
	if strings.Contains(h.out(), "\x1b") {
		t.Errorf("doctor prints a control character: %q", h.out())
	}
	h.mustRun(0, "system", "info")
	if !strings.Contains(h.out(), "Network log:       3 records lost") {
		t.Errorf("info does not tell about the lost records:\n%s", h.out())
	}

	set(&api.NetworkLogInfo{Lost: 1, Error: ptr("no space left on device")})
	h.mustRun(0, "doctor")
	if !strings.Contains(h.out(), "could not write 1 record of") || !strings.Contains(h.out(), "do not come back") {
		t.Errorf("doctor after the failure:\n%s", h.out())
	}
}

// Doctor names the sandboxes that need a repair, with their ID and what to
// do. It says nothing about the other sandboxes.
func TestDoctorRepairs(t *testing.T) {
	h := newHarness(t)
	h.probes = newFakeHost(t).probes(t)
	h.srv.AddSandbox(api.Sandbox{Name: "good", Agent: "claude", State: api.SandboxStateRunning})
	h.srv.AddSandbox(api.Sandbox{Name: "failed", Agent: "claude", State: api.SandboxStateError, Error: ptr("the start failed")})
	h.mustRun(0, "doctor")
	if strings.Contains(h.out(), "  sandbox") {
		t.Errorf("doctor has a sandbox line:\n%s", h.out())
	}
	add := func(name string, r api.SandboxRepair) string {
		return h.srv.AddSandbox(api.Sandbox{Name: name, Agent: "claude", State: api.SandboxStateError,
			Error: ptr("broken\x1b[31m " + name), Repair: &r}).Id
	}
	add("half", api.SandboxRepairCreate)
	add("disk", api.SandboxRepairRecreate)
	add("part", api.SandboxRepairRemove)
	id := add("file", api.SandboxRepairStateFile)
	add("later", "a-new-repair")
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"warn  sandbox half", "Run the command that made the sandbox again. Or remove it: sandpit rm half",
		"warn  sandbox disk", "sandpit recreate disk",
		"warn  sandbox part", "sandpit rm -f part",
		"warn  sandbox file (" + id + ")", "sandpit rm -f " + id,
		"warn  sandbox later", "sandpit rm -f later",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor does not have %q:\n%s", want, h.out())
		}
	}
	if strings.Contains(h.out(), "\x1b") {
		t.Errorf("doctor prints a control character: %q", h.out())
	}
	h.mustRun(0, "inspect", "disk")
	if !strings.Contains(h.out(), "Run the recreate again: sandpit recreate disk") {
		t.Errorf("inspect does not tell about the repair:\n%s", h.out())
	}

	for i := range maxRepairChecks {
		add(fmt.Sprintf("more%02d", i), api.SandboxRepairCreate)
	}
	h.mustRun(0, "doctor")
	if n := strings.Count(h.out(), "warn  sandbox "); n != maxRepairChecks || !strings.Contains(h.out(), "that need a repair is 5") {
		t.Errorf("doctor has %d sandbox lines:\n%s", n, h.out())
	}
}

// Run makes a sandbox complete whose create did not end: it sends a create
// request, and does not start the sandbox.
func TestRunIncompleteSandbox(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	r := api.SandboxRepairCreate
	h.srv.AddSandbox(api.Sandbox{Name: "claude-app", Agent: "claude", Workspace: &ws, State: api.SandboxStateError, Repair: &r})

	// With no agent, run cannot create it.
	h.wd = ws
	if code := h.run("run"); code != 125 || !strings.Contains(h.errs(), "sandpit run claude") || !strings.Contains(h.errs(), "not complete") {
		t.Fatalf("run with no agent: exit %d, %s", code, h.errs())
	}
	if code := h.run("run", "--name", "claude-app"); code != 125 || !strings.Contains(h.errs(), "not complete") {
		t.Fatalf("run with a name and no agent: exit %d, %s", code, h.errs())
	}
	creates := func() int { return len(h.srv.RequestsTo("POST", "/v1/sandboxes")) }
	h.mustRun(0, "run", "claude", ws, "-d", "--cpus", "4")
	if n := creates(); n != 1 {
		t.Fatalf("%d create requests, want 1", n)
	}
	if strings.Contains(h.errs(), "exists") {
		t.Errorf("run warns about the flags: %q", h.errs())
	}
	h.srv.AddSandbox(api.Sandbox{Name: "half", Agent: "claude", Mode: api.Mountless, State: api.SandboxStateError, Repair: &r})
	h.mustRun(0, "run", "claude", "-d", "--mode", "mountless", "--name", "half")
	if n := creates(); n != 2 {
		t.Fatalf("%d create requests, want 2", n)
	}

	// A complete sandbox comes first.
	h.srv.AddSandbox(api.Sandbox{Name: "a-half", Agent: "claude", Workspace: &ws, State: api.SandboxStateError, Repair: &r})
	h.mustRun(0, "run", "claude", ws, "-d")
	if n := creates(); n != 2 {
		t.Fatalf("run made a new sandbox (%d creates)", n)
	}

	// Create does not compare the options with a sandbox that is not
	// complete: the daemon makes it again with the options of the request.
	lib := h.workspace("lib")
	h.srv.AddSandbox(api.Sandbox{Name: "claude-lib", Agent: "claude", Workspace: &lib, State: api.SandboxStateError, Repair: &r,
		Resources: api.Resources{Cpus: ptr(2)}})
	h.mustRun(0, "create", "claude", lib, "--cpus", "4")
	if n := creates(); n != 3 || strings.Contains(h.errs(), "exists") {
		t.Errorf("create: %d create requests, want 3; %q", n, h.errs())
	}
}
