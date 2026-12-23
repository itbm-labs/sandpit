//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The addresses of the sandbox network (see docs/network-policy.md).
const (
	gatewayIP      = "192.168.127.1"
	hostServicesIP = "192.168.127.254"
	proxyPort      = "3128"
)

// recordTimeout is the time for a decision record to come into the policy
// log. The gateway writes some records after the guest has the answer.
const recordTimeout = 30 * time.Second

// blockedTitle is the first line of the page of a blocked request.
const blockedTitle = "Blocked by Sandpit policy"

// netDaemon makes a daemon whose gateway sends all traffic through a new
// FakeNet. extra has more settings.
func netDaemon(t *testing.T, extra map[string]any) (*Daemon, *FakeNet) {
	t.Helper()
	f := NewFakeNet(t)
	d := NewDaemon(t, WithSettings(mergeMaps(f.Settings(), extra)))
	return d, f
}

// guestHTTP is the result of one request of BusyBox wget in a sandbox.
type guestHTTP struct {
	// Status is the last HTTP status of the answers, or 0 when there was
	// no HTTP answer.
	Status int
	// Body is the body of the answer. BusyBox wget does not give the body
	// of an error status.
	Body string
	Res  Result
}

func (g guestHTTP) String() string { return fmt.Sprintf("HTTP status %d\n%s", g.Status, g.Res) }

// statusLine finds the HTTP status lines in the output of wget -S.
var statusLine = regexp.MustCompile(`HTTP/\d(?:\.\d)? (\d{3})`)

// fetch is one wget request in a sandbox.
type fetch struct {
	URL string
	// Direct makes wget ignore the proxy variables (-Y off), so that the
	// request takes the transparent path.
	Direct bool
	// Headers are "Name: value" headers. A value can use the variables of
	// the guest, for example $ANTHROPIC_API_KEY. It must not have double
	// quotes, backslashes or backquotes.
	Headers []string
	// PostData makes a POST request with this body. Variables expand as
	// in Headers. It needs Direct: through a proxy, BusyBox wget sends
	// the body with the method GET.
	PostData string
	// Shell is a shell command whose output is a header value, for
	// example "cat /tmp/x". Its header name is ShellHeader.
	ShellHeader, Shell string
}

// Get runs wget in the sandbox and returns the status and the body.
func (d *Daemon) Get(t testing.TB, sandbox string, f fetch) guestHTTP {
	t.Helper()
	args, err := f.args(sandbox)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return parseWget(d.Run(t, args...))
}

// args returns the arguments of "sandpit exec" for the request.
func (f fetch) args(sandbox string) ([]string, error) {
	if f.PostData != "" && !f.Direct {
		return nil, errors.New("fetch: BusyBox wget sends GET through a proxy also with --post-data; use Direct, or Raw")
	}
	for _, h := range append(slices.Clone(f.Headers), f.PostData) {
		if strings.ContainsAny(h, "\"\\`") {
			return nil, fmt.Errorf("fetch: the header or body %q has a character that the shell script cannot quote", h)
		}
	}
	var b strings.Builder
	b.WriteString(`exec wget -S -T 30 -O -`)
	if f.Direct {
		b.WriteString(` -Y off`)
	}
	for _, h := range f.Headers {
		b.WriteString(` --header "` + h + `"`)
	}
	if f.Shell != "" {
		b.WriteString(` --header "` + f.ShellHeader + `: $(` + f.Shell + `)"`)
	}
	if f.PostData != "" {
		b.WriteString(` --post-data "` + f.PostData + `"`)
	}
	b.WriteString(` "$1"`)
	return []string{"exec", sandbox, "--", "sh", "-c", b.String(), "sh", f.URL}, nil
}

// parseWget reads the result of wget -S.
func parseWget(r Result) guestHTTP {
	g := guestHTTP{Res: r}
	if m := statusLine.FindAllStringSubmatch(r.Stderr, -1); len(m) > 0 {
		g.Status, _ = strconv.Atoi(m[len(m)-1][1])
	}
	if r.Code == 0 {
		g.Body = r.Stdout
	}
	return g
}

// GetAsync starts a request in the background. Read the result from the
// channel.
func (d *Daemon) GetAsync(t testing.TB, sandbox string, f fetch) <-chan guestHTTP {
	t.Helper()
	args, err := f.args(sandbox)
	if err != nil {
		t.Fatalf("%v", err)
	}
	ch := make(chan guestHTTP, 1)
	go func() { ch <- parseWget(d.run(RunOptions{}, args...)) }()
	return ch
}

// wantStatus fetches and fails the test when the status is not want.
func (d *Daemon) wantStatus(t testing.TB, sandbox string, f fetch, want int) guestHTTP {
	t.Helper()
	g := d.Get(t, sandbox, f)
	if g.Status != want {
		t.Fatalf("wget %s (direct %v) in %s: want HTTP status %d: %s", f.URL, f.Direct, sandbox, want, g)
	}
	return g
}

// Raw sends data to host:port from the sandbox with BusyBox nc, and returns
// what came back. Use it to see the pages of blocked requests, because
// wget does not show the body of an error status.
func (d *Daemon) Raw(t testing.TB, sandbox, host, port, data string) string {
	t.Helper()
	r := d.Exec(t, sandbox, "sh", "-c", `printf '%s' "$1" | nc -w 20 "$2" "$3"`, "sh", data, host, port)
	return r.Stdout
}

// httpRequest returns a request with "Connection: close". target is the
// request target: an absolute URL for the proxy, or a path.
func httpRequest(method, target, host string, extra ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s HTTP/1.1\r\nHost: %s\r\n", method, target, host)
	for _, h := range extra {
		b.WriteString(h + "\r\n")
	}
	b.WriteString("Connection: close\r\n\r\n")
	return b.String()
}

// proxyGet sends a request for an absolute URL to the forward proxy of the
// sandbox and returns the raw answer.
func (d *Daemon) proxyGet(t testing.TB, sandbox, rawURL string) string {
	t.Helper()
	host := strings.SplitN(strings.SplitN(rawURL, "://", 2)[1], "/", 2)[0]
	return d.Raw(t, sandbox, "gateway.sandpit.internal", proxyPort, httpRequest("GET", rawURL, host))
}

// checkBlockedPage checks that a raw answer is the page of a blocked
// request with the rule ID.
func checkBlockedPage(t testing.TB, what, answer, ruleID string) {
	t.Helper()
	if !strings.HasPrefix(answer, "HTTP/1.1 403 ") || !strings.Contains(answer, blockedTitle) ||
		!strings.Contains(answer, "Rule:   "+ruleID+"\n") {
		t.Errorf("%s: want a 403 page %q with the rule %s; got:\n%s", what, blockedTitle, ruleID, answer)
	}
}

// addRule runs "sandpit policy allow|deny ARGS..." and returns the new
// rule.
func (d *Daemon) addRule(t testing.TB, args ...string) api.PolicyRule {
	t.Helper()
	r := d.MustRun(t, append([]string{"--format", "json", "policy"}, args...)...)
	var rule api.PolicyRule
	if err := json.Unmarshal([]byte(r.Stdout), &rule); err != nil || rule.Id == "" {
		t.Fatalf("read the new rule: %v\n%s", err, r)
	}
	return rule
}

// checkPolicy runs "sandpit policy check DEST ARGS..." with --format json.
func (d *Daemon) checkPolicy(t testing.TB, dest string, args ...string) api.PolicyCheckResult {
	t.Helper()
	r := d.MustRun(t, append([]string{"--format", "json", "policy", "check", dest}, args...)...)
	var res api.PolicyCheckResult
	if err := json.Unmarshal([]byte(r.Stdout), &res); err != nil {
		t.Fatalf("read the result of policy check: %v\n%s", err, r)
	}
	return res
}

// wantCheck runs policy check and fails the test when the decision or the
// rule ID differs.
func (d *Daemon) wantCheck(t testing.TB, decision, ruleID, dest string, args ...string) api.PolicyCheckResult {
	t.Helper()
	res := d.checkPolicy(t, dest, args...)
	if string(res.Decision) != decision || res.RuleId != ruleID {
		t.Errorf("policy check %s %v: want %s by %s, got %s by %s (%s)", dest, args, decision, ruleID, res.Decision, res.RuleId, res.Reason)
	}
	return res
}

// policyLog returns the records of "sandpit policy log --format json".
func (d *Daemon) policyLog(t testing.TB, args ...string) []api.NetworkRecord {
	t.Helper()
	r := d.MustRun(t, append([]string{"--format", "json", "policy", "log", "--limit", "5000"}, args...)...)
	var recs []api.NetworkRecord
	if err := json.Unmarshal([]byte(r.Stdout), &recs); err != nil {
		t.Fatalf("read the policy log: %v\n%s", err, r)
	}
	return recs
}

// recordMatch selects policy log records. Empty fields match all.
type recordMatch struct {
	Host, Decision, RuleID, Method, Path, Kind string
	PathType                                   api.PathType
	Port                                       int
	Status                                     int
}

func (m recordMatch) match(r api.NetworkRecord) bool {
	return (m.Host == "" || r.Host == m.Host || r.Host == "" && str(r.Ip) == m.Host) &&
		(m.Decision == "" || string(r.Decision) == m.Decision) &&
		(m.RuleID == "" || r.RuleId == m.RuleID) &&
		(m.Method == "" || str(r.Method) == m.Method) &&
		(m.Path == "" || str(r.Path) == m.Path) &&
		(m.Kind == "" || str(r.Kind) == m.Kind) &&
		(m.PathType == "" || r.PathType == m.PathType) &&
		(m.Port == 0 || r.Port == m.Port) &&
		(m.Status == 0 || r.Status != nil && *r.Status == m.Status)
}

func (m recordMatch) String() string {
	var parts []string
	add := func(k, v string) {
		if v != "" && v != "0" {
			parts = append(parts, k+"="+v)
		}
	}
	add("host", m.Host)
	add("decision", m.Decision)
	add("rule_id", m.RuleID)
	add("method", m.Method)
	add("path", m.Path)
	add("kind", m.Kind)
	add("path_type", string(m.PathType))
	add("port", strconv.Itoa(m.Port))
	add("status", strconv.Itoa(m.Status))
	return strings.Join(parts, " ")
}

// waitRecord waits until the policy log of the sandbox has a record that
// matches, and returns it.
func (d *Daemon) waitRecord(t testing.TB, sandbox string, m recordMatch) api.NetworkRecord {
	t.Helper()
	var found api.NetworkRecord
	var recs []api.NetworkRecord
	err := PollErr(recordTimeout, func() error {
		recs = d.policyLog(t, "--sandbox", sandbox)
		for _, r := range recs {
			if m.match(r) {
				found = r
				return nil
			}
		}
		return errors.New("no record yet")
	})
	if err != nil {
		t.Fatalf("the policy log of %s has no record with %s after %v; records:\n%s", sandbox, m, recordTimeout, formatRecords(recs))
	}
	return found
}

func formatRecords(recs []api.NetworkRecord) string {
	var b strings.Builder
	for _, r := range recs {
		fmt.Fprintf(&b, "  %s %s %s %s:%d %s %s %s %s %s\n", r.Time.Format("15:04:05.000"), r.Sandbox, r.Decision,
			r.Host, r.Port, r.PathType, r.RuleId, str(r.Method), str(r.Path), str(r.Kind))
	}
	return b.String()
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// nslookup resolves name in the sandbox with BusyBox nslookup (A records
// only) and returns the IPv4 addresses of the answer. NXDOMAIN gives nil
// and nxdomain true.
func (d *Daemon) nslookup(t testing.TB, sandbox, name string, server ...string) (addrs []string, nxdomain bool, r Result) {
	t.Helper()
	r = d.Exec(t, sandbox, append([]string{"nslookup", "-type=A", name}, server...)...)
	out := r.Stdout + r.Stderr
	nxdomain = strings.Contains(out, "NXDOMAIN")
	// The answer follows "Name:"; the server address comes first.
	if _, ans, ok := strings.Cut(out, "Name:"); ok {
		for _, m := range regexp.MustCompile(`(?m)^Address:\s*(\d+\.\d+\.\d+\.\d+)\s*$`).FindAllStringSubmatch(ans, -1) {
			addrs = append(addrs, m[1])
		}
	}
	return addrs, nxdomain, r
}

// wantResolves fails the test when name does not resolve in the sandbox.
func (d *Daemon) wantResolves(t testing.TB, sandbox, name string) []string {
	t.Helper()
	addrs, _, r := d.nslookup(t, sandbox, name)
	if r.Code != 0 || len(addrs) == 0 {
		t.Errorf("%s does not resolve in %s: %s", name, sandbox, r)
	}
	return addrs
}

// wantNXDOMAIN fails the test when name does not give NXDOMAIN.
func (d *Daemon) wantNXDOMAIN(t testing.TB, sandbox, name string) {
	t.Helper()
	addrs, nx, r := d.nslookup(t, sandbox, name)
	if r.Code == 0 || !nx || len(addrs) > 0 {
		t.Errorf("%s in %s: want NXDOMAIN: %s", name, sandbox, r)
	}
}

// TestDNSFiltering checks that the gateway resolves only the names that an
// allow rule can match, and that a new rule has an effect at once.
func TestDNSFiltering(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))

	// The names of the sandbox network have fixed addresses.
	for name, want := range map[string]string{"gateway.sandpit.internal": gatewayIP, "host.sandpit.internal": hostServicesIP} {
		if addrs, _, r := d.nslookup(t, sb.Name, name); !slices.Equal(addrs, []string{want}) {
			t.Errorf("%s resolves to %v, want %s: %s", name, addrs, want, r)
		}
	}

	// No rule of the balanced preset allows example.com.
	d.wantNXDOMAIN(t, sb.Name, "example.com")
	// The gateway answers all DNS queries, also those for another server.
	if addrs, _, r := d.nslookup(t, sb.Name, "example.com", "1.1.1.1"); r.Code == 0 || len(addrs) > 0 {
		t.Errorf("example.com resolves through another DNS server: %s", r)
	}
	// Loopback names never resolve.
	d.wantNXDOMAIN(t, sb.Name, "e2e.localhost")
	// A host of the balanced preset resolves.
	d.wantResolves(t, sb.Name, "api.anthropic.com")
	// The gateway gives no AAAA records.
	r := d.Exec(t, sb.Name, "nslookup", "-type=AAAA", "api.anthropic.com")
	if regexp.MustCompile(`(?m)^Address:\s*[0-9a-f]*:[0-9a-f:]+\s*$`).MatchString(r.Stdout) {
		t.Errorf("an AAAA query gave an IPv6 address: %s", r)
	}

	// A new rule has an effect at once.
	rule := d.addRule(t, "allow", "network", "example.com", "--sandbox", sb.Name)
	d.wantResolves(t, sb.Name, "example.com")
	// The rule does not match subdomains.
	d.wantNXDOMAIN(t, sb.Name, "www.example.com")
	wild := d.addRule(t, "allow", "network", "*.example.com", "--sandbox", sb.Name)
	d.wantResolves(t, sb.Name, "www.example.com")

	// A deny rule for all ports wins over the preset.
	deny := d.addRule(t, "deny", "network", "api.anthropic.com", "--sandbox", sb.Name)
	d.wantNXDOMAIN(t, sb.Name, "api.anthropic.com")
	// After the removal of the rules, the names give NXDOMAIN again.
	d.MustRun(t, "policy", "rm", rule.Id, wild.Id, deny.Id)
	d.wantNXDOMAIN(t, sb.Name, "example.com")
	d.wantResolves(t, sb.Name, "api.anthropic.com")

	// The policy log has a record for each answer, with the rule.
	for _, m := range []recordMatch{
		{Host: "example.com", Decision: "deny", RuleID: "preset:default-deny", PathType: "dns"},
		{Host: "example.com", Decision: "allow", RuleID: rule.Id, PathType: "dns"},
		{Host: "www.example.com", Decision: "allow", RuleID: wild.Id, PathType: "dns"},
		{Host: "api.anthropic.com", Decision: "deny", RuleID: deny.Id, PathType: "dns"},
		{Host: "api.anthropic.com", Decision: "allow", RuleID: "balanced:anthropic", PathType: "dns"},
		{Host: "e2e.localhost", Decision: "deny", RuleID: "builtin:private-address", PathType: "dns"},
	} {
		d.waitRecord(t, sb.Name, m)
	}
}

// TestPolicyRules checks the balanced preset, rules for one sandbox and
// global rules, the order of the rules, policy check, policy rm, the
// presets and the policy log.
func TestPolicyRules(t *testing.T) {
	d, f := netDaemon(t, nil)
	sb1 := d.CreateShell(t, NewWorkspace(t))
	sb2 := d.CreateShell(t, NewWorkspace(t))
	// A claude sandbox has the rules of its agent. It has no secret.
	claude := d.Create(t, "claude", "--mode", "mountless", "--name", UniqueName("claude"))
	const url = "https://example.com/rules"

	// Deny by default: no rule of the balanced preset allows example.com.
	d.wantStatus(t, sb1.Name, fetch{URL: url}, http.StatusForbidden)
	checkBlockedPage(t, "default deny", d.proxyGet(t, sb1.Name, url), "preset:default-deny")
	d.wantCheck(t, "deny", "preset:default-deny", url, "--sandbox", sb1.Name)
	d.waitRecord(t, sb1.Name, recordMatch{Host: "example.com", Decision: "deny", RuleID: "preset:default-deny", PathType: "forward"})
	if n := len(f.RequestsTo("example.com")); n != 0 {
		t.Errorf("the server got %d requests that the policy denied", n)
	}

	// A rule for one sandbox.
	r1 := d.addRule(t, "allow", "network", "example.com", "--sandbox", sb1.Name)
	if str(r1.Sandbox) != sb1.Name || r1.Source != api.PolicyRuleSourceUser || r1.Decision != api.RuleDecisionAllow {
		t.Errorf("the new rule: %+v", r1)
	}
	g := d.wantStatus(t, sb1.Name, fetch{URL: url}, http.StatusOK)
	if e, err := f.ParseEcho(g.Body); err != nil {
		t.Error(err)
	} else if e.Host != "example.com" || e.Path != "/rules" || !e.TLS {
		t.Errorf("the server got the wrong request: %+v", e)
	}
	d.waitRecord(t, sb1.Name, recordMatch{Host: "example.com", Decision: "allow", RuleID: r1.Id, PathType: "forward", Status: 200})
	d.wantCheck(t, "allow", r1.Id, url, "--sandbox", sb1.Name)
	// The rule does not apply to the other sandbox or to the global
	// rules.
	d.wantStatus(t, sb2.Name, fetch{URL: url}, http.StatusForbidden)
	d.wantCheck(t, "deny", "preset:default-deny", url, "--sandbox", sb2.Name)
	d.wantCheck(t, "deny", "preset:default-deny", url)

	// A global deny rule wins over the allow rule of the sandbox.
	r2 := d.addRule(t, "deny", "network", "example.com")
	if r2.Sandbox != nil && *r2.Sandbox != "" {
		t.Errorf("the global rule has the scope %q", *r2.Sandbox)
	}
	d.wantStatus(t, sb1.Name, fetch{URL: url}, http.StatusForbidden)
	checkBlockedPage(t, "global deny", d.proxyGet(t, sb1.Name, url), r2.Id)
	d.wantCheck(t, "deny", r2.Id, url, "--sandbox", sb1.Name)
	d.waitRecord(t, sb1.Name, recordMatch{Host: "example.com", Decision: "deny", RuleID: r2.Id, PathType: "forward"})
	// The daemon refuses a rule with the opposite decision for the same
	// hosts and scope.
	if r := d.Run(t, "policy", "allow", "network", "example.com"); r.Code != 125 {
		t.Errorf("an allow rule for the hosts of a global deny rule: %s", r)
	}

	// policy ls shows both rules with their scopes.
	var rules []api.PolicyRule
	r := d.MustRun(t, "--format", "json", "policy", "ls")
	if err := json.Unmarshal([]byte(r.Stdout), &rules); err != nil {
		t.Fatalf("policy ls JSON: %v\n%s", err, r)
	}
	ids := map[string]api.PolicyRule{}
	for _, rule := range rules {
		ids[rule.Id] = rule
	}
	if ids[r1.Id].Id == "" || ids[r2.Id].Id == "" {
		t.Errorf("policy ls does not have the rules %s and %s: %s", r1.Id, r2.Id, r.Stdout)
	}
	if out := d.MustRun(t, "policy", "ls").Stdout; !strings.Contains(out, r1.Id) || !strings.Contains(out, sb1.Name) || !strings.Contains(out, "Preset: balanced") {
		t.Errorf("policy ls table:\n%s", out)
	}

	// Remove the deny rule: the sandbox rule allows the host again.
	d.MustRun(t, "policy", "rm", r2.Id)
	d.wantStatus(t, sb1.Name, fetch{URL: url}, http.StatusOK)
	d.wantCheck(t, "allow", r1.Id, url, "--sandbox", sb1.Name)
	if r := d.Run(t, "policy", "rm", r2.Id); r.Code != 125 {
		t.Errorf("policy rm of a removed rule: %s", r)
	}

	// A global allow rule applies to all sandboxes.
	r3 := d.addRule(t, "allow", "network", "example.net:443")
	for _, sb := range []string{sb1.Name, sb2.Name} {
		g := d.wantStatus(t, sb, fetch{URL: "https://example.net/global"}, http.StatusOK)
		if _, err := f.ParseEcho(g.Body); err != nil {
			t.Error(err)
		}
		d.wantCheck(t, "allow", r3.Id, "https://example.net/global", "--sandbox", sb)
	}
	// The rule has a port: other ports stay closed.
	d.wantStatus(t, sb1.Name, fetch{URL: "http://example.net/port80"}, http.StatusForbidden)
	d.wantCheck(t, "deny", "preset:default-deny", "http://example.net/port80", "--sandbox", sb1.Name)

	// The policy log: each record of the sandbox, with the rule.
	recs := d.policyLog(t, "--sandbox", sb1.Name)
	for _, rec := range recs {
		if rec.Sandbox != sb1.Name {
			t.Errorf("policy log --sandbox %s has a record of %s", sb1.Name, rec.Sandbox)
		}
	}
	for _, m := range []recordMatch{
		{Host: "example.com", Decision: "deny", RuleID: "preset:default-deny"},
		{Host: "example.com", Decision: "allow", RuleID: r1.Id},
		{Host: "example.com", Decision: "deny", RuleID: r2.Id},
		{Host: "example.net", Decision: "allow", RuleID: r3.Id, Port: 443},
		{Host: "example.net", Decision: "deny", RuleID: "preset:default-deny", Port: 80},
	} {
		d.waitRecord(t, sb1.Name, m)
	}
	for _, rec := range d.policyLog(t, "--sandbox", sb1.Name, "--decision", "deny") {
		if rec.Decision != "deny" {
			t.Errorf("policy log --decision deny has an allow record: %+v", rec)
		}
	}
	if recs := d.policyLog(t, "--sandbox", sb1.Name, "--since", "2h"); len(recs) == 0 {
		t.Errorf("policy log --since 2h has no records")
	}
	out := d.MustRun(t, "policy", "log", "--sandbox", sb1.Name).Stdout
	if !strings.Contains(out, r1.Id) || !strings.Contains(out, "example.com") {
		t.Errorf("the policy log table does not show the rule %s:\n%s", r1.Id, out)
	}

	// policy rm --sandbox removes all user rules of one sandbox.
	r5 := d.addRule(t, "allow", "network", "example.org", "--sandbox", sb1.Name)
	d.MustRun(t, "policy", "rm", "--sandbox", sb1.Name, "-f")
	if out := d.MustRun(t, "-q", "policy", "ls").Stdout; strings.Contains(out, r1.Id) || strings.Contains(out, r5.Id) || !strings.Contains(out, r3.Id) {
		t.Errorf("after policy rm --sandbox %s, want only the global rule %s:\n%s", sb1.Name, r3.Id, out)
	}
	d.wantStatus(t, sb1.Name, fetch{URL: url}, http.StatusForbidden)

	// The deny-all preset: the hosts of the preset close, user rules and
	// agent rules stay.
	d.MustRun(t, "policy", "init", "--preset", "deny-all")
	d.wantCheck(t, "deny", "preset:default-deny", "https://api.openai.com/", "--sandbox", sb2.Name)
	d.wantStatus(t, sb2.Name, fetch{URL: "https://api.openai.com/v1/models"}, http.StatusForbidden)
	d.wantStatus(t, sb2.Name, fetch{URL: "https://example.net/deny-all"}, http.StatusOK)
	d.wantNXDOMAIN(t, sb2.Name, "api.openai.com")
	d.wantCheck(t, "deny", "preset:default-deny", "https://api.anthropic.com/", "--sandbox", sb2.Name)
	res := d.checkPolicy(t, "https://api.anthropic.com/v1/messages", "--sandbox", claude.Name)
	if res.Decision != "allow" || res.Rule == nil || res.Rule.Source != api.PolicyRuleSourceTemplate {
		t.Errorf("policy check of the API of the agent with deny-all: want an allow by a template rule: %+v", res)
	}
	d.wantStatus(t, claude.Name, fetch{URL: "https://api.anthropic.com/v1/deny-all"}, http.StatusOK)
	d.wantStatus(t, claude.Name, fetch{URL: "https://api.openai.com/v1/models"}, http.StatusForbidden)

	// The allow-all preset: all public hosts open.
	d.MustRun(t, "policy", "init", "--preset", "allow-all")
	d.wantStatus(t, sb2.Name, fetch{URL: "https://example.org/allow-all"}, http.StatusOK)
	d.wantCheck(t, "allow", "preset:allow-all", "https://example.org/", "--sandbox", sb2.Name)
	d.waitRecord(t, sb2.Name, recordMatch{Host: "example.org", Decision: "allow", RuleID: "preset:allow-all"})
	// The gateway resolves all names.
	d.wantResolves(t, sb2.Name, "example.org")
	// Private addresses stay blocked.
	d.wantCheck(t, "deny", "builtin:private-address", "10.0.0.1:80", "--sandbox", sb2.Name)

	// reset removes all user and approval rules and sets the balanced
	// preset. The template rules of the claude sandbox stay.
	d.MustRun(t, "policy", "reset", "-f")
	var left []api.PolicyRule
	r = d.MustRun(t, "--format", "json", "policy", "ls")
	if err := json.Unmarshal([]byte(r.Stdout), &left); err != nil {
		t.Fatalf("policy ls JSON: %v\n%s", err, r)
	}
	for _, rule := range left {
		if rule.Source != api.PolicyRuleSourceTemplate {
			t.Errorf("a rule with the source %s after policy reset: %+v", rule.Source, rule)
		}
	}
	if !slices.ContainsFunc(left, func(rule api.PolicyRule) bool { return str(rule.Sandbox) == claude.Name }) {
		t.Errorf("policy reset removed the template rules of %s:\n%s", claude.Name, r.Stdout)
	}
	if pol, err := d.Client().GetPolicy(Context(t)); err != nil {
		t.Fatal(err)
	} else if pol.Default != api.Balanced {
		t.Errorf("the preset after policy reset is %s, want balanced", pol.Default)
	}
	d.wantStatus(t, sb1.Name, fetch{URL: url}, http.StatusForbidden)
	d.wantCheck(t, "deny", "preset:default-deny", "https://example.org/", "--sandbox", sb2.Name)

	// The removal of a sandbox removes its rules.
	r4 := d.addRule(t, "allow", "network", "example.org", "--sandbox", sb2.Name)
	d.MustRun(t, "rm", "-f", sb2.Name)
	if out := d.MustRun(t, "-q", "policy", "ls").Stdout; strings.Contains(out, r4.Id) {
		t.Errorf("the rule %s of the removed sandbox %s is still there:\n%s", r4.Id, sb2.Name, out)
	}
}

// TestPolicyHTTPRules checks HTTP method and path rules on the forward
// proxy, on intercepted TLS and on plain HTTP.
func TestPolicyHTTPRules(t *testing.T) {
	d, f := netDaemon(t, nil)
	sb := d.CreateShell(t, NewWorkspace(t))
	// An http rule cannot open a host with no network rule.
	get := d.addRule(t, "allow", "http", "example.com", "--method", "GET", "--path", "/api/**", "--sandbox", sb.Name)
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.com/api/v1"}, http.StatusForbidden)
	d.wantCheck(t, "deny", "preset:default-deny", "https://example.com/api/v1", "--method", "GET", "--sandbox", sb.Name)

	d.addRule(t, "allow", "network", "example.com", "--sandbox", sb.Name)
	for _, direct := range []bool{false, true} {
		for _, scheme := range []string{"https", "http"} {
			name := fmt.Sprintf("%s direct=%v", scheme, direct)
			// The allowed method and path pass.
			path := fmt.Sprintf("/api/%s/%v", scheme, direct)
			g := d.wantStatus(t, sb.Name, fetch{URL: scheme + "://example.com" + path, Direct: direct}, http.StatusOK)
			if e, err := f.ParseEcho(g.Body); err != nil {
				t.Errorf("%s: %v", name, err)
			} else if e.Path != path || e.Method != "GET" {
				t.Errorf("%s: the server got %s %s", name, e.Method, e.Path)
			}
			// Another path and another method get the page of a blocked
			// request.
			d.wantStatus(t, sb.Name, fetch{URL: scheme + "://example.com/other", Direct: direct}, http.StatusForbidden)
			if direct {
				d.wantStatus(t, sb.Name, fetch{URL: scheme + "://example.com/api/post", Direct: true, PostData: "a=1"}, http.StatusForbidden)
			} else {
				// BusyBox wget sends GET through a proxy also with
				// --post-data, so nc sends the POST.
				checkBlockedPage(t, name+" POST", d.Raw(t, sb.Name, "gateway.sandpit.internal", proxyPort,
					httpRequest("POST", scheme+"://example.com/api/post", "example.com", "Content-Length: 3")+"a=1"), "builtin:http-not-allowed")
			}
		}
	}
	for _, r := range f.RequestsTo("example.com") {
		if r.Method != "GET" || !strings.HasPrefix(r.Path, "/api/") {
			t.Errorf("the server got a request that the HTTP rule does not allow: %s %s", r.Method, r.Path)
		}
	}
	// The pages of the blocked requests, on the forward proxy and on the
	// transparent path.
	checkBlockedPage(t, "forward https", d.proxyGet(t, sb.Name, "https://example.com/other"), "builtin:http-not-allowed")
	checkBlockedPage(t, "forward http", d.proxyGet(t, sb.Name, "http://example.com/other"), "builtin:http-not-allowed")
	checkBlockedPage(t, "transparent http", d.Raw(t, sb.Name, "example.com", "80", httpRequest("GET", "/other", "example.com")), "builtin:http-not-allowed")

	// policy check gives the same decisions, and tells that the gateway
	// decrypts TLS for the host.
	res := d.wantCheck(t, "allow", get.Id, "https://example.com/api/v1", "--method", "GET", "--sandbox", sb.Name)
	if !res.Intercept {
		t.Errorf("policy check: the host has an HTTP rule, but intercept is false: %+v", res)
	}
	d.wantCheck(t, "deny", "builtin:http-not-allowed", "https://example.com/other", "--method", "GET", "--sandbox", sb.Name)
	d.wantCheck(t, "deny", "builtin:http-not-allowed", "https://example.com/api/v1", "--method", "POST", "--sandbox", sb.Name)

	// The records of intercepted requests have the method, the path and
	// the status.
	for _, m := range []recordMatch{
		{Host: "example.com", Decision: "allow", RuleID: get.Id, PathType: "intercepted", Method: "GET", Path: "/api/https/true", Status: 200},
		{Host: "example.com", Decision: "deny", RuleID: "builtin:http-not-allowed", PathType: "intercepted", Method: "GET", Path: "/other", Status: 403},
		{Host: "example.com", Decision: "deny", RuleID: "builtin:http-not-allowed", PathType: "intercepted", Method: "POST", Path: "/api/post", Status: 403},
		{Host: "example.com", Decision: "allow", RuleID: get.Id, PathType: "forward", Method: "GET", Path: "/api/https/false", Status: 200},
		{Host: "example.com", Decision: "deny", RuleID: "builtin:http-not-allowed", PathType: "transparent", Method: "GET", Path: "/other", Status: 403},
	} {
		d.waitRecord(t, sb.Name, m)
	}

	// A deny http rule blocks only the requests that it matches.
	d.addRule(t, "allow", "network", "example.org", "--sandbox", sb.Name)
	post := d.addRule(t, "deny", "http", "example.org", "--method", "POST", "--sandbox", sb.Name)
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.org/any/path", Direct: true}, http.StatusOK)
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.org/upload", Direct: true, PostData: "data=1"}, http.StatusForbidden)
	checkBlockedPage(t, "deny http rule", d.Raw(t, sb.Name, "gateway.sandpit.internal", proxyPort,
		httpRequest("POST", "http://example.org/upload", "example.org", "Content-Length: 0")), post.Id)
	d.wantCheck(t, "deny", post.Id, "https://example.org/upload", "--method", "POST", "--sandbox", sb.Name)
	d.waitRecord(t, sb.Name, recordMatch{Host: "example.org", Decision: "deny", RuleID: post.Id, Method: "POST", Path: "/upload", Status: 403})
	for _, r := range f.RequestsTo("example.org") {
		if r.Method == "POST" {
			t.Errorf("the server got a POST that a deny rule blocks: %s", r.Path)
		}
	}
}

// localAddrs returns the IPv4 addresses of the host, other than loopback.
func localAddrs() []string {
	var out []string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			out = append(out, n.IP.String())
		}
	}
	return out
}

// startHostServer starts a plain HTTP server on the host at addr
// ("IP:0"). Each answer has the body "<name> <token> <path>". It returns
// the port.
func startHostServer(t *testing.T, addr, name, token string) string {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		ReadHeaderTimeout: 30 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "%s %s %s\n", name, token, r.URL.Path)
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return port
}

// TestPrivateAddresses checks the block of private, link-local, metadata
// and sandbox network addresses, and that only an IP rule opens one.
func TestPrivateAddresses(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))
	// A rule for all public hosts does not open private addresses.
	d.addRule(t, "allow", "network", "**", "--sandbox", sb.Name)

	for _, ip := range []string{"10.0.0.1", "169.254.169.254", "192.168.1.1", "172.16.0.1", "100.64.0.1"} {
		// The forward proxy.
		checkBlockedPage(t, "forward "+ip, d.proxyGet(t, sb.Name, "http://"+ip+"/latest/meta-data/"), "builtin:private-address")
		// The transparent path.
		checkBlockedPage(t, "transparent "+ip, d.Raw(t, sb.Name, ip, "80", httpRequest("GET", "/latest/meta-data/", ip)), "builtin:private-address")
		d.wantStatus(t, sb.Name, fetch{URL: "http://" + ip + "/", Direct: true}, http.StatusForbidden)
		d.wantCheck(t, "deny", "builtin:private-address", ip+":80", "--sandbox", sb.Name)
	}
	d.waitRecord(t, sb.Name, recordMatch{Host: "169.254.169.254", Decision: "deny", RuleID: "builtin:private-address", PathType: "forward"})
	d.waitRecord(t, sb.Name, recordMatch{Host: "169.254.169.254", Decision: "deny", RuleID: "builtin:private-address", PathType: "transparent"})
	// The name localhost never opens.
	checkBlockedPage(t, "forward localhost", d.proxyGet(t, sb.Name, "http://localhost:8080/"), "builtin:private-address")

	// No rule opens the addresses of the sandbox network. The gateway
	// closes a connection to them at once.
	for _, port := range []string{"8080", "22"} {
		if out := d.Raw(t, sb.Name, gatewayIP, port, httpRequest("GET", "/", gatewayIP)); out != "" {
			t.Errorf("a connection to the gateway address on port %s gave an answer: %q", port, out)
		}
		n, _ := strconv.Atoi(port)
		d.waitRecord(t, sb.Name, recordMatch{Host: gatewayIP, Decision: "deny", RuleID: "builtin:gateway", PathType: "tcp", Port: n})
	}
	checkBlockedPage(t, "the gateway address through the proxy", d.proxyGet(t, sb.Name, "http://"+gatewayIP+":8080/"), "builtin:gateway")
	d.wantCheck(t, "deny", "builtin:gateway", gatewayIP+":8080", "--sandbox", sb.Name)

	// An IP rule opens one private address and port. The test uses an
	// address of the host in a blocked range, when the host has one.
	var hostIP string
	for _, ip := range localAddrs() {
		if res := d.checkPolicy(t, ip+":80", "--sandbox", sb.Name); res.RuleId == "builtin:private-address" {
			hostIP = ip
			break
		}
	}
	if hostIP == "" {
		t.Logf("the host has no address in a blocked range (%v); the test of an IP rule is left out", localAddrs())
		return
	}
	port := startHostServer(t, hostIP+":0", "private", "e2e-private")
	target := "http://" + net.JoinHostPort(hostIP, port) + "/ok"
	d.wantStatus(t, sb.Name, fetch{URL: target}, http.StatusForbidden)
	ipRule := d.addRule(t, "allow", "network", net.JoinHostPort(hostIP, port), "--sandbox", sb.Name)
	for _, direct := range []bool{false, true} {
		g := d.wantStatus(t, sb.Name, fetch{URL: target, Direct: direct}, http.StatusOK)
		if g.Body != "private e2e-private /ok\n" {
			t.Errorf("the server on %s gave %q", hostIP, g.Body)
		}
	}
	d.wantCheck(t, "allow", ipRule.Id, net.JoinHostPort(hostIP, port), "--sandbox", sb.Name)
	// Other ports of the address stay closed.
	d.wantCheck(t, "deny", "builtin:private-address", hostIP+":1", "--sandbox", sb.Name)
}

// TestNetworkPaths checks the forward proxy and the transparent path for
// HTTP, HTTPS and raw TCP.
func TestNetworkPaths(t *testing.T) {
	d, f := netDaemon(t, nil)
	sb := d.CreateShell(t, NewWorkspace(t))
	rule := d.addRule(t, "allow", "network", "example.com", "--sandbox", sb.Name)

	for _, tc := range []struct {
		name     string
		url      string
		direct   bool
		pathType api.PathType
		tls      bool
	}{
		// BusyBox wget sends the absolute https URL to the proxy. The
		// gateway then makes the TLS connection itself.
		{"forward https", "https://example.com/forward-https", false, "forward", true},
		{"forward http", "http://example.com/forward-http", false, "forward", false},
		// With no proxy settings, TLS stays end to end between the guest
		// and the server.
		{"transparent https", "https://example.com/transparent-https", true, "transparent", true},
		{"transparent http", "http://example.com/transparent-http", true, "transparent", false},
	} {
		g := d.wantStatus(t, sb.Name, fetch{URL: tc.url, Direct: tc.direct}, http.StatusOK)
		e, err := f.ParseEcho(g.Body)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		path := tc.url[strings.LastIndex(tc.url, "/"):]
		if e.Path != path || e.TLS != tc.tls || e.Host != "example.com" {
			t.Errorf("%s: the server got %s (TLS %v, host %s)", tc.name, e.Path, e.TLS, e.Host)
		}
		port := 80
		if tc.tls {
			port = 443
		}
		d.waitRecord(t, sb.Name, recordMatch{Host: "example.com", Decision: "allow", RuleID: rule.Id, PathType: tc.pathType, Port: port})
	}
	// TLS that stays end to end has no record of an intercepted request.
	for _, rec := range d.policyLog(t, "--sandbox", sb.Name) {
		if rec.PathType == "intercepted" {
			t.Errorf("the gateway decrypted TLS for a host with no HTTP rule and no credential: %+v", rec)
		}
	}
	if res := d.checkPolicy(t, "https://example.com/", "--sandbox", sb.Name); res.Intercept {
		t.Errorf("policy check: intercept is true for a host with no HTTP rule: %+v", res)
	}
	// The gateway sends the names, not the addresses of the guest, to the
	// upstream proxy.
	if c := f.Connects(); !slices.Contains(c, "CONNECT example.com:443") {
		t.Errorf("the upstream proxy got no CONNECT for example.com:443: %v", c)
	}

	// The gateway checks the certificate of the server when it makes the
	// TLS connection (the forward proxy), and the guest checks it when TLS
	// stays end to end. The certificate of untrustedName comes from an
	// unknown CA.
	d.addRule(t, "allow", "network", untrustedName, "--sandbox", sb.Name)
	if g := d.Get(t, sb.Name, fetch{URL: "https://" + untrustedName + "/forward"}); g.Status != http.StatusBadGateway {
		t.Errorf("the forward proxy and a server certificate of an unknown CA: want HTTP status 502: %s", g)
	}
	if g := d.Get(t, sb.Name, fetch{URL: "https://" + untrustedName + "/transparent", Direct: true}); g.Res.Code == 0 {
		t.Errorf("the guest accepted a server certificate of an unknown CA on the transparent path: %s", g)
	}
	if n := len(f.RequestsTo(untrustedName)); n != 0 {
		t.Errorf("the server with the certificate of an unknown CA got %d requests", n)
	}

	// CONNECT, as most clients use the proxy: a tunnel for plain HTTP.
	out := d.Raw(t, sb.Name, "gateway.sandpit.internal", proxyPort,
		"CONNECT example.com:80 HTTP/1.1\r\nHost: example.com:80\r\n\r\n"+httpRequest("GET", "/connect", "example.com"))
	if !strings.HasPrefix(out, "HTTP/1.1 200") || !strings.Contains(out, `"path":"/connect"`) || !strings.Contains(out, f.Token) {
		t.Errorf("a CONNECT tunnel: %q", out)
	}
	// CONNECT to a host that no rule allows.
	out = d.Raw(t, sb.Name, "gateway.sandpit.internal", proxyPort, "CONNECT example.net:443 HTTP/1.1\r\nHost: example.net:443\r\n\r\n")
	if !strings.HasPrefix(out, "HTTP/1.1 403") {
		t.Errorf("CONNECT to a denied host: %q", out)
	}
	d.waitRecord(t, sb.Name, recordMatch{Host: "example.net", Decision: "deny", RuleID: "preset:default-deny", PathType: "forward", Port: 443})

	// Raw TCP: the gateway finds the name in the DNS map of the sandbox.
	out = d.Raw(t, sb.Name, "example.com", "7777", "hello\n")
	if out != "echo "+f.Token+" hello\n" {
		t.Errorf("raw TCP to example.com:7777: %q", out)
	}
	d.waitRecord(t, sb.Name, recordMatch{Host: "example.com", Decision: "allow", RuleID: rule.Id, PathType: "tcp", Port: 7777})

	// ICMP is blocked.
	if r := d.Exec(t, sb.Name, "ping", "-c", "1", "-W", "3", "1.1.1.1"); r.Code == 0 {
		t.Errorf("ping works in the sandbox: %s", r)
	}
}

// TestHostServices checks that host.sandpit.internal:PORT reaches
// localhost:PORT on the host only with a rule for the port.
func TestHostServices(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))
	port := startHostServer(t, "127.0.0.1:0", "hostsvc", "e2e-host-service")
	url := "http://host.sandpit.internal:" + port + "/svc"

	// No rule: the forward proxy gives the page of a blocked request, and
	// the transparent path closes the connection.
	d.wantStatus(t, sb.Name, fetch{URL: url}, http.StatusForbidden)
	checkBlockedPage(t, "host service with no rule", d.proxyGet(t, sb.Name, url), "builtin:host-services")
	if g := d.Get(t, sb.Name, fetch{URL: url, Direct: true}); g.Status == http.StatusOK || g.Res.Code == 0 {
		t.Errorf("the transparent path reached a host service with no rule: %s", g)
	}
	d.wantCheck(t, "deny", "builtin:host-services", "host.sandpit.internal:"+port, "--sandbox", sb.Name)
	d.waitRecord(t, sb.Name, recordMatch{Host: "host.sandpit.internal", Decision: "deny", RuleID: "builtin:host-services", PathType: "forward"})
	// The gateway closes the connection before it reads data, so the
	// record has the path type tcp.
	d.waitRecord(t, sb.Name, recordMatch{Host: "host.sandpit.internal", Decision: "deny", RuleID: "builtin:host-services", PathType: "tcp"})

	// The pattern ** does not open host services.
	d.addRule(t, "allow", "network", "**", "--sandbox", sb.Name)
	d.wantStatus(t, sb.Name, fetch{URL: url}, http.StatusForbidden)
	d.wantCheck(t, "deny", "builtin:host-services", "host.sandpit.internal:"+port, "--sandbox", sb.Name)

	// The documented rule opens the port.
	rule := d.addRule(t, "allow", "network", "host.sandpit.internal:"+port, "--sandbox", sb.Name)
	for _, direct := range []bool{false, true} {
		g := d.wantStatus(t, sb.Name, fetch{URL: url, Direct: direct}, http.StatusOK)
		if g.Body != "hostsvc e2e-host-service /svc\n" {
			t.Errorf("the host service gave %q (direct %v)", g.Body, direct)
		}
	}
	d.wantCheck(t, "allow", rule.Id, "host.sandpit.internal:"+port, "--sandbox", sb.Name)
	d.waitRecord(t, sb.Name, recordMatch{Host: "host.sandpit.internal", Decision: "allow", RuleID: rule.Id, PathType: "forward"})
	// With no HTTP rule, the gateway sends a host service connection on
	// as raw TCP.
	d.waitRecord(t, sb.Name, recordMatch{Host: "host.sandpit.internal", Decision: "allow", RuleID: rule.Id, PathType: "tcp"})

	// Other ports stay closed.
	other := startHostServer(t, "127.0.0.1:0", "other", "e2e-other")
	d.wantStatus(t, sb.Name, fetch{URL: "http://host.sandpit.internal:" + other + "/"}, http.StatusForbidden)
	// The rule is for one sandbox.
	sb2 := d.CreateShell(t, "")
	d.wantStatus(t, sb2.Name, fetch{URL: url}, http.StatusForbidden)
}

// TestPolicyFile checks changes of the policy file by hand: a reload
// applies them, a file with an error keeps the old policy, and the daemon
// writes the file again when a command changes the rules.
func TestPolicyFile(t *testing.T) {
	d, _ := netDaemon(t, nil)
	sb := d.CreateShell(t, NewWorkspace(t))
	path := d.Paths.PolicyFile()
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.com/before"}, http.StatusForbidden)

	writeFile(t, path, fmt.Sprintf(`# Written by the e2e test.
default: balanced
rules:
  - allow: network
    hosts: ["example.com", "example.net:443"]
    sandbox: %s
  - deny: network
    hosts: ["example.net"]
    id: e2e-deny-net
`, sb.Name))
	d.Reload(t)
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.com/after"}, http.StatusOK)
	// The deny rule wins over the allow rule.
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.net/after"}, http.StatusForbidden)
	d.wantCheck(t, "deny", "e2e-deny-net", "https://example.net/", "--sandbox", sb.Name)
	var rules []api.PolicyRule
	r := d.MustRun(t, "--format", "json", "policy", "ls")
	if err := json.Unmarshal([]byte(r.Stdout), &rules); err != nil {
		t.Fatalf("policy ls JSON: %v\n%s", err, r)
	}
	if len(rules) != 2 || rules[1].Id != "e2e-deny-net" || !regexp.MustCompile(`^r-[0-9a-f]{8}$`).MatchString(rules[0].Id) {
		t.Errorf("the rules of the file: want a rule with an r-XXXXXXXX ID and the rule e2e-deny-net:\n%s", r.Stdout)
	}
	allowID := rules[0].Id

	// A file with an error: the daemon keeps the old policy, and the log
	// gives the line of the problem.
	good := readFile(t, path)
	other := d.CreateShell(t, "")
	writeFile(t, path, "default: balanced\nrules:\n  - allow: network\n    hosts: [\"example.org\"]\n  - allow: e2e-bad-kind\n    hosts: [\"example.org\"]\n")
	from := d.logSize()
	d.Reload(t)
	if log := d.logTail(from); !strings.Contains(log, "the old policy stays") || !strings.Contains(log, "line 5") {
		t.Errorf("the daemon log does not tell about the error on line 5 of the policy file:\n%s", log)
	}
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.com/old-policy"}, http.StatusOK)
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.org/old-policy"}, http.StatusForbidden)
	d.wantCheck(t, "allow", allowID, "https://example.com/", "--sandbox", sb.Name)
	// A command that changes the rules reads the file first, so that it
	// does not lose the edits. While the file has an error, the command
	// fails and gives the line, and the file stays as the user wrote it.
	if r := d.Run(t, "policy", "allow", "network", "example.org", "--sandbox", sb.Name); r.Code != 125 || !strings.Contains(r.Stderr, "line 5") {
		t.Errorf("policy allow with an error in the policy file: want exit code 125 and the line of the error: %s", r)
	}
	if data := readFile(t, path); !strings.Contains(data, "e2e-bad-kind") {
		t.Errorf("policy allow wrote the policy file that has an error:\n%s", data)
	}
	// The removal of a sandbox cannot remove its rules either. The hint
	// tells the user to correct the file.
	if r := d.Run(t, "rm", "-f", other.Name); r.Code == 0 || !strings.Contains(r.Stderr, "Correct the policy file "+path) {
		t.Errorf("rm -f with an error in the policy file: want a failure and a hint to correct the file: %s", r)
	}
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.org/old-policy"}, http.StatusForbidden)

	// With the file corrected, the changes work again.
	writeFile(t, path, good)
	d.Reload(t)
	d.MustRun(t, "rm", "-f", other.Name)

	// A command writes the file again with the current rules. The rule
	// IDs stay the same.
	rule := d.addRule(t, "allow", "network", "example.org", "--sandbox", sb.Name)
	data := readFile(t, path)
	for _, want := range []string{"example.org", "e2e-deny-net", sb.Name} {
		if !strings.Contains(data, want) {
			t.Errorf("the policy file does not have %q after policy allow:\n%s", want, data)
		}
	}
	if !strings.HasPrefix(data, "# Sandpit network policy.") || strings.Contains(data, "Written by the e2e test") {
		t.Errorf("the daemon did not write the policy file with its own comment:\n%s", data)
	}
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.org/new-rule"}, http.StatusOK)
	d.wantCheck(t, "allow", allowID, "https://example.com/", "--sandbox", sb.Name)
	d.wantCheck(t, "allow", rule.Id, "https://example.org/", "--sandbox", sb.Name)
	// The preset goes into the file too, and a new daemon reads it.
	d.MustRun(t, "policy", "init", "--preset", "deny-all")
	if data := readFile(t, path); !strings.Contains(data, "deny-all") {
		t.Errorf("the policy file does not have the preset deny-all:\n%s", data)
	}
	d.Restart(t)
	d.WaitState(t, sb.Name, api.SandboxStateRunning, stateTimeout)
	pol, err := d.Client().GetPolicy(Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if pol.Default != api.DenyAll {
		t.Errorf("the preset after a restart is %s, want deny-all", pol.Default)
	}
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.org/after-restart"}, http.StatusOK)
	d.wantStatus(t, sb.Name, fetch{URL: "https://api.openai.com/v1/models"}, http.StatusForbidden)
}

// TestPolicyLogFollow checks that "sandpit policy log --follow" shows new
// records as they come.
func TestPolicyLogFollow(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := d.Command(ctx, "--format", "json", "policy", "log", "--follow", "--sandbox", sb.Name)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	lines := make(chan string, 100)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			lines <- sc.Text()
		}
	}()
	// wait reads records until one matches m.
	wait := func(m recordMatch, trigger func()) {
		t.Helper()
		deadline := time.After(recordTimeout)
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		trigger()
		for {
			select {
			case l, ok := <-lines:
				if !ok {
					t.Fatalf("policy log --follow ended; stderr:\n%s", stderr.String())
				}
				var rec api.NetworkRecord
				if err := json.Unmarshal([]byte(l), &rec); err != nil {
					t.Fatalf("policy log --follow wrote a line that is not a JSON record: %v\n%s", err, l)
				}
				if rec.Sandbox != sb.Name {
					t.Errorf("policy log --follow --sandbox %s showed a record of %s", sb.Name, rec.Sandbox)
				}
				if m.match(rec) {
					return
				}
			case <-tick.C:
				// The command can start to listen after the first
				// request, so the request goes again.
				trigger()
			case <-deadline:
				t.Fatalf("policy log --follow showed no record with %s in %v; stderr:\n%s", m, recordTimeout, stderr.String())
			}
		}
	}
	host := "follow-" + strings.TrimPrefix(UniqueName("x"), "x-") + ".example.com"
	wait(recordMatch{Host: host, Decision: "deny", RuleID: "preset:default-deny", PathType: "forward"}, func() {
		d.Get(t, sb.Name, fetch{URL: "https://" + host + "/"})
	})
	rule := d.addRule(t, "allow", "network", "www.example.com", "--sandbox", sb.Name)
	wait(recordMatch{Host: "www.example.com", Decision: "allow", RuleID: rule.Id, PathType: "dns"}, func() {
		d.nslookup(t, sb.Name, "www.example.com")
	})
}
