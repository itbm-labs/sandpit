package tui

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// addSecrets adds a secret of each kind to the fake daemon: a service
// secret, a sandbox secret, an OAuth login, a custom secret and a secret
// of a credential helper.
func (h *harness) addSecrets() {
	at := time.Date(2026, 12, 10, 8, 30, 0, 0, time.UTC)
	exp := time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC)
	list := []api.Secret{
		{Scope: "global", Name: "anthropic", Kind: api.SecretKindService, Env: &[]string{"ANTHROPIC_API_KEY"},
			Hosts: &[]string{"api.anthropic.com"}, Store: ptr("file"), UpdatedAt: &at},
		{Scope: "claude-app", Name: "github", Kind: api.SecretKindService, Env: &[]string{"GH_TOKEN", "GITHUB_TOKEN"},
			Hosts: &[]string{"api.github.com", "github.com"}, Store: ptr("file"), UpdatedAt: &at},
		{Scope: "global", Name: "openai", Kind: api.SecretKindService, Env: &[]string{"OPENAI_API_KEY"},
			Hosts: &[]string{"api.openai.com"}, Store: ptr("file"), UpdatedAt: &at,
			Oauth: &api.SecretOAuth{Provider: "openai", AccountEmail: ptr("me@example.com"), ExpiresAt: &exp, Origin: api.SecretOAuthOriginHost}},
		{Scope: "global", Name: "corp-api", Kind: api.SecretKindCustom, Env: &[]string{"CORP_API_KEY"},
			Hosts: &[]string{"api.corp.example"}, Store: ptr("file"), UpdatedAt: &at},
		{Scope: "global", Name: "npm", Kind: api.SecretKindCustom, Env: &[]string{"NPM_TOKEN"},
			Hosts: &[]string{"registry.npmjs.org"}, Store: ptr("helper:op"), Helper: ptr("op")},
	}
	h.srv.Lock()
	defer h.srv.Unlock()
	for _, s := range list {
		h.srv.Secrets[s.Scope+"/"+s.Name] = s
		h.srv.SecretValues[s.Scope+"/"+s.Name] = "old-value-1234"
	}
	h.srv.CustomSecrets["global/corp-api"] = api.CustomSecretSpec{Hosts: &[]string{"api.corp.example"}, Env: &[]string{"CORP_API_KEY"}}
}

// secretValue returns the value of a secret in the fake daemon.
func (h *harness) secretValue(key string) string {
	h.srv.Lock()
	defer h.srv.Unlock()
	return h.srv.SecretValues[key]
}

// typeText sends each character of s as a key press.
func (h *harness) typeText(s string) {
	h.t.Helper()
	for _, r := range s {
		h.tm.Send(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

// secretsTabOf returns the Secrets tab.
func secretsTabOf(m *model) *secretsTab {
	for _, t := range m.tabs {
		if s, ok := t.(*secretsTab); ok {
			return s
		}
	}
	return nil
}

// selectSecret moves the selection to a secret.
func (h *harness) selectSecret(scope, name string) {
	h.t.Helper()
	h.press("g")
	for range 10 {
		var done bool
		h.inspect(func(m *model) {
			s := secretsTabOf(m).selected()
			done = s != nil && s.Scope == scope && s.Name == name
		})
		if done {
			return
		}
		h.press("down")
	}
	h.t.Fatalf("cannot select the secret %s/%s:\n%s", scope, name, h.frame())
}

// TestSecrets checks the Secrets tab: the list, the details of each kind,
// a new secret with a masked value, a paste, the checks of the form, a
// helper secret and the remove.
func TestSecrets(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.addSecrets()
	h.start()
	h.waitReady()
	h.press("4")
	h.waitText("corp-api")
	h.waitText("5 secrets. No command shows a value.")
	h.goldenSub("list")

	h.selectSecret("global", "openai")
	h.waitText("me@example.com")
	h.goldenSub("oauth")

	// A new secret: the value never shows, and q, ? and 1 are text.
	const value = "ghp_q?1-SECRET-VALUE"
	h.press("n")
	h.waitText("Set a secret")
	h.goldenSub("new")
	h.typeText("github")
	h.press("enter")
	h.waitFor("the scope field", func(m *model) bool { return secretsTabOf(m).form.cur == 1 })
	h.press("enter")
	h.typeText(value)
	h.waitText(strings.Repeat("•", len(value)) + "_")
	frame := h.frame()
	if strings.Contains(frame, "SECRET") {
		t.Fatalf("the screen shows the value:\n%s", frame)
	}
	h.goldenSub("value")
	var f *form
	h.inspect(func(m *model) { f = secretsTabOf(m).form })
	h.press("enter")
	h.waitText("Set the secret github (global) in the file store.")
	if got := h.secretValue("global/github"); got != value {
		t.Errorf("value = %q, want %q", got, value)
	}
	// The form overwrote the text of its fields.
	h.inspect(func(m *model) {
		if secretsTabOf(m).form != nil {
			t.Error("the form is still open")
		}
		for _, field := range f.fields {
			if b := field.buf[:cap(field.buf)]; bytes.ContainsFunc(b, func(r rune) bool { return r != 0 }) {
				t.Errorf("the field %s keeps its text: %q", field.label, b)
			}
		}
	})
	h.waitFor("the new secret in the list", func(m *model) bool { return secretsTabOf(m).total == 6 })

	// A paste sets the value of the selected secret. The line end at the
	// end is not part of the value.
	h.selectSecret("global", "anthropic")
	h.press("enter")
	h.waitText("Set the value of anthropic (global)")
	h.tm.Send(tea.PasteMsg{Content: "sk-ant-PASTED\n"})
	h.waitText(strings.Repeat("•", len("sk-ant-PASTED")) + "_")
	h.press("enter")
	h.waitText("Set the secret anthropic (global) in the file store.")
	if got := h.secretValue("global/anthropic"); got != "sk-ant-PASTED" {
		t.Errorf("value = %q, want sk-ant-PASTED", got)
	}

	// An empty value: the form stays open and tells why.
	h.press("enter")
	h.waitText("Set the value of anthropic (global)")
	h.press("enter")
	h.waitText("Type the value. The value cannot be empty.")
	// Esc closes the form and sends nothing.
	h.typeText("abc")
	h.press("esc")
	h.waitFor("the form closes", func(m *model) bool { return secretsTabOf(m).form == nil })
	if got := h.secretValue("global/anthropic"); got != "sk-ant-PASTED" {
		t.Errorf("Esc changed the value to %q", got)
	}

	// A helper secret takes no value.
	h.selectSecret("global", "npm")
	h.press("s")
	h.waitText("npm (global) gets its value from the credential helper op.")

	// A sandbox secret: the details name the sandbox.
	h.selectSecret("claude-app", "github")
	h.waitText("the sandbox claude-app")

	// x asks first, then removes the secret.
	h.selectSecret("global", "corp-api")
	h.press("x")
	h.waitText("Remove the secret corp-api (global)?")
	h.goldenSub("remove")
	h.press("n")
	h.waitFor("the question closes", func(m *model) bool { return m.e.prompt == nil })
	h.press("x", "y")
	h.waitText("Removed the secret corp-api (global).")
	if n := len(h.srv.RequestsTo("DELETE", "/v1/secrets/global/corp-api")); n != 1 {
		t.Errorf("DELETE calls = %d, want 1", n)
	}
	h.waitFor("the list without the secret", func(m *model) bool { return secretsTabOf(m).total == 5 })

	// The value is in no frame that the program wrote.
	h.press("ctrl+c")
	out, err := io.ReadAll(h.tm.FinalOutput(t, teatest.WithFinalTimeout(5*time.Second)))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"SECRET-VALUE", "PASTED", "old-value"} {
		if bytes.Contains(out, []byte(v)) {
			t.Errorf("the output has the value %q", v)
		}
	}
}

// TestSecretDetails checks the scope of an account and the problem of a
// secret in the details.
func TestSecretDetails(t *testing.T) {
	h := newHarness(t)
	h.addSecrets()
	hint := "Make a new token, then run: sandpit secret set github --account work"
	h.srv.Secrets["account_work/github"] = api.Secret{Scope: "account_work", Name: "github", Kind: api.SecretKindService,
		Status: &api.SecretStatus{State: api.SecretStateRejected, Message: "api.github.com\x1b[2J refused the credential with HTTP 401.", Hint: &hint}}
	h.srv.Secrets["global/mistral"] = api.Secret{Scope: "global", Name: "mistral", Kind: api.SecretKindService,
		Status: &api.SecretStatus{State: api.SecretStateOk, Message: "A server accepted the credential."}}
	h.start()
	h.waitReady()
	h.press("4")
	h.waitText("account_work")
	h.selectSecret("account_work", "github")
	h.waitText("the account work")
	h.waitText("Problem")
	h.waitText("refused the credential with HTTP 401. Make a new token")
	h.selectSecret("global", "mistral")
	h.waitText("mistral")
	if f := h.frame(); strings.Contains(f, "Problem") {
		t.Errorf("a secret that works has a problem:\n%s", f)
	}
	if got := scopeFlag("account_work"); got != " --account work" {
		t.Errorf("scopeFlag = %q", got)
	}
}

// TestSecretError checks that the banner of a refused value names the
// secret, and does not show the value.
func TestSecretError(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.waitReady()
	h.press("4")
	h.waitText("No secrets. Press n to set one")
	h.press("n")
	h.typeText("nosuch")
	h.press("enter", "enter")
	h.typeText("value-NOT-SHOWN")
	h.press("enter")
	h.waitText("Cannot set the secret nosuch (global): unknown service")
	if strings.Contains(h.frame(), "NOT-SHOWN") {
		t.Fatalf("the screen shows the value:\n%s", h.frame())
	}
	h.srv.Lock()
	n := len(h.srv.SecretValues)
	h.srv.Unlock()
	if n != 0 {
		t.Errorf("the fake daemon has %d values", n)
	}
}

// TestFormLimits checks the limits of a form: a value longer than the
// limit, control characters in a field that is not masked, backspace and
// Ctrl-U.
func TestFormLimits(t *testing.T) {
	name := &textField{label: "Name", max: 8}
	value := &textField{label: "Value", masked: true, max: 4}
	f := &form{fields: []*textField{name, value}}
	f.add("ab\x1b[2Jc\u202e")
	if got := string(name.buf); got != "ab[2Jc" {
		t.Errorf("name = %q, want ab[2Jc", got)
	}
	f.add("xyz")
	if f.problem == "" || string(name.buf) != "ab[2Jc" {
		t.Errorf("a text over the limit: problem %q, name %q", f.problem, name.buf)
	}
	f.cur = 1
	f.paste("a\x00b\n")
	if got := string(value.buf); got != "a\x00b" {
		t.Errorf("value = %q, want the pasted text with its control character", got)
	}
	if cap(value.buf) != value.max {
		t.Errorf("the value buffer has the capacity %d, want %d", cap(value.buf), value.max)
	}
	if got := value.display(10, "*"); got != "***" {
		t.Errorf("display = %q, want ***", got)
	}
	value.backspace()
	if got := string(value.buf); got != "a\x00" || value.buf[:3][2] != 0 {
		t.Errorf("backspace left %q", value.buf[:3])
	}
	k := tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl}
	if closed, _ := f.key(k); closed || len(value.buf) != 0 {
		t.Errorf("Ctrl-U: closed %v, value %q", closed, value.buf)
	}
	f.close()
	for _, field := range f.fields {
		if bytes.ContainsFunc(field.buf[:cap(field.buf)], func(r rune) bool { return r != 0 }) {
			t.Errorf("close left the text of %s", field.label)
		}
	}
}
