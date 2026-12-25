package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// lastCreate returns the last create request.
func lastCreate(t *testing.T, h *harness) api.SandboxCreate {
	t.Helper()
	reqs := h.srv.RequestsTo("POST", "/v1/sandboxes")
	if len(reqs) == 0 {
		t.Fatal("no create request")
	}
	var req api.SandboxCreate
	if err := json.Unmarshal(reqs[len(reqs)-1].Body, &req); err != nil {
		t.Fatal(err)
	}
	return req
}

func TestCreateOptions(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	h.mustRun(0, "run", "shell", ws, "-d", "-w", "packages/api", "--pull", "always",
		"--allow-network", "a.example,b.example:443", "--allow-network", "10.0.0.0/8:22", "--deny-network", "*.ads.example")
	req := lastCreate(t, h)
	if str(req.Workdir) != "packages/api" || req.Pull == nil || *req.Pull != api.SandboxCreatePullAlways ||
		!slices.Equal(strs(req.AllowNetwork), []string{"a.example", "b.example:443", "10.0.0.0/8:22"}) ||
		!slices.Equal(strs(req.DenyNetwork), []string{"*.ads.example"}) {
		t.Fatalf("the request %+v", req)
	}
	h.srv.Lock()
	rules := len(h.srv.Rules)
	h.srv.Unlock()
	if n := len(h.srv.RequestsTo("POST", "/v1/policy/rules")); n != 0 {
		t.Errorf("a create sent %d rule requests", n)
	}

	// The sandbox exists: the rules apply, and the other options do not.
	h.mustRun(0, "run", "shell", ws, "-d", "--allow-network", "c.example", "--deny-network", "d.example")
	if strings.Contains(h.errs(), "no effect") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.srv.Lock()
	added := slices.Clone(h.srv.Rules[rules:])
	h.srv.Unlock()
	if len(added) != 2 || added[0].Decision != api.RuleDecisionDeny || added[0].Hosts[0] != "d.example" ||
		added[1].Decision != api.RuleDecisionAllow || str(added[1].Sandbox) != "shell-app" {
		t.Fatalf("the new rules %+v", added)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-w", "x"}, "--workdir x"},
		{[]string{"--pull", "always"}, "--pull always"},
		{[]string{"-e", "A=1"}, "--env"},
	} {
		h.mustRun(0, append([]string{"run", "shell", ws, "-d"}, tc.args...)...)
		if !strings.Contains(h.errs(), "sandbox shell-app exists, so these options have no effect: "+tc.want) {
			t.Errorf("%q: stderr = %q", tc.args, h.errs())
		}
	}
	// The sandbox has this start folder, and a sandbox that exists pulls
	// nothing.
	h.mustRun(0, "run", "shell", ws, "-d", "-w", "packages/api", "--pull", "never")
	if strings.Contains(h.errs(), "no effect") {
		t.Errorf("stderr = %q", h.errs())
	}

	h.mustRun(125, "create", "shell", h.workspace("two"), "--pull", "sometimes")
	if !strings.Contains(h.errs(), `unknown --pull "sometimes": use always, missing or never`) {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(125, "create", "shell", h.workspace("two"), "--pull", "always", "--kit", "ghcr.io/acme/kit:1")
	if !strings.Contains(h.errs(), "--pull does not work with --kit") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// TestRunNoFolder checks the hint for a task that the user gave as the
// folder.
func TestRunNoFolder(t *testing.T) {
	h := newHarness(t)
	const folder = "Give a folder that exists."
	const prompt = "To give the agent a task, use --prompt."
	h.mustRun(125, "run", "claude", "fix the failing test")
	if e := h.errs(); !strings.Contains(e, folder) || !strings.Contains(e, prompt) {
		t.Errorf("run: stderr = %q", e)
	}
	for _, args := range [][]string{{"create", "claude", "no-folder"}, {"task", "run", "-C", "no-folder", "Fix it"}} {
		h.mustRun(125, args...)
		if e := h.errs(); !strings.Contains(e, folder) || strings.Contains(e, prompt) || strings.Contains(e, "argument") {
			t.Errorf("%s: stderr = %q", args[0], e)
		}
	}
}

// TestCreateOptionsOldDaemon checks the error for a daemon that does not
// know a field of the create request.
func TestCreateOptionsOldDaemon(t *testing.T) {
	h := newHarness(t)
	h.srv.Lock()
	h.srv.UnknownFields = []string{"ports", "workdir", "pull", "allow_network", "deny_network"}
	h.srv.Unlock()
	for _, args := range [][]string{{"--publish", "80"}, {"--workdir", "x"}, {"--pull", "always"}, {"--allow-network", "a.example"}, {"--deny-network", "a.example"}} {
		h.mustRun(125, append([]string{"create", "shell", h.workspace("app")}, args...)...)
		if !strings.Contains(h.errs(), "the daemon is older than this CLI and cannot use "+args[0]) {
			t.Errorf("%q: stderr = %q", args, h.errs())
		}
	}
}

// Run and create refuse a bad name before they tell that they create the
// sandbox, and before they send a request.
func TestCreateBadName(t *testing.T) {
	for name, want := range map[string]string{
		"Bad Name":              `the sandbox name "Bad Name" is not valid`,
		"x\x1b[2J":              `is not valid`,
		"-bad":                  `is not valid`,
		"x..y":                  `is not valid`,
		"a":                     `must have 2 to 63 characters`,
		strings.Repeat("a", 64): `must have 2 to 63 characters`,
		"Default":               `is reserved`,
		"0123456789ab":          `looks like a sandbox ID`,
	} {
		for _, args := range [][]string{{"run", "claude", "--name", name}, {"run", "--name", name, "claude", "--detach"}, {"create", "claude", "--name", name}} {
			h := newHarness(t)
			if code := h.run(args...); code != exitSandpit || !strings.Contains(h.errs(), want) {
				t.Errorf("%q: exit %d, stderr %q, want %q", args, code, h.errs(), want)
			}
			if strings.Contains(h.errs(), "Creating") || strings.Contains(h.errs(), "\x1b[2J") {
				t.Errorf("%q: stderr %q", args, h.errs())
			}
			if n := h.creates(); n != 0 {
				t.Errorf("%q sent %d create requests", args, n)
			}
		}
	}
}
