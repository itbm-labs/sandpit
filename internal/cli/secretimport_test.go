package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// importHarness is a harness for secret import on a computer with no key.
// host answers the commands of the CLI.
func importHarness(t *testing.T) (*harness, *fakeHost) {
	t.Helper()
	h := newHarness(t)
	host := newFakeHost(t)
	host.run = func(string, ...string) (string, error) { return "", errors.New("exit status 1") }
	h.probes = host.probes(t)
	h.srv.Services = append(h.srv.Services,
		api.Service{Name: "aws", Env: []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}, Available: ptr(true)},
		api.Service{Name: "copilot", Env: []string{"COPILOT_GITHUB_TOKEN"}, Available: ptr(true)},
		api.Service{Name: "groq", Env: []string{"GROQ_API_KEY"}},
		api.Service{Name: "xai", Env: []string{"XAI_API_KEY"}, Available: ptr(false)})
	return h, host
}

// file writes a file in the home folder of the harness.
func (h *harness) file(name, text string) {
	h.t.Helper()
	p := filepath.Join(h.env["HOME"], name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) importJSON(args ...string) []foundSecret {
	h.t.Helper()
	h.mustRun(0, append([]string{"secret", "import", "--format", "json"}, args...)...)
	var out []foundSecret
	if err := json.Unmarshal([]byte(h.out()), &out); err != nil {
		h.t.Fatalf("%v: %s", err, h.out())
	}
	return out
}

// puts returns the number of PUT requests to the daemon.
func (h *harness) puts() int {
	h.srv.Lock()
	defer h.srv.Unlock()
	n := 0
	for _, r := range h.srv.Requests {
		if r.Method == "PUT" {
			n++
		}
	}
	return n
}

func TestSecretImportAll(t *testing.T) {
	const (
		anthropic = "sk-ant-test-value-111"
		openai    = "sk-test-value-222"
		github    = "ghp_testvalue3333333333333333"
	)
	h, _ := importHarness(t)
	h.env["ANTHROPIC_API_KEY"] = " " + anthropic + "\n"
	h.env["GITHUB_TOKEN"] = github
	h.env["XAI_API_KEY"] = "xai-not-available"
	h.file(".codex/auth.json", `{"OPENAI_API_KEY":"`+openai+`","tokens":null}`)
	h.srv.Secrets["global/groq"] = api.Secret{Scope: "global", Name: "groq", Kind: api.SecretKindService}
	h.srv.SecretValues["global/groq"] = "old"
	h.env["GROQ_API_KEY"] = "gsk_new"

	h.mustRun(0, "secret", "import", "--dry-run")
	for _, want := range []string{"anthropic", "the variable ANTHROPIC_API_KEY", "the login of Codex with an API key", "the variable GITHUB_TOKEN", "is set already"} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("dry run has no %q:\n%s", want, h.out())
		}
	}
	if strings.Contains(h.out(), "xai") {
		t.Errorf("dry run shows a service that the daemon does not support:\n%s", h.out())
	}
	noValue(t, h, "test")
	if n := h.puts(); n != 0 {
		t.Errorf("dry run sent %d values", n)
	}

	h.mustRun(0, "secret", "import", "--all")
	noValue(t, h, "test")
	for k, want := range map[string]string{"global/anthropic": anthropic, "global/openai": openai, "global/github": github, "global/groq": "old"} {
		if got := secretValue(h, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if !strings.Contains(h.errs(), "groq is set already. To replace it with the variable GROQ_API_KEY: sandpit secret import groq --force") {
		t.Errorf("err: %q", h.errs())
	}
	h.mustRun(0, "secret", "import", "groq", "--force", "--sandbox", "box")
	h.mustRun(0, "secret", "import", "groq", "--force")
	if secretValue(h, "global/groq") != "gsk_new" || secretValue(h, "box/groq") != "gsk_new" {
		t.Error("--force did not replace the secret")
	}

	// The second import changes nothing, and gives exit code 0.
	n := h.puts()
	for _, f := range h.importJSON("--all") {
		if f.Status != importSet {
			t.Errorf("second import: %+v", f)
		}
	}
	if h.puts() != n {
		t.Error("second import sent a value")
	}
}

func TestSecretImportAsks(t *testing.T) {
	h, _ := importHarness(t)
	if code := h.run("secret", "import"); code != 125 || !strings.Contains(h.errs(), "sandpit secret import --all") {
		t.Errorf("no terminal: exit %d, %q", code, h.errs())
	}
	h.term.isTerm = true
	h.mustRun(0, "secret", "import")
	if !strings.Contains(h.errs(), "Found no keys") {
		t.Errorf("no keys: %q", h.errs())
	}

	h.env["ANTHROPIC_API_KEY"] = "sk-ant-test"
	h.env["OPENAI_API_KEY"] = "sk-test"
	h.env["GH_TOKEN"] = "ghp_test"
	h.srv.Secrets["global/openai"] = api.Secret{Scope: "global", Name: "openai", Kind: api.SecretKindService}
	// Enter takes the default: import a key, and import no GitHub token and
	// replace nothing.
	h.stdin = strings.NewReader("\n\n\n")
	h.mustRun(0, "secret", "import")
	for _, want := range []string{
		"Import anthropic from the variable ANTHROPIC_API_KEY? [Y/n]",
		"Import github from the variable GH_TOKEN? The agents can then use all rights of this token. [y/N]",
		"A secret for openai is set already. Replace it with the variable OPENAI_API_KEY? [y/N]",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("no question %q in %q", want, h.errs())
		}
	}
	if len(h.srv.SecretValues) != 1 || secretValue(h, "global/anthropic") != "sk-ant-test" {
		t.Errorf("stored: %d", len(h.srv.SecretValues))
	}
	noValue(t, h, "test")
	h.stdin = strings.NewReader("n\ny\ny\n")
	h.mustRun(0, "secret", "import")
	if secretValue(h, "global/openai") != "sk-test" || secretValue(h, "global/github") != "ghp_test" {
		t.Error("yes did not import")
	}
}

func TestSecretImportNames(t *testing.T) {
	h, host := importHarness(t)
	if code := h.run("secret", "import", "nope"); code != 125 || !strings.Contains(h.errs(), `no built-in service has the name "nope"`) {
		t.Errorf("unknown service: exit %d, %q", code, h.errs())
	}
	if code := h.run("secret", "import", "groq", "--all"); code != 125 {
		t.Errorf("a name with --all: exit %d", code)
	}
	if code := h.run("secret", "import", "groq"); code != 125 || !strings.Contains(h.errs(), "found no key for groq") || !strings.Contains(h.errs(), "sandpit secret set groq") {
		t.Errorf("no key: exit %d, %q", code, h.errs())
	}
	// gh gives its token for github, and for copilot only by name.
	host.stats["/usr/bin/gh"] = true
	host.run = func(name string, args ...string) (string, error) {
		if name == "gh" && strings.Join(args, " ") == "auth token --hostname github.com" {
			return "gho_testtoken4444444444444\n", nil
		}
		return "", errors.New("exit status 1")
	}
	h.probes = host.probes(t)
	if l := h.importJSON("--dry-run"); len(l) != 1 || l[0].Service != "github" || l[0].Source != "the login of the GitHub CLI (gh)" {
		t.Errorf("found %+v", l)
	}
	h.mustRun(0, "secret", "import", "copilot")
	if secretValue(h, "global/copilot") != "gho_testtoken4444444444444" {
		t.Error("the copilot token is not set")
	}
	noValue(t, h, "testtoken")
	host.run = func(string, ...string) (string, error) { return "To log in, run gh auth login\n", nil }
	h.probes = host.probes(t)
	if l := h.importJSON("--dry-run"); len(l) != 0 {
		t.Errorf("text of gh as a token: %+v", l)
	}
}

// TestSecretImportAgentFiles checks the files of the agents. An account
// login is never a key.
func TestSecretImportAgentFiles(t *testing.T) {
	h, host := importHarness(t)
	h.srv.Services = append(h.srv.Services, api.Service{Name: "google", Env: []string{"GEMINI_API_KEY"},
		LoginMethods: &[]api.SecretLoginMethod{api.SecretLoginMethodBrowser}})
	h.file(".codex/auth.json", `{"OPENAI_API_KEY":"sk-test-from-login","tokens":{"refresh_token":"rt-test"}}`)
	h.file(".claude/.credentials.json", `{"claudeAiOauth":{"accessToken":"at-test","refreshToken":"rt-test"}}`)
	h.file(".gemini/oauth_creds.json", `{"refresh_token":"rt-test"}`)
	h.file(".local/share/opencode/auth.json", `{"groq":{"type":"api","key":"gsk_test"},"anthropic":{"type":"oauth","refresh":"rt-test"},"github":{"type":"api","key":"x"}}`)
	got := h.importJSON("--all")
	noValue(t, h, "rt-test")
	noValue(t, h, "at-test")
	var text []string
	for _, f := range got {
		text = append(text, f.Service+" "+f.Status)
	}
	if want := []string{"anthropic login", "google login", "groq imported", "openai login"}; !slices.Equal(text, want) {
		t.Errorf("found %q, want %q", text, want)
	}
	if !strings.Contains(got[0].Hint, "sandpit secret login anthropic") {
		t.Errorf("hint: %q", got[0].Hint)
	}
	if len(h.srv.SecretValues) != 1 || secretValue(h, "global/groq") != "gsk_test" {
		t.Errorf("stored %d values", len(h.srv.SecretValues))
	}

	// The variables of the agents move their folders. A file that is not
	// JSON, or that is too large, is no key.
	h.env["CODEX_HOME"] = filepath.Join(h.env["HOME"], "codex")
	h.file("codex/auth.json", `{"OPENAI_API_KEY":"sk-test-moved"}`)
	h.env["CLAUDE_CONFIG_DIR"] = filepath.Join(h.env["HOME"], "claude")
	h.file("claude/.credentials.json", `not JSON`)
	h.file(".gemini/oauth_creds.json", `{"refresh_token":"`+strings.Repeat("x", importLimit)+`"}`)
	if got := h.importJSON("--dry-run"); len(got) != 2 || got[0].Status != importSet || got[1].Service != "openai" || got[1].Status != importNew {
		t.Errorf("moved folders: %+v", got)
	}

	// On macOS, Claude Code has its login in the keychain. The CLI reads no
	// value there.
	host.run = func(name string, args ...string) (string, error) {
		if name == "security" && !slices.Contains(args, "-w") && !slices.Contains(args, "-g") {
			return "keychain: ...", nil
		}
		return "", errors.New("exit status 44")
	}
	h.probes = host.probes(t)
	h.probes.goos = "darwin"
	if code := h.run("secret", "import", "anthropic"); code != 125 || !strings.Contains(h.errs(), "anthropic: found the account login of Claude Code.") ||
		!strings.Contains(h.errs(), "only an account login") || !strings.Contains(h.errs(), "Hint: Log in for the sandboxes with: sandpit secret login anthropic") {
		t.Errorf("keychain: exit %d, %q", code, h.errs())
	}
}

func TestSecretImportAWS(t *testing.T) {
	h, _ := importHarness(t)
	h.env["AWS_ACCESS_KEY_ID"] = "AKIATEST"
	if got := h.importJSON("--all"); len(got) != 1 || got[0].Status != importNotValid || !strings.Contains(got[0].Hint, "AWS_SECRET_ACCESS_KEY is not set") {
		t.Errorf("half a key: %+v", got)
	}
	h.env["AWS_SECRET_ACCESS_KEY"] = "secrettest"
	h.env["AWS_SESSION_TOKEN"] = "tokentest"
	h.mustRun(0, "secret", "import", "--all")
	noValue(t, h, "test")
	if !strings.Contains(h.errs(), "the key has a session token, so it expires") {
		t.Errorf("err: %q", h.errs())
	}
	var k map[string]any
	if err := json.Unmarshal([]byte(secretValue(h, "global/aws")), &k); err != nil || k["AccessKeyId"] != "AKIATEST" || k["SecretAccessKey"] != "secrettest" || k["SessionToken"] != "tokentest" {
		t.Errorf("stored key: %v", err)
	}
}

// TestSecretImportNotAKey checks values that are not a key of the user.
func TestSecretImportNotAKey(t *testing.T) {
	h, _ := importHarness(t)
	h.env["ANTHROPIC_API_KEY"] = "sk-ant-sandpit-PLACEHOLDER"
	h.env["AWS_ACCESS_KEY_ID"] = "AKIASANDPITPLACEHOLDER"
	h.env["AWS_SECRET_ACCESS_KEY"] = "sandpit-aws-PLACEHOLDER"
	h.env["OPENAI_API_KEY"] = "sk-test\r\nHost: evil"
	h.env["GROQ_API_KEY"] = strings.Repeat("x", maxSecret+1)
	got := h.importJSON("--all")
	if len(got) != 2 || got[0].Service != "groq" || got[1].Service != "openai" || got[0].Status != importNotValid || got[1].Status != importNotValid {
		t.Errorf("found %+v", got)
	}
	noValue(t, h, "evil")
	if len(h.srv.SecretValues) != 0 {
		t.Error("a value is stored")
	}
}

func TestSecretImportErrors(t *testing.T) {
	h, _ := importHarness(t)
	h.env["GROQ_API_KEY"] = "gsk_test"
	h.env["ANTHROPIC_API_KEY"] = "sk-ant-test"
	// The daemon refuses one value. The import of the others continues.
	h.srv.SecretErrors = map[string]string{"global/anthropic": "the value is not a key"}
	h.srv.Secrets["global/anthropic"] = api.Secret{Scope: "global", Name: "anthropic", Kind: api.SecretKindService}
	if code := h.run("secret", "import", "--all", "--force"); code != 125 || !strings.Contains(h.errs(), "cannot import anthropic") || secretValue(h, "global/groq") != "gsk_test" {
		t.Errorf("exit %d, %q", code, h.errs())
	}
	noValue(t, h, "test")
	h.srv.SetOrgPolicy(orgActive())
	if code := h.run("secret", "import", "--dry-run"); code != 125 || !strings.Contains(h.errs(), "does not allow secrets from environment variables") {
		t.Errorf("organisation policy: exit %d, %q", code, h.errs())
	}
}

func TestSecretImportEnvFile(t *testing.T) {
	h, _ := importHarness(t)
	const openai, stripe = "sk-file-0123456789", "other-value-31337"
	h.env["OPENAI_API_KEY"] = "sk-env-0123456789"
	h.env["ANTHROPIC_API_KEY"] = "sk-ant-env-0123456789"
	file := filepath.Join(h.wd, ".env")
	if err := os.WriteFile(file, []byte("OPENAI_API_KEY='"+openai+"'\nSTRIPE_KEY="+stripe+"\nGROQ_API_KEY=$OTHER\n"+stripe+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "secret", "import", "--env-file", ".env", "--dry-run")
	noValue(t, h, "0123456789")
	noValue(t, h, stripe)
	for name, want := range map[string]string{
		"openai":    "the variable OPENAI_API_KEY in " + file,
		"anthropic": "the variable ANTHROPIC_API_KEY ",
		"groq":      "it uses another variable or a command",
	} {
		if row := tableLine(h.out(), name); !strings.Contains(row, want) {
			t.Errorf("row %q has no %q", row, want)
		}
	}
	for _, want := range []string{"No built-in service uses these variables of " + file + ": STRIPE_KEY", "does not understand line 4 of " + file} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr has no %q: %q", want, h.errs())
		}
	}

	// The file wins over the shell, and the account gets the secret.
	h.mustRun(0, "secret", "import", "openai", "--env-file", ".env", "--account", "work")
	noValue(t, h, "0123456789")
	if got := secretValue(h, "account_work/openai"); got != openai || secretValue(h, "global/openai") != "" {
		t.Errorf("the account has %q", got)
	}
	h.mustRun(125, "secret", "import", "openai", "--account", "work", "--sandbox", "box")
	for name, want := range map[string]string{"missing.env": "missing.env", h.wd: "it is not a file"} {
		if h.mustRun(125, "secret", "import", "--all", "--env-file", name); !strings.Contains(h.errs(), want) {
			t.Errorf("%s: %q", name, h.errs())
		}
	}

	// A secret of a credential helper stays, also with --force.
	setFakeHelpers(h)
	h.mustRun(0, "secret", "set", "anthropic", "--helper", "vault", "--key", "kv/anthropic")
	n := h.puts()
	h.mustRun(0, "secret", "import", "anthropic", "--force")
	if h.puts() != n || !strings.Contains(h.errs(), "the credential helper vault gives the value") {
		t.Errorf("%d requests, %q", h.puts()-n, h.errs())
	}
}
