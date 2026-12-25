//go:build desktope2e && linux

package e2e

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// orgSinkValue is the value of the credential header that the test types.
// It must never show on the page after the save.
const orgSinkValue = "Bearer e2e-sink-value-5150"

// addOrgDemo adds an active organisation policy, event sinks, driver
// plug-ins and credential helpers to the fake daemon.
func addOrgDemo(f *clienttest.Server, now time.Time) {
	f.SetOrgPolicy(activeOrgPolicy(now))
	f.SetEventSinks([]api.EventSink{
		{
			Name: "audit-file", Type: api.EventSinkTypeJsonl, Format: api.EventSinkFormatSandpit, State: api.EventSinkStateOk,
			Delivered: ptr(int64(1820)), Failed: ptr(int64(0)), Dropped: ptr(int64(0)), Queued: ptr(0),
		},
		{
			Name: "otel", Type: api.EventSinkTypeOtlp, Protocol: ptr(api.EventSinkProtocolHTTPProtobuf), Format: api.EventSinkFormatOcsf,
			State: api.EventSinkStateFailing, Delivered: ptr(int64(12)), Failed: ptr(int64(3)), Dropped: ptr(int64(0)), Queued: ptr(2),
			LastError: ptr("HTTP status 401: the collector refused the credential"),
		},
		{
			Name: "acme-siem", Type: api.EventSinkTypeHTTP, Format: api.EventSinkFormatOcsf, State: api.EventSinkStateOk, Locked: true,
			Delivered: ptr(int64(640)), Failed: ptr(int64(0)), Dropped: ptr(int64(0)), Queued: ptr(0),
		},
	})
	f.SetDriverPlugins([]api.DriverPlugin{
		{
			Name: "firecracker", Kind: ptr("plugin"), Path: "/usr/local/lib/sandpit/plugins/sandpit-firecracker",
			Sha256: "5c1f0d9e7a2b44e1c0d3f8a9b6e2d1c4a7f0e3b9d2c5a8f1e4b7d0c3a6f9e2b5", State: api.DriverPluginStateRunning,
			Capabilities: &[]string{"exec", "ports"},
		},
		{
			Name: "chv", Kind: ptr("plugin"), Path: "/usr/local/lib/sandpit/plugins/sandpit-chv",
			Sha256: "93ab21c4e8f07d6a5b4c3d2e1f0a9b8c7d6e5f4a3b2c1d0e9f8a7b6c5d4e3f2a", State: api.DriverPluginStateFailed,
			Error: ptr("the plug-in stopped: exit status 1"),
		},
	})
	f.SetSecretHelpers(
		api.SecretHelper{Name: "1password", Path: "/usr/local/bin/sandpit-credential-1password"},
		api.SecretHelper{Name: "pass", Path: "/home/demo/.config/sandpit/helpers/sandpit-credential-pass", Version: ptr("1.2")},
		api.SecretHelper{Name: "vault", Path: "/usr/local/bin/sandpit-credential-vault", Version: ptr("1.0.0")},
	)
	f.SetSecretHelperKeys("vault",
		api.SecretHelperKey{Key: "secret/data/anthropic#api_key", Description: ptr("Anthropic API key")},
		api.SecretHelperKey{Key: "secret/data/github#token", Description: ptr("GitHub token")},
	)
}

// TestDesktopOrgPolicy checks the parts of the app for an organisation
// policy, event sinks, driver plug-ins and credential helpers against the
// fake daemon: the banner and the locked rules of the Network policy
// screen, a reload that finds an expired policy and a reload that finds an
// active policy again, a sink credential that goes to the daemon and not
// to the page, the plug-in list, and a service secret that gets its value
// from a credential helper.
func TestDesktopOrgPolicy(t *testing.T) {
	f := newFake(t)
	now := time.Now()
	addOrgDemo(f, now)
	a := StartApp(t, AppOptions{Host: f.Host()})

	// 1. The banner, the locked rules and the preset that the policy does
	// not allow.
	a.Go(t, "/policy", "screen-policy")
	var pol struct {
		State     string   `json:"state"`
		Name      string   `json:"name"`
		Preset    string   `json:"preset"`
		Locked    []string `json:"locked"`
		RemoveOff bool     `json:"removeOff"`
		AllowAll  bool     `json:"allowAll"`
		DenyAll   bool     `json:"denyAll"`
		Block     string   `json:"block"`
	}
	a.EvalInto(t, "main", `await waitFor(() => $('[data-testid="org-banner"]'), 15000, "the banner");
await waitFor(() => $$('[data-testid="global-rule"][data-locked="yes"]').length === 2, 15000, "the locked rules");
await waitFor(() => $('[data-testid="preset-block"]'), 15000, "the blocked preset");
const locked = $$('[data-testid="global-rule"][data-locked="yes"]');
return {
  state: $('[data-testid="org-banner"]').dataset.state,
  name: norm($('[data-testid="org-name"]').textContent),
  preset: norm($('[data-testid="org-preset"]').textContent),
  locked: locked.map((r) => r.dataset.source),
  removeOff: $('button[aria-label^="Remove the rule"]', locked[0]).disabled,
  allowAll: $('[data-testid="preset-allow-all"] input').disabled,
  denyAll: $('[data-testid="preset-deny-all"] input').disabled,
  block: norm($('[data-testid="preset-allow-all"] [data-testid="preset-block"]').textContent),
};`, &pol)
	if pol.State != "active" || pol.Name != "acme-engineering · serial 7" || pol.Preset != "At most Balanced." {
		t.Errorf("the banner shows the state %q, the policy %q and the preset %q", pol.State, pol.Name, pol.Preset)
	}
	if !slices.Equal(pol.Locked, []string{"org", "org"}) || !pol.RemoveOff {
		t.Errorf("the locked rules are %q, and Remove is off: %v", pol.Locked, pol.RemoveOff)
	}
	if !pol.AllowAll || pol.DenyAll || pol.Block != "Your organisation allows at most the preset Balanced." {
		t.Errorf("Allow all is off: %v, Deny all is off: %v, the reason is %q", pol.AllowAll, pol.DenyAll, pol.Block)
	}
	screenshot(t, a, "main", "policy-org")

	// 2. A reload that finds an expired policy shows an alert.
	f.SetOrgPolicyOnReload(api.OrgPolicy{
		State: api.OrgPolicyStateExpired, Dir: "/etc/sandpit/org", Name: ptr("acme-engineering"),
		Error: ptr("the policy bundle expired on 2026-01-01"),
	})
	var expired struct {
		Role   string `json:"role"`
		Error  string `json:"error"`
		Blocks int    `json:"blocks"`
	}
	a.EvalInto(t, "main", `click($('[data-testid="org-reload"]'));
await waitFor(() => ($('[data-testid="org-banner"]') || {dataset: {}}).dataset.state === "expired", 15000, "the expired banner");
await waitFor(() => $$('[data-testid="preset-block"]').length === 0, 15000, "the presets");
return {
  role: $('[data-testid="org-banner"]').getAttribute("role"),
  error: norm($('[data-testid="org-error"]').textContent),
  blocks: $$('[data-testid="preset-block"]').length,
};`, &expired)
	if expired.Role != "alert" || expired.Error != "the policy bundle expired on 2026-01-01" || expired.Blocks != 0 {
		t.Errorf("the expired banner has the role %q, the error %q and %d blocked presets", expired.Role, expired.Error, expired.Blocks)
	}
	if n := f.OrgPolicyReloads(); n != 1 {
		t.Errorf("the app loaded the policy again %d times, want 1", n)
	}

	// The administrator installs a new bundle. The next reload makes the
	// policy active again, and the organisation blocks a preset again.
	f.SetOrgPolicyOnReload(activeOrgPolicy(now))
	var again struct {
		State  string `json:"state"`
		Blocks int    `json:"blocks"`
	}
	a.EvalInto(t, "main", `click($('[data-testid="org-reload"]'));
await waitFor(() => ($('[data-testid="org-banner"]') || {dataset: {}}).dataset.state === "active", 15000, "the active banner");
await waitFor(() => $$('[data-testid="preset-block"]').length > 0, 15000, "the blocked preset");
return { state: $('[data-testid="org-banner"]').dataset.state, blocks: $$('[data-testid="preset-block"]').length };`, &again)
	if again.State != "active" || again.Blocks != 1 {
		t.Errorf("after the second reload, the banner state is %q and %d presets are blocked", again.State, again.Blocks)
	}
	if n := f.OrgPolicyReloads(); n != 2 {
		t.Errorf("the app loaded the policy again %d times, want 2", n)
	}

	// 3. The Event sinks part sends a credential to the daemon, and the
	// value leaves the page.
	a.Go(t, "/settings/sinks", "screen-settings")
	var sinks struct {
		Names  []string `json:"names"`
		Org    []string `json:"org"`
		OnPage bool     `json:"onPage"`
		Note   string   `json:"note"`
	}
	a.EvalInto(t, "main", fmt.Sprintf(`await waitFor(() => $$('[data-testid="sink-row"]').length === 3, 15000, "the sinks");
const names = $$('[data-testid="sink-row"]').map((r) => r.dataset.name);
const org = $$('[data-testid="sink-org"]').map((b) => b.closest("tr").dataset.name);
click($('button[aria-label="Set the credential of otel"]'));
await waitFor(() => $('[data-testid="sink-credential"]'), 5000, "the form");
setValue($('[data-testid="sink-header-value"]'), %q);
click($('[data-testid="sink-credential-save"]'));
await waitFor(() => $('[data-testid="sinks-note"]'), 10000, "the note");
const v = %q;
const onPage = (document.documentElement.textContent || "").includes(v) || $$("input").some((i) => i.value.includes(v));
return { names, org, onPage, note: norm($('[data-testid="sinks-note"]').textContent) };`, orgSinkValue, orgSinkValue), &sinks)
	if want := []string{"audit-file", "otel", "acme-siem"}; !slices.Equal(sinks.Names, want) {
		t.Errorf("the sinks are %q, want %q", sinks.Names, want)
	}
	if !slices.Equal(sinks.Org, []string{"acme-siem"}) {
		t.Errorf("the sinks of the organisation are %q", sinks.Org)
	}
	if sinks.OnPage {
		t.Error("the value of the credential header is still on the page")
	}
	if sinks.Note != "Saved the credential of the sink otel. The sink uses it at its next send." {
		t.Errorf("the note is %q", sinks.Note)
	}
	poll(t, 5*time.Second, "the credential of otel", func() error {
		got := f.EventSinkCredential("otel")
		if want := map[string]string{"Authorization": orgSinkValue}; !maps.Equal(got, want) {
			return errors.New("the fake daemon has not got the credential")
		}
		return nil
	})
	screenshot(t, a, "main", "settings-sinks")

	// 4. The Plug-ins part lists the plug-ins.
	a.Go(t, "/settings/plugins", "screen-settings")
	var plugins struct {
		States []string `json:"states"`
		Error  string   `json:"error"`
	}
	a.EvalInto(t, "main", `await waitFor(() => $$('[data-testid="plugin-row"]').length === 2, 15000, "the plug-ins");
return {
  states: $$('[data-testid="plugin-row"]').map((r) => r.dataset.name + "=" + r.dataset.state),
  error: norm(($('[data-testid="plugin-error"]') || {}).textContent || ""),
};`, &plugins)
	if want := []string{"firecracker=running", "chv=failed"}; !slices.Equal(plugins.States, want) || plugins.Error != "the plug-in stopped: exit status 1" {
		t.Errorf("the plug-ins are %q with the error %q", plugins.States, plugins.Error)
	}
	screenshot(t, a, "main", "settings-plugins")

	// 5. A service secret gets its value from a key of a helper. The
	// organisation policy allows only the helpers pass and vault, so the
	// dialog does not offer 1password.
	a.Go(t, "/secrets", "screen-secrets")
	var helper struct {
		Helpers []string `json:"helpers"`
		Keys    int      `json:"keys"`
		Key     string   `json:"key"`
		Badge   string   `json:"badge"`
		SetOff  bool     `json:"setOff"`
	}
	a.EvalInto(t, "main", `const open = await waitFor(() => $('button[aria-label="Use a helper for github"]'), 15000, "the button");
click(open);
const dialog = await waitFor(() => $('[data-testid="helper-dialog"]'), 5000, "the dialog");
await waitFor(() => $$('[data-testid="helper-name"] option').length === 2, 10000, "the helpers");
const helpers = $$('[data-testid="helper-name"] option').map((o) => o.value);
setValue($('[data-testid="helper-name"]'), "vault");
await sleep(100);
click($('[data-testid="helper-list-keys"]'));
await waitFor(() => $$('[data-testid="helper-key-item"]').length === 2, 10000, "the keys");
const keys = $$('[data-testid="helper-key-item"]').length;
click($$('[data-testid="helper-key-item"]')[1]);
await sleep(100);
const key = $('[data-testid="helper-key"]').value;
click($('[data-testid="helper-save"]'));
await waitFor(() => !$('[data-testid="helper-dialog"]'), 10000, "the dialog to close");
const row = await waitFor(() => {
  const r = $('[data-testid="service-row"][data-name="github"]');
  return r && $('[data-testid="helper-badge"]', r) ? r : null;
}, 10000, "the badge");
return {
  helpers, keys, key,
  badge: norm($('[data-testid="helper-badge"]', row).textContent),
  setOff: $('button[aria-label="Set key of github"]', row).disabled,
};`, &helper)
	if !slices.Equal(helper.Helpers, []string{"pass", "vault"}) || helper.Keys != 2 || helper.Key != "secret/data/github#token" {
		t.Errorf("the dialog lists the helpers %q and %d keys, and the key is %q", helper.Helpers, helper.Keys, helper.Key)
	}
	if helper.Badge != "Helpervault" || !helper.SetOff {
		t.Errorf("the row shows the badge %q, and Set key is off: %v", helper.Badge, helper.SetOff)
	}
	ref, ok := f.SecretHelperRef("global", "github")
	if !ok || ref.Helper != "vault" || ref.Key != "secret/data/github#token" {
		t.Errorf("the fake daemon has the reference %+v (%v)", ref, ok)
	}
	screenshot(t, a, "main", "secrets-helper")
}

// activeOrgPolicy returns an active organisation policy. It allows at most
// the preset Balanced, adds two locked rules and allows only the credential
// helpers pass and vault.
func activeOrgPolicy(now time.Time) api.OrgPolicy {
	return api.OrgPolicy{
		State: api.OrgPolicyStateActive, Dir: "/etc/sandpit/org",
		Name: ptr("acme-engineering"), Serial: ptr(int64(7)),
		KeyId:     ptr("RWQf6LRCGA9i53mlYecO4IzT51TGPpvWucNSCh1CBM0QTaLn73Y7GFO3"),
		Expires:   ptr(now.Add(60 * 24 * time.Hour).UTC().Truncate(time.Second)),
		Mode:      ptr(api.OrgPolicyModeOpen),
		MaxPreset: ptr(api.Balanced),
		Rules: &[]api.PolicyRule{
			{Id: "org-1", Kind: api.Network, Decision: api.RuleDecisionAllow, Hosts: []string{"*.acme.example"}},
			{Id: "org-2", Kind: api.Network, Decision: api.RuleDecisionDeny, Hosts: []string{"pastebin.com"}},
		},
		Constraints: &api.OrgConstraints{Helpers: &[]string{"pass", "vault"}},
	}
}
