package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// addService gives the fake daemon one more service.
func addService(h *harness, name, variable string) {
	h.srv.Lock()
	defer h.srv.Unlock()
	h.srv.Services = append(h.srv.Services, api.Service{Name: name, Env: []string{variable}, Hosts: []string{"api." + name + ".example"}})
}

// TestSecretSetChecksFirst checks that a wrong name gives its error before
// the question for the value.
func TestSecretSetChecksFirst(t *testing.T) {
	h := newHarness(t)
	h.term.isTerm = true
	h.term.password = "sk-ant-test-0123456789\n"
	if code := h.run("secret", "set", "antropic"); code != 125 || strings.Contains(h.errs(), "Value for") {
		t.Errorf("exit %d, %q", code, h.errs())
	}
	if code := h.run("secret", "set-custom", "tok", "--host", "a b"); code != 125 || strings.Contains(h.errs(), "Value for") {
		t.Errorf("set-custom: exit %d, %q", code, h.errs())
	}
	for _, r := range h.srv.RequestsTo("PUT", "/v1/secrets/global/antropic") {
		if strings.Contains(string(r.Body), "sk-ant") {
			t.Error("the value went to the daemon")
		}
	}
	// A daemon that does not know the check: the CLI goes on.
	h.srv.Lock()
	h.srv.NoDryRun = true
	h.srv.Unlock()
	h.mustRun(0, "secret", "set", "anthropic")
	if got := secretValue(h, "global/anthropic"); got != "sk-ant-test-0123456789" {
		t.Errorf("stored %q", got)
	}
}

// TestSecretOldDaemon checks the commands with a daemon that is older than
// this CLI. The error tells what to do, and the user types no value for
// nothing.
func TestSecretOldDaemon(t *testing.T) {
	const value = "sk-ant-test-0123456789"
	h := newHarness(t)
	h.srv.Lock()
	h.srv.OldSecrets = true
	h.srv.Unlock()
	h.term.isTerm = true
	h.term.password = value + "\n"
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"set", "anthropic", "--account", "work"}, "the daemon has no accounts for secrets"},
		{[]string{"rm", "anthropic", "--account", "work"}, `no sandbox "account_work"`},
		{[]string{"set-custom", "tok", "--host", "a.example", "--host", "b.example"}, `unknown field "hosts"`},
		{[]string{"set-custom", "tok", "--host", "a.example", "--in", "header,body"}, `unknown field "places"`},
		{[]string{"set-custom", "tok", "--host", "a.example", "--keep-value"}, `unknown field "keep_value"`},
		{[]string{"verify", "anthropic"}, "no API endpoint POST /v1/secrets/global/anthropic/verify"},
	} {
		code := h.run(append([]string{"secret"}, tt.args...)...)
		errs := h.errs()
		if code != 125 || !strings.Contains(errs, tt.want) || !strings.Contains(errs, "older than this CLI") ||
			!strings.Contains(errs, "Hint: On the computer of the daemon, update Sandpit if necessary. Then restart the daemon: sandpit daemon restart.") {
			t.Errorf("%v: exit %d, %q", tt.args, code, errs)
		}
		if strings.Contains(errs, "Value for") || strings.Contains(errs, "The API paths") {
			t.Errorf("%v: %q", tt.args, errs)
		}
	}
	// The commands of the old version work.
	h.mustRun(0, "secret", "set", "anthropic")
	h.mustRun(0, "secret", "set-custom", "tok", "--host", "a.example")
	if got := secretValue(h, "global/anthropic"); got != value {
		t.Errorf("stored %q", got)
	}
}

// TestSecretWarnings checks the warnings of the daemon for a value, and
// --verify.
func TestSecretWarnings(t *testing.T) {
	const value = "sk-proj-0123456789"
	h := newHarness(t)
	addService(h, "groq", "GROQ_API_KEY")
	h.srv.Lock()
	h.srv.SecretWarnings = map[string][]string{"global/anthropic": {"The value does not look like a key of anthropic.\x1b[31m"}}
	h.srv.Verifications = map[string]api.SecretVerification{
		"global/anthropic": {Result: api.SecretVerificationRefused, Message: "api.anthropic.com refused the credential with HTTP 401.", Hint: ptr("To set a new value, run: sandpit secret set anthropic"), Host: ptr("api.anthropic.com"), HttpStatus: ptr(401)},
		"global/openai":    {Result: api.SecretVerificationAccepted, Message: "api.openai.com accepted the credential."},
		"global/groq":      {Result: api.SecretVerificationUnknown, Message: "api.groq.com did not answer."},
	}
	h.srv.Unlock()

	h.stdin = strings.NewReader(value)
	h.mustRun(0, "secret", "set", "anthropic")
	if !strings.Contains(h.errs(), "Warning: The value does not look like a key of anthropic.") || strings.Contains(h.errs(), "\x1b") {
		t.Errorf("stderr = %q", h.errs())
	}

	h.stdin = strings.NewReader(value)
	if code := h.run("secret", "set", "anthropic", "--verify"); code != 1 || !strings.Contains(h.out(), "Secret anthropic is set") ||
		!strings.Contains(h.errs(), "the secret anthropic does not work: api.anthropic.com refused the credential with HTTP 401.") ||
		!strings.Contains(h.errs(), "Hint: To set a new value") {
		t.Errorf("refused: exit %d, %q, %q", code, h.out(), h.errs())
	}
	h.stdin = strings.NewReader(value)
	h.mustRun(0, "secret", "set", "openai", "--verify")
	if !strings.Contains(h.errs(), "api.openai.com accepted the credential.") {
		t.Errorf("accepted: %q", h.errs())
	}
	h.stdin = strings.NewReader(value)
	h.mustRun(0, "secret", "set", "groq", "--verify")
	if !strings.Contains(h.errs(), "Warning: Sandpit cannot tell if the secret groq works: api.groq.com did not answer.") {
		t.Errorf("unknown: %q", h.errs())
	}
	// A service with no check: the secret is set, with a warning.
	h.stdin = strings.NewReader("ghp_0123456789")
	h.mustRun(0, "secret", "set", "github", "--verify")
	if !strings.Contains(h.errs(), "Warning: Sandpit did not check the value: Sandpit cannot check the secret github") {
		t.Errorf("no check: %q", h.errs())
	}
	h.stdin = strings.NewReader(value)
	var s api.Secret
	if code := h.run("--format", "json", "secret", "set", "anthropic", "--verify"); code != 1 || json.Unmarshal([]byte(h.out()), &s) != nil || s.Status == nil || s.Status.State != api.SecretStateRejected {
		t.Errorf("json: exit %d, %q", code, h.out())
	}
	noValue(t, h, value)

	// secret verify.
	for _, tc := range []struct {
		name string
		code int
		want string
	}{
		{"openai", 0, "The secret openai works: api.openai.com accepted the credential."},
		{"anthropic", 1, "the secret anthropic does not work"},
		{"groq", 1, "Sandpit cannot tell if the secret groq works"},
		{"github", 125, "Sandpit cannot check the secret github"},
		{"xai", 125, "not found"},
	} {
		if code := h.run("secret", "verify", tc.name); code != tc.code || !strings.Contains(h.out()+h.errs(), tc.want) {
			t.Errorf("verify %s: exit %d, %q, %q", tc.name, code, h.out(), h.errs())
		}
	}
	var v api.SecretVerification
	if code := h.run("--format", "json", "secret", "verify", "anthropic"); code != 1 || json.Unmarshal([]byte(h.out()), &v) != nil || v.Result != api.SecretVerificationRefused {
		t.Errorf("verify json: exit %d, %q", code, h.out())
	}
	if code := h.run("secret", "set", "openai", "--oauth", "--verify"); code != 125 || !strings.Contains(h.errs(), "not with --oauth") {
		t.Errorf("--oauth --verify: exit %d, %q", code, h.errs())
	}
}

// TestSecretSetHelperFails checks that the error of the first run of a
// credential helper goes to the user.
func TestSecretSetHelperFails(t *testing.T) {
	h := newHarness(t)
	setFakeHelpers(h)
	h.srv.Lock()
	h.srv.HelperStates = map[string]api.SecretStatus{
		"global/github": {State: api.SecretStateHelperFailed, Message: "The credential helper vault did not give the value: it has no value for the key. Its error text: no such key", Hint: ptr("Check the key. To see the keys of the helper, run: sandpit secret helpers keys vault")},
		"global/jira":   {State: api.SecretStateHelperFailed, Message: "The credential helper vault did not give the value: it stopped with exit code 1."},
	}
	h.srv.Unlock()
	code := h.run("secret", "set", "github", "--helper", "vault", "--key", "kv/github")
	if code != 1 || !strings.Contains(h.out(), "Secret github is set for global") ||
		!strings.Contains(h.errs(), "Error: the secret github has no value: The credential helper vault did not give the value: it has no value for the key. Its error text: no such key") ||
		!strings.Contains(h.errs(), "Hint: The secret is set, and the daemon runs the helper again when a sandbox needs the value. Check the key. To see the keys of the helper, run: sandpit secret helpers keys vault\n") {
		t.Errorf("exit %d, %q, %q", code, h.out(), h.errs())
	}
	code = h.run("secret", "set-custom", "jira", "--host", "jira.example.com", "--helper", "vault", "--key", "kv/jira")
	if code != 1 || !strings.Contains(h.out(), "Custom secret jira is set") || !strings.Contains(h.errs(), "the secret jira has no value") {
		t.Errorf("custom: exit %d, %q, %q", code, h.out(), h.errs())
	}
}

// TestSecretLsState checks the STATE column and what ls tells to do.
func TestSecretLsState(t *testing.T) {
	h := newHarness(t)
	at := time.Now().Add(-5 * time.Minute)
	h.srv.Lock()
	h.srv.Secrets = map[string]api.Secret{
		"global/github": {Scope: "global", Name: "github", Kind: api.SecretKindService, Status: &api.SecretStatus{
			State: api.SecretStateRejected, Message: "api.github.com refused the credential with HTTP 401.", Hint: ptr("To set a new value, run: sandpit secret set github"), Time: &at, Sandbox: ptr("web\x1b[2J")}},
		"account_work/openai": {Scope: "account_work", Name: "openai", Kind: api.SecretKindService, Status: &api.SecretStatus{State: api.SecretStateOk, Message: "x"}},
		"box/jira": {Scope: "box", Name: "jira", Kind: api.SecretKindCustom, Hosts: &[]string{"a.example.com", "b.example.com"}, Places: &[]api.SecretPlace{"header", "body"}, Status: &api.SecretStatus{
			State: api.SecretStateHelperFailed, Message: "The credential helper vault did not give the value: it stopped."}},
		"global/anthropic": {Scope: "global", Name: "anthropic", Kind: api.SecretKindService, Oauth: &api.SecretOAuth{NeedsLogin: true}},
		"global/xai":       {Scope: "global", Name: "xai", Kind: api.SecretKindService},
	}
	h.srv.Unlock()
	h.mustRun(0, "secret", "ls")
	lines := strings.Split(h.out(), "\n")
	at0, at1 := strings.Index(lines[0], "STATE"), strings.Index(lines[0], "VARIABLES")
	for name, want := range map[string]string{"github": "refused", "openai": "ok", "jira": "helper failed", "anthropic": "login needed", "xai": "-"} {
		if row := tableLine(h.out(), name); strings.TrimSpace(row[at0:at1]) != want {
			t.Errorf("%s: row %q, want the state %q", name, row, want)
		}
	}
	if row := tableLine(h.out(), "openai"); !strings.Contains(row, "account work") {
		t.Errorf("row %q", row)
	}
	if row := tableLine(h.out(), "jira"); !strings.Contains(row, "a.example.com,b.example.com (header, body)") {
		t.Errorf("row %q", row)
	}
	for _, want := range []string{
		"Warning: the secret github (global) does not work. api.github.com refused the credential with HTTP 401, 5 minutes ago, for the sandbox web",
		"To set a new value, run: sandpit secret set github",
		"Warning: the secret jira (box) does not work. The credential helper vault did not give the value: it stopped.",
		"Warning: the secret anthropic (global) does not work. The login needs a new sign-in. To log in again, run: sandpit secret login anthropic",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr has no %q: %q", want, h.errs())
		}
	}
	if strings.Contains(h.errs(), "\x1b") || strings.Contains(h.errs(), "openai") || strings.Contains(h.errs(), "xai") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// TestSecretAccount checks the option --account of the secret commands.
func TestSecretAccount(t *testing.T) {
	const value = "ghp_work0123456789"
	h := newHarness(t)
	h.stdin = strings.NewReader(value)
	h.mustRun(0, "secret", "set", "github", "--account", "work")
	if !strings.Contains(h.errs(), "sandpit run AGENT --account github=work") {
		t.Errorf("the command does not tell how a sandbox gets the secret: %q", h.errs())
	}
	if got := secretValue(h, "account_work/github"); got != value {
		t.Fatalf("stored %q", got)
	}
	if !strings.Contains(h.out(), "Secret github is set for account work in the file store.") {
		t.Errorf("output %q", h.out())
	}
	for _, args := range [][]string{
		{"secret", "set", "github", "--account", "Work"},
		{"secret", "set", "github", "--account", ""},
		{"secret", "set", "github", "--account", "work", "--sandbox", "box"},
		{"secret", "rm", "github", "--account", "a_b"},
	} {
		h.stdin = strings.NewReader(value)
		if code := h.run(args...); code != 125 || !strings.Contains(h.errs(), "--account") {
			t.Errorf("%v: exit %d, %q", args, code, h.errs())
		}
	}
	h.env["MY"] = value
	h.mustRun(0, "secret", "import-env", "MY", "--service", "github", "--account", "home")
	if got := secretValue(h, "account_home/github"); got != value {
		t.Errorf("stored %q", got)
	}
	h.mustRun(0, "secret", "rm", "github", "--account", "work")
	if got := secretValue(h, "account_work/github"); got != "" {
		t.Error("rm did not remove the secret")
	}
	noValue(t, h, value)
}

// TestSetCustomDefinition checks the hosts, the places and --keep-value.
func TestSetCustomDefinition(t *testing.T) {
	const value = "tok-custom-0123456789"
	h := newHarness(t)
	h.stdin = strings.NewReader(value)
	h.mustRun(0, "secret", "set-custom", "tok", "--host", "api.example.com,*.example.net", "--host", "b.example.org:8443", "--in", "header", "--in", "BODY,header")
	var body api.SecretValue
	h.body("PUT", "/v1/secrets/global/tok", &body)
	if body.Custom == nil || body.Custom.Host != nil || !slices.Equal(strs(body.Custom.Hosts), []string{"api.example.com", "*.example.net", "b.example.org:8443"}) ||
		body.Custom.Places == nil || !slices.Equal(*body.Custom.Places, []api.SecretPlace{"header", "body"}) {
		t.Errorf("custom %+v", body.Custom)
	}
	if want := "hosts api.example.com, *.example.net, b.example.org:8443, places header, body, variables TOK."; !strings.Contains(h.out(), want) {
		t.Errorf("output %q", h.out())
	}
	// The command for a wildcard is safe for a shell.
	if !strings.Contains(h.errs(), "does not allow *.example.net:443") || !strings.Contains(h.errs(), "sandpit policy allow network "+shellQuoted("*.example.net")) {
		t.Errorf("stderr %q", h.errs())
	}

	h.mustRun(0, "secret", "set-custom", "tok", "--in", "query", "--keep-value")
	body = api.SecretValue{}
	h.body("PUT", "/v1/secrets/global/tok", &body)
	if body.KeepValue == nil || !*body.KeepValue || body.Value != "" || body.Custom == nil || body.Custom.Hosts != nil || body.Custom.Host != nil ||
		body.Custom.Places == nil || !slices.Equal(*body.Custom.Places, []api.SecretPlace{"query"}) {
		t.Errorf("keep: %+v %+v", body, body.Custom)
	}
	if got := secretValue(h, "global/tok"); got != value {
		t.Errorf("stored %q", got)
	}
	noValue(t, h, value)

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--host", "a.example.com", "--in", "path"}, "unknown place"},
		{[]string{"--host", "a.example.com", "--in", ""}, "--in needs"},
		{[]string{"--in", "body"}, "needs the host"},
		{[]string{"--keep-value", "--value-stdin", "--in", "body"}, "--keep-value keeps"},
		{[]string{"--keep-value", "--helper", "vault", "--key", "k"}, "--keep-value keeps"},
	} {
		h.stdin = strings.NewReader(value)
		if code := h.run(append([]string{"secret", "set-custom", "tok"}, tc.args...)...); code != 125 || !strings.Contains(h.errs(), tc.want) {
			t.Errorf("%v: exit %d, %q", tc.args, code, h.errs())
		}
	}
}

// TestSetCustomPolicy checks the policy warnings of set-custom: a rule of
// one sandbox can allow the host, and --allow adds a rule.
func TestSetCustomPolicy(t *testing.T) {
	const value = "tok-custom-0123456789"
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Id: "0123456789ab", Name: "alp", Agent: "shell"})
	h.srv.AddSandbox(api.Sandbox{Id: "0123456789ac", Name: "web", Agent: "shell"})
	h.srv.Lock()
	h.srv.Rules = []api.PolicyRule{{Id: "r1", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"api.example.com"}, Sandbox: ptr("alp")}}
	// The secret file is encrypted, so there is no warning about it.
	h.srv.Info.SecretStore = "file+systemd-creds"
	h.srv.Unlock()
	h.stdin = strings.NewReader(value)
	h.mustRun(0, "secret", "set-custom", "tok", "--host", "api.example.com")
	if want := "Warning: the network policy allows api.example.com:443 only in the sandbox alp, so only this sandbox can use the secret. To allow the host in all sandboxes, run: sandpit policy allow network api.example.com"; !strings.Contains(h.errs(), want) || strings.Contains(h.errs(), "does not allow") {
		t.Errorf("stderr %q", h.errs())
	}
	// In the scope of the sandbox, all is correct.
	h.stdin = strings.NewReader(value)
	h.mustRun(0, "secret", "set-custom", "tok", "--host", "api.example.com", "--sandbox", "alp")
	if strings.Contains(h.errs(), "Warning") {
		t.Errorf("stderr %q", h.errs())
	}
	h.stdin = strings.NewReader(value)
	h.mustRun(0, "secret", "set-custom", "tok", "--host", "api.example.com", "--host", "up.example.com", "--sandbox", "alp", "--allow")
	var rule api.PolicyRuleCreate
	h.body("POST", "/v1/policy/rules", &rule)
	if rule.Decision != api.RuleDecisionAllow || rule.Kind != api.Network || !slices.Equal(rule.Hosts, []string{"up.example.com"}) || str(rule.Sandbox) != "alp" {
		t.Errorf("rule %+v", rule)
	}
	if strings.Contains(h.errs(), "Warning") || !strings.Contains(h.errs(), "Added rule ") {
		t.Errorf("stderr %q", h.errs())
	}
	noValue(t, h, value)
}
