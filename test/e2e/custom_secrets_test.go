//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// customPlaceholderRE is the format of a custom secret placeholder with
// the default prefix.
var customPlaceholderRE = regexp.MustCompile(`^sandpit-cs-[A-Za-z0-9]{32}$`)

// setCustom runs "sandpit secret set-custom NAME ARGS... --value-stdin" and
// returns the result. The value is on stdin only.
func (d *Daemon) setCustom(t testing.TB, name, value string, args ...string) Result {
	t.Helper()
	r := d.RunWith(t, RunOptions{Stdin: strings.NewReader(value + "\n")}, append([]string{"secret", "set-custom", name, "--value-stdin"}, args...)...)
	if r.Code != 0 {
		t.Fatalf("set the custom secret %s: exit code %d\n%s\n%s", name, r.Code, r.Stdout, r.Stderr)
	}
	if strings.Contains(r.Stdout+r.Stderr, value) {
		t.Errorf("secret set-custom shows the value")
	}
	return r
}

// TestCustomSecrets checks a custom secret for one host against FakeNet:
// the placeholder in the guest, the real value in the header, the query
// and the body of a request to the host, no real value in the answer, the
// blocks for misuse to example.net, a new value with no restart, the
// default place of the value, the sandbox scope, and that no log, record or
// event has the value.
func TestCustomSecrets(t *testing.T) {
	d, f := netDaemon(t, nil)
	events := collectEvents(t, d, "alert", "network.decision")

	real1 := fakeSecret("e2e-custom-")
	reals := []string{real1}
	// The balanced preset does not allow example.com, so set-custom warns.
	r := d.setCustom(t, "tok", real1, "--host", "example.com", "--env", "TOK", "--in", "header,query,body")
	if !strings.Contains(r.Stderr, "Warning: the network policy does not allow example.com:443") {
		t.Errorf("set-custom does not warn about the policy:\n%s", r.Stderr)
	}

	ws := NewWorkspace(t)
	sb := d.CreateShell(t, ws)
	name := sb.Name
	d.addRule(t, "allow", "network", "example.com,example.net", "--sandbox", name)

	ph := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$TOK"`))
	if !customPlaceholderRE.MatchString(ph) {
		t.Fatalf("TOK in the guest is %q, want a placeholder sandpit-cs-<32 characters>", ph)
	}
	if env := d.Sh(t, name, "env"); strings.Contains(env, real1) {
		t.Fatalf("the environment of the guest has the real value")
	}
	if res := d.checkPolicy(t, "example.com:443", "--sandbox", name); res.Decision != "allow" || !res.Intercept {
		t.Errorf("policy check for the host of the custom secret: want allow and intercept: %+v", res)
	}

	// call sends the placeholder to example.com in a header and in the
	// query (and, on the transparent path, in a form body). It checks the
	// request that FakeNet got and the answer that the guest got.
	call := func(t *testing.T, path string, direct bool, current string) SeenRequest {
		t.Helper()
		before := len(f.RequestsTo("example.com"))
		fe := fetch{
			URL:     "https://example.com" + path + "&q=" + ph,
			Direct:  direct,
			Headers: []string{"Authorization: Bearer $TOK", "X-Custom: a $TOK b"},
		}
		if direct {
			fe.PostData = "k=$TOK&other=1"
		}
		g := d.wantStatus(t, name, fe, http.StatusOK)
		for i, v := range reals {
			if strings.Contains(g.Res.Stdout+g.Res.Stderr, v) {
				t.Errorf("the guest got the real value %d in the answer (direct %v)", i+1, direct)
			}
		}
		// FakeNet sends the request back. The gateway writes the
		// placeholder in place of the value.
		e, err := f.ParseEcho(g.Body)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(e.Headers["Authorization"], ","), ph) || !strings.Contains(e.Path, ph) {
			t.Errorf("the echo in the answer does not have the placeholder")
		}
		reqs := f.RequestsTo("example.com")
		if len(reqs) != before+1 {
			t.Fatalf("example.com got %d new requests, want 1", len(reqs)-before)
		}
		req := reqs[len(reqs)-1]
		if !req.TLS {
			t.Errorf("the request did not come over TLS")
		}
		if got := req.Header.Get("Authorization"); got != "Bearer "+current {
			t.Errorf("Authorization at the server: a value of %d characters, want Bearer and the real value", len(got))
		}
		if got := req.Header.Get("X-Custom"); got != "a "+current+" b" {
			t.Errorf("X-Custom at the server: a value of %d characters, want the real value in the text", len(got))
		}
		if got := req.Query.Get("q"); got != current {
			t.Errorf("the query parameter q at the server: a value of %d characters, want the real value", len(got))
		}
		if direct && req.Body != "k="+current+"&other=1" {
			t.Errorf("the body at the server has %d bytes, want the form with the real value", len(req.Body))
		}
		if all := headerValues(req.Header) + req.Path + req.Body; strings.Contains(all, ph) {
			t.Errorf("the server got the placeholder")
		}
		return req
	}

	t.Run("replacement", func(t *testing.T) {
		// The transparent path: header, query and body.
		call(t, "/upload?path=transparent", true, real1)
		// The forward proxy: header and query.
		call(t, "/get?path=forward", false, real1)
		d.waitRecord(t, name, recordMatch{Host: "example.com", Decision: "allow", PathType: "intercepted", Method: "POST", Path: "/upload", Status: 200})
		d.waitRecord(t, name, recordMatch{Host: "example.com", Decision: "allow", PathType: "forward", Method: "GET", Path: "/get", Status: 200})
	})

	t.Run("misuse", func(t *testing.T) {
		for _, tc := range []struct {
			what string
			f    fetch
		}{
			{"placeholder in a header to another host, forward", fetch{URL: "https://example.net/h", Headers: []string{"Authorization: Bearer $TOK"}}},
			{"placeholder in the query to another host, forward", fetch{URL: "https://example.net/q?k=" + ph}},
			{"placeholder in the body to another host, plain HTTP", fetch{URL: "http://example.net/b", Direct: true, PostData: "k=$TOK"}},
			{"placeholder to the host over plain HTTP", fetch{URL: "http://example.com/plain", Direct: true, Headers: []string{"Authorization: Bearer $TOK"}}},
		} {
			if g := d.Get(t, name, tc.f); g.Status != http.StatusForbidden {
				t.Errorf("%s: want HTTP status 403: %s", tc.what, g)
			}
		}
		page := d.proxyGet(t, name, "https://example.net/page?k="+ph)
		checkBlockedPage(t, "misuse page", page, "builtin:credential-misuse")
		if strings.Contains(page, ph) {
			t.Errorf("the page of the blocked request has the placeholder")
		}
		// The gateway finds a placeholder in a header or in the query
		// before it sends the request. It finds a placeholder in the body
		// while it sends the body, and then stops the request, so the
		// server can get the start of the request with no placeholder.
		for _, r := range f.RequestsTo("example.net") {
			if r.Path != "/b" {
				t.Errorf("example.net got the request %s %s; the gateway must block it", r.Method, r.Path)
			}
			if all := headerValues(r.Header) + r.Path + r.Body; strings.Contains(all, ph) || strings.Contains(all, real1) {
				t.Errorf("example.net got the placeholder or the value in %s %s", r.Method, r.Path)
			}
		}
		for _, r := range f.RequestsTo("example.com") {
			if r.Path == "/plain" {
				t.Errorf("example.com got the plain HTTP request with the placeholder")
			}
		}
		for _, m := range []recordMatch{
			{Host: "example.net", Decision: "deny", RuleID: "builtin:credential-misuse", Kind: "credential-misuse", PathType: "forward", Path: "/h"},
			{Host: "example.net", Decision: "deny", RuleID: "builtin:credential-misuse", Kind: "credential-misuse", PathType: "forward", Path: "/q"},
			{Host: "example.net", Decision: "deny", RuleID: "builtin:credential-misuse", Kind: "credential-misuse", PathType: "transparent", Path: "/b"},
			{Host: "example.com", Decision: "deny", RuleID: "builtin:credential-misuse", Kind: "credential-misuse", PathType: "transparent", Path: "/plain"},
		} {
			rec := d.waitRecord(t, name, m)
			if !strings.Contains(str(rec.Reason), "custom secret tok") {
				t.Errorf("the reason of the misuse record does not name the custom secret: %q", str(rec.Reason))
			}
		}
		Poll(t, recordTimeout, "an alert for the misuse of the custom secret", func() error {
			evs, _ := events.events()
			for _, ev := range evs {
				det, _ := ev.Data["details"].(map[string]any)
				if ev.Type == "alert" && ev.Sandbox != nil && *ev.Sandbox == name && ev.Data["kind"] == "credential-misuse" && det["service"] == "tok" && det["host"] == "example.net" {
					return nil
				}
			}
			return fmt.Errorf("no alert yet")
		})
	})

	t.Run("new value at once", func(t *testing.T) {
		// secret set changes only the value.
		real2 := fakeSecret("e2e-custom-new-")
		reals = append(reals, real2)
		d.setSecret(t, "tok", real2)
		call(t, "/upload?path=rotated", true, real2)
		// set-custom with the same host and variable keeps the
		// placeholder of the sandbox.
		real3 := fakeSecret("e2e-custom-again-")
		reals = append(reals, real3)
		d.setCustom(t, "tok", real3, "--host", "example.com", "--env", "TOK", "--in", "header,query,body")
		call(t, "/get?path=redefined", false, real3)
		if got := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$TOK"`)); got != ph {
			t.Errorf("the placeholder changed with no restart")
		}
	})

	// By default, the gateway writes the value only into the headers.
	t.Run("header only", func(t *testing.T) {
		current := reals[len(reals)-1]
		d.MustRun(t, "secret", "set-custom", "tok", "--in", "header", "--keep-value")
		// The placeholder is also in the header, so the request goes. The
		// placeholder in the query stays as it is.
		d.wantStatus(t, name, fetch{URL: "https://example.com/both?q=" + ph, Headers: []string{"Authorization: Bearer $TOK"}}, http.StatusOK)
		if req := f.LastRequestTo(t, "example.com"); req.Header.Get("Authorization") != "Bearer "+current || req.Query.Get("q") != ph {
			t.Errorf("the server did not get the value in the header and the placeholder in the query")
		}
		// The placeholder is only in the query: the request cannot work.
		before := len(f.RequestsTo("example.com"))
		page := d.proxyGet(t, name, "https://example.com/only?q="+ph)
		checkBlockedPage(t, "page of a placeholder in the wrong place", page, "builtin:credential-place")
		if !strings.Contains(page, "--keep-value") || strings.Contains(page, ph) {
			t.Errorf("the page must have the command that adds the place, and no placeholder:\n%s", page)
		}
		if n := len(f.RequestsTo("example.com")) - before; n != 0 {
			t.Errorf("example.com got %d blocked requests", n)
		}
		d.waitRecord(t, name, recordMatch{Host: "example.com", Decision: "deny", RuleID: "builtin:credential-place", PathType: "forward", Path: "/only"})
	})

	t.Run("list", func(t *testing.T) {
		out := d.MustRun(t, "secret", "ls").Stdout
		row := tableRow(out, "tok")
		if row == nil || !strings.Contains(out, "VARIABLES") || !strings.Contains(strings.Join(row, " "), "custom - TOK example.com") {
			t.Errorf("secret ls does not show the custom secret with its variable and host:\n%s", out)
		}
		var list []api.Secret
		if err := json.Unmarshal([]byte(d.MustRun(t, "--format", "json", "secret", "ls").Stdout), &list); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, s := range list {
			if s.Name == "tok" && s.Kind == api.SecretKindCustom && s.Env != nil && (*s.Env)[0] == "TOK" && s.Hosts != nil && (*s.Hosts)[0] == "example.com" {
				found = true
			}
		}
		if !found {
			t.Errorf("secret ls --format json does not show the custom secret")
		}
	})

	t.Run("sandbox scope", func(t *testing.T) {
		realS := fakeSecret("e2e-custom-sandbox-")
		reals = append(reals, realS)
		d.setCustom(t, "local", realS, "--host", "example.com", "--env", "LOCAL_TOK", "--sandbox", name)
		// The sandbox gets the placeholder at its next start.
		d.MustRun(t, "stop", "-t", "1", name)
		d.MustRun(t, "start", name)
		local := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$LOCAL_TOK"`))
		if !customPlaceholderRE.MatchString(local) {
			t.Fatalf("LOCAL_TOK in the guest is %q, want a placeholder", local)
		}
		if got := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$TOK"`)); got != ph {
			t.Errorf("the restart changed the placeholder of the global custom secret")
		}
		d.wantStatus(t, name, fetch{URL: "https://example.com/local?x=1", Direct: true, Headers: []string{"Authorization: Bearer $LOCAL_TOK"}}, http.StatusOK)
		if got := f.LastRequestTo(t, "example.com").Header.Get("Authorization"); got != "Bearer "+realS {
			t.Errorf("Authorization with the sandbox custom secret: a value of %d characters", len(got))
		}
	})

	t.Run("no secret in logs", func(t *testing.T) {
		check := func(what, s string) {
			t.Helper()
			for i, v := range reals {
				if strings.Contains(s, v) {
					t.Errorf("%s has the real value of custom secret %d", what, i+1)
				}
			}
		}
		check("the daemon log", readFile(t, d.LogPath))
		check("the audit log", readFile(t, d.Paths.AuditLog()))
		check("policy log --format json", d.MustRun(t, "--format", "json", "policy", "log", "--limit", "5000").Stdout)
		check("sandpit inspect", d.MustRun(t, "--format", "json", "inspect", name).Stdout)
		check("secret ls", d.MustRun(t, "--format", "json", "secret", "ls").Stdout)
		_, raw := events.events()
		check("the events", strings.Join(raw, "\n"))
		// The files of the daemon, with the custom secrets file. The
		// secret store, the sandbox disk and the templates are left out.
		roots := []string{d.Paths.StateDir, d.Paths.DataDir, d.Paths.RuntimeDir, d.Paths.ConfigDir}
		if hits := filesWith(roots, notDaemonFiles, reals...); len(hits) > 0 {
			t.Errorf("these files of the daemon have a real value: %v", hits)
		}
		if !strings.Contains(readFile(t, d.Paths.CustomSecretsFile()), `"host": "example.com"`) {
			t.Errorf("the custom secrets file does not have the definition")
		}
	})

	t.Run("rm removes the sandbox scope", func(t *testing.T) {
		d.MustRun(t, "rm", "-f", name)
		out := d.MustRun(t, "--format", "json", "secret", "ls").Stdout
		if strings.Contains(out, `"local"`) {
			t.Errorf("secret ls shows the custom secret of the removed sandbox:\n%s", out)
		}
		if !strings.Contains(out, `"tok"`) {
			t.Errorf("rm of a sandbox removed the global custom secret:\n%s", out)
		}
		if strings.Contains(readFile(t, d.Paths.CustomSecretsFile()), `"local"`) {
			t.Errorf("the custom secrets file still has the definition of the removed sandbox")
		}
	})
}
