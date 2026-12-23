package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"golang.org/x/crypto/ssh/agent"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/sshagent"
)

// sshAgentCap returns an ssh-agent@1 request with the config a.
func sshAgentCap(t *testing.T, a spec.SSHAgent, optional bool) spec.Capability {
	t.Helper()
	c, err := spec.CapabilityWithConfig(kitCap(t, "ssh-agent@1", optional), a)
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// bounded returns the unrestricted field of a bounded SSH agent request.
func bounded() *bool {
	f := false
	return &f
}

// newKitSSHEnv is newSSHEnv with kit grants and a guest agent that serves
// the kit operations, ssh-agent@1 and git-identity@1. The settings name no
// host agent: the tests give it with KitOptions.SSHAgentSocket.
func newKitSSHEnv(t *testing.T) *sshEnv {
	t.Helper()
	g := newSSHGuest()
	g.features = append(g.features, guestproto.FeatureKit, guestproto.FeatureKitConfine,
		guestproto.FeatureKitSSHAgent, guestproto.FeatureKitGitIdentity)
	se := &sshEnv{ssh: g, host: newHostAgent(t)}
	se.testEnv = newTestEnv(t, withKitGrants, func(te *testEnv, o *Options) {
		o.Drivers = map[string]backend.Driver{"gvisor": &sshDriver{fakeDriver: te.drv, ssh: g}}
	})
	return se
}

// startKitSSH makes and starts a kit sandbox with the kit options opts.
func (se *sshEnv) startKitSSH(name, ref string, opts *KitOptions) *Sandbox {
	se.t.Helper()
	sb := se.create(CreateRequest{Agent: "shell", Name: name, Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: opts})
	se.setKitGuest(sb.ID, nil)
	se.mustOp(se.m.Start(bg, name))
	return se.get(name)
}

// kitSkipped tells if the kit state of the sandbox name records a skipped
// request whose decision names typ.
func kitSkipped(te *testEnv, name, typ string) bool {
	te.t.Helper()
	st, err := te.m.KitState(name)
	if err != nil {
		te.t.Fatal(err)
	}
	for _, sel := range st.Selections {
		if slices.ContainsFunc(sel.Skipped, func(r spec.SelectionRecord) bool {
			return slices.ContainsFunc(r.Decisions, func(d spec.CapabilityDecision) bool { return strings.Contains(d.Message, typ) })
		}) {
			return true
		}
	}
	return false
}

func TestKitSSHTypesClaimed(t *testing.T) {
	for _, typ := range []string{spec.CapabilitySSHAgent, spec.CapabilityGitIdentity} {
		if hs := kitHandlersFor(map[string]bool{typ: true}); len(hs) != 1 {
			t.Errorf("%d handlers claim %s, want 1", len(hs), typ)
		}
	}
}

// TestKitSSHRuntime checks a bounded runtime grant end to end: the guest
// config, the relay of list and sign, the bounds, the events, and the end
// at a stop.
func TestKitSSHRuntime(t *testing.T) {
	se := newKitSSHEnv(t)
	ref := writeRuntimeKitLayout(t, nil, sshAgentCap(t, spec.SSHAgent{
		Phase: spec.SSHAgentPhases{"runtime"}, Unrestricted: bounded(), Sign: []string{"git"}, Authenticate: []string{"git@github.com"},
	}, false))
	grantKit(se.testEnv, ref)
	evs, cancel := se.signEvents()
	defer cancel()
	sb := se.startKitSSH("rt", ref, &KitOptions{SSHAgentSocket: se.host.path})

	sp := se.drv.spec(sb.ID)
	if !sp.Guest.SSHAgent || sp.Guest.Kit == nil {
		t.Fatalf("guest config: SSH agent %v, kit %v", sp.Guest.SSHAgent, sp.Guest.Kit != nil)
	}
	if got := sp.Guest.Kit.RuntimeEnv["SSH_AUTH_SOCK"]; got != guestproto.SSHAgentSocket {
		t.Errorf("SSH_AUTH_SOCK of the workload %q", got)
	}
	if sp.Guest.Kit.SSHAgentInstallOnly {
		t.Error("a runtime grant closes the socket after the install hooks")
	}
	if _, ok := sp.Guest.Env["SSH_AUTH_SOCK"]; ok {
		t.Error("the sandbox environment has SSH_AUTH_SOCK without SSH agent forwarding")
	}

	g := agent.NewClient(se.ssh.connect(t))
	keys, err := g.List()
	if err != nil || len(keys) != 2 {
		t.Fatalf("list: %d keys, %v", len(keys), err)
	}
	if _, err := g.Sign(keys[0], sshsigTestData("git")); err != nil {
		t.Fatalf("git signature: %v", err)
	}
	if ev := nextSignEvent(t, evs); ev.Decision != sshagent.DecisionAllowed || ev.Purpose != sshagent.PurposeSSHSig || ev.Sandbox != "rt" {
		t.Errorf("event %+v", ev)
	}
	if _, err := g.Sign(keys[0], sshsigTestData("file")); err == nil {
		t.Fatal("a file signature passed the bounds")
	}
	if ev := nextSignEvent(t, evs); ev.Decision != sshagent.DecisionDenied || ev.Fingerprint != se.host.fingerprint(0) {
		t.Errorf("event %+v", ev)
	}
	// A login with no session binding of a known server is refused.
	if _, err := g.Sign(keys[0], []byte("not an SSH login")); err == nil {
		t.Fatal("unknown data passed the bounds")
	}
	if err := g.RemoveAll(); err == nil {
		t.Fatal("the guest removed the keys of the host agent")
	}
	if keys, err := agent.NewClient(se.ssh.connect(t)).List(); err != nil || len(keys) != 2 {
		t.Fatalf("list after the refusals: %d keys, %v", len(keys), err)
	}

	se.mustOp(se.m.Stop(bg, "rt", time.Second))
	if kitSSHFor(sb.ID) != nil {
		t.Error("the grant stays after the stop")
	}
}

// sshsigTestData returns the signed data of an SSHSIG signature.
func sshsigTestData(ns string) []byte {
	str := func(b []byte) []byte {
		return append([]byte{byte(len(b) >> 24), byte(len(b) >> 16), byte(len(b) >> 8), byte(len(b))}, b...)
	}
	var b []byte
	b = append(b, "SSHSIG"...)
	b = append(b, str([]byte(ns))...)
	b = append(b, str(nil)...)
	b = append(b, str([]byte("sha512"))...)
	return append(b, str(bytes.Repeat([]byte{7}, 64))...)
}

// TestKitSSHInstallOnly checks an install grant: the install hook that
// declares SSH_AUTH_SOCK gets it, the guest closes the socket after the
// install hooks, the workload gets no SSH_AUTH_SOCK, the daemon serves no
// connection in the runtime phase, and a restart has no socket.
func TestKitSSHInstallOnly(t *testing.T) {
	se := newKitSSHEnv(t)
	ref := writeRuntimeKitLayout(t, nil,
		sshAgentCap(t, spec.SSHAgent{Phase: spec.SSHAgentPhases{"install"}}, false),
		lifecycleCap(t, spec.Lifecycle{
			Install: []spec.InstallHook{{Command: spec.CommandLine{"/bin/true"}, Env: []string{"SSH_AUTH_SOCK"}}},
			Startup: []spec.StartupHook{{Command: spec.CommandLine{"/bin/true"}, Env: []string{"SSH_AUTH_SOCK"}}},
		}))
	grantKit(se.testEnv, ref)
	sb := se.startKitSSH("inst", ref, &KitOptions{SSHAgentSocket: se.host.path})

	sp := se.drv.spec(sb.ID)
	kc := sp.Guest.Kit
	if !sp.Guest.SSHAgent || kc == nil || !kc.SSHAgentInstallOnly {
		t.Fatalf("guest config: SSH agent %v, kit %+v", sp.Guest.SSHAgent, kc)
	}
	if v, ok := envOf(kc.Install[0].Env, "SSH_AUTH_SOCK"); !ok || v != guestproto.SSHAgentSocket {
		t.Errorf("install hook env %q", kc.Install[0].Env)
	}
	if _, ok := envOf(kc.Startup[0].Env, "SSH_AUTH_SOCK"); ok {
		t.Errorf("the startup hook got SSH_AUTH_SOCK: %q", kc.Startup[0].Env)
	}
	if _, ok := kc.RuntimeEnv["SSH_AUTH_SOCK"]; ok {
		t.Error("the workload got SSH_AUTH_SOCK")
	}
	if err := kc.Validate(); err != nil {
		t.Errorf("the kit config is not valid: %v", err)
	}

	// The start ended in the runtime phase: no grant applies.
	if k := kitSSHFor(sb.ID); k == nil {
		t.Fatal("no ssh-agent@1 state while the sandbox runs")
	} else if _, _, ok := k.current(); ok {
		t.Fatal("a grant applies in the runtime phase")
	}
	if _, err := agent.NewClient(se.ssh.connect(t)).List(); err == nil {
		t.Fatal("the daemon served a guest connection in the runtime phase")
	}

	// A restart runs no install hooks: no socket at all.
	se.mustOp(se.m.Stop(bg, "inst", time.Second))
	se.mustOp(se.m.Start(bg, "inst"))
	if sp := se.drv.spec(sb.ID); sp.Guest.SSHAgent || sp.Guest.Kit.SSHAgentInstallOnly {
		t.Errorf("restart: SSH agent %v, install only %v", sp.Guest.SSHAgent, sp.Guest.Kit.SSHAgentInstallOnly)
	}
}

// TestKitSSHPhases checks the grant of each phase and the end of the
// connections of a phase.
func TestKitSSHPhases(t *testing.T) {
	install := kits.SSHAgentGrant{Phase: kits.PhaseInstall, Unrestricted: true}
	runtime := kits.SSHAgentGrant{Phase: kits.PhaseRuntime, Sign: []string{"git"}}
	kr := &kitRun{tr: &kits.Translation{SSHAgents: []kits.SSHAgentGrant{install, runtime}}}
	k := newKitSSH(kr, kits.PhaseInstall)
	if !k.guest {
		t.Fatal("no socket with both grants")
	}
	k.setPhase(kits.PhaseInstall)
	g, ictx, ok := k.current()
	if !ok || !g.Unrestricted || ictx.Err() != nil {
		t.Fatalf("install phase: %+v %v", g, ok)
	}
	k.setPhase(kits.PhaseRuntime)
	if ictx.Err() == nil {
		t.Error("the connections of the install phase did not end")
	}
	if g, _, ok := k.current(); !ok || g.Unrestricted || !slices.Equal(g.Sign, []string{"git"}) {
		t.Fatalf("runtime phase: %+v %v", g, ok)
	}
	k.setPhase("")
	if _, _, ok := k.current(); ok {
		t.Fatal("a grant applies after the end")
	}

	// An install grant alone gives a socket only at a boot with the
	// install hooks.
	kr = &kitRun{tr: &kits.Translation{SSHAgents: []kits.SSHAgentGrant{install}}}
	if !newKitSSH(kr, kits.PhaseInstall).guest || newKitSSH(kr, kits.PhaseRuntime).guest {
		t.Error("install grant: wrong socket choice")
	}
}

// TestKitSSHUnavailable checks a request with no backing agent: a
// required request stops the create and names the type, and an optional
// request is skipped and recorded.
func TestKitSSHUnavailable(t *testing.T) {
	se := newKitSSHEnv(t)
	missing := filepath.Join(t.TempDir(), "no-agent.sock")
	required := writeRuntimeKitLayout(t, nil, sshAgentCap(t, spec.SSHAgent{Phase: spec.SSHAgentPhases{"runtime"}}, false))
	grantKit(se.testEnv, required)
	e := se.wantFailed(opOf(se.m.Create(bg, CreateRequest{Agent: "shell", Name: "req", Kits: []kits.RefArgs{{Ref: required}},
		KitOptions: &KitOptions{SSHAgentSocket: missing}})), CodeInvalid, ReasonKitCapabilityUnsupported)
	if !strings.Contains(e.Message, "ssh-agent@1") || !strings.Contains(e.Message, "no SSH agent") || strings.Contains(e.Message, missing) {
		t.Errorf("message %q", e.Message)
	}
	if !strings.Contains(e.Hint, "--reject-capability ssh-agent@1") || !strings.Contains(e.Hint, "--kit-ssh-agent-socket") {
		t.Errorf("hint %q", e.Hint)
	}

	optional := writeRuntimeKitLayout(t, nil, kitCap(t, "long-running@1", false),
		sshAgentCap(t, spec.SSHAgent{Phase: spec.SSHAgentPhases{"runtime"}}, true))
	grantKit(se.testEnv, optional)
	sb := se.startKitSSH("opt", optional, &KitOptions{SSHAgentSocket: missing})
	if sp := se.drv.spec(sb.ID); sp.Guest.SSHAgent || sp.Guest.Kit.RuntimeEnv["SSH_AUTH_SOCK"] != "" {
		t.Errorf("a skipped request: SSH agent %v, env %v", sp.Guest.SSHAgent, sp.Guest.Kit.RuntimeEnv)
	}
	if !kitSkipped(se.testEnv, "opt", "ssh-agent@1") {
		t.Error("the kit state does not record the skip")
	}
}

// TestKitSSHOrg checks the organisation policy: it withholds ssh-agent@1
// at a create, and stops the start of a sandbox that has it.
func TestKitSSHOrg(t *testing.T) {
	var org orgLimits
	g := newSSHGuest()
	g.features = append(g.features, guestproto.FeatureKit, guestproto.FeatureKitConfine, guestproto.FeatureKitSSHAgent)
	se := &sshEnv{ssh: g, host: newHostAgent(t)}
	se.testEnv = newTestEnv(t, withKitGrants, withOrg(&org), func(te *testEnv, o *Options) {
		o.Drivers = map[string]backend.Driver{"gvisor": &sshDriver{fakeDriver: te.drv, ssh: g}}
	})
	ref := writeRuntimeKitLayout(t, nil, sshAgentCap(t, spec.SSHAgent{Phase: spec.SSHAgentPhases{"runtime"}}, false))
	grantKit(se.testEnv, ref)
	opts := &KitOptions{SSHAgentSocket: se.host.path}
	before := se.create(CreateRequest{Agent: "shell", Name: "before", Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: opts})
	se.setKitGuest(before.ID, nil)

	org.set(&orgpolicy.Constraints{SSHAgent: orgpolicy.SwitchOff})
	e := se.wantFailed(opOf(se.m.Create(bg, CreateRequest{Agent: "shell", Name: "after", Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: opts})),
		CodeInvalid, ReasonKitCapabilityUnsupported)
	if !strings.Contains(e.Message, "ssh-agent@1") || !strings.Contains(e.Message, "organisation policy") || !strings.Contains(e.Hint, "administrator") {
		t.Errorf("create error %q, hint %q", e.Message, e.Hint)
	}
	se.wantStartOrg("before", ReasonOrgLocked)
	if se.drv.startCount(before.ID) != 0 {
		t.Error("the backend started a sandbox that the policy refuses")
	}
}

// TestKitSSHNeedsGuest checks that a start stops when the guest agent
// cannot close the socket after the install hooks.
func TestKitSSHNeedsGuest(t *testing.T) {
	se := newKitSSHEnv(t)
	se.ssh.features = slices.DeleteFunc(se.ssh.features, func(f string) bool { return f == guestproto.FeatureKitSSHAgent })
	ref := writeRuntimeKitLayout(t, nil, sshAgentCap(t, spec.SSHAgent{Phase: spec.SSHAgentPhases{"install"}}, false))
	grantKit(se.testEnv, ref)
	sb := se.create(CreateRequest{Agent: "shell", Name: "old", Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: &KitOptions{SSHAgentSocket: se.host.path}})
	se.setKitGuest(sb.ID, nil)
	o := se.wait(mustOperation(t)(se.m.Start(bg, "old")))
	if o.State != OpFailed || o.Err == nil || !strings.Contains(o.Err.Message, "ssh-agent@1") {
		t.Fatalf("start: %+v", o.Err)
	}
}

// mustOperation returns a function that fails the test when an operation
// does not start.
func mustOperation(t *testing.T) func(*Operation, error) *Operation {
	return func(op *Operation, err error) *Operation {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return op
	}
}

func TestParseGitIdentity(t *testing.T) {
	tckSource := "[user]\n name = \"Kit TCK \\\"Author\\\"; $(false)\"\n email = \"kit-tck-author@example.invalid\"\n" +
		" signingKey = kit-tck-source-signing-key\n[alias]\n kit-tck-source = !false\n[credential]\n helper = kit-tck-source-helper\n" +
		"[include]\n path = /kit-tck-source-include\n[filter \"kit-tck-source\"]\n clean = kit-tck-source-filter\n"
	for _, tt := range []struct {
		name, data, wantName, wantEmail string
	}{
		{"TCK source", tckSource, `Kit TCK "Author"; $(false)`, "kit-tck-author@example.invalid"},
		{"plain", "[user]\n\tname = Ann Example\n\temail = ann@example.com\n", "Ann Example", "ann@example.com"},
		{"last value wins", "[user]\nname = A\n[user]\nname = B\nemail = b@x\n", "B", "b@x"},
		{"case", "[USER]\n\tName = A\n\tEMAIL = a@x", "A", "a@x"},
		{"subsection", "[user \"work\"]\n\tname = W\n[user]\n\temail = e@x\n", "", "e@x"},
		{"other section", "[core]\n\tname = C\n\temail = c@x\n", "", ""},
		{"comments", "# [user]\n[user] ; c\n\tname = A # trailing\n\temail = \"a@x;y\"\n", "A", "a@x;y"},
		{"spaces", "[user]\n\tname =   Ann   Example  \n", "Ann   Example", ""},
		{"escapes", "[user]\n\tname = \"a\\tb\\\\c\" d\\\n e\n", "a\tb\\c d e", ""},
		{"key with no value", "[user]\n\tname = A\n\tname\n", "", ""},
		{"CRLF", "[user]\r\n\tname = A\r\n\temail = a@x\r\n", "A", "a@x"},
		{"byte order mark", "\xef\xbb\xbf[user]\nname = A\n", "A", ""},
		{"stops at an error", "[user]\nname = A\n[bad\nname = B\n", "A", ""},
		{"bad escape", "[user]\nemail = e@x\nname = \"a\\q\"\n", "", "e@x"},
		{"open quote", "[user]\nname = \"a\nemail = e@x\n", "", ""},
		{"include not followed", "[include]\n\tpath = ~/.gitconfig-user\n", "", ""},
	} {
		name, email := parseGitIdentity([]byte(tt.data))
		if name != tt.wantName || email != tt.wantEmail {
			t.Errorf("%s: got %q %q, want %q %q", tt.name, name, email, tt.wantName, tt.wantEmail)
		}
	}
}

func FuzzGitIdentitySource(f *testing.F) {
	f.Add([]byte("[user]\n\tname = \"A \\\"B\\\"\"\n\temail = a@b # c\n"))
	f.Add([]byte("[user \"x\"]\nname = y\n[User]\nNAME = z \\\n w\n"))
	f.Add([]byte("\xef\xbb\xbf[user]\r\nemail=\"x;y\"\r\n"))
	f.Add([]byte("[user\n"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		name, email := parseGitIdentity(data)
		if len(name) > len(data) || len(email) > len(data) {
			t.Fatalf("values longer than the data: %d, %d, %d", len(name), len(email), len(data))
		}
		if !bytes.Contains(bytes.ToLower(data), []byte("[user")) && (name != "" || email != "") {
			t.Fatalf("values with no [user] section: %q %q", name, email)
		}
		// A [user] section after the data sets the values when the data
		// has no syntax error.
		n2, e2 := parseGitIdentity(append(slices.Clone(data), "\n[user]\nname = N\nemail = E\n"...))
		if (n2 != "N") != (e2 != "E") {
			t.Fatalf("one value of the last section: %q %q", n2, e2)
		}
		_ = (kitGitPair{Name: name, Email: email}).check()
	})
}

// TestKitGitIdentitySource checks the sources of the Git identity.
func TestKitGitIdentitySource(t *testing.T) {
	te := newTestEnv(t)
	dir := t.TempDir()
	write := func(name, data string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := write("good", "[user]\n\tname = File User\n\temail = file@example.com\n")
	noEmail := write("noemail", "[user]\n\tname = File User\n")
	control := write("control", "[user]\n\tname = \"a\\nb\"\n\temail = c@d\n")
	big := write("big", "#"+strings.Repeat("x", maxGitIdentitySource)+"\n")
	for _, tt := range []struct {
		name   string
		opts   *KitOptions
		want   kitGitPair
		reason string
	}{
		{"daemon user", nil, kitGitPair{"Test User", "test@example.com"}, ""},
		{"file", &KitOptions{GitIdentityConfig: good}, kitGitPair{"File User", "file@example.com"}, ""},
		{"off", &KitOptions{GitIdentityConfig: gitIdentityOff}, kitGitPair{}, kitGitIdentityOffText},
		{"no email", &KitOptions{GitIdentityConfig: noEmail}, kitGitPair{}, kitGitIdentityNotFound},
		{"control character", &KitOptions{GitIdentityConfig: control}, kitGitPair{}, kitGitIdentityNotFound},
		{"missing file", &KitOptions{GitIdentityConfig: filepath.Join(dir, "missing")}, kitGitPair{}, "cannot be read"},
		{"folder", &KitOptions{GitIdentityConfig: dir}, kitGitPair{}, "cannot be read"},
		{"large file", &KitOptions{GitIdentityConfig: big}, kitGitPair{}, "cannot be read"},
	} {
		p, reason := te.mi.kitGitIdentitySource(bg, tt.opts)
		if p != tt.want || !strings.Contains(reason, tt.reason) || (tt.reason == "") != (reason == "") {
			t.Errorf("%s: %+v %q, want %+v %q", tt.name, p, reason, tt.want, tt.reason)
		}
		if strings.Contains(reason, dir) {
			t.Errorf("%s: the reason names the path: %q", tt.name, reason)
		}
	}
	te.mi.gitIdentity = func(context.Context) (string, string) { return "Only Name", "" }
	if _, reason := te.mi.kitGitIdentitySource(bg, nil); reason != kitGitIdentityNotFound {
		t.Errorf("daemon user with no email: %q", reason)
	}
}

// TestKitGitIdentity checks git-identity@1 from the create to a recreate:
// the guest gets the pair of the source at the create, keeps it when the
// source changes, gets no identity of the daemon outside the type, and
// loses it at a recreate without the type.
func TestKitGitIdentity(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	src := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(src, []byte("[user]\n\tname = \"Kit TCK \\\"Author\\\"; $(false)\"\n\temail = first@example.invalid\n[alias]\n\tleak = !false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ref := writeRuntimeKitLayout(t, nil, kitCap(t, "git-identity@1", false))
	plain := writeRuntimeKitLayout(t, nil, kitCap(t, "long-running@1", false))
	grantKit(te, ref)
	grantKit(te, plain)
	sb := te.create(CreateRequest{Agent: "shell", Name: "gi", Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: &KitOptions{GitIdentityConfig: src}})
	g := te.setKitGuest(sb.ID, nil)
	g.mu.Lock()
	g.features = append(g.features, guestproto.FeatureKitGitIdentity)
	g.mu.Unlock()
	te.mustOp(te.m.Start(bg, "gi"))
	want := guestproto.KitGitIdentity{Name: `Kit TCK "Author"; $(false)`, Email: "first@example.invalid"}
	check := func(when string) {
		t.Helper()
		sp := te.drv.spec(sb.ID)
		if sp.Guest.Kit == nil || sp.Guest.Kit.GitIdentity == nil || *sp.Guest.Kit.GitIdentity != want {
			t.Fatalf("%s: Git identity %+v", when, sp.Guest.Kit)
		}
		if sp.Guest.GitName != "" || sp.Guest.GitEmail != "" {
			t.Errorf("%s: the guest also got the identity of the daemon", when)
		}
		if err := sp.Guest.Kit.Validate(); err != nil {
			t.Errorf("%s: %v", when, err)
		}
	}
	check("first start")
	pin := filepath.Join(te.paths.SandboxDataDir(sb.ID), kitGitIdentityFile)
	if fi, err := os.Stat(pin); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("pin file: %v %v", fi, err)
	}

	// A change of the source has no effect on this sandbox.
	if err := os.WriteFile(src, []byte("[user]\n\tname = Second\n\temail = second@example.invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Stop(bg, "gi", time.Second))
	te.mustOp(te.m.Start(bg, "gi"))
	check("restart")
	te.mustOp(te.m.Stop(bg, "gi", time.Second))
	te.mustOp(te.m.Recreate(bg, "gi", RecreateRequest{}))
	if te.get("gi").State != StateRunning {
		te.mustOp(te.m.Start(bg, "gi"))
	}
	check("recreate")
	te.mustOp(te.m.Stop(bg, "gi", time.Second))

	// A recreate without the type removes the pin and the identity.
	te.mustOp(te.m.Recreate(bg, "gi", RecreateRequest{Kits: []kits.RefArgs{{Ref: plain}}}))
	if _, err := os.Stat(pin); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the pin stays: %v", err)
	}
	if te.get("gi").State != StateRunning {
		te.mustOp(te.m.Start(bg, "gi"))
	}
	if sp := te.drv.spec(sb.ID); sp.Guest.Kit.GitIdentity != nil || sp.Guest.GitName != "" {
		t.Errorf("without git-identity@1: %+v, %q", sp.Guest.Kit.GitIdentity, sp.Guest.GitName)
	}
}

// TestKitGitIdentityRefused checks a source with no identity: a required
// request stops the create and names the type, an optional request is
// skipped and recorded, and "off" turns the identity off.
func TestKitGitIdentityRefused(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	noEmail := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(noEmail, []byte("[user]\n\tname = secret-name-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	required := writeRuntimeKitLayout(t, nil, kitCap(t, "git-identity@1", false))
	optional := writeRuntimeKitLayout(t, nil, kitCap(t, "long-running@1", false), kitCap(t, "git-identity@1", true))
	grantKit(te, required)
	grantKit(te, optional)
	for _, opts := range []*KitOptions{{GitIdentityConfig: noEmail}, {GitIdentityConfig: gitIdentityOff}} {
		e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "req", Kits: []kits.RefArgs{{Ref: required}}, KitOptions: opts})),
			CodeInvalid, ReasonKitCapabilityUnsupported)
		if !strings.Contains(e.Message, "git-identity@1") || strings.Contains(e.Message, "secret-name-value") || strings.Contains(e.Message, noEmail) {
			t.Errorf("%s: message %q", opts.GitIdentityConfig, e.Message)
		}
		if !strings.Contains(e.Hint, "--reject-capability git-identity@1") {
			t.Errorf("%s: hint %q", opts.GitIdentityConfig, e.Hint)
		}
	}
	sb, _, kc := startKitBoxWith(te, "opt", optional, &KitOptions{GitIdentityConfig: gitIdentityOff})
	if kc.GitIdentity != nil || te.drv.spec(sb.ID).Guest.GitName != "" {
		t.Errorf("a skipped request: %+v", kc.GitIdentity)
	}
	if !kitSkipped(te, "opt", "git-identity@1") {
		t.Error("the kit state does not record the skip")
	}
}

// startKitBoxWith is startKitBox with kit options.
func startKitBoxWith(te *testEnv, name, ref string, opts *KitOptions) (*Sandbox, *fakeGuest, *guestproto.KitConfig) {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "shell", Name: name, Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: opts})
	g := te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, name))
	kc := te.drv.spec(sb.ID).Guest.Kit
	if kc == nil {
		te.t.Fatal("the guest config has no kit part")
	}
	return sb, g, kc
}

// TestKitHostError checks the error of a withheld type, and that other
// errors stay.
func TestKitHostError(t *testing.T) {
	other := errors.New("other")
	if got := kitHostError(other, map[string]string{"ssh-agent@1": kitSSHUnavailable}); got != other {
		t.Errorf("other error: %v", got)
	}
	ke := &kits.Error{Reason: kits.ReasonCapabilityUnsupported, Types: []string{"ssh-agent@1", "volume@1"}, Message: "m"}
	if got := kitHostError(ke, map[string]string{"ssh-agent@1": kitSSHUnavailable}); got != error(ke) {
		t.Errorf("a type that the host did not withhold: %v", got)
	}
	ke.Types = []string{"git-identity@1", "ssh-agent@1"}
	got := kitHostError(ke, map[string]string{"ssh-agent@1": kitSSHOrgOff, "git-identity@1": kitGitIdentityNotFound})
	var e *Error
	if !errors.As(got, &e) || e.Code != CodeInvalid || e.Reason != kits.ReasonCapabilityUnsupported {
		t.Fatalf("error %v", got)
	}
	for _, s := range []string{"com.docker.sandbox/git-identity@1 (", "com.docker.sandbox/ssh-agent@1 (the organisation"} {
		if !strings.Contains(e.Message, s) {
			t.Errorf("message %q does not have %q", e.Message, s)
		}
	}
	for _, s := range []string{"administrator", "--kit-git-identity-config", "--reject-capability git-identity@1 --reject-capability ssh-agent@1"} {
		if !strings.Contains(e.Hint, s) {
			t.Errorf("hint %q does not have %q", e.Hint, s)
		}
	}
	// The hint gives advice only for the types that the error names.
	ke.Types = []string{"open-url@1"}
	got = kitHostError(ke, map[string]string{"open-url@1": "no program", "ssh-agent@1": kitSSHUnavailable, "git-identity@1": kitGitIdentityNotFound})
	if !errors.As(got, &e) {
		t.Fatalf("error %v", got)
	}
	if !strings.Contains(e.Message, "com.docker.sandbox/open-url@1 (no program)") {
		t.Errorf("message %q", e.Message)
	}
	if e.Hint != "Turn the capability off: --reject-capability open-url@1." {
		t.Errorf("hint %q", e.Hint)
	}
	if kitHostError(nil, map[string]string{"ssh-agent@1": "x"}) != nil {
		t.Error("no error became an error")
	}
}
