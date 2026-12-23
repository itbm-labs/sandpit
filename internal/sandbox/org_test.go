package sandbox

import (
	"strings"
	"sync/atomic"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
)

// orgLimits holds the limits of the organisation policy of a test. A nil
// value means no organisation policy.
type orgLimits struct {
	p atomic.Pointer[orgpolicy.Constraints]
}

func (l *orgLimits) set(c *orgpolicy.Constraints) { l.p.Store(c) }
func (l *orgLimits) get() *orgpolicy.Constraints  { return l.p.Load() }

// withOrg gives the manager the limits of l.
func withOrg(l *orgLimits) envOpt {
	return func(_ *testEnv, o *Options) { o.Org = l.get }
}

// wantOrg checks that err is a forbidden error with the reason.
func wantOrg(t *testing.T, err error, reason string) *Error {
	t.Helper()
	e := wantCode(t, err, CodeForbidden)
	if e.Reason != reason || e.Hint == "" {
		t.Fatalf("error %+v, want the reason %s and a hint", e, reason)
	}
	return e
}

// wantStartOrg starts the sandbox name and checks that the start fails
// with a forbidden error with the reason.
func (te *testEnv) wantStartOrg(name, reason string) *Error {
	te.t.Helper()
	op, err := te.m.Start(bg, name)
	if err != nil {
		te.t.Fatal(err)
	}
	o := te.wait(op)
	if o.State != OpFailed || o.Err == nil {
		te.t.Fatalf("operation %s %s: state %s, want a failure", o.Kind, o.Target, o.State)
	}
	return wantOrg(te.t, o.Err, reason)
}

// TestOrgFailClosed checks that a policy that is not valid or expired
// refuses each create and each start, and that a running sandbox keeps
// running.
func TestOrgFailClosed(t *testing.T) {
	var org orgLimits
	te := newTestEnv(t, withOrg(&org))
	running := te.create(CreateRequest{Agent: "shell", Name: "running", Start: true})
	stopped := te.create(CreateRequest{Agent: "shell", Name: "stopped"})
	starts := te.drv.startCount(stopped.ID)

	org.set(orgpolicy.ConstraintsFor(nil, orgpolicy.Status{State: orgpolicy.StateExpired, Error: "the bundle expired on 2026-12-01"}))
	_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "new", Start: true})
	e := wantOrg(t, err, ReasonOrgPolicyInvalid)
	if !strings.Contains(e.Message, "expired on 2026-12-01") || e.Hint != orgHint {
		t.Errorf("error %+v", e)
	}
	if _, err := te.m.Get(bg, "new"); err == nil {
		t.Error("the refused create made a sandbox")
	}
	te.wantStartOrg(stopped.Name, ReasonOrgPolicyInvalid)
	if n := te.drv.startCount(stopped.ID); n != starts {
		t.Errorf("the driver started the sandbox %d times", n-starts)
	}
	if sb := te.get(stopped.ID); sb.State != StateStopped {
		t.Errorf("stopped sandbox: state %s", sb.State)
	}
	// The running sandbox keeps running. The policy engine denies its
	// network traffic.
	if sb := te.get(running.ID); sb.State != StateRunning {
		t.Errorf("running sandbox: state %s", sb.State)
	}
	te.drv.mu.Lock()
	stops := len(te.drv.stops)
	te.drv.mu.Unlock()
	if stops != 0 {
		t.Errorf("the driver stopped %d sandboxes", stops)
	}

	// A valid policy again lets the sandbox start.
	org.set(nil)
	te.mustOp(te.m.Start(bg, stopped.Name))
	org.set(&orgpolicy.Constraints{})
	te.create(CreateRequest{Agent: "shell", Name: "after", Start: true})
}

// TestOrgBackends checks the backend list: auto selects an allowed
// backend, and a create or a start with another backend is refused.
func TestOrgBackends(t *testing.T) {
	var org orgLimits
	vm := newHostVM()
	te := newTestEnv(t, withVM(vm), withOrg(&org))
	tpl := "oci-layout:" + te.layout + ":shell"
	micro := te.create(CreateRequest{Agent: "shell", Name: "micro", Template: tpl, Backend: vm.name})
	if micro.Backend != vm.name {
		t.Fatalf("backend %s", micro.Backend)
	}

	org.set(&orgpolicy.Constraints{Backends: []string{backendGVisor}})
	// auto prefers the microVM backend, but the policy allows only gVisor.
	if got := te.m.DefaultBackend(bg); got != backendGVisor {
		t.Errorf("default backend %q, want gvisor", got)
	}
	sb := te.create(CreateRequest{Agent: "shell", Name: "auto", Template: tpl})
	if sb.Backend != backendGVisor {
		t.Errorf("auto: backend %s", sb.Backend)
	}
	_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "refused", Template: tpl, Backend: "microvm"})
	e := wantOrg(t, err, ReasonOrgLocked)
	if !strings.Contains(e.Message, "backend "+vm.name) || !strings.Contains(e.Hint, "gvisor") || strings.Contains(e.Hint, vm.name) {
		t.Errorf("error %+v", e)
	}
	e = te.wantStartOrg(micro.Name, ReasonOrgLocked)
	if e.Hint != "Ask your administrator, or remove the sandbox (sandpit rm micro) and make it again with another backend. Use one of the backends that the organisation policy allows: gvisor." {
		t.Errorf("start error %+v", e)
	}
	if n := vm.startCount(micro.ID); n != 0 {
		t.Errorf("the %s driver started %d times", vm.name, n)
	}

	// A policy that allows only the microVM backend, while its check
	// fails: auto still selects it, and the create tells why it does not work.
	org.set(&orgpolicy.Constraints{Backends: []string{vm.name}})
	te.setCheck(vm.fakeDriver, backend.Check{Name: vm.name, Reason: "/dev/kvm does not exist"})
	if got := te.m.DefaultBackend(bg); got != vm.name {
		t.Errorf("default backend %q, want %s", got, vm.name)
	}
	_, err = te.m.Create(bg, CreateRequest{Agent: "shell", Name: "nokvm", Template: tpl})
	if e := wantCode(t, err, CodeUnavailable); e.Hint != "/dev/kvm does not exist" {
		t.Errorf("error %+v", e)
	}
}

// TestOrgPlugins checks the switch of the driver plug-ins: a backend that
// is not built in is a plug-in.
func TestOrgPlugins(t *testing.T) {
	var org orgLimits
	plug := newFakeDriver()
	plug.name = "example"
	plug.check = backend.Check{Name: "example", Available: true}
	te := newTestEnv(t, withOrg(&org), func(te *testEnv, o *Options) {
		o.Drivers = map[string]backend.Driver{backendGVisor: te.drv, "example": plug}
	})
	sb := te.create(CreateRequest{Agent: "shell", Name: "plug", Backend: "example"})

	org.set(&orgpolicy.Constraints{Plugins: orgpolicy.SwitchOff})
	_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "refused", Backend: "example"})
	if e := wantOrg(t, err, ReasonOrgLocked); !strings.Contains(e.Message, "plug-in") {
		t.Errorf("error %+v", e)
	}
	if e := te.wantStartOrg(sb.Name, ReasonOrgLocked); e.Hint != "Ask your administrator, or remove the sandbox (sandpit rm plug) and make it again with another backend." {
		t.Errorf("start error %+v", e)
	}
	// The built-in backends still work.
	te.create(CreateRequest{Agent: "shell", Name: "builtin", Backend: backendGVisor, Start: true})
	// A plug-in in the backend list still needs the plug-in switch.
	org.set(&orgpolicy.Constraints{Plugins: orgpolicy.SwitchOff, Backends: []string{"example", backendGVisor}})
	_, err = te.m.Create(bg, CreateRequest{Agent: "shell", Name: "refused2", Backend: "example"})
	if e := wantOrg(t, err, ReasonOrgLocked); !strings.Contains(e.Message, "plug-in") {
		t.Errorf("error %+v", e)
	}

	org.set(&orgpolicy.Constraints{Backends: []string{backendGVisor}})
	_, err = te.m.Create(bg, CreateRequest{Agent: "shell", Name: "refused3", Backend: "example"})
	if e := wantOrg(t, err, ReasonOrgLocked); e.Hint != "Use one of the backends that the organisation policy allows: gvisor." {
		t.Errorf("error %+v", e)
	}
	org.set(&orgpolicy.Constraints{})
	te.mustOp(te.m.Start(bg, sb.Name))
}

// TestOrgWorkspaceModes checks the list of workspace modes at create and
// at start.
func TestOrgWorkspaceModes(t *testing.T) {
	var org orgLimits
	te := newTestEnv(t, withOrg(&org))
	direct := te.create(CreateRequest{Agent: "shell", Name: "direct", Workspace: workspaceDir(t, "direct")})

	org.set(&orgpolicy.Constraints{WorkspaceModes: []string{"mountless", "clone"}})
	_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "refused", Workspace: workspaceDir(t, "refused")})
	e := wantOrg(t, err, ReasonOrgLocked)
	if !strings.Contains(e.Message, "workspace mode direct") || e.Hint != "Use one of the workspace modes that the organisation policy allows: mountless, clone." {
		t.Errorf("error %+v", e)
	}
	te.create(CreateRequest{Agent: "shell", Name: "mountless", Start: true})
	e = te.wantStartOrg(direct.Name, ReasonOrgLocked)
	if !strings.Contains(e.Hint, "(sandpit rm direct) and make it again with another workspace mode.") || !strings.HasSuffix(e.Hint, "allows: mountless, clone.") {
		t.Errorf("start error %+v", e)
	}
}

// TestOrgSSHAgent checks the SSH agent switch at create and at start.
func TestOrgSSHAgent(t *testing.T) {
	var org orgLimits
	se := newSSHEnv(t, nil)
	// newSSHEnv makes its own options, so the test sets the field before
	// the first create.
	se.mi.org = org.get
	key := "SHA256:" + strings.Repeat("A", 43)
	stopped := se.create(CreateRequest{Agent: "shell", Name: "ssh", SSHAgent: &SSHAgentConfig{Enabled: true, Keys: []string{key}}})

	org.set(&orgpolicy.Constraints{SSHAgent: orgpolicy.SwitchOff})
	_, err := se.m.Create(bg, CreateRequest{Agent: "shell", Name: "refused", SSHAgent: &SSHAgentConfig{Enabled: true, Keys: []string{key}}})
	if e := wantOrg(t, err, ReasonOrgLocked); !strings.Contains(e.Message, "SSH agent") || !strings.Contains(e.Hint, "without SSH agent forwarding") {
		t.Errorf("error %+v", e)
	}
	e := se.wantStartOrg(stopped.Name, ReasonOrgLocked)
	if !strings.Contains(e.Hint, "sandpit rm ssh") {
		t.Errorf("start error %+v", e)
	}
	// A sandbox with no SSH agent forwarding is not affected.
	se.create(CreateRequest{Agent: "shell", Name: "nossh", Start: true})
}

// TestOrgDockerBrowser checks that the policy turns the Docker Engine and
// the BROWSER shim off.
func TestOrgDockerBrowser(t *testing.T) {
	var org orgLimits
	f := newFakeOAuth()
	te := newTestEnv(t, withOrg(&org), withOAuth(f))
	before := te.create(CreateRequest{Agent: "shell", Name: "before", Start: true})
	if sp := te.drv.spec(before.ID); !sp.Docker || !sp.Guest.Docker || !sp.Guest.Browser {
		t.Fatalf("no policy: docker %v %v, browser %v", sp.Docker, sp.Guest.Docker, sp.Guest.Browser)
	}

	org.set(&orgpolicy.Constraints{Docker: orgpolicy.SwitchOff, BrowserShim: orgpolicy.SwitchOff})
	sb := te.create(CreateRequest{Agent: "shell", Name: "after", Start: true})
	sp := te.drv.spec(sb.ID)
	if sp.Docker || sp.Guest.Docker || sp.Guest.Browser || len(sb.Limited) != 0 {
		t.Errorf("policy: docker %v %v, browser %v, limited %v", sp.Docker, sp.Guest.Docker, sp.Guest.Browser, sb.Limited)
	}
	if sb.Docker == nil || *sb.Docker {
		t.Errorf("the sandbox keeps Docker %v", sb.Docker)
	}
	// A sandbox of before the policy gets no Docker Engine and no shim at
	// its next start.
	te.mustOp(te.m.Stop(bg, before.Name, 0))
	te.mustOp(te.m.Start(bg, before.Name))
	if sp := te.drv.spec(before.ID); sp.Docker || sp.Guest.Docker || sp.Guest.Browser {
		t.Errorf("restart: docker %v %v, browser %v", sp.Docker, sp.Guest.Docker, sp.Guest.Browser)
	}
}
