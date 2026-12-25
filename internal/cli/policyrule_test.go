package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// A URL gives the host and the port of a rule, and never shows its password.
func TestPolicyRuleURL(t *testing.T) {
	h := newHarness(t)
	for _, tt := range []struct {
		args  []string
		hosts string
		paths string
		errs  string
	}{
		{[]string{"allow", "network", "https://api.example.com"}, "api.example.com:443", "", ""},
		{[]string{"allow", "network", "http://api.example.com:8080/", "b.example"}, "api.example.com:8080 b.example", "", ""},
		{[]string{"allow", "network", "postgres://me:hunter2@db.example.com/app"}, "db.example.com:5432", "", "sandpit policy allow http db.example.com:5432 --path /app"},
		{[]string{"allow", "network", "https://[2001:db8::1]/"}, "[2001:db8::1]:443", "", ""},
		{[]string{"deny", "network", "HTTPS://api.example.com/x"}, "api.example.com:443", "", "use in its place an http rule: sandpit policy deny http api.example.com:443 --path /x"},
		{[]string{"allow", "http", "https://api.example.com/v1/x?token=hunter2#a", "--method", "get"}, "api.example.com:443", "/v1/x", "Only requests with the method GET and the path /v1/x can now go to api.example.com:443. "},
		{[]string{"allow", "http", "https://api.example.com/v1/x", "--path", "/v1/**"}, "api.example.com:443", "/v1/**", "the path /v1/** can now go to"},
		{[]string{"allow", "http", "https://a.example/", "https://b.example"}, "a.example:443 b.example:443", "", ""},
		// A path that ends with a slash is for all paths below it.
		{[]string{"allow", "http", "https://api.example.com/repos/", "--method", "GET"}, "api.example.com:443", "/repos/**", "the method GET and the path /repos/** can now go to"},
		{[]string{"deny", "http", "https://api.example.com/admin/"}, "api.example.com:443", "/admin/**", ""},
		{[]string{"allow", "network", "https://api.example.com/v1/"}, "api.example.com:443", "", "sandpit policy allow http api.example.com:443 --path " + shellQuoted("/v1/**")},
	} {
		h.mustRun(0, append([]string{"policy"}, tt.args...)...)
		var got api.PolicyRuleCreate
		h.body("POST", "/v1/policy/rules", &got)
		if strings.Join(got.Hosts, " ") != tt.hosts || strings.Join(strs(got.Paths), " ") != tt.paths || got.Groups != nil {
			t.Errorf("%v: body %+v", tt.args, got)
		}
		if tt.errs == "" && h.errs() != "" || !strings.Contains(h.errs(), tt.errs) || strings.Contains(h.errs()+h.out(), "hunter2") {
			t.Errorf("%v: stderr %q, want %q", tt.args, h.errs(), tt.errs)
		}
	}
	n := len(h.srv.RequestsTo("POST", "/v1/policy/rules"))
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"network", "gopher://me:hunter2@a.example/"}, "the port of a gopher URL is not known; give the host and the port, for example a.example:443"},
		{[]string{"network", "https:///x"}, "the URL is not valid"},
		{[]string{"network", "https://me:hunter2@a.example:x/"}, "the URL is not valid"},
		{[]string{"http", "https://a.example/x", "https://b.example/y"}, "the only host of an http rule"},
	} {
		if code := h.run(append([]string{"policy", "allow"}, tt.args...)...); code != 125 || !strings.Contains(h.errs(), tt.want) || strings.Contains(h.errs(), "hunter2") {
			t.Errorf("%v: exit %d, stderr %q", tt.args, code, h.errs())
		}
	}
	if got := len(h.srv.RequestsTo("POST", "/v1/policy/rules")); got != n {
		t.Errorf("bad URLs made %d requests", got-n)
	}
}

// With no rule kind, the error has the correct command.
func TestPolicyRuleNoKind(t *testing.T) {
	h := newHarness(t)
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"allow", "api.stripe.com"}, "Run: sandpit policy allow network api.stripe.com\n"},
		{[]string{"allow", "api.stripe.com,*.b.example", "--sandbox", "box"}, "Run: sandpit policy allow network api.stripe.com " + shellQuoted("*.b.example") + " --sandbox box\n"},
		{[]string{"allow", "https://me:hunter2@api.stripe.com/v1"}, "Run: sandpit policy allow network api.stripe.com:443\n"},
		{[]string{"deny", "10.0.0.1:22"}, "Run: sandpit policy deny network 10.0.0.1:22\n"},
		{[]string{"allow", "api.github.com", "--method", "GET", "--path", "/repos/**"}, "Run: sandpit policy allow http api.github.com --method GET --path " + shellQuoted("/repos/**") + "\n"},
		{[]string{"allow", "playwright", "rust"}, "Run: sandpit policy allow group playwright rust\n"},
		{[]string{"allow", "localhost"}, "Run: sandpit policy allow network localhost\n"},
		{[]string{"allow", "dns", "a.com"}, `unknown rule kind "dns": use network, http, group or github-repo`},
		{[]string{"deny", "playwright"}, `unknown rule kind "playwright": use network or http`},
	} {
		if code := h.run(append([]string{"policy"}, tt.args...)...); code != 125 || !strings.Contains(h.errs(), tt.want) || strings.Contains(h.errs(), "hunter2") {
			t.Errorf("%v: exit %d, stderr %q, want %q", tt.args, code, h.errs(), tt.want)
		}
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/policy/rules")); n != 0 {
		t.Errorf("%d requests", n)
	}
}

func TestPolicyRuleExistedAndWarnings(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "policy", "allow", "network", "a.example")
	h.srv.Lock()
	h.srv.RuleWarnings = []string{"No sandbox has the name b\x1b[2Jox."}
	h.srv.Unlock()
	h.mustRun(0, "policy", "allow", "network", "a.example")
	if h.out() != "Rule r-0001 exists already: allow network a.example (global).\n" {
		t.Errorf("output %q", h.out())
	}
	if !strings.HasPrefix(h.errs(), "Warning: No sandbox has the name b") || strings.Contains(h.errs(), "\x1b") {
		t.Errorf("stderr %q", h.errs())
	}
	h.mustRun(0, "policy", "ls", "-q")
	if h.out() != "r-0001\n" {
		t.Errorf("rules %q", h.out())
	}
	// A warning tells that the rule has no effect. The note about the requests
	// that it blocks would tell the opposite.
	h.mustRun(0, "policy", "allow", "http", "b.example", "--method", "GET")
	if strings.Contains(h.errs(), "Only requests") {
		t.Errorf("stderr %q", h.errs())
	}
}

func TestPolicyGroups(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "policy", "groups")
	for _, want := range []string{"playwright: ", "  cdn.playwright.dev, ", "\nrust: ", "  Only downloads from storage.googleapis.com: "} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("groups output has no %q:\n%s", want, h.out())
		}
	}
	if !strings.Contains(h.errs(), "sandpit policy allow group NAME") {
		t.Errorf("stderr %q", h.errs())
	}
	h.mustRun(0, "policy", "groups", "Playwright")
	if !strings.HasPrefix(h.out(), "playwright: ") || strings.Contains(h.out(), "rust:") || !strings.Contains(h.out(), "See: https://") || !strings.Contains(h.errs(), "sandpit policy allow group playwright") {
		t.Errorf("one group: %q, %q", h.out(), h.errs())
	}
	h.mustRun(0, "policy", "groups", "-q")
	if n := len(strings.Fields(h.out())); n != len(policy.Groups()) {
		t.Errorf("-q lists %d groups, want %d", n, len(policy.Groups()))
	}
	h.mustRun(0, "policy", "groups", "go", "--format", "json")
	var list []api.PolicyGroup
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list) != 1 || list[0].Name != "go" {
		t.Errorf("json %q (%v)", h.out(), err)
	}
	if code := h.run("policy", "groups", "nope"); code != 125 || !strings.Contains(h.errs(), `no group "nope"`) || !strings.Contains(h.errs(), "sandpit policy groups") {
		t.Errorf("exit %d, stderr %q", code, h.errs())
	}
}

func TestPolicyAllowGroup(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "policy", "allow", "group", "huggingface,playwright", "--sandbox", "box")
	var got api.PolicyRuleCreate
	h.body("POST", "/v1/policy/rules", &got)
	if got.Kind != api.Group || got.Hosts == nil || len(got.Hosts) != 0 || strings.Join(strs(got.Groups), " ") != "huggingface playwright" || str(got.Sandbox) != "box" {
		t.Errorf("body %+v", got)
	}
	if h.out() != "Added rule r-0001: allow group huggingface, playwright (box).\n" {
		t.Errorf("output %q", h.out())
	}
	// The user learns that the hosts take uploads.
	if !strings.Contains(h.errs(), "Note for huggingface: ") || !strings.Contains(h.errs(), "sandpit policy groups huggingface playwright") {
		t.Errorf("stderr %q", h.errs())
	}
	// The list has the names, and not all hosts.
	h.mustRun(0, "policy", "ls")
	if !strings.Contains(h.out(), "huggingface,playwright") || strings.Contains(h.out(), "cdn.playwright.dev") {
		t.Errorf("ls %q", h.out())
	}
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"allow", "group"}, "sandpit policy groups"},
		{[]string{"allow", "group", "nope"}, `no group "nope"`},
		{[]string{"allow", "group", "rust", "--path", "/x"}, "need the rule kind http"},
		{[]string{"deny", "group", "rust"}, "sandpit policy deny network HOST"},
	} {
		if code := h.run(append([]string{"policy"}, tt.args...)...); code != 125 || !strings.Contains(h.errs(), tt.want) {
			t.Errorf("%v: exit %d, stderr %q", tt.args, code, h.errs())
		}
	}
	// A daemon with no groups.
	h.srv.Lock()
	h.srv.NoGroups = true
	h.srv.Unlock()
	for _, args := range [][]string{{"allow", "group", "rust"}, {"groups"}} {
		if code := h.run(append([]string{"policy"}, args...)...); code != 125 || !strings.Contains(h.errs(), "older than this CLI") || !strings.Contains(h.errs(), "sandpit policy allow network HOST") {
			t.Errorf("%v: exit %d, stderr %q", args, code, h.errs())
		}
	}
}

// FuzzURLTarget checks that no error and no result has the user name or the
// password of a URL.
func FuzzURLTarget(f *testing.F) {
	f.Add("https://a.example/x", "pw")
	f.Add("ssh://[::1]:22", "")
	f.Add("x://%zz", "a@b")
	f.Fuzz(func(t *testing.T, s, password string) {
		host, _, err := urlTarget(s)
		if err != nil && host != "" {
			t.Fatalf("host %q with the error %v", host, err)
		}
		if strings.ContainsAny(password, "/?#@\\") || len(password) < 6 {
			return
		}
		host, _, err = urlTarget("https://user:" + password + "@a.example/")
		if strings.Contains(host, password) || err != nil && strings.Contains(err.Error(), password) {
			t.Fatalf("the password is in %q, %v", host, err)
		}
	})
}
