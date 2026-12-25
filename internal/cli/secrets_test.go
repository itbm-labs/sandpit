package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// noValue fails the test when the secret value is in the output or in a
// request other than the PUT of the secret.
func noValue(t *testing.T, h *harness, value string) {
	t.Helper()
	if strings.Contains(h.out(), value) || strings.Contains(h.errs(), value) {
		t.Errorf("the secret value is in the output: stdout %q, stderr %q", h.out(), h.errs())
	}
	h.srv.Lock()
	defer h.srv.Unlock()
	for _, r := range h.srv.Requests {
		if r.Method == "PUT" && strings.HasPrefix(r.Path, "/v1/secrets/") {
			continue
		}
		if strings.Contains(r.Path, value) || strings.Contains(r.Query, value) || strings.Contains(string(r.Body), value) {
			t.Errorf("the secret value is in the request %s %s", r.Method, r.Path)
		}
		for k, vs := range r.Header {
			for _, v := range vs {
				if strings.Contains(v, value) {
					t.Errorf("the secret value is in the header %s of %s %s", k, r.Method, r.Path)
				}
			}
		}
	}
}

func secretValue(h *harness, key string) string {
	h.srv.Lock()
	defer h.srv.Unlock()
	return h.srv.SecretValues[key]
}

// TestSecretPlainStore checks the warning for a secret file that is not
// encrypted: no other store gives it, and the JSON output does not change.
func TestSecretPlainStore(t *testing.T) {
	const warning = "is not encrypted"
	h := newHarness(t)
	set := func(store string, args ...string) {
		t.Helper()
		h.srv.Lock()
		h.srv.Info.SecretStore = store
		h.srv.Unlock()
		h.stdin = strings.NewReader("sk-ant-test-0123456789")
		h.mustRun(0, args...)
	}
	custom := []string{"secret", "set-custom", "mine", "--host", "api.example.com"}
	for _, store := range []string{"keychain", "file+systemd-creds", "file+dpapi"} {
		for _, args := range [][]string{{"secret", "set", "anthropic"}, custom} {
			if set(store, args...); strings.Contains(h.errs(), warning) {
				t.Errorf("%s: %v: stderr %q", store, args, h.errs())
			}
		}
	}
	if set("file", custom...); strings.Count(h.errs(), warning) != 1 {
		t.Errorf("set-custom: stderr %q", h.errs())
	}
	set("file", "--format", "json", "secret", "set", "anthropic")
	if s := h.out() + h.errs(); strings.Contains(s, warning) || !strings.Contains(s, `"store": "file"`) {
		t.Errorf("JSON: %q", s)
	}
}

func TestSecretSetFromStdin(t *testing.T) {
	const value = "sk-ant-test-0123456789"
	h := newHarness(t)
	// stdin is not a terminal, so set reads stdin. One new line at the end
	// goes; other white space stays.
	h.stdin = strings.NewReader(value + "\n")
	h.mustRun(0, "secret", "set", "anthropic")
	if got := secretValue(h, "global/anthropic"); got != value {
		t.Fatalf("stored %q", got)
	}
	if h.out() != "Secret anthropic is set for global in the file store.\n" {
		t.Errorf("output = %q", h.out())
	}
	if want := "Warning: the secret file of the daemon is not encrypted. "; strings.Count(h.errs(), want) != 1 || !strings.Contains(h.errs(), "run: sandpit doctor\n") {
		t.Errorf("stderr = %q", h.errs())
	}
	var body api.SecretValue
	h.body("PUT", "/v1/secrets/global/anthropic", &body)
	if body.Value != value {
		t.Errorf("body value = %q", body.Value)
	}
	noValue(t, h, value)

	h.stdin = strings.NewReader("  spaced\r\n")
	h.mustRun(0, "secret", "set", "openai", "--sandbox", "box", "--value-stdin")
	if got := secretValue(h, "box/openai"); got != "  spaced" {
		t.Errorf("stored %q", got)
	}
	if !strings.Contains(h.errs(), "Restart it if the service is new") {
		t.Errorf("stderr = %q", h.errs())
	}

	h.stdin = strings.NewReader("\n")
	if code := h.run("secret", "set", "anthropic"); code != 125 || !strings.Contains(h.errs(), "the secret is empty") {
		t.Errorf("empty: exit %d, %q", code, h.errs())
	}
	h.stdin = strings.NewReader(strings.Repeat("x", maxSecret+1))
	if code := h.run("secret", "set", "anthropic"); code != 125 || !strings.Contains(h.errs(), "longer than") {
		t.Errorf("too long: exit %d, %q", code, h.errs())
	}
	h.stdin = strings.NewReader(value)
	if code := h.run("secret", "set", "nosuch"); code != 125 || !strings.Contains(h.errs(), `unknown service "nosuch"`) || !strings.Contains(h.errs(), "Hint: sandpit services") {
		t.Errorf("unknown service: exit %d, %q", code, h.errs())
	}
	noValue(t, h, value)
}

func TestSecretSetPrompt(t *testing.T) {
	const value = "ghp_promptvalue42"
	h := newHarness(t)
	h.term.isTerm = true
	h.term.password = "  " + value + " \n"
	h.mustRun(0, "secret", "set", "github")
	if got := secretValue(h, "global/github"); got != value {
		t.Fatalf("stored %q", got)
	}
	if !strings.HasPrefix(h.errs(), "Value for github (no echo): \n") {
		t.Errorf("prompt = %q", h.errs())
	}
	noValue(t, h, value)

	// --no-input in a terminal: no prompt, and a hint with --value-stdin.
	if code := h.run("--no-input", "secret", "set", "github"); code != 125 || !strings.Contains(h.errs(), "Hint: Give the value on stdin: sandpit secret set github --value-stdin < FILE") {
		t.Errorf("--no-input: exit %d, %q", code, h.errs())
	}
}

func TestSecretSetNeverTakesTheValueAsAnArgument(t *testing.T) {
	const value = "sk-live-in-argv-0000"
	h := newHarness(t)
	for _, args := range [][]string{
		{"secret", "set", "anthropic", value},
		{"secret", "set", "anthropic", "--sandbox", "box", value},
		{"secret", "set", "anthropic", "--value", value},
		{"secret", "set", "anthropic", "--value=" + value},
	} {
		code := h.run(args...)
		if code != 125 {
			t.Errorf("%v: exit %d", args[:3], code)
		}
		noValue(t, h, value)
	}
	if n := len(h.srv.RequestsTo("PUT", "/v1/secrets/global/anthropic")); n != 0 {
		t.Errorf("%d PUT requests", n)
	}
	h.mustRun(125, "secret", "set")
}

func TestSecretImportEnv(t *testing.T) {
	const value = "sk-from-env-777"
	h := newHarness(t)
	h.env["ANTHROPIC_API_KEY"] = value
	h.env["MY_TOKEN"] = "tok-123456"
	h.mustRun(0, "secret", "import-env", "ANTHROPIC_API_KEY")
	if got := secretValue(h, "global/anthropic"); got != value {
		t.Fatalf("stored %q", got)
	}
	noValue(t, h, value)
	h.mustRun(0, "secret", "import-env", "MY_TOKEN", "--service", "github", "--sandbox", "box")
	if got := secretValue(h, "box/github"); got != "tok-123456" {
		t.Errorf("stored %q", got)
	}
	noValue(t, h, "tok-123456")

	if code := h.run("secret", "import-env", "UNSET_VAR"); code != 125 || !strings.Contains(h.errs(), "UNSET_VAR is not set") {
		t.Errorf("unset: exit %d, %q", code, h.errs())
	}
	h.env["OTHER"] = "x"
	if code := h.run("secret", "import-env", "OTHER"); code != 125 || !strings.Contains(h.errs(), "no built-in service uses OTHER") || !strings.Contains(h.errs(), "--service SERVICE") {
		t.Errorf("no service: exit %d, %q", code, h.errs())
	}
	if code := h.run("secret", "import-env", "ANTHROPIC_API_KEY=sk-x"); code != 125 || strings.Contains(h.errs(), "sk-x") {
		t.Errorf("a value as the name: exit %d, %q", code, h.errs())
	}
}

func TestSecretLsRmServices(t *testing.T) {
	const value = "sk-list-test-31337"
	h := newHarness(t)
	h.stdin = strings.NewReader(value)
	h.mustRun(0, "secret", "set", "anthropic")
	h.stdin = strings.NewReader(value)
	h.mustRun(0, "secret", "set", "openai", "--sandbox", "box")

	h.mustRun(0, "secret", "ls")
	if !strings.Contains(h.out(), "NAME") || !strings.Contains(h.out(), "api.anthropic.com") || !strings.Contains(h.out(), "box") {
		t.Errorf("ls = %q", h.out())
	}
	noValue(t, h, value)
	h.mustRun(0, "secret", "ls", "-q")
	if h.out() != "openai\nanthropic\n" {
		t.Errorf("ls -q = %q", h.out())
	}
	h.mustRun(0, "--format", "json", "secret", "ls")
	var list []api.Secret
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list) != 2 {
		t.Errorf("json = %q (%v)", h.out(), err)
	}
	noValue(t, h, value)

	h.mustRun(0, "secret", "rm", "openai", "--sandbox", "box")
	if h.out() != "openai\n" || secretValue(h, "box/openai") != "" {
		t.Errorf("rm: %q", h.out())
	}
	if code := h.run("secret", "rm", "openai"); code != 125 {
		t.Errorf("rm of a missing secret: exit %d", code)
	}

	h.mustRun(0, "services")
	if !strings.Contains(h.out(), "GH_TOKEN,GITHUB_TOKEN") {
		t.Errorf("services = %q", h.out())
	}
	h.mustRun(0, "secret", "services", "-q")
	if h.out() != "anthropic\nopenai\ngithub\n" {
		t.Errorf("services -q = %q", h.out())
	}
}

// TestSecretSandboxes checks the messages for the running sandboxes after a
// change of a secret.
func TestSecretSandboxes(t *testing.T) {
	list := []api.CredentialSandbox{
		{Name: "a", Restart: api.CredentialRestartNone},
		{Name: "b", Restart: api.CredentialRestartAgent},
		{Name: "c", Restart: api.CredentialRestartSandbox},
	}
	const (
		agent   = "The agent of sandbox b runs since before the change. To use the credential, exit the agent, then run: sandpit attach b"
		restart = "Sandbox c gets the credential at its next start. Run: sandpit stop c && sandpit start c"
	)
	custom := []string{"secret", "set-custom", "stripe", "--host", "api.stripe.com", "--value-stdin"}
	commands := [][]string{
		{"secret", "set", "anthropic", "--value-stdin"},
		{"secret", "login", "anthropic", "--no-browser"},
		custom,
	}
	for _, args := range commands {
		h := newHarness(t)
		withDisplay(h)
		h.srv.CredentialSandboxes = list
		h.stdin = strings.NewReader("VERYSECRETVALUE")
		h.mustRun(0, args...)
		for _, want := range []string{agent, restart} {
			if strings.Count(h.errs(), want) != 1 {
				t.Errorf("%v: stderr has no %q: %q", args, want, h.errs())
			}
		}
		if strings.Contains(h.errs(), "sandpit attach a") {
			t.Errorf("%v: a message for a sandbox that needs nothing: %q", args, h.errs())
		}

		// More than one sandbox of a kind.
		h.srv.CredentialSandboxes = append(list, api.CredentialSandbox{Name: "d", Restart: api.CredentialRestartAgent}, api.CredentialSandbox{Name: "e", Restart: api.CredentialRestartSandbox})
		h.stdin = strings.NewReader("VERYSECRETVALUE")
		h.mustRun(0, args...)
		for _, want := range []string{"The agents of these sandboxes run since before the change: b, d.", "These sandboxes get the credential at their next start: c, e."} {
			if !strings.Contains(h.errs(), want) {
				t.Errorf("%v: stderr has no %q: %q", args, want, h.errs())
			}
		}

		// The agent goes on with its conversation, when it can.
		h.srv.AddSandbox(api.Sandbox{Name: "b", Agent: "claude"})
		h.srv.AddSandbox(api.Sandbox{Name: "d", Agent: "shell"})
		h.srv.AddSandbox(api.Sandbox{Name: "e", Agent: "codex"})
		h.stdin = strings.NewReader("VERYSECRETVALUE")
		h.mustRun(0, args...)
		for _, want := range []string{"\n  sandpit run claude --name b --continue\n", "\n  sandpit attach d\n", "\n  sandpit stop c && sandpit start c\n", "\n  sandpit stop e && sandpit run codex --name e --continue\n"} {
			if !strings.Contains(h.errs(), want) {
				t.Errorf("%v: stderr has no %q: %q", args, want, h.errs())
			}
		}
		h.srv.CredentialSandboxes = list
		h.stdin = strings.NewReader("VERYSECRETVALUE")
		h.mustRun(0, args...)
		if want := "exit the agent, then run: sandpit run claude --name b --continue\n"; !strings.Contains(h.errs(), want) {
			t.Errorf("%v: stderr has no %q: %q", args, want, h.errs())
		}

		// No running sandbox needs a restart.
		h.srv.CredentialSandboxes = list[:1]
		h.stdin = strings.NewReader("VERYSECRETVALUE")
		h.mustRun(0, args...)
		if strings.Contains(h.errs(), "sandpit attach") || strings.Contains(h.errs(), "sandpit stop") || strings.Contains(h.errs(), "Restart") {
			t.Errorf("%v: %q", args, h.errs())
		}
	}

	// A daemon of an earlier version has no list.
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", State: api.SandboxStateRunning})
	h.stdin = strings.NewReader("VERYSECRETVALUE")
	h.mustRun(0, "secret", "set", "anthropic", "--sandbox", "box", "--value-stdin")
	if !strings.Contains(h.errs(), "Restart it if the service is new") {
		t.Errorf("stderr with an old daemon: %q", h.errs())
	}
	h.stdin = strings.NewReader("VERYSECRETVALUE")
	h.mustRun(0, custom...)
	if !strings.Contains(h.errs(), "Restart a running sandbox to use a new custom secret.") {
		t.Errorf("stderr with an old daemon: %q", h.errs())
	}
}
