package cli

import (
	"maps"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// setAccounts gives the fake daemon secrets of the accounts work and home.
func setAccounts(h *harness) {
	h.srv.Lock()
	defer h.srv.Unlock()
	for _, s := range [][2]string{{"account_work", "anthropic"}, {"account_work", "github"}, {"account_home", "github"}, {"global", "openai"}} {
		h.srv.Secrets[s[0]+"/"+s[1]] = api.Secret{Scope: s[0], Name: s[1], Kind: api.SecretKindService}
	}
}

func TestCreateAccount(t *testing.T) {
	h := newHarness(t)
	setAccounts(h)
	for i, tc := range []struct {
		flags []string
		want  map[string]string
	}{
		{nil, nil},
		{[]string{"--account", "work"}, map[string]string{"anthropic": "work", "github": "work"}},
		{[]string{"--account", "github=home"}, map[string]string{"github": "home"}},
		{[]string{"--account", "work", "--account", "github=home"}, map[string]string{"anthropic": "work", "github": "home"}},
		{[]string{"--account", "work,home", "--account", "github=home"}, map[string]string{"anthropic": "work", "github": "home"}},
	} {
		for _, verb := range [][]string{{"create"}, {"run", "--detach"}} {
			args := append(append(verb, "claude", h.workspace(verb[0]+string(rune('a'+i)))), tc.flags...)
			h.mustRun(0, args...)
			var req api.SandboxCreate
			h.body("POST", "/v1/sandboxes", &req)
			var got map[string]string
			if req.Accounts != nil {
				got = *req.Accounts
			}
			if !maps.Equal(got, tc.want) || (req.Accounts == nil) != (tc.want == nil) {
				t.Errorf("%v: accounts %v, want %v", args, got, tc.want)
			}
		}
	}
	n := len(h.srv.RequestsTo("POST", "/v1/sandboxes"))
	for _, tc := range []struct {
		flag string
		code int
		want string
	}{
		{"nosuch", 125, "the account nosuch has no secret"},
		{"work,home", 125, "the accounts work and home both have a secret github"},
		{"Work", 125, "bad --account"},
		{"=work", 125, "bad --account"},
		{"github=", 125, "bad --account"},
		{"github=a,github=b", 125, "two accounts for github"},
		{"", 125, "needs the name of an account"},
	} {
		if code := h.run("create", "claude", h.workspace("bad"), "--account", tc.flag); code != tc.code || !strings.Contains(h.errs(), tc.want) {
			t.Errorf("--account %q: exit %d, %q", tc.flag, code, h.errs())
		}
	}
	if got := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); got != n {
		t.Errorf("%d create requests after the errors", got-n)
	}
}

// TestRunAccountExisting checks that run does not use a sandbox that has
// other accounts.
func TestRunAccountExisting(t *testing.T) {
	h := newHarness(t)
	setAccounts(h)
	ws := h.workspace("app")
	h.srv.AddSandbox(api.Sandbox{Name: "claude-app", Agent: "claude", Workspace: &ws, State: api.SandboxStateRunning, Accounts: &map[string]string{"github": "home"}})
	h.mustRun(0, "run", "claude", ws, "--detach", "--account", "home")
	if strings.Contains(h.errs(), "Warning") {
		t.Errorf("stderr %q", h.errs())
	}
	h.mustRun(0, "run", "claude", ws, "--detach")
	if code := h.run("run", "claude", ws, "--detach", "--account", "work"); code != 125 ||
		!strings.Contains(h.errs(), "sandbox claude-app exists, and it does not use the account work for anthropic") || !strings.Contains(h.errs(), "give another --name") {
		t.Errorf("another account: exit %d, %q", code, h.errs())
	}
	if code := h.run("create", "claude", ws, "--account", "work"); code != 125 ||
		!strings.Contains(h.errs(), "sandbox claude-app exists with other options: --account anthropic=work, github=work (it has github=home)") || strings.Contains(h.errs(), "sandpit update") {
		t.Errorf("create with another account: exit %d, %q", code, h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Errorf("%d create requests", n)
	}
	h.mustRun(0, "inspect", "claude-app", "--format", "table")
	if got := inspectRow(h.out(), "Accounts:"); got != "github=home" {
		t.Errorf("inspect: %q in %q", got, h.out())
	}
}

// TestCreateSSHAgentWarnings checks the warnings about the SSH agent of the
// host at create.
func TestCreateSSHAgentWarnings(t *testing.T) {
	h := newHarness(t)
	// With a credential, create gives no warning about a missing one.
	h.srv.Secrets["global/anthropic"] = api.Secret{Scope: "global", Name: "anthropic", Kind: api.SecretKindService}
	create := func(name string, key string) string {
		t.Helper()
		h.mustRun(0, "create", "claude", h.workspace(name), "--ssh-agent", "--ssh-key", key)
		return h.errs()
	}
	// An older daemon does not tell about its agent.
	if errs := create("a", "me@laptop"); strings.Contains(errs, "Warning") {
		t.Errorf("no information: %q", errs)
	}
	h.srv.Lock()
	h.srv.Info.SshAgent = &api.SSHAgentInfo{Socket: ptr("/run/agent.sock"), Error: ptr("the SSH agent does not answer")}
	h.srv.Unlock()
	if errs := create("b", "me@laptop"); !strings.Contains(errs, "Warning: the daemon has no SSH agent to forward, so SSH does not work with your keys in the sandbox: the SSH agent does not answer. Make sure that the SSH agent runs") ||
		strings.Contains(errs, "restart the sandbox") { // The daemon connects to the agent for each guest connection.
		t.Errorf("no agent: %q", errs)
	}
	h.srv.Lock()
	h.srv.Info.SshAgent = &api.SSHAgentInfo{Available: true, Socket: ptr("/run/agent.sock"), Keys: &[]api.SSHKey{{Fingerprint: ptr(testFP1), Comment: ptr("me@laptop")}}}
	h.srv.Unlock()
	for i, key := range []string{"me@laptop", testFP1} {
		if errs := create("c"+string(rune('0'+i)), key); strings.Contains(errs, "Warning") {
			t.Errorf("%s: %q", key, errs)
		}
	}
	if errs := create("d", "you@laptop"); !strings.Contains(errs, "Warning: the SSH agent of the host has no key for --ssh-key you@laptop, so the sandbox cannot use it.") {
		t.Errorf("no key: %q", errs)
	}
	// With no --ssh-agent, the CLI does not ask.
	h.mustRun(0, "create", "claude", h.workspace("e"))
	if strings.Contains(h.errs(), "Warning") {
		t.Errorf("no forwarding: %q", h.errs())
	}
}

// TestDoctorSecrets checks the lines of doctor for the secrets.
func TestDoctorSecrets(t *testing.T) {
	h := newHarness(t)
	h.probes = newFakeHost(t).probes(t)
	line := func(name string) string {
		t.Helper()
		h.mustRun(0, "doctor")
		for _, l := range strings.Split(h.out(), "\n") {
			if strings.Contains(l, " "+name+" ") {
				return l
			}
		}
		return ""
	}
	if got := line("secrets"); got != "" {
		t.Errorf("no secret: %q", got)
	}
	setAccounts(h)
	if got := line("secrets"); !strings.HasPrefix(got, "ok") || !strings.Contains(got, "4 secrets") {
		t.Errorf("good secrets: %q", got)
	}
	h.srv.Lock()
	s := h.srv.Secrets["account_work/github"]
	s.Status = &api.SecretStatus{State: api.SecretStateRejected, Message: "api.github.com refused the credential with HTTP 401.", Hint: ptr("To set a new value, run: sandpit secret set github --account work")}
	h.srv.Secrets["account_work/github"] = s
	h.srv.Unlock()
	if got := line("secret github"); !strings.HasPrefix(got, "warn") || !strings.Contains(got, "for account work: api.github.com refused the credential with HTTP 401.") {
		t.Errorf("refused: %q", got)
	}
	if !strings.Contains(h.out(), "sandpit secret set github --account work") {
		t.Errorf("no hint: %q", h.out())
	}
}

// TestMCPAddNoSandbox checks the warning for a definition of a sandbox that
// does not exist.
func TestMCPAddNoSandbox(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Id: "0123456789ab", Name: "claude-app", Agent: "claude"})
	h.mustRun(0, "mcp", "add", "one", "https://example.com/mcp", "--sandbox", "claude-app")
	if strings.Contains(h.errs(), "no sandbox") {
		t.Errorf("stderr %q", h.errs())
	}
	h.mustRun(0, "mcp", "add", "two", "https://example.com/mcp", "--sandbox", "claude-ap")
	if want := "Warning: no sandbox claude-ap exists. Did you mean claude-app? The definition applies when you make a sandbox with this name. To remove the definition, run: sandpit mcp rm two --sandbox claude-ap"; !strings.Contains(h.errs(), want) {
		t.Errorf("stderr %q", h.errs())
	}
}
