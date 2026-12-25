package cli

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// kitAskHarness returns a harness with a daemon that has the approvals
// off, and an inspection with one required and two optional types. The
// kit text is hostile.
func kitAskHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.srv.Lock()
	h.srv.KitsNeedGrant = true
	h.srv.Unlock()
	cp := func(typ, name string, optional bool) api.KitCapability {
		return api.KitCapability{Type: typ, Name: &name, Optional: &optional, Claimed: true, Decision: &api.KitCapabilityDecision{Accepted: true}}
	}
	h.srv.SetKitInspection(&api.KitInspection{
		Kits: []api.Kit{{Ref: "docker.io/acme/kit:1", Digest: "sha256:" + strings.Repeat("ab", 32), DisplayName: ptr("Acme\x1b]0;pwn\a")}},
		Capabilities: []api.KitCapability{
			cp("network-policy@2", "api", false),
			cp("volume@1", "cache", true),
			// One required clipboard, so no answer can turn off the type.
			cp("clipboard@1", "a", true), cp("clipboard@1", "b", false),
			cp("port@1", "web", true),
		},
		Widenings: []api.KitWidening{
			{Kind: "network.runtime.allow", Type: "com.docker.sandbox/network-policy@2", Detail: ptr("api.example.com\u202e")},
			{Kind: "storage.paths", Type: "volume@1", Detail: ptr("/cache")},
		},
		Surface: map[string]any{},
	})
	return h
}

// TestCreateKitGrantQuestion checks the first create with a kit in a
// terminal while the approvals are off: the CLI shows the permissions,
// asks, stores a grant and makes the sandbox.
func TestCreateKitGrantQuestion(t *testing.T) {
	h := kitAskHarness(t)
	h.term.isTerm = true
	h.stdin = strings.NewReader("y\ny\n\n")
	h.mustRun(0, "create", "claude", "--name", "box", "--kit", "acme/kit:1,token=s3cret")
	errs := h.errs()
	for _, want := range []string{
		"The kits of sandbox box ask for new permissions.\n",
		`Kits: Acme\x1b]0;pwn\a`,
		"Reference: acme/kit:1\n",
		`New: network.runtime.allow (network-policy@2): api.example.com\u202e`,
		"Optional: volume@1 (cache), port@1 (web)\n",
		"Allow the new permissions, and store a grant for these kits? [y/N] ",
		"Turn on the optional capability volume@1 (cache)? [y/N] ",
		"Turn on the optional capability port@1 (web)? [y/N] ",
		"sandpit kit revoke ",
	} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr has no %q:\n%s", want, errs)
		}
	}
	if strings.Contains(errs, "s3cret") || strings.Contains(errs, "optional capability clipboard") {
		t.Errorf("stderr:\n%s", errs)
	}
	assertClean(t, "stderr", errs)
	if !strings.Contains(h.out(), "Sandbox box") {
		t.Errorf("stdout %q", h.out())
	}
	reqs := h.srv.KitGrantRequests()
	if len(reqs) != 1 {
		t.Fatalf("%d grant requests", len(reqs))
	}
	r := reqs[0]
	if len(r.Kits) != 1 || r.Kits[0].Args == nil || (*r.Kits[0].Args)["token"] != "s3cret" {
		t.Errorf("grant kits %+v", r.Kits)
	}
	// The grant of mixin kits counts only for the agent of the sandbox.
	if r.Agent == nil || *r.Agent != "claude" {
		t.Errorf("grant agent %v", r.Agent)
	}
	if r.RejectCapabilities == nil || !slices.Equal(*r.RejectCapabilities, []string{"port@1"}) ||
		r.Accept == nil || slices.Contains(*r.Accept, "port@1") || !slices.Contains(*r.Accept, "volume@1") {
		t.Errorf("grant request %+v %+v", r.RejectCapabilities, r.Accept)
	}
	// The second create turns off the same type.
	if got := h.srv.SandboxKitRejects("box"); !slices.Equal(got, []string{"port@1"}) {
		t.Errorf("the create turned off %v", got)
	}

	// The grant covers the kits: the next create does not ask.
	h.stdin = strings.NewReader("")
	h.mustRun(0, "create", "claude", "--name", "box2", "--kit", "acme/kit:1", "--reject-capability", "port@1")
	if strings.Contains(h.errs(), "new permissions") {
		t.Errorf("the second create asks: %q", h.errs())
	}
}

// TestInspectionApprovalNames checks that the question shows the name of each
// kit, and the reference of a kit with no name.
func TestInspectionApprovalNames(t *testing.T) {
	long := strings.Repeat("x", 4*maxKitLine)
	for _, tt := range []struct {
		names []string
		want  string
	}{
		{[]string{"Hello"}, "Hello"},
		{[]string{"Hello", "Tools"}, "Hello, Tools"},
		{[]string{"", "Tools"}, "acme/kit:0, Tools"},
		{[]string{long, "Tools"}, kitCell(long) + ", Tools"},
		{[]string{"", ""}, ""},
	} {
		ins := &api.KitInspection{}
		for i, n := range tt.names {
			ins.Kits = append(ins.Kits, api.Kit{Ref: fmt.Sprintf("acme/kit:%d", i), DisplayName: ptr(n)})
		}
		if got := str(inspectionApproval(nil, ins).DisplayName); got != tt.want {
			t.Errorf("%q: %q, want %q", tt.names, got, tt.want)
		}
	}
}

// TestCreateKitGrantNo checks the answer no, and the cases with no
// question: no terminal and --no-input. No grant is stored.
func TestCreateKitGrantNo(t *testing.T) {
	h := kitAskHarness(t)
	h.term.isTerm = true
	h.stdin = strings.NewReader("\n")
	if code := h.run("create", "claude", "--name", "box", "--kit", "acme/kit:1"); code != exitFailed || !strings.Contains(h.errs(), "you did not approve the permissions") {
		t.Errorf("answer no: exit %d, %q", code, h.errs())
	}
	for _, args := range [][]string{
		{"--no-input", "create", "claude", "--name", "box", "--kit", "acme/kit:1"},
		{"create", "claude", "--name", "box", "--kit", "acme/kit:1"},
	} {
		h.term.isTerm = args[0] == "--no-input"
		h.stdin = strings.NewReader("y\ny\ny\n")
		if code := h.run(args...); code != exitSandpit || !strings.Contains(h.errs(), "sandpit kit grant acme/kit:1") || strings.Contains(h.errs(), "[y/N]") {
			t.Errorf("%q: exit %d, %q", args, code, h.errs())
		}
	}
	if n := len(h.srv.KitGrantRequests()); n != 0 {
		t.Errorf("%d grants", n)
	}
}

// TestCreateKitApprovalNotAskedAgain checks that a denied approval of the
// daemon does not start a second question.
func TestCreateKitApprovalNotAskedAgain(t *testing.T) {
	h := kitAskHarness(t)
	setKitApprovals(h, kitApproval("ap-kit"))
	h.term.isTerm = true
	h.stdin = strings.NewReader("n\ny\ny\ny\n")
	if code := h.run("create", "claude", "--name", "box", "--kit", "acme/kit:1"); code != exitSandpit || strings.Contains(h.errs(), "store a grant for these kits") {
		t.Errorf("exit %d, %q", code, h.errs())
	}
}

// TestRecreateKitGrantQuestion checks the same question for a recreate
// with new kits.
func TestRecreateKitGrantQuestion(t *testing.T) {
	h := kitAskHarness(t)
	h.term.isTerm = true
	h.stdin = strings.NewReader("y\ny\ny\n")
	h.mustRun(0, "create", "claude", "--name", "box", "--kit", "acme/kit:1")
	h.stdin = strings.NewReader("y\ny\ny\n")
	h.mustRun(0, "recreate", "box", "--kit", "acme/other:1")
	if n := len(h.srv.KitGrants()); n != 2 || !strings.Contains(h.errs(), "Stored grant ") {
		t.Errorf("%d grants, stderr %q", n, h.errs())
	}
}

// TestEnvUpKitGrantQuestion checks that env up asks the same question for
// the kits of an entry while the approvals are off, with the key of the
// entry before the progress. With the answer no, no sandbox stays, and with
// no terminal the hint gives the command that stores a grant.
func TestEnvUpKitGrantQuestion(t *testing.T) {
	h := kitAskHarness(t)
	h.wd = h.workspace("proj")
	h.writeEnv(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    name: box\n    kits: [acme/kit:1]\n")
	if code := h.run("env", "up", "--yes"); code != exitSandpit || !strings.Contains(h.errs(), "sandpit kit grant acme/kit:1") || strings.Contains(h.errs(), "store a grant for these kits") {
		t.Errorf("no terminal: exit %d, %q", code, h.errs())
	}
	h.term.isTerm = true
	h.stdin = strings.NewReader("\n")
	if code := h.run("env", "up"); code != exitFailed || !strings.Contains(h.errs(), "you did not approve the permissions") {
		t.Errorf("answer no: exit %d, %q", code, h.errs())
	}
	if n, sb := len(h.srv.KitGrantRequests()), h.envSandboxes(); n != 0 || len(sb) != 0 {
		t.Fatalf("%d grants, sandboxes %v", n, sb)
	}
	h.stdin = strings.NewReader("y\ny\n\n")
	h.mustRun(0, "env", "up")
	if n, sb := len(h.srv.KitGrantRequests()), h.envSandboxes(); n != 1 || !slices.Equal(sb, []string{"box"}) {
		t.Errorf("%d grants, sandboxes %v, stderr %q", n, sb, h.errs())
	}
	if got := h.srv.SandboxKitRejects("box"); !slices.Equal(got, []string{"port@1"}) {
		t.Errorf("the create turned off %v", got)
	}
	if strings.Contains(h.errs(), "Creating the sandbox: ") {
		t.Errorf("a progress line has no key of the entry:\n%s", h.errs())
	}
	h.stdin = strings.NewReader("")
	h.mustRun(0, "env", "up")
	if !strings.Contains(h.out(), "unchanged") {
		t.Errorf("the second env up: %q", h.out())
	}
}
