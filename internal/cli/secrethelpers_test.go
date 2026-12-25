package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// setFakeHelpers gives the fake daemon the helpers vault and pass, and
// keys for vault.
func setFakeHelpers(h *harness) {
	h.srv.SetSecretHelpers(
		api.SecretHelper{Name: "pass", Path: "/usr/libexec/sandpit/sandpit-credential-pass"},
		api.SecretHelper{Name: "vault", Path: "/home/me/.config/sandpit/helpers/sandpit-credential-vault", Version: ptr("1.4.0")},
	)
	h.srv.SetSecretHelperKeys("vault",
		api.SecretHelperKey{Key: "kv/github", Description: ptr("GitHub token\x1b[31m")},
		api.SecretHelperKey{Key: "kv/jira"},
	)
}

func TestSecretSetHelper(t *testing.T) {
	h := newHarness(t)
	setFakeHelpers(h)

	h.mustRun(0, "secret", "set", "github", "--helper", "vault", "--key", "kv/github", "--cache", "1h")
	if h.out() != "Secret github is set for global: the credential helper vault gives its value.\n" {
		t.Errorf("output = %q", h.out())
	}
	var body api.SecretHelperRef
	h.body("PUT", "/v1/secrets/global/github/helper", &body)
	if body.Helper != "vault" || body.Key != "kv/github" || body.CacheSeconds == nil || *body.CacheSeconds != 3600 {
		t.Errorf("body = %+v", body)
	}
	if ref, ok := h.srv.SecretHelperRef("global", "github"); !ok || ref.Key != "kv/github" {
		t.Errorf("reference %+v %v", ref, ok)
	}

	// With no --cache, the body has no cache time. --cache 0 sends 0.
	h.mustRun(0, "secret", "set", "github", "--helper", "pass", "--key", "github", "--sandbox", "box")
	body = api.SecretHelperRef{}
	h.body("PUT", "/v1/secrets/box/github/helper", &body)
	if body.CacheSeconds != nil {
		t.Errorf("body = %+v", body)
	}
	if !strings.Contains(h.errs(), "Restart it if the service is new") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(0, "secret", "set", "github", "--helper", "pass", "--key", "github", "--cache", "0")
	body = api.SecretHelperRef{}
	h.body("PUT", "/v1/secrets/global/github/helper", &body)
	if body.CacheSeconds == nil || *body.CacheSeconds != 0 {
		t.Errorf("body = %+v", body)
	}

	// JSON output.
	h.mustRun(0, "--format", "json", "secret", "set", "github", "--helper", "vault", "--key", "kv/github")
	var s api.Secret
	if err := json.Unmarshal([]byte(h.out()), &s); err != nil || s.Helper == nil || *s.Helper != "vault" || str(s.Store) != "helper:vault" {
		t.Errorf("json = %q (%v)", h.out(), err)
	}

	// ls shows the helper in the STORE column.
	h.mustRun(0, "secret", "ls")
	if !strings.Contains(h.out(), "helper:vault") || !strings.Contains(h.out(), "helper:pass") {
		t.Errorf("ls = %q", h.out())
	}

	// A value write over a helper secret fails with a hint.
	h.stdin = strings.NewReader("ghp_NEWVALUE0123456789")
	if code := h.run("secret", "set", "github"); code != 125 || !strings.Contains(h.errs(), "sandpit secret rm github") {
		t.Errorf("value write: exit %d, %q", code, h.errs())
	}

	// A helper that the daemon does not find.
	if code := h.run("secret", "set", "github", "--helper", "none", "--key", "k"); code != 125 || !strings.Contains(h.errs(), "sandpit-credential-none") {
		t.Errorf("unknown helper: exit %d, %q", code, h.errs())
	}
	// The organisation policy does not allow the helper.
	h.srv.SetOrgPolicy(api.OrgPolicy{State: api.OrgPolicyStateActive, Constraints: &api.OrgConstraints{Helpers: &[]string{"pass"}}})
	if code := h.run("secret", "set", "github", "--helper", "vault", "--key", "kv/github"); code == 0 || !strings.Contains(h.errs(), "sandpit policy org show") {
		t.Errorf("org: exit %d, %q", code, h.errs())
	}
}

func TestSecretSetHelperFlags(t *testing.T) {
	h := newHarness(t)
	setFakeHelpers(h)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"secret", "set", "github", "--helper", "vault"}, "--key KEY"},
		{[]string{"secret", "set", "github", "--helper", "", "--key", "k"}, "--helper needs the name"},
		{[]string{"secret", "set", "github", "--key", "k"}, "go with --helper"},
		{[]string{"secret", "set", "github", "--cache", "1h"}, "go with --helper"},
		{[]string{"secret", "set", "github", "--helper", "vault", "--key", "k", "--value-stdin"}, "takes no value"},
		{[]string{"secret", "set", "github", "--helper", "vault", "--key", "k", "--from-file", "x"}, "takes no value"},
		{[]string{"secret", "set", "openai", "--helper", "vault", "--key", "k", "--oauth"}, "takes no value"},
		{[]string{"secret", "set", "github", "--helper", "vault", "--key", "k", "--cache", "5s"}, "--cache must be"},
		{[]string{"secret", "set", "github", "--helper", "vault", "--key", "k", "--cache", "25h"}, "--cache must be"},
		{[]string{"secret", "set", "github", "--helper", "vault", "--key", "k", "--cache", "10500ms"}, "--cache must be"},
		{[]string{"secret", "set-custom", "jira", "--host", "jira.example.com", "--helper", "vault", "--key", "k", "--value-stdin"}, "takes no value"},
		{[]string{"secret", "set-custom", "jira", "--host", "jira.example.com", "--key", "k"}, "go with --helper"},
	} {
		if code := h.run(tc.args...); code != 125 || !strings.Contains(h.errs(), tc.want) {
			t.Errorf("%v: exit %d, stderr %q, want %q", tc.args, code, h.errs(), tc.want)
		}
	}
	if reqs := h.srv.RequestsTo("PUT", "/v1/secrets/global/github/helper"); len(reqs) != 0 {
		t.Errorf("%d requests", len(reqs))
	}
}

func TestSecretSetCustomHelper(t *testing.T) {
	h := newHarness(t)
	setFakeHelpers(h)

	h.mustRun(0, "secret", "set-custom", "jira", "--host", "jira.example.com", "--helper", "vault", "--key", "kv/jira", "--cache", "30m")
	if h.out() != "Custom secret jira is set for global in the helper:vault store: host jira.example.com, variables JIRA.\n" {
		t.Errorf("output = %q", h.out())
	}
	if !strings.Contains(h.errs(), "The value of jira comes from the credential helper vault.") {
		t.Errorf("stderr = %q", h.errs())
	}
	ref, ok := h.srv.SecretHelperRef("global", "jira")
	if !ok || ref.Key != "kv/jira" || ref.CacheSeconds == nil || *ref.CacheSeconds != 1800 {
		t.Fatalf("reference %+v %v", ref, ok)
	}
	if v := secretValue(h, "global/jira"); v != "" {
		t.Errorf("a value stays: %q", v)
	}
	h.srv.Lock()
	_, def := h.srv.CustomSecrets["global/jira"]
	h.srv.Unlock()
	if !def {
		t.Fatal("no definition")
	}

	// A secret that exists stays as it is.
	if code := h.run("secret", "set-custom", "jira", "--host", "other.example.com", "--helper", "vault", "--key", "kv/jira"); code != 125 ||
		!strings.Contains(h.errs(), "already has a secret jira") || !strings.Contains(h.errs(), "sandpit secret set jira --helper vault --key KEY") {
		t.Errorf("exists: exit %d, %q", code, h.errs())
	}
	h.srv.Lock()
	hosts := strs(h.srv.CustomSecrets["global/jira"].Hosts)
	h.srv.Unlock()
	if !slices.Equal(hosts, []string{"jira.example.com"}) {
		t.Errorf("hosts %q", hosts)
	}

	// An unknown helper makes nothing.
	if code := h.run("secret", "set-custom", "wiki", "--host", "wiki.example.com", "--helper", "none", "--key", "k"); code != 125 || !strings.Contains(h.errs(), "no credential helper none") {
		t.Errorf("unknown helper: exit %d, %q", code, h.errs())
	}
	// When the daemon refuses the reference, the CLI removes the new
	// secret.
	if code := h.run("secret", "set-custom", "wiki", "--host", "wiki.example.com", "--helper", "vault", "--key", "bad\tkey"); code != 125 {
		t.Errorf("bad key: exit %d, %q", code, h.errs())
	}
	h.srv.Lock()
	_, def = h.srv.CustomSecrets["global/wiki"]
	_, sec := h.srv.Secrets["global/wiki"]
	h.srv.Unlock()
	if def || sec {
		t.Errorf("the new secret stays: definition %v, secret %v", def, sec)
	}

	// The temporary value never goes to the output.
	for _, r := range h.srv.RequestsTo("PUT", "/v1/secrets/global/jira") {
		var b api.SecretValue
		if err := json.Unmarshal(r.Body, &b); err != nil || len(b.Value) < 16 {
			t.Fatalf("body %s", r.Body)
		}
		noValue(t, h, b.Value)
	}

	// A sandbox scope.
	h.srv.AddSandbox(api.Sandbox{Id: "0123456789ab", Name: "claude-app", Agent: "claude"})
	h.mustRun(0, "secret", "set-custom", "jira", "--host", "jira.example.com", "--helper", "vault", "--key", "kv/jira", "--sandbox", "claude-app")
	if _, ok := h.srv.SecretHelperRef("claude-app", "jira"); !ok {
		t.Error("no reference in the sandbox scope")
	}
}

func TestSecretHelpersLs(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "secret", "helpers", "ls")
	if h.out() != "" || !strings.Contains(h.errs(), "finds no credential helper") {
		t.Errorf("empty: stdout %q, stderr %q", h.out(), h.errs())
	}
	setFakeHelpers(h)
	h.mustRun(0, "secret", "helpers", "ls")
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "NAME") || !strings.Contains(lines[0], "VERSION") ||
		!strings.Contains(lines[1], "pass") || !strings.Contains(lines[2], "1.4.0") || !strings.Contains(lines[2], "sandpit-credential-vault") {
		t.Errorf("ls = %q", h.out())
	}
	if strings.Contains(lines[0], "PROBLEM") {
		t.Errorf("ls with no problem = %q", h.out())
	}
	h.mustRun(0, "secret", "helpers", "ls", "-q")
	if h.out() != "pass\nvault\n" {
		t.Errorf("ls -q = %q", h.out())
	}
	h.mustRun(0, "--format", "json", "secret", "helpers", "ls")
	var list []api.SecretHelper
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list) != 2 {
		t.Errorf("json = %q (%v)", h.out(), err)
	}
	if code := h.run("secret", "helpers", "ls", "extra"); code != 125 {
		t.Errorf("extra argument: exit %d", code)
	}
	// A program that the daemon does not run has the reason.
	const why = "the group or other users can write to the helper program /opt/sandpit-credential-bad (mode 0775)"
	h.srv.SetSecretHelpers(api.SecretHelper{Name: "bad", Path: "/opt/sandpit-credential-bad", Problem: ptr(why + "\x1b[2J")},
		api.SecretHelper{Name: "pass", Path: "/opt/sandpit-credential-pass", Version: ptr("1.0")})
	h.mustRun(0, "secret", "helpers", "ls")
	lines = strings.Split(strings.TrimSpace(h.out()), "\n")
	if len(lines) != 3 || !strings.HasSuffix(strings.TrimSpace(lines[0]), "PROBLEM") || !strings.Contains(lines[1], why) || !strings.HasSuffix(strings.TrimSpace(lines[2]), "-") {
		t.Errorf("ls = %q", h.out())
	}
	noControl(t, "ls", h.out())
	if !strings.Contains(h.errs(), "chmod go-w") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(0, "--format", "json", "secret", "helpers", "ls")
	if !strings.Contains(h.out(), `"problem": "`+why) {
		t.Errorf("json = %q", h.out())
	}
}

func TestSecretHelpersKeys(t *testing.T) {
	h := newHarness(t)
	setFakeHelpers(h)
	h.mustRun(0, "secret", "helpers", "keys", "vault")
	if row := tableLine(h.out(), "kv/github"); !strings.Contains(row, "GitHub token") || strings.Contains(h.out(), "\x1b") {
		t.Errorf("keys = %q", h.out())
	}
	if row := tableLine(h.out(), "kv/jira"); row == "" {
		t.Errorf("keys = %q", h.out())
	}
	h.mustRun(0, "secret", "helpers", "keys", "vault", "-q")
	if h.out() != "kv/github\nkv/jira\n" {
		t.Errorf("keys -q = %q", h.out())
	}
	h.mustRun(0, "--format", "json", "secret", "helpers", "keys", "vault")
	var keys []api.SecretHelperKey
	if err := json.Unmarshal([]byte(h.out()), &keys); err != nil || len(keys) != 2 {
		t.Errorf("json = %q (%v)", h.out(), err)
	}
	h.mustRun(0, "secret", "helpers", "keys", "pass")
	if h.out() != "" || !strings.Contains(h.errs(), "gives no keys") {
		t.Errorf("no keys: stdout %q, stderr %q", h.out(), h.errs())
	}
	if code := h.run("secret", "helpers", "keys", "none"); code != 125 || !strings.Contains(h.errs(), "sandpit-credential-none") {
		t.Errorf("unknown: exit %d, %q", code, h.errs())
	}
	if code := h.run("secret", "helpers", "keys"); code != 125 {
		t.Errorf("no argument: exit %d", code)
	}
}
