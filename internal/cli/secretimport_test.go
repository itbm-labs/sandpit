package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestSecretImport(t *testing.T) {
	h := newHarness(t)
	addService(h, "xai", "XAI_API_KEY")
	h.env["ANTHROPIC_API_KEY"] = "sk-ant-env-0123456789"
	h.env["OPENAI_API_KEY"] = "sk-env-0123456789"
	h.ghToken = "gho_fromgh0123456789"
	values := []string{"sk-ant-env-0123456789", "sk-env-0123456789", "sk-file-0123456789", "gho_fromgh0123456789", "other-value-31337"}
	file := filepath.Join(h.wd, ".env")
	if err := os.WriteFile(file, []byte("OPENAI_API_KEY='sk-file-0123456789'\nSTRIPE_KEY=other-value-31337\nXAI_API_KEY=$OTHER\nother-value-31337\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.srv.Lock()
	h.srv.SecretWarnings = map[string][]string{"global/openai": {"The value does not look like a key of openai."}}
	h.srv.Unlock()
	check := func() {
		t.Helper()
		for _, v := range values {
			if strings.Contains(h.out(), v) || strings.Contains(h.errs(), v) {
				t.Errorf("a value is in the output: %q, %q", h.out(), h.errs())
			}
		}
	}

	// The preview stores nothing.
	h.mustRun(0, "secret", "import", "--env-file", ".env", "--dry-run")
	check()
	for name, want := range map[string][]string{
		"anthropic": {"environment", "ANTHROPIC_API_KEY", "set"},
		"openai":    {file, "OPENAI_API_KEY", "set"},
		"github":    {"gh auth token", "set"},
		"xai":       {file, "XAI_API_KEY", "skip", "it uses another variable or a command"},
	} {
		row := tableLine(h.out(), name)
		for _, w := range want {
			if !strings.Contains(row, w) {
				t.Errorf("row %q has no %q", row, w)
			}
		}
	}
	for _, want := range []string{"No built-in service uses these variables of " + file + ": STRIPE_KEY", "does not understand line 4 of " + file, "Warning: openai: The value does not look like a key of openai.", "A fine-grained token is safer"} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr has no %q: %q", want, h.errs())
		}
	}
	h.srv.Lock()
	n := len(h.srv.Secrets)
	h.srv.Unlock()
	if n != 0 {
		t.Fatalf("the preview stored %d secrets", n)
	}

	// With no terminal and no --yes, import stores nothing.
	if code := h.run("secret", "import", "--env-file", ".env", "--no-gh"); code != 1 || !strings.Contains(h.errs(), "Hint: Run: sandpit secret import --env-file .env --no-gh --yes") {
		t.Errorf("no --yes: exit %d, %q", code, h.errs())
	}
	// The question in a terminal.
	h.term.isTerm = true
	h.stdin = strings.NewReader("n\n")
	if code := h.run("secret", "import", "anthropic"); code != 1 || !strings.Contains(h.errs(), "Store 1 secret for global? [y/N]") || secretValue(h, "global/anthropic") != "" {
		t.Errorf("no: exit %d, %q", code, h.errs())
	}
	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "secret", "import", "anthropic")
	if secretValue(h, "global/anthropic") != values[0] || secretValue(h, "global/openai") != "" {
		t.Error("import anthropic stored the wrong secrets")
	}
	h.term.isTerm = false

	// An existing secret stays, except with --force.
	h.env["ANTHROPIC_API_KEY"] = "sk-ant-env-new"
	h.mustRun(0, "secret", "import", "--yes")
	check()
	if row := tableLine(h.out(), "anthropic"); !strings.Contains(row, "keep") || !strings.Contains(row, "--force") {
		t.Errorf("row %q", row)
	}
	if secretValue(h, "global/anthropic") != values[0] || secretValue(h, "global/openai") != values[1] || secretValue(h, "global/github") != values[3] {
		t.Error("import stored the wrong values")
	}
	h.mustRun(0, "secret", "import", "anthropic", "--yes", "--force")
	if secretValue(h, "global/anthropic") != "sk-ant-env-new" || !strings.Contains(tableLine(h.out(), "anthropic"), "replace") {
		t.Errorf("--force: %q", h.out())
	}
	h.mustRun(0, "secret", "import", "anthropic", "--yes")
	if !strings.Contains(h.errs(), "nothing to store") {
		t.Errorf("stderr %q", h.errs())
	}

	// JSON, in an account.
	h.mustRun(0, "--format", "json", "secret", "import", "openai", "--account", "work", "--yes")
	var items []importItem
	if err := json.Unmarshal([]byte(h.out()), &items); err != nil || len(items) != 1 || items[0].Service != "openai" || !items[0].Done || items[0].Action != importSet {
		t.Errorf("json %q (%v)", h.out(), err)
	}
	if secretValue(h, "account_work/openai") != values[1] {
		t.Error("the account has no secret")
	}
	check()
	if code := h.run("--format", "json", "secret", "import"); code != 125 || !strings.Contains(h.errs(), "--dry-run") {
		t.Errorf("json with no --yes: exit %d, %q", code, h.errs())
	}
}

func TestSecretImportMore(t *testing.T) {
	h := newHarness(t)
	addService(h, "groq", "GROQ_API_KEY")
	if code := h.run("secret", "import", "--yes"); code != 1 || !strings.Contains(h.errs(), "found no key") {
		t.Errorf("nothing: exit %d, %q", code, h.errs())
	}
	if code := h.run("secret", "import", "nosuch"); code != 125 || !strings.Contains(h.errs(), "nosuch") {
		t.Errorf("unknown service: exit %d, %q", code, h.errs())
	}
	if code := h.run("secret", "import", "--env-file", "missing.env"); code != 1 || !strings.Contains(h.errs(), "missing.env") {
		t.Errorf("no file: exit %d, %q", code, h.errs())
	}
	if code := h.run("secret", "import", "--env-file", h.wd); code != 1 || !strings.Contains(h.errs(), "it is not a file") {
		t.Errorf("a folder: exit %d, %q", code, h.errs())
	}

	// A helper secret stays, also with --force.
	setFakeHelpers(h)
	h.mustRun(0, "secret", "set", "github", "--helper", "vault", "--key", "kv/github")
	h.env["GH_TOKEN"] = "ghp_0123456789"
	h.mustRun(0, "secret", "import", "github", "--force", "--yes")
	if row := tableLine(h.out(), "github"); !strings.Contains(row, "keep") || !strings.Contains(row, "the credential helper vault") {
		t.Errorf("row %q", row)
	}

	// A daemon that does not know the check does not get the value before
	// the user agrees.
	h.srv.Lock()
	h.srv.NoDryRun = true
	h.srv.Unlock()
	h.env["GROQ_API_KEY"] = "gsk_0123456789"
	h.mustRun(0, "secret", "import", "groq", "--dry-run")
	if secretValue(h, "global/groq") != "" {
		t.Error("--dry-run stored the value on an older daemon")
	}
	h.mustRun(0, "secret", "import", "groq", "--yes")
	if secretValue(h, "global/groq") != "gsk_0123456789" {
		t.Error("the value is not stored")
	}

	// The organisation policy.
	off := api.OrgSwitchOff
	h.srv.SetOrgPolicy(api.OrgPolicy{State: api.OrgPolicyStateActive, Constraints: &api.OrgConstraints{ImportEnv: &off}})
	if code := h.run("secret", "import", "--dry-run"); code == 0 || !strings.Contains(h.errs(), "does not allow secrets from environment variables") {
		t.Errorf("org: exit %d, %q", code, h.errs())
	}
}

// TestAWSItem checks the AWS key of a source.
func TestAWSItem(t *testing.T) {
	v := func(s string) envFileVar { return envFileVar{value: s} }
	if awsItem(map[string]envFileVar{awsTokenVar: v("t")}) != nil {
		t.Error("a token with no key")
	}
	if it := awsItem(map[string]envFileVar{awsKeyIDVar: v("AKIA")}); it == nil || it.Action != importSkip {
		t.Errorf("half a key: %+v", it)
	}
	it := awsItem(map[string]envFileVar{awsKeyIDVar: v("AKIA1"), awsSecretVar: v("s"), awsTokenVar: v("t")})
	var key struct{ AccessKeyId, SecretAccessKey, SessionToken string }
	if it == nil || it.Action != "" || json.Unmarshal(it.value, &key) != nil || key.AccessKeyId != "AKIA1" || key.SecretAccessKey != "s" || key.SessionToken != "t" {
		t.Errorf("key %+v", it)
	}
}
