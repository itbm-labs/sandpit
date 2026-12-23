//go:build e2e

package e2e

import (
	"context"
	"encoding/base64"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// kitPlaceholderRE is the format of the placeholder of a kit credential in
// the guest.
var kitPlaceholderRE = regexp.MustCompile(`^sandpit-kit-[A-Za-z0-9]{32}$`)

// kitCredCap returns a credential@1 request for an API key.
func kitCredCap(t *testing.T, service string, optional bool, phase string, k spec.APIKey) spec.Capability {
	t.Helper()
	c, err := spec.CapabilityWithConfig(e2eCap(t, "credential@1", optional), spec.Credential{
		Service: service, Phase: spec.Phases{phase}, APIKey: &k,
	})
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// kitCredCaps are the capabilities of the kit of TestKitCredential:
//
//   - network-policy@2: the install phase allows example.net, the runtime
//     phase allows example.com, www.example.com and example.org.
//   - e2e-kit-install: install phase, KIT_INSTALL_TOKEN, header
//     X-Kit-Install for example.net.
//   - e2e-kit-run: runtime phase, KIT_TOKEN, Authorization: Bearer for
//     example.com.
//   - e2e-kit-basic: runtime phase, inject only, Basic auth with the user
//     kit-user for example.org.
//   - e2e-kit-opt: optional, runtime phase, KIT_OPT_TOKEN, header X-Opt for
//     www.example.com.
//   - lifecycle@1: an install hook that sends its credential to
//     example.net, and a startup hook. Each hook declares the variables of
//     both phases, and writes the values that it gets to a file.
func kitCredCaps(t *testing.T) []spec.Capability {
	t.Helper()
	net := map[string]any{
		"install": map[string]any{"allow": []any{"example.net"}},
		"runtime": map[string]any{"allow": []any{"example.com", "www.example.com", "example.org"}},
	}
	install := `printf '%s|%s' "$KIT_INSTALL_TOKEN" "$KIT_TOKEN" > /var/tmp/kit-install.env
echo i >> /var/tmp/kit-install.count
wget -q -T 30 -O /var/tmp/kit-install.out --header "X-Kit-Install: $KIT_INSTALL_TOKEN" https://example.net/install || true`
	startup := `printf '%s|%s' "$KIT_TOKEN" "$KIT_INSTALL_TOKEN" > /var/tmp/kit-startup.env; echo s >> /var/tmp/kit-startup.count`
	return []spec.Capability{
		kitNetCap(t, "network-policy@2", net),
		kitCredCap(t, "e2e-kit-install", false, "install", spec.APIKey{
			Name: "KIT_INSTALL_TOKEN", ProxyManaged: true, Inject: []spec.Inject{{Domain: "example.net", Header: "X-Kit-Install"}},
		}),
		kitCredCap(t, "e2e-kit-run", false, "runtime", spec.APIKey{
			Name: "KIT_TOKEN", ProxyManaged: true, Inject: []spec.Inject{{Domain: "example.com", Header: "Authorization", Format: "Bearer %s"}},
		}),
		kitCredCap(t, "e2e-kit-basic", false, "runtime", spec.APIKey{
			ProxyManaged: true, Inject: []spec.Inject{{Domain: "example.org", Scheme: "basic", Username: "kit-user"}},
		}),
		kitCredCap(t, "e2e-kit-opt", true, "runtime", spec.APIKey{
			Name: "KIT_OPT_TOKEN", ProxyManaged: true, Inject: []spec.Inject{{Domain: "www.example.com", Header: "X-Opt"}},
		}),
		lifecycleRequest(t, spec.Lifecycle{
			Install: []spec.InstallHook{{Command: spec.CommandLine{"/bin/sh", "-c", install}, Env: []string{"KIT_INSTALL_TOKEN", "KIT_TOKEN"}}},
			Startup: []spec.StartupHook{{Command: spec.CommandLine{"/bin/sh", "-c", startup}, Env: []string{"KIT_TOKEN", "KIT_INSTALL_TOKEN"}}},
		}),
	}
}

// sandboxWarnings returns the warnings of the sandbox name as one text.
func sandboxWarnings(t *testing.T, d *Daemon, name string) string {
	t.Helper()
	sb := d.Inspect(t, name)
	if sb.Warnings == nil {
		return ""
	}
	return strings.Join(*sb.Warnings, "\n")
}

// TestKitCredential checks credential@1 against FakeNet: the warnings of
// the create, the start that fails with no secret, the placeholders in the
// hooks and the execs of each phase, the real values in the requests to
// the inject domains (a header, a header with a format and Basic auth),
// the end of the install credential at the change to the runtime phase,
// the blocks for misuse, an optional credential that is skipped and then
// set, a restart of the sandbox and of the daemon, and that the daemon log
// has no value.
func TestKitCredential(t *testing.T) {
	d, f := netDaemon(t, nil)
	c := d.Client()
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()
	ref, _ := newE2EKit(t, d, e2eKit{caps: kitCredCaps(t)})
	refs := []api.KitRefArgs{{Ref: ref}}
	if _, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
		t.Fatalf("PutKitGrant: %v", err)
	}

	// The create works with no secret, and warns. The hint of a name
	// that is not a built-in service sets a kit secret in the scope of the
	// sandbox: a value with no host and no guest variable.
	name := UniqueName("kitcred")
	if err := createKitSandbox(ctx, t, d, name, "", false, refs...); err != nil {
		t.Fatalf("create a kit sandbox: %v", err)
	}
	warnings := sandboxWarnings(t, d, name)
	for _, want := range []string{
		"The kit credential e2e-kit-install has no secret. The sandbox cannot start without it. Set it with: sandpit secret set e2e-kit-install --sandbox " + name,
		"The kit credential e2e-kit-run has no secret. The sandbox cannot start without it.",
		"The kit credential e2e-kit-basic has no secret. The sandbox cannot start without it.",
		"The kit credential e2e-kit-opt has no secret. It is optional",
	} {
		if !strings.Contains(warnings, want) {
			t.Errorf("no warning %q in:\n%s", want, warnings)
		}
	}

	// A start with no secret for a required credential fails, and the
	// install phase does not start.
	op, err := c.StartSandbox(ctx, name)
	if err == nil {
		_, err = c.Wait(ctx, op.Id)
	}
	e := wantClientErr(t, err, client.CodeConflict, client.ReasonKitCredentialMissing)
	if !strings.Contains(e.Message, "has no secret") || !strings.Contains(e.Hint, "sandpit secret set e2e-kit-") {
		t.Errorf("the error of the start: %q, hint %q", e.Message, e.Hint)
	}
	if sb := d.Inspect(t, name); sb.State == api.SandboxStateRunning {
		t.Fatal("the sandbox runs with no secret for a required kit credential")
	}
	if n := len(f.RequestsTo("example.net")); n != 0 {
		t.Errorf("example.net got %d requests before the install phase", n)
	}

	// The secrets of the required credentials: a kit secret in the scope
	// of the sandbox, as the hint gives it, and two custom secrets in the
	// global scope. The optional one stays without a secret.
	realInstall := fakeSecret("e2e-kit-install-")
	realRun := fakeSecret("e2e-kit-run-")
	realBasic := fakeSecret("e2e-kit-basic-")
	reals := []string{realInstall, realRun, realBasic}
	d.setSecret(t, "e2e-kit-install", realInstall, "--sandbox", name)
	d.setCustom(t, "e2e-kit-run", realRun, "--host", "example.com")
	d.setCustom(t, "e2e-kit-basic", realBasic, "--host", "example.org")
	d.MustRun(t, "start", name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)

	// The install hook got the install placeholder and no runtime
	// variable, and the proxy wrote the real value into its request.
	installPh, rest, _ := strings.Cut(d.Sh(t, name, "cat /var/tmp/kit-install.env"), "|")
	if !kitPlaceholderRE.MatchString(installPh) || rest != "" {
		t.Fatalf("the install hook got %q and %q, want a placeholder sandpit-kit-<32 characters> and nothing", installPh, rest)
	}
	reqs := f.RequestsTo("example.net")
	if len(reqs) != 1 || reqs[0].Path != "/install" || !reqs[0].TLS {
		t.Fatalf("example.net got %d requests, want the one TLS request of the install hook", len(reqs))
	}
	if got := reqs[0].Header.Get("X-Kit-Install"); got != realInstall {
		t.Errorf("X-Kit-Install at the server: a value of %d characters, want the real value", len(got))
	}
	// The proxy removes the value from the answer.
	if out := d.Sh(t, name, "cat /var/tmp/kit-install.out"); strings.Contains(out, realInstall) || !strings.Contains(out, f.Token) {
		t.Errorf("the answer to the install hook has the real value, or is not from FakeNet")
	}

	// The runtime phase: the startup hook, the workload and each exec get
	// the runtime placeholder. The install placeholder and the skipped
	// optional credential are not there.
	runPh := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$KIT_TOKEN"`))
	if !kitPlaceholderRE.MatchString(runPh) || runPh == installPh {
		t.Fatalf("KIT_TOKEN in the guest is %q, want a new placeholder sandpit-kit-<32 characters>", runPh)
	}
	pollGuestFile(t, d, name, "/var/tmp/kit-startup.env", runPh+"|")
	if out := d.Sh(t, name, `printf '%s|%s' "${KIT_INSTALL_TOKEN-unset}" "${KIT_OPT_TOKEN-unset}"`); out != "unset|unset" {
		t.Errorf("KIT_INSTALL_TOKEN and KIT_OPT_TOKEN in an exec: %q, want both unset", out)
	}
	// The kit secret gives the guest no variable of its own.
	if out := d.Sh(t, name, `printf '%s' "${E2E_KIT_INSTALL-unset}"`); out != "unset" {
		t.Errorf("E2E_KIT_INSTALL in an exec: %d bytes, want unset", len(out))
	}
	if env := d.Sh(t, name, "env; cat /var/tmp/kit-*.env"); containsAny(env, reals) {
		t.Fatal("the guest has a real value")
	}
	warnings = sandboxWarnings(t, d, name)
	if !strings.Contains(warnings, "The kit credential e2e-kit-opt has no secret. It is optional") ||
		strings.Contains(warnings, "e2e-kit-run has no secret") {
		t.Errorf("the warnings after the start:\n%s", warnings)
	}

	// The gateway decrypts TLS for an inject domain of an active
	// credential.
	if res := d.checkPolicy(t, "https://example.com/", "--sandbox", name); res.Decision != "allow" || !res.Intercept {
		t.Errorf("policy check for the inject domain: want allow and intercept: %+v", res)
	}

	// A header with a format, through the proxy and on the transparent
	// path.
	for _, direct := range []bool{false, true} {
		g := d.wantStatus(t, name, fetch{URL: "https://example.com/kit-run", Direct: direct, Headers: []string{"Authorization: Bearer $KIT_TOKEN"}}, http.StatusOK)
		if containsAny(g.Res.Stdout+g.Res.Stderr, reals) {
			t.Errorf("the guest got a real value in the answer (direct %v)", direct)
		}
		req := f.LastRequestTo(t, "example.com")
		if got := req.Header.Get("Authorization"); got != "Bearer "+realRun {
			t.Errorf("Authorization at the server (direct %v): a value of %d characters, want Bearer and the real value", direct, len(got))
		}
		if strings.Contains(headerValues(req.Header)+req.Path, runPh) {
			t.Errorf("the server got the placeholder (direct %v)", direct)
		}
	}

	// Basic auth for an inject-only credential: the proxy writes it into
	// each request to its domain.
	d.wantStatus(t, name, fetch{URL: "https://example.org/kit-basic"}, http.StatusOK)
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("kit-user:"+realBasic))
	if got := f.LastRequestTo(t, "example.org").Header.Get("Authorization"); got != want {
		t.Errorf("Authorization at example.org: a value of %d characters, want Basic auth with the real value", len(got))
	}

	t.Run("misuse", func(t *testing.T) {
		// The custom secret e2e-kit-run gives the guest its own variable,
		// but the kit credential with the same name shadows it: its
		// placeholder is a misuse also at its host.
		if ph := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$E2E_KIT_RUN"`)); !strings.HasPrefix(ph, "sandpit-cs-") {
			t.Fatalf("E2E_KIT_RUN in the guest (%d bytes) is not the placeholder of the custom secret", len(ph))
		}
		for _, tc := range []struct {
			what string
			f    fetch
		}{
			{"the custom placeholder of a kit credential", fetch{URL: "https://example.com/kit-custom-leak", Headers: []string{"Authorization: Bearer $E2E_KIT_RUN"}}},
			{"the runtime placeholder to another inject domain", fetch{URL: "https://example.org/kit-leak", Headers: []string{"X-Leak: $KIT_TOKEN"}}},
			{"the runtime placeholder over plain HTTP", fetch{URL: "http://example.com/kit-plain", Direct: true, Headers: []string{"Authorization: Bearer $KIT_TOKEN"}}},
			{"the install placeholder in the runtime phase", fetch{URL: "https://example.com/kit-install-leak", ShellHeader: "X-Leak", Shell: "cut -d '|' -f 1 /var/tmp/kit-install.env"}},
		} {
			if g := d.Get(t, name, tc.f); g.Status != http.StatusForbidden {
				t.Errorf("%s: want HTTP status 403: %s", tc.what, g)
			}
		}
		page := d.proxyGet(t, name, "https://example.org/kit-page?k="+runPh)
		checkBlockedPage(t, "misuse page", page, "builtin:credential-misuse")
		if strings.Contains(page, runPh) {
			t.Errorf("the page of the blocked request has the placeholder")
		}
		for _, host := range []string{"example.com", "example.org"} {
			for _, r := range f.RequestsTo(host) {
				if strings.Contains(r.Path, "leak") || strings.Contains(r.Path, "plain") || strings.Contains(r.Path, "page") {
					t.Errorf("%s got the request %s %s; the gateway must block it", host, r.Method, r.Path)
				}
			}
		}
		for _, m := range []struct {
			match   recordMatch
			service string
		}{
			{recordMatch{Host: "example.org", Decision: "deny", RuleID: "builtin:credential-misuse", Kind: "credential-misuse", Path: "/kit-leak"}, "kit:e2e-kit-run"},
			{recordMatch{Host: "example.com", Decision: "deny", RuleID: "builtin:credential-misuse", Kind: "credential-misuse", Path: "/kit-install-leak"}, "kit:e2e-kit-install"},
		} {
			rec := d.waitRecord(t, name, m.match)
			if reason := str(rec.Reason); !strings.Contains(reason, m.service) || strings.Contains(reason, "sandpit-kit-") {
				t.Errorf("the reason of the misuse record: %q, want the binding %s and no placeholder", reason, m.service)
			}
		}
	})

	// A restart runs no install hook and keeps the placeholder. The
	// optional credential gets its secret, and works after the restart.
	realOpt := fakeSecret("e2e-kit-opt-")
	reals = append(reals, realOpt)
	d.MustRun(t, "stop", name)
	d.setCustom(t, "e2e-kit-opt", realOpt, "--host", "www.example.com")
	d.MustRun(t, "start", name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	pollGuestFile(t, d, name, "/var/tmp/kit-startup.count", "s\ns\n")
	if got := d.Sh(t, name, "cat /var/tmp/kit-install.count"); got != "i\n" {
		t.Errorf("the install hook ran again: %q", got)
	}
	if ph := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$KIT_TOKEN"`)); ph != runPh {
		t.Errorf("the placeholder of KIT_TOKEN changed after the restart")
	}
	optPh := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$KIT_OPT_TOKEN"`))
	if !kitPlaceholderRE.MatchString(optPh) {
		t.Fatalf("KIT_OPT_TOKEN in the guest is %q, want a placeholder", optPh)
	}
	d.wantStatus(t, name, fetch{URL: "https://www.example.com/kit-opt", Headers: []string{"X-Opt: $KIT_OPT_TOKEN"}}, http.StatusOK)
	if got := f.LastRequestTo(t, "www.example.com").Header.Get("X-Opt"); got != realOpt {
		t.Errorf("X-Opt at the server: a value of %d characters, want the real value", len(got))
	}
	d.wantStatus(t, name, fetch{URL: "https://example.com/kit-restart", Headers: []string{"Authorization: Bearer $KIT_TOKEN"}}, http.StatusOK)
	if got := f.LastRequestTo(t, "example.com").Header.Get("Authorization"); got != "Bearer "+realRun {
		t.Errorf("Authorization at the server after the restart: a value of %d characters", len(got))
	}
	if w := sandboxWarnings(t, d, name); strings.Contains(w, "e2e-kit-opt has no secret") {
		t.Errorf("the warning of the optional credential stays after its secret is set:\n%s", w)
	}

	// A new daemon makes the bindings of the runtime phase active again,
	// and the install binding stays inactive.
	d.Restart(t)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	d.wantStatus(t, name, fetch{URL: "https://example.com/kit-daemon-restart", Direct: true, Headers: []string{"Authorization: Bearer $KIT_TOKEN"}}, http.StatusOK)
	if got := f.LastRequestTo(t, "example.com").Header.Get("Authorization"); got != "Bearer "+realRun {
		t.Errorf("Authorization at the server after the restart of the daemon: a value of %d characters", len(got))
	}
	if g := d.Get(t, name, fetch{URL: "https://example.com/kit-install-leak-2", ShellHeader: "X-Leak", Shell: "cut -d '|' -f 1 /var/tmp/kit-install.env"}); g.Status != http.StatusForbidden {
		t.Errorf("the install placeholder after the restart of the daemon: want HTTP status 403: %s", g)
	}

	// The daemon log has no value.
	if containsAny(readFile(t, d.LogPath), reals) {
		t.Error("the daemon log has a real value")
	}
}

// containsAny tells if s contains one of the values.
func containsAny(s string, values []string) bool {
	for _, v := range values {
		if v != "" && strings.Contains(s, v) {
			return true
		}
	}
	return false
}
