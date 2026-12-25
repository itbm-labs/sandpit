package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// setSecret puts a secret of a service into the global scope of the fake.
// oauth is the login of the secret, or nil for an API key.
func (h *harness) setSecret(service string, oauth *api.SecretOAuth) {
	h.t.Helper()
	h.srv.Lock()
	defer h.srv.Unlock()
	h.srv.Secrets["global/"+service] = api.Secret{Scope: "global", Name: service, Kind: api.SecretKindService, Oauth: oauth}
}

// allServices makes the fake offer the services that the agents use, as the
// daemon does. The fake offers three of them.
func (h *harness) allServices() {
	h.t.Helper()
	h.srv.Lock()
	defer h.srv.Unlock()
	h.srv.Services = append(h.srv.Services, api.Service{Name: "google", LoginMethods: &[]api.SecretLoginMethod{api.SecretLoginMethodBrowser}})
	for _, n := range []string{"copilot", "kiro", "groq", "openrouter"} {
		h.srv.Services = append(h.srv.Services, api.Service{Name: n})
	}
}

// creates returns the number of create requests.
func (h *harness) creates() int { return len(h.srv.RequestsTo("POST", "/v1/sandboxes")) }

// sentKey returns the value of the last PUT of the secret of a service in
// the global scope, or "".
func (h *harness) sentKey(service string) string {
	reqs := h.srv.RequestsTo("PUT", "/v1/secrets/global/"+service)
	if len(reqs) == 0 {
		return ""
	}
	var v api.SecretValue
	if err := json.Unmarshal(reqs[len(reqs)-1].Body, &v); err != nil {
		h.t.Fatal(err)
	}
	return v.Value
}

// TestCreateNoCredential checks the warning of create for an agent with no
// credential, with no terminal: it names the commands, and the create goes
// on.
func TestCreateNoCredential(t *testing.T) {
	const (
		login = "sandpit secret login "
		set   = "sandpit secret set "
	)
	expired := &api.SecretOAuth{Provider: "anthropic", NeedsLogin: true}
	works := &api.SecretOAuth{Provider: "anthropic"}
	for _, c := range []struct {
		name  string
		agent string
		args  []string
		setup func(h *harness)
		// want are parts of the warning. No parts mean no warning.
		want []string
		not  []string
	}{
		{name: "claude", agent: "claude", want: []string{"the agent claude has no credential", login + "anthropic", set + "anthropic"}},
		{name: "codex", agent: "codex", want: []string{login + "openai", set + "openai"}},
		{name: "gemini", agent: "gemini", want: []string{login + "google", "set a paid API key with: " + set + "google", "Standard or Enterprise licence"}},
		{name: "copilot", agent: "copilot", want: []string{set + "copilot", "Copilot Requests"}, not: []string{login}},
		{name: "kiro", agent: "kiro", want: []string{set + "kiro"}, not: []string{login}},
		{name: "opencode", agent: "opencode", want: []string{"no API key of a model provider", set + "anthropic", "openrouter"}, not: []string{login}},
		{name: "shell", agent: "shell"},
		{name: "key", agent: "claude", setup: func(h *harness) { h.setSecret("anthropic", nil) }},
		{name: "login", agent: "claude", setup: func(h *harness) { h.setSecret("anthropic", works) }},
		{name: "expired login", agent: "claude", setup: func(h *harness) { h.setSecret("anthropic", expired) }, want: []string{"the login of the service anthropic does not work any more", login + "anthropic"}},
		// Only the agent of the service can use a login.
		{name: "login of another agent", agent: "opencode", setup: func(h *harness) { h.setSecret("anthropic", works) }, want: []string{"no API key"}},
		{name: "key of one provider", agent: "opencode", setup: func(h *harness) { h.setSecret("groq", nil) }},
		{name: "secret of another service", agent: "claude", setup: func(h *harness) { h.setSecret("github", nil) }, want: []string{set + "anthropic"}},
		{name: "secret of another sandbox", agent: "claude", setup: func(h *harness) {
			h.srv.Secrets["box/anthropic"] = api.Secret{Scope: "box", Name: "anthropic", Kind: api.SecretKindService}
		}, want: []string{set + "anthropic"}},
		{name: "custom secret", agent: "claude", setup: func(h *harness) {
			h.srv.Secrets["global/mine"] = api.Secret{Scope: "global", Name: "mine", Kind: api.SecretKindCustom, Env: &[]string{"ANTHROPIC_API_KEY"}}
		}},
		{name: "key in the environment", agent: "claude", args: []string{"--env", "ANTHROPIC_API_KEY=x"}},
		{name: "another provider", agent: "claude", args: []string{"--env", "CLAUDE_CODE_USE_BEDROCK=1"}},
		{name: "quiet", agent: "claude", args: []string{"-q"}, want: []string{set + "anthropic"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.allServices()
			if c.setup != nil {
				c.setup(h)
			}
			h.mustRun(0, append([]string{"create", c.agent, h.workspace("app")}, c.args...)...)
			if h.creates() != 1 {
				t.Errorf("%d creates", h.creates())
			}
			if len(c.want) == 0 && strings.Contains(h.errs(), "Warning") {
				t.Errorf("a warning: %q", h.errs())
			}
			for _, w := range c.want {
				if !strings.Contains(h.errs(), w) {
					t.Errorf("stderr has no %q: %q", w, h.errs())
				}
			}
			for _, w := range c.not {
				if strings.Contains(h.errs(), w) {
					t.Errorf("stderr has %q: %q", w, h.errs())
				}
			}
			if strings.Contains(h.errs(), "Choice") {
				t.Errorf("a question with no terminal: %q", h.errs())
			}
		})
	}
}

// TestCreateFileAgentCredential checks the warning for an agent of an agent
// file, also in a terminal, where the CLI asks nothing.
func TestCreateFileAgentCredential(t *testing.T) {
	const (
		set  = "sandpit secret set "
		head = "version: 1\nname: mine\n"
		own  = head + "image: example.com/mine:1\ncommand: [mine]\n"
	)
	for _, c := range []struct {
		name, file string
		secret     string
		args       []string
		want       []string
	}{
		{name: "one service", file: own + "services: [openai]\n", want: []string{"the agent mine has no credential: the host has no secret for the service openai. Set an API key with: " + set + "openai\n"}},
		{name: "two services", file: own + "services: [github, anthropic, openai]\n", want: []string{"any of the services anthropic, openai. ", set + "anthropic\n"}},
		{name: "a key", file: own + "services: [anthropic, openai]\n", secret: "openai"},
		{name: "a key of github only", file: own + "services: [anthropic, github]\n", secret: "github", want: []string{set + "anthropic\n"}},
		{name: "github", file: own + "services: [github]\n", want: []string{set + "github\n"}},
		{name: "no services", file: own},
		{name: "a key in the environment", file: own + "services: [openai]\n", args: []string{"--env", "OPENAI_API_KEY=x"}},
		{name: "extends claude", file: head + "extends: claude\n", want: []string{"sandpit secret login anthropic", set + "anthropic\n"}},
		{name: "extends claude with a key", file: head + "extends: claude\n", secret: "anthropic"},
		{name: "extends claude with another provider", file: head + "extends: claude\n", args: []string{"--env", "CLAUDE_CODE_USE_BEDROCK=1"}},
		{name: "extends claude with another provider in the file", file: head + "extends: claude\nenv:\n  CLAUDE_CODE_USE_BEDROCK: \"1\"\n"},
		{name: "extends copilot with another service", file: head + "extends: copilot\nservices: [openai]\n", want: []string{"Set an API key with: " + set + "openai\n"}},
		{name: "extends the shell", file: head + "extends: shell\n"},
	} {
		for _, terminal := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%v", c.name, terminal), func(t *testing.T) {
				h := newHarness(t)
				h.allServices()
				h.srv.AddAgentFile(c.file)
				h.term.isTerm = terminal
				if c.secret != "" {
					h.setSecret(c.secret, nil)
				}
				h.mustRun(0, append([]string{"create", "mine", h.workspace("app")}, c.args...)...)
				if n := h.creates(); n != 1 {
					t.Errorf("%d creates", n)
				}
				if len(c.want) == 0 && strings.Contains(h.errs(), "credential") {
					t.Errorf("a warning: %q", h.errs())
				}
				hasAll(t, "stderr", h.errs(), c.want...)
				if strings.Contains(h.errs(), "Choice") {
					t.Errorf("a question: %q", h.errs())
				}
			})
		}
	}
}

// create returns a sandbox that exists, so it does not look for the
// credential. A daemon that does not list the secrets gives no warning.
func TestCreateCredentialSkipped(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	h.mustRun(0, "create", "claude", ws)
	h.mustRun(0, "create", "claude", ws)
	if strings.Contains(h.errs(), "credential") {
		t.Errorf("stderr for a sandbox that exists: %q", h.errs())
	}
	h = newHarness(t)
	h.srv.Lock()
	h.srv.FailSecrets = &api.Error{Code: "forbidden", Message: "the token has no scope for the secrets"}
	h.srv.Unlock()
	h.mustRun(0, "create", "claude", h.workspace("app"))
	if strings.Contains(h.errs(), "credential") {
		t.Errorf("stderr with no list: %q", h.errs())
	}
}

// TestCreateOffersCredential checks the choices in a terminal.
func TestCreateOffersCredential(t *testing.T) {
	const key = "sk-ant-api03-VERYSECRET"
	ask := func(t *testing.T, agent, answers string, setup func(h *harness)) (*harness, int) {
		t.Helper()
		h := newHarness(t)
		h.allServices()
		withDisplay(h)
		fakeOpener(t, h, false)
		h.term.isTerm = true
		h.term.password = key
		h.stdin = strings.NewReader(answers)
		if setup != nil {
			setup(h)
		}
		code := h.run("create", agent, h.workspace("app"))
		if strings.Contains(h.out()+h.errs(), key) {
			t.Errorf("the output has the key: %q %q", h.out(), h.errs())
		}
		return h, code
	}
	has := func(t *testing.T, h *harness, parts ...string) {
		t.Helper()
		rest := h.errs()
		for _, p := range parts {
			i := strings.Index(rest, p)
			if i < 0 {
				t.Errorf("stderr has no %q in this order: %q", p, h.errs())
				return
			}
			rest = rest[i+len(p):]
		}
	}

	t.Run("login", func(t *testing.T) {
		h, code := ask(t, "claude", "\n", nil)
		has(t, h, "The agent claude needs a credential, and the host has no secret for the service anthropic:",
			"1) Log in on the host (sandpit secret login anthropic)", "2) Set an API key (sandpit secret set anthropic)",
			"3) Continue with no credential", "Choice [1]: ")
		if code != 0 || h.creates() != 1 || loginOp(h) == nil || loginOp(h).State != api.OperationStateSucceeded {
			t.Errorf("exit %d, %d creates, login %+v", code, h.creates(), loginOp(h))
		}
		if !strings.HasPrefix(h.out(), "Secret anthropic is set for global with an OAuth login") {
			t.Errorf("stdout %q", h.out())
		}
	})
	t.Run("key", func(t *testing.T) {
		h, code := ask(t, "claude", "2\n", nil)
		if code != 0 || h.creates() != 1 || h.sentKey("anthropic") != key {
			t.Errorf("exit %d, %d creates, key sent %v", code, h.creates(), h.sentKey("anthropic") != "")
		}
	})
	t.Run("continue", func(t *testing.T) {
		h, code := ask(t, "claude", "7\nx\n3\n", nil)
		has(t, h, "Warning: type a number from 1 to 3", "Warning: type a number from 1 to 3", "Creating the sandbox")
		if code != 0 || h.creates() != 1 || h.sentKey("anthropic") != "" || loginOp(h) != nil {
			t.Errorf("exit %d, %d creates", code, h.creates())
		}
	})
	t.Run("no answer", func(t *testing.T) {
		h, code := ask(t, "claude", "", nil)
		if code != 125 || h.creates() != 0 || !strings.Contains(h.errs(), "--no-input") {
			t.Errorf("exit %d, %d creates, %q", code, h.creates(), h.errs())
		}
		h, code = ask(t, "claude", strings.Repeat("9\n", 20), nil)
		if code != 125 || h.creates() != 0 || strings.Count(h.errs(), "Choice") != maxCredentialAsks {
			t.Errorf("exit %d, %d creates, %q", code, h.creates(), h.errs())
		}
	})
	// The key of this shell. A key is the usual credential of gemini, so the
	// login is last.
	t.Run("shell key", func(t *testing.T) {
		h, code := ask(t, "gemini", "1\n", func(h *harness) { h.env["GEMINI_API_KEY"] = key })
		has(t, h, "1) Use the value of GEMINI_API_KEY in this shell (sandpit secret import-env GEMINI_API_KEY)",
			"2) Set a paid API key", "3) Log in on the host; it needs a Gemini Code Assist Standard or Enterprise licence", "4) Continue")
		if code != 0 || h.sentKey("google") != key {
			t.Errorf("exit %d, key sent %v", code, h.sentKey("google") != "")
		}
	})
	t.Run("token of copilot", func(t *testing.T) {
		h, code := ask(t, "copilot", "1\n", nil)
		has(t, h, `1) Set a fine-grained GitHub token with the "Copilot Requests" permission`, "2) Continue")
		if code != 0 || h.sentKey("copilot") != key {
			t.Errorf("exit %d", code)
		}
	})
	t.Run("provider", func(t *testing.T) {
		h, code := ask(t, "opencode", "nosuch\nopenrouter\n", nil)
		has(t, h, "The services are anthropic, openai, google", "Warning: nosuch is not one of the services", "Type a service")
		if code != 0 || h.sentKey("openrouter") != key || h.creates() != 1 {
			t.Errorf("exit %d, %d creates", code, h.creates())
		}
		h, code = ask(t, "opencode", "\n", nil)
		if code != 0 || h.creates() != 1 {
			t.Errorf("Enter: exit %d, %d creates", code, h.creates())
		}
	})
	// A login that fails: the CLI tells the error, and asks again.
	t.Run("failed login", func(t *testing.T) {
		h, code := ask(t, "claude", "1\n3\n", func(h *harness) {
			h.srv.FailLogin = &api.Error{Code: "unavailable", Message: "the provider said no", Hint: ptr("Try again.")}
		})
		has(t, h, "Warning: the provider said no", "Hint: Try again.", "Choice [1]: ", "Creating the sandbox")
		if code != 0 || h.creates() != 1 {
			t.Errorf("exit %d, %d creates", code, h.creates())
		}
	})
	t.Run("no question", func(t *testing.T) {
		for _, flag := range []string{"--no-input", "--quiet", "--format=json"} {
			h := newHarness(t)
			h.term.isTerm = true
			h.mustRun(0, flag, "create", "claude", h.workspace("app"))
			if strings.Contains(h.errs(), "Choice") || !strings.Contains(h.errs(), "Warning: the agent claude has no credential") {
				t.Errorf("%s: %q", flag, h.errs())
			}
		}
	})
}

// Ctrl-C in the login of the offer ends the command, and makes no sandbox.
func TestCreateOfferCancelled(t *testing.T) {
	h := newHarness(t)
	overSSH(h)
	h.stdin = strings.NewReader("1\n")
	term := &codeTerm{fakeTerm: fakeTerm{isTerm: true}, h: h, block: make(chan struct{})}
	defer close(term.block)
	done := make(chan int, 1)
	ws := h.workspace("app")
	go func() { done <- h.runWithTerm(term, "run", "claude", ws) }()
	waitUntil(t, "the prompt", func() bool { return term.readCount() == 1 })
	waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	if code := <-done; code != 130 || !strings.Contains(h.errs(), "Error: the login was cancelled, so Sandpit did not make a sandbox") {
		t.Errorf("exit %d, %q", code, h.errs())
	}
	if n := h.creates(); n != 0 {
		t.Errorf("%d creates", n)
	}
	if op := loginOp(h); op == nil || op.State != api.OperationStateFailed {
		t.Errorf("login %+v", op)
	}
}

// The daemon also warns about a missing copilot secret. The user gets one
// message.
func TestCopilotWarningOnce(t *testing.T) {
	h := newHarness(t)
	h.srv.Lock()
	h.srv.CreateWarnings = []string{"The copilot service has no secret. Run: sandpit secret set copilot", "another warning"}
	h.srv.Unlock()
	h.mustRun(0, "create", "copilot", h.workspace("app"))
	if n := strings.Count(h.errs(), "sandpit secret set copilot"); n != 1 || !strings.Contains(h.errs(), "Warning: another warning") {
		t.Errorf("%d messages: %q", n, h.errs())
	}
}
