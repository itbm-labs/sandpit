package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestSecretSetCustom(t *testing.T) {
	const value = "sk_test_custom-value-0123456789"
	h := newHarness(t)
	// The policy allows the host, so there is no policy warning.
	h.srv.Rules = []api.PolicyRule{{Id: "r1", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"api.stripe.com"}}}
	// The secret file is encrypted, so there is no warning about it.
	h.srv.Info.SecretStore = "file+systemd-creds"
	h.stdin = strings.NewReader(value + "\n")
	h.mustRun(0, "secret", "set-custom", "stripe", "--host", "api.stripe.com", "--env", "STRIPE_API_KEY,STRIPE_KEY", "--prefix", "sk_test_")
	if got := secretValue(h, "global/stripe"); got != value {
		t.Fatalf("stored %q", got)
	}
	want := "Custom secret stripe is set for global in the file+systemd-creds store: host api.stripe.com, variables STRIPE_API_KEY, STRIPE_KEY.\n"
	if h.out() != want {
		t.Errorf("output = %q", h.out())
	}
	if strings.Contains(h.errs(), "Warning") || !strings.Contains(h.errs(), "next start") {
		t.Errorf("stderr = %q", h.errs())
	}
	var body api.SecretValue
	h.body("PUT", "/v1/secrets/global/stripe", &body)
	if body.Value != value || body.Custom == nil || str(body.Custom.Host) != "api.stripe.com" || body.Custom.Env == nil ||
		strings.Join(*body.Custom.Env, ",") != "STRIPE_API_KEY,STRIPE_KEY" || body.Custom.Prefix == nil || *body.Custom.Prefix != "sk_test_" {
		t.Errorf("body = %+v", body)
	}
	// The policy check is for the host of the secret, with no value.
	var check api.PolicyCheckRequest
	h.body("POST", "/v1/policy/check", &check)
	if str(check.Host) != "api.stripe.com" || check.Sandbox != nil {
		t.Errorf("policy check = %+v", check)
	}
	noValue(t, h, value)

	// With no --env and no --prefix, the body has neither: the daemon
	// picks the defaults. An empty --prefix is sent.
	h.stdin = strings.NewReader(value)
	h.mustRun(0, "secret", "set-custom", "jira", "--host", "jira.example.com:8443", "--sandbox", "box", "--value-stdin")
	var raw map[string]json.RawMessage
	h.body("PUT", "/v1/secrets/box/jira", &raw)
	var spec map[string]any
	if err := json.Unmarshal(raw["custom"], &spec); err != nil || len(spec) != 1 || spec["host"] != "jira.example.com:8443" {
		t.Errorf("custom = %s", raw["custom"])
	}
	h.body("POST", "/v1/policy/check", &check)
	if str(check.Host) != "jira.example.com" || check.Port == nil || *check.Port != 8443 || str(check.Sandbox) != "box" {
		t.Errorf("policy check = %+v", check)
	}
	// The host is not allowed: a warning with the command that allows it.
	if !strings.Contains(h.errs(), "Warning: the network policy does not allow jira.example.com:8443 (rule preset:default-deny)") ||
		!strings.Contains(h.errs(), "sandpit policy allow network jira.example.com:8443 --sandbox box") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.stdin = strings.NewReader(value)
	h.mustRun(0, "secret", "set-custom", "bare", "--host", "api.stripe.com", "--prefix", "")
	h.body("PUT", "/v1/secrets/global/bare", &body)
	if body.Custom == nil || body.Custom.Prefix == nil || *body.Custom.Prefix != "" {
		t.Errorf("empty prefix: %+v", body.Custom)
	}

	// A variable of a built-in service gives a warning.
	h.stdin = strings.NewReader(value)
	h.mustRun(0, "secret", "set-custom", "gitea", "--host", "api.stripe.com", "--env", "GH_TOKEN")
	if !strings.Contains(h.errs(), "Warning: the variable GH_TOKEN is also a variable of the built-in service github.") {
		t.Errorf("stderr = %q", h.errs())
	}

	// JSON output.
	h.stdin = strings.NewReader(value)
	h.mustRun(0, "--format", "json", "secret", "set-custom", "stripe", "--host", "api.stripe.com")
	var s api.Secret
	if err := json.Unmarshal([]byte(h.out()), &s); err != nil || s.Kind != api.SecretKindCustom || s.Env == nil || (*s.Env)[0] != "STRIPE" {
		t.Errorf("json = %q (%v)", h.out(), err)
	}

	// secret set changes only the value.
	h.stdin = strings.NewReader(value + "-new")
	h.mustRun(0, "secret", "set", "stripe")
	if got := secretValue(h, "global/stripe"); got != value+"-new" {
		t.Errorf("stored %q", got)
	}
	raw = nil
	h.body("PUT", "/v1/secrets/global/stripe", &raw)
	if _, ok := raw["custom"]; ok {
		t.Error("secret set sent a custom definition")
	}
	if strings.Contains(h.errs(), "Restart it") {
		t.Errorf("stderr = %q", h.errs())
	}
	noValue(t, h, value)
	noValue(t, h, value+"-new")

	// ls shows the variables; rm removes the definition.
	h.mustRun(0, "secret", "ls")
	if row := tableLine(h.out(), "stripe"); !strings.Contains(row, "custom") || !strings.Contains(row, "STRIPE") || !strings.Contains(row, "api.stripe.com") {
		t.Errorf("ls = %q", h.out())
	}
	if !strings.Contains(h.out(), "VARIABLES") {
		t.Errorf("ls has no VARIABLES column: %q", h.out())
	}
	h.mustRun(0, "secret", "rm", "stripe")
	h.srv.Lock()
	_, def := h.srv.CustomSecrets["global/stripe"]
	h.srv.Unlock()
	if def || secretValue(h, "global/stripe") != "" {
		t.Error("rm did not remove the custom secret")
	}
	h.stdin = strings.NewReader(value)
	if code := h.run("secret", "set", "stripe"); code == 0 || !strings.Contains(h.errs(), "set-custom stripe") {
		t.Errorf("set after rm: exit %d, %q", code, h.errs())
	}
	noValue(t, h, value)
}

func TestSecretSetCustomErrors(t *testing.T) {
	const value = "sk_live-in-argv-000000"
	h := newHarness(t)
	for _, tc := range []struct {
		args []string
		code int
		msg  string
	}{
		{[]string{"secret", "set-custom", "stripe"}, 125, "needs the host"},
		{[]string{"secret", "set-custom", "--host", "api.stripe.com"}, 125, "needs a NAME"},
		{[]string{"secret", "set-custom", "stripe", value, "--host", "api.stripe.com"}, 125, "never as an argument"},
		{[]string{"secret", "set-custom", "stripe", "--host", "api.stripe.com", "--value", value}, 125, ""},
	} {
		h.stdin = strings.NewReader("")
		if code := h.run(tc.args...); code != tc.code || !strings.Contains(h.errs(), tc.msg) {
			t.Errorf("%v: exit %d, stderr %q", tc.args[:3], code, h.errs())
		}
		noValue(t, h, value)
	}
	// An empty value.
	h.stdin = strings.NewReader("\n")
	if code := h.run("secret", "set-custom", "stripe", "--host", "api.stripe.com"); code != 125 || !strings.Contains(h.errs(), "the secret is empty") {
		t.Errorf("empty: exit %d, %q", code, h.errs())
	}
	// The daemon refuses a short value and a host with a path.
	h.stdin = strings.NewReader("short")
	if code := h.run("secret", "set-custom", "stripe", "--host", "api.stripe.com"); code == 0 || !strings.Contains(h.errs(), "at least 8 bytes") {
		t.Errorf("short: exit %d, %q", code, h.errs())
	}
	h.stdin = strings.NewReader(value)
	if code := h.run("secret", "set-custom", "stripe", "--host", "api.stripe.com/v1"); code == 0 || !strings.Contains(h.errs(), "must be a host name") {
		t.Errorf("a path: exit %d, %q", code, h.errs())
	}
	// The prompt in a terminal, and --no-input.
	h.term.isTerm = true
	h.term.password = " " + value + " \n"
	h.mustRun(0, "secret", "set-custom", "stripe", "--host", "api.stripe.com")
	if got := secretValue(h, "global/stripe"); got != value {
		t.Errorf("stored %q", got)
	}
	if !strings.HasPrefix(h.errs(), "Value for stripe (no echo): \n") {
		t.Errorf("prompt = %q", h.errs())
	}
	if code := h.run("--no-input", "secret", "set-custom", "stripe", "--host", "api.stripe.com"); code != 125 ||
		!strings.Contains(h.errs(), "secret set-custom needs a value") ||
		!strings.Contains(h.errs(), "Hint: Give the value on stdin: sandpit secret set-custom stripe --host api.stripe.com --value-stdin < FILE") {
		t.Errorf("--no-input: exit %d, %q", code, h.errs())
	}
	// The hint keeps the variables, the prefix and the scope.
	if code := h.run("--no-input", "secret", "set-custom", "jira", "--host", "jira.example.com", "--env", "JIRA_TOKEN", "--env", "JIRA_KEY", "--prefix", "", "--sandbox", "box"); code != 125 ||
		!strings.Contains(h.errs(), `Hint: Give the value on stdin: sandpit secret set-custom jira --host jira.example.com --env JIRA_TOKEN,JIRA_KEY --prefix "" --sandbox box --value-stdin < FILE`) {
		t.Errorf("--no-input with a sandbox: exit %d, %q", code, h.errs())
	}
	noValue(t, h, value)
}

// tableLine returns the first line of a table that starts with name.
func tableLine(out, name string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, name+" ") {
			return l
		}
	}
	return ""
}
