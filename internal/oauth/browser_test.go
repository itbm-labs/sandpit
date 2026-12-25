package oauth

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/policy"
)

func TestParseBrowserURL(t *testing.T) {
	long := "https://example.com/" + strings.Repeat("a", MaxBrowserURL-len("https://example.com/"))
	ok := []struct{ in, want string }{
		{"https://claude.com/cai/oauth/authorize?x=1", "https://claude.com/cai/oauth/authorize?x=1"},
		{"HTTPS://Claude.COM/Path", "https://claude.com/Path"},
		{"https://claude.com", "https://claude.com/"},
		{"https://claude.com:443/x", "https://claude.com/x"},
		{"https://claude.com./x", "https://claude.com/x"},
		{"https://example.com/a/../b/./c", "https://example.com/b/c"},
		{"https://example.com/a/%2e%2E/b", "https://example.com/b"},
		{"https://example.com/a/.%2e/b/%2E", "https://example.com/b/"},
		{"https://example.com/../..", "https://example.com/"},
		{"https://example.com/a%2Fb", "https://example.com/a%2Fb"},
		{"https://example.com/a b", "https://example.com/a%20b"},
		{"https://example.com/a\\b", "https://example.com/a%5Cb"},
		{"https://example.com/ü", "https://example.com/%C3%BC"},
		{"https://example.com/?q=a b&r=\"<>\"|^`{}[]", "https://example.com/?q=a%20b&r=%22%3C%3E%22%7C%5E%60%7B%7D%5B%5D"},
		{"https://example.com/?q=%41%2f&r=ü", "https://example.com/?q=%41%2f&r=%C3%BC"},
		{"https://example.com/?b=2&a=1&b=3", "https://example.com/?b=2&a=1&b=3"},
		{"https://example.com/p?", "https://example.com/p"},
		{"https://example.com/?a=$(id);b='x'", "https://example.com/?a=$(id);b='x'"},
		{"https://xn--bcher-kva.example/", "https://xn--bcher-kva.example/"},
		{"https://192.168.1.10/x", "https://192.168.1.10/x"},
		{"https://[::1]/", "https://[::1]/"},
		{"https://[0:0::1]:443/", "https://[::1]/"},
		{"https://[2001:DB8::1]/", "https://[2001:db8::1]/"},
		{"https://1.example.com/", "https://1.example.com/"},
		{"https://a-b.c0m/", "https://a-b.c0m/"},
		{long, long},
	}
	for _, tt := range ok {
		u, err := ParseBrowserURL(tt.in)
		if err != nil {
			t.Errorf("ParseBrowserURL(%.60q): %v", tt.in, err)
			continue
		}
		if got := u.String(); got != tt.want {
			t.Errorf("ParseBrowserURL(%.60q) = %.80q, want %.80q", tt.in, got, tt.want)
		}
		again, err := ParseBrowserURL(u.String())
		if err != nil || again.String() != u.String() {
			t.Errorf("ParseBrowserURL of the canonical form of %.60q: %v, %v", tt.in, again, err)
		}
	}

	bad := []struct{ in, reason string }{
		{"", "empty"},
		{"http://claude.com/", "https://"},
		{"ftp://claude.com/", "https://"},
		{"javascript:alert(1)", "https://"},
		{"https:claude.com/x", "https://"},
		{"https:/claude.com/x", "https://"},
		{`https:\\claude.com/x`, "https://"},
		{" https://claude.com/", "https://"},
		{"https://claude.com:8443/", "port"},
		{"https://claude.com:0443/", "port"},
		{"https://claude.com:/", "port"},
		{"https://claude.com:443:443/", "parse"},
		{"https://user@claude.com/", "user information"},
		{"https://user:pw@claude.com/", "user information"},
		{`https://claude.com\@evil.com/`, "parse"},
		{"https://claude.com@evil.com/", "user information"},
		{`https://evil.com\.claude.com/`, "parse"},
		{"https://claude.com/#x", "fragment"},
		{"https://claude.com/#", "fragment"},
		{"https://claude.com/?q=1#x", "fragment"},
		{"https://bücher.example/", "ASCII"},
		{"https://claude．com/", "ASCII"},
		{"https://%63laude.com/", "percent"},
		{"https://claude.com%2F@evil.com/", "user information"},
		{"https://[::1%25eth0]/", "percent"},
		{"https://2130706433/", "host"},
		{"https://127.1/", "host"},
		{"https://0x7f.0.0.1/", "host"},
		{"https://0177.0.0.1/", "host"},
		{"https://1.2.3.4.5/", "host"},
		{"https://example.0x/", "host"},
		{"https://example.0x1F/", "host"},
		{"https://exa_mple.com/", "host"},
		{"https://-a.com/", "host"},
		{"https://a-.com/", "host"},
		{"https://a..com/", "host"},
		{"https://./", "host"},
		{"https://" + strings.Repeat("a", 64) + ".com/", "host"},
		{"https://" + strings.Repeat("a.", 127) + "com/", "host"},
		{"https:///path", "no host"},
		{"https://[::1/", "parse"},
		{"https://[1.2.3.4]/", "parse"},
		{"https://exa mple.com/", "parse"},
		{"https://example.com/\x00", "control"},
		{"https://example.com/\u202e", "control"},
		{"https://example.com/ ", "control"},
		{"https://example.com/\x7f", "control"},
		{"https://example.com/?q=%zz", "percent escape"},
		{"https://example.com/?q=%4", "percent escape"},
		{"https://example.com/%zz", "parse"},
		{"https://example.com/\xff", "UTF-8"},
		{long + "b", "longer"},
		{"https://example.com/?" + strings.Repeat(" ", MaxBrowserURL/2), "canonical"},
	}
	for _, tt := range bad {
		u, err := ParseBrowserURL(tt.in)
		if err == nil {
			t.Errorf("ParseBrowserURL(%.60q) = %v, want an error", tt.in, u)
			continue
		}
		if !errors.Is(err, ErrBrowserURL) {
			t.Errorf("ParseBrowserURL(%.60q): %v is not ErrBrowserURL", tt.in, err)
		}
		if !strings.Contains(err.Error(), tt.reason) {
			t.Errorf("ParseBrowserURL(%.60q): %q, want a reason with %q", tt.in, err, tt.reason)
		}
		if strings.Contains(err.Error(), "claude.com") || strings.Contains(err.Error(), "evil") {
			t.Errorf("the error %q quotes the URL", err)
		}
	}
}

// testChallenge is a valid S256 code challenge.
var testChallenge = PKCEChallenge("verifier-verifier-verifier-verifier-verifier-0123")

func mustProvider(t testing.TB, name string) Provider {
	t.Helper()
	p, ok := LookupProvider(name)
	if !ok {
		t.Fatalf("no provider %s", name)
	}
	return p
}

// loginURL returns the authorize URL of a login with the redirect URI, as
// the agent makes it.
func loginURL(t testing.TB, p Provider, redirect string) string {
	t.Helper()
	s, err := p.AuthorizeURL(redirect, "state-value-0123456789", testChallenge)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// withQuery returns the URL with the query changed by edit.
func withQuery(t testing.TB, raw string, edit func(q url.Values)) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	edit(q)
	u.RawQuery = q.Encode()
	return u.String()
}

func TestMatchAuthorize(t *testing.T) {
	anthropic := mustProvider(t, ProviderAnthropic)
	openai := mustProvider(t, ProviderOpenAI)
	claude := loginURL(t, anthropic, "http://localhost:45678/callback")
	codex := loginURL(t, openai, "http://127.0.0.1:1455/auth/callback")

	type want struct {
		ok     bool
		host   string
		port   uint16
		manual bool
		v6     bool
		// unknown are the scopes that the provider does not list.
		unknown []string
	}
	tests := []struct {
		name string
		p    Provider
		raw  string
		want want
	}{
		{"claude login", anthropic, claude, want{ok: true, host: "localhost", port: 45678, v6: true}},
		{"codex login", openai, codex, want{ok: true, host: "127.0.0.1", port: 1455}},
		{"codex v6", openai, loginURL(t, openai, "http://[::1]:1457/auth/callback"), want{ok: true, host: "[::1]", port: 1457, v6: true}},
		{"claude console", anthropic, strings.Replace(claude, "https://claude.com/cai/", "https://platform.claude.com/", 1), want{ok: true, host: "localhost", port: 45678, v6: true}},
		{"claude manual", anthropic, loginURL(t, anthropic, anthropic.ManualRedirectURL), want{ok: true, manual: true}},
		{"optional parameters", anthropic, withQuery(t, claude, func(q url.Values) {
			q.Set("orgUUID", "1234")
			q.Set("login_hint", "me@example.com")
		}), want{ok: true, host: "localhost", port: 45678, v6: true}},
		{"scope subset", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("scope", "org:create_api_key user:profile") }), want{ok: true, host: "localhost", port: 45678, v6: true}},
		{"lowest port", anthropic, loginURL(t, anthropic, "http://localhost:1024/callback"), want{ok: true, host: "localhost", port: 1024, v6: true}},
		{"highest port", anthropic, loginURL(t, anthropic, "http://127.0.0.1:65535/callback"), want{ok: true, host: "127.0.0.1", port: 65535}},

		{"wrong provider", openai, claude, want{}},
		{"foreign client ID", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("client_id", "someone-else") }), want{}},
		{"extra parameter", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("prompt", "none") }), want{}},
		{"parameter of another provider", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("originator", "codex_cli_rs") }), want{}},
		{"duplicate parameter", anthropic, claude + "&state=other", want{}},
		{"missing state", anthropic, withQuery(t, claude, func(q url.Values) { q.Del("state") }), want{}},
		{"missing challenge", anthropic, withQuery(t, claude, func(q url.Values) { q.Del("code_challenge") }), want{}},
		{"token response", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("response_type", "token") }), want{}},
		{"plain challenge", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("code_challenge_method", "plain") }), want{}},
		{"short challenge", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("code_challenge", "abc") }), want{}},
		{"challenge alphabet", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("code_challenge", strings.Repeat("+", 43)) }), want{}},
		{"state with space", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("state", "a b") }), want{}},
		{"long state", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("state", strings.Repeat("s", maxBrowserState+1)) }), want{}},
		{"control in value", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("login_hint", "a\x00b") }), want{}},
		{"unknown scope", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("scope", "user:profile admin:all new:scope admin:all") }),
			want{ok: true, host: "localhost", port: 45678, v6: true, unknown: []string{"admin:all", "new:scope"}}},
		{"unknown scope of codex", openai, withQuery(t, codex, func(q url.Values) { q.Set("scope", "openid api.new") }),
			want{ok: true, host: "127.0.0.1", port: 1455, unknown: []string{"api.new"}}},
		{"claude 2.1.332", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("scope", q.Get("scope")+" org:desktop_config") }),
			want{ok: true, host: "localhost", port: 45678, v6: true}},
		{"unknown scope and foreign client ID", anthropic, withQuery(t, claude, func(q url.Values) {
			q.Set("scope", "admin:all")
			q.Set("client_id", "someone-else")
		}), want{}},
		{"unknown scope and remote redirect", anthropic, withQuery(t, claude, func(q url.Values) {
			q.Set("scope", "admin:all")
			q.Set("redirect_uri", "http://evil.com:4567/callback")
		}), want{}},
		{"most scopes", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("scope", strings.Repeat("user:profile ", maxScopes)) }),
			want{ok: true, host: "localhost", port: 45678, v6: true}},
		{"too many scopes", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("scope", strings.Repeat("user:profile ", maxScopes+1)) }), want{}},
		{"long scope", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("scope", strings.Repeat("s", maxScopeLen+1)) }), want{}},
		{"scope with a letter that is not ASCII", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("scope", "user:pröfile") }), want{}},
		{"empty scope", anthropic, withQuery(t, claude, func(q url.Values) { q.Set("scope", " ") }), want{}},
		{"other host", anthropic, strings.Replace(claude, "https://claude.com/", "https://claude.evil.com/", 1), want{}},
		{"other path", anthropic, strings.Replace(claude, "/oauth/authorize?", "/oauth/authorize/?", 1), want{}},
		{"encoded path", anthropic, strings.Replace(claude, "/oauth/authorize?", "/oauth/%61uthorize?", 1), want{}},
		{"http scheme", anthropic, strings.Replace(claude, "https://", "http://", 1), want{}},
		{"other port", anthropic, strings.Replace(claude, "claude.com/", "claude.com:8443/", 1), want{}},
		{"fragment", anthropic, claude + "#x", want{}},
		{"remote redirect", anthropic, loginURL(t, anthropic, "http://evil.com:4567/callback"), want{}},
		{"https redirect", anthropic, loginURL(t, anthropic, "https://localhost:4567/callback"), want{}},
		{"low port", anthropic, loginURL(t, anthropic, "http://localhost:80/callback"), want{}},
		{"port zero", anthropic, loginURL(t, anthropic, "http://localhost:0/callback"), want{}},
		{"big port", anthropic, loginURL(t, anthropic, "http://localhost:65536/callback"), want{}},
		{"leading zero port", anthropic, loginURL(t, anthropic, "http://localhost:04567/callback"), want{}},
		{"no port", anthropic, loginURL(t, anthropic, "http://localhost/callback"), want{}},
		{"other redirect path", anthropic, loginURL(t, anthropic, "http://localhost:4567/other"), want{}},
		{"redirect query", anthropic, loginURL(t, anthropic, "http://localhost:4567/callback?x=1"), want{}},
		{"redirect user", anthropic, loginURL(t, anthropic, "http://u@localhost:4567/callback"), want{}},
		{"redirect upper case", anthropic, loginURL(t, anthropic, "http://LOCALHOST:4567/callback"), want{}},
		{"redirect other loopback", anthropic, loginURL(t, anthropic, "http://127.0.0.2:4567/callback"), want{}},
		{"manual of another provider", openai, loginURL(t, openai, anthropic.ManualRedirectURL), want{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, err := ParseBrowserURL(tt.raw)
			if err != nil {
				if tt.want.ok {
					t.Fatalf("ParseBrowserURL: %v", err)
				}
				return
			}
			a, ok := tt.p.MatchAuthorize(u)
			if ok != tt.want.ok {
				t.Fatalf("MatchAuthorize = %v, want %v", ok, tt.want.ok)
			}
			if !ok {
				if a.Provider != "" || a.RedirectURI != "" {
					t.Errorf("a refused URL gives %+v", a)
				}
				return
			}
			if a.Provider != tt.p.Name || a.ClientID != tt.p.ClientID || a.Manual != tt.want.manual ||
				a.RedirectHost != tt.want.host || a.RedirectPort != tt.want.port || a.RedirectV6() != tt.want.v6 {
				t.Errorf("MatchAuthorize = %+v, want %+v", a, tt.want)
			}
			if !tt.want.manual && !slices.Contains(tt.p.RedirectPaths, a.RedirectPath) {
				t.Errorf("redirect path %q", a.RedirectPath)
			}
			if len(a.Scopes) == 0 {
				t.Error("no scopes")
			}
			if !slices.Equal(a.UnknownScopes, tt.want.unknown) {
				t.Errorf("unknown scopes %q, want %q", a.UnknownScopes, tt.want.unknown)
			}
		})
	}
	if _, ok := anthropic.MatchAuthorize(nil); ok {
		t.Error("MatchAuthorize(nil) is true")
	}
}

// fakePolicy is a network policy that gives one decision and records the
// requests.
type fakePolicy struct {
	mu   sync.Mutex
	d    policy.Decision
	reqs []policy.Request
}

func (f *fakePolicy) Decide(_ context.Context, req policy.Request) policy.Decision {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	return f.d
}

func (f *fakePolicy) requests() []policy.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reqs)
}

var (
	allowAll = policy.Decision{Action: policy.Allow, RuleID: "r-allow"}
	askAll   = policy.Decision{Action: policy.Ask, RuleID: policy.RulePresetDefault}
	denyAll  = policy.Decision{Action: policy.Deny, RuleID: "r-deny", Reason: "Rule r-deny denies claude.com:443 GET /cai/oauth/authorize."}
)

func TestDecide(t *testing.T) {
	anthropic := mustProvider(t, ProviderAnthropic)
	login := loginURL(t, anthropic, "http://localhost:45678/callback")
	other := "https://github.com/login/device?code=1"

	tests := []struct {
		name      string
		url       string
		services  []string
		policy    policy.Decision
		approvals bool
		grant     string
		action    BrowserAction
		login     bool
		granted   bool
		reason    string
	}{
		{"login opens", login, []string{"github", "anthropic"}, allowAll, false, "", BrowserActionOpen, true, false, "login URL of the provider anthropic"},
		{"login opens with approvals", login, []string{"anthropic"}, allowAll, true, "", BrowserActionOpen, true, false, "login URL"},
		{"login of an unbound service", login, []string{"openai"}, allowAll, true, "", BrowserActionAsk, false, false, "not a login URL"},
		{"login with no services", login, nil, allowAll, false, "", BrowserActionDeny, false, false, "approvals are off"},
		{"policy denies login", login, []string{"anthropic"}, denyAll, true, "", BrowserActionDeny, false, false, "Rule r-deny denies"},
		{"policy asks for login", login, []string{"anthropic"}, askAll, true, "", BrowserActionAsk, true, false, "No network rule allows"},
		{"policy asks, approvals off", login, []string{"anthropic"}, askAll, false, "", BrowserActionDeny, true, false, "approvals are off"},
		{"other URL asks", other, []string{"anthropic"}, allowAll, true, "", BrowserActionAsk, false, false, "not a login URL"},
		{"other URL, approvals off", other, []string{"anthropic"}, allowAll, false, "", BrowserActionDeny, false, false, "approvals are off"},
		{"granted host opens", other, nil, allowAll, false, "github.com", BrowserActionOpen, false, true, "earlier answer"},
		{"granted host, policy asks", other, nil, askAll, true, "GitHub.com", BrowserActionOpen, false, true, "earlier answer"},
		{"grant of another host", other, nil, allowAll, true, "gitlab.com", BrowserActionAsk, false, false, "not a login URL"},
		{"policy deny beats a grant", other, nil, denyAll, true, "github.com", BrowserActionDeny, false, false, "does not allow"},
		{"unknown action denies", other, nil, policy.Decision{Action: "maybe"}, true, "", BrowserActionDeny, false, false, "does not allow"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fp := &fakePolicy{d: tt.policy}
			grants := &BrowserGrants{}
			if tt.grant != "" {
				grants.Grant("box", tt.grant)
			}
			d := Decide(context.Background(), BrowserInput{
				Request:   BrowserRequest{Sandbox: "box", Services: tt.services, URL: tt.url},
				Policy:    fp,
				Approvals: tt.approvals,
				Limiter:   NewBrowserLimiter(),
				Grants:    grants,
			})
			if d.Action != tt.action || d.Login != tt.login || d.Granted != tt.granted {
				t.Fatalf("Decide = %s login=%v granted=%v (%s), want %s login=%v granted=%v", d.Action, d.Login, d.Granted, d.Reason, tt.action, tt.login, tt.granted)
			}
			if !strings.Contains(d.Reason, tt.reason) {
				t.Errorf("reason %q, want %q", d.Reason, tt.reason)
			}
			if strings.Contains(d.Reason, "state-value") || strings.Contains(d.Reason, "client_id") || strings.Contains(d.Reason, "code=1") {
				t.Errorf("the reason %q has the query", d.Reason)
			}
			if d.URL == nil || d.RuleID != tt.policy.RuleID {
				t.Errorf("URL %v, rule %q", d.URL, d.RuleID)
			}
			reqs := fp.requests()
			if len(reqs) != 1 {
				t.Fatalf("%d policy requests, want 1", len(reqs))
			}
			want := policy.Request{Sandbox: "box", Host: d.URL.Hostname(), Port: 443, Method: "GET", Path: d.URL.EscapedPath(), Phase: policy.PhaseHTTP}
			if reqs[0] != want {
				t.Errorf("policy request %+v, want %+v", reqs[0], want)
			}
			if d.Host != d.URL.Host || d.Path != d.URL.EscapedPath() {
				t.Errorf("host %q path %q", d.Host, d.Path)
			}
			if d.Login && (d.Authorize.Provider != ProviderAnthropic || d.Authorize.RedirectPort != 45678) {
				t.Errorf("authorize %+v", d.Authorize)
			}
		})
	}
}

// TestDecideOnlyInjected checks a login URL while credentials.only_injected
// is on: the login cannot end, so the browser does not open.
func TestDecideOnlyInjected(t *testing.T) {
	login := loginURL(t, mustProvider(t, ProviderAnthropic), "http://localhost:45678/callback")
	in := BrowserInput{
		Request:   BrowserRequest{Sandbox: "box", Services: []string{"anthropic"}, URL: login},
		Policy:    &fakePolicy{d: allowAll},
		Approvals: true,
		Keys:      config.Credentials{OnlyInjected: true},
	}
	if d := Decide(context.Background(), in); d.Action != BrowserActionDeny || !strings.Contains(d.Reason, "sandpit secret login anthropic") {
		t.Errorf("Decide = %s (%s)", d.Action, d.Reason)
	}
	in.Request.URL = "https://example.com/docs"
	if d := Decide(context.Background(), in); d.Action != BrowserActionAsk {
		t.Errorf("another URL: %s (%s)", d.Action, d.Reason)
	}
	in.Request.URL, in.Keys.OwnKeyHosts = login, []string{"platform.claude.com"}
	if d := Decide(context.Background(), in); d.Action != BrowserActionOpen {
		t.Errorf("with own_key_hosts: %s (%s)", d.Action, d.Reason)
	}
}

// Service names the service of a login page, also when Sandpit does not
// open the URL.
func TestDecideService(t *testing.T) {
	anthropic := mustProvider(t, ProviderAnthropic)
	login := loginURL(t, anthropic, "http://localhost:45678/callback")
	param := login + "&new=1"
	tests := []struct {
		name      string
		url       string
		services  []string
		policy    policy.Decision
		approvals bool
		action    BrowserAction
		service   string
		reason    string
	}{
		{"login", login, []string{"github", "anthropic"}, allowAll, false, BrowserActionOpen, "anthropic", "login URL of the provider"},
		{"policy denies", login, []string{"anthropic"}, denyAll, false, BrowserActionDeny, "anthropic", "Rule r-deny denies"},
		{"new parameter asks", param, []string{"anthropic"}, allowAll, true, BrowserActionAsk, "anthropic", "a part that Sandpit does not know. The user must approve"},
		{"new parameter, approvals off", param, []string{"anthropic"}, allowAll, false, BrowserActionDeny, "anthropic", "a part that Sandpit does not know, and approvals are off"},
		{"new parameter, policy asks", param, []string{"anthropic"}, askAll, true, BrowserActionAsk, "anthropic", "No network rule allows"},
		{"unbound service", login, []string{"openai"}, allowAll, true, BrowserActionAsk, "", "not a login URL"},
		{"another path of the host", "https://claude.com/pricing", []string{"anthropic"}, allowAll, true, BrowserActionAsk, "", "not a login URL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(context.Background(), BrowserInput{
				Request:   BrowserRequest{Sandbox: "box", Services: tt.services, URL: tt.url},
				Policy:    &fakePolicy{d: tt.policy},
				Approvals: tt.approvals,
			})
			if d.Action != tt.action || d.Service != tt.service || !strings.Contains(d.Reason, tt.reason) {
				t.Errorf("Decide = %s service=%q (%s), want %s service=%q (%s)", d.Action, d.Service, d.Reason, tt.action, tt.service, tt.reason)
			}
		})
	}
}

// Decide refuses a bad URL, a host of the sandbox network and a missing
// policy before the policy, and gives the cleaned host and path.
func TestDecideRefusesEarly(t *testing.T) {
	tests := []struct {
		name, url, host, path, reason string
	}{
		{"http", "http://claude.com/x?state=s3cr3t", "claude.com", "/x", "must start with https://"},
		{"user info", "https://me:pw@claude.com/", "claude.com", "/", "user information"},
		{"port", "https://claude.com:8443/a", "claude.com:8443", "/a", "port"},
		{"control", "https://claude.com/\x1b[2J", "", "", "control character"},
		{"internal host", "https://host.sandpit.internal/x", "host.sandpit.internal", "/x", "works only in the sandbox"},
		{"alias of the internal host", "https://host.docker.internal/x", "host.docker.internal", "/x", "works only in the sandbox"},
		{"gateway", "https://GATEWAY.sandpit.internal./x", "gateway.sandpit.internal", "/x", "works only in the sandbox"},
		{"internal suffix", "https://sandpit.internal/", "sandpit.internal", "/", "works only in the sandbox"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fp := &fakePolicy{d: allowAll}
			d := Decide(context.Background(), BrowserInput{
				Request:   BrowserRequest{Sandbox: "box", Services: []string{"anthropic"}, URL: tt.url},
				Policy:    fp,
				Approvals: true,
			})
			if d.Action != BrowserActionDeny || !strings.Contains(d.Reason, tt.reason) {
				t.Fatalf("Decide = %s %q, want deny with %q", d.Action, d.Reason, tt.reason)
			}
			if d.Host != tt.host || d.Path != tt.path {
				t.Errorf("host %q path %q, want %q %q", d.Host, d.Path, tt.host, tt.path)
			}
			if strings.Contains(d.Reason, "s3cr3t") || strings.Contains(d.Reason, "pw") {
				t.Errorf("the reason %q has a part of the URL", d.Reason)
			}
			if n := len(fp.requests()); n != 0 {
				t.Errorf("%d policy requests, want none", n)
			}
		})
	}
	d := Decide(context.Background(), BrowserInput{Request: BrowserRequest{Sandbox: "box", URL: "https://example.com/"}, Approvals: true})
	if d.Action != BrowserActionDeny || d.Reason != reasonNoPolicy {
		t.Errorf("with no policy: %s %q", d.Action, d.Reason)
	}
}

// The rate limit counts each URL that parses, before the policy.
func TestDecideRateLimit(t *testing.T) {
	fp := &fakePolicy{d: allowAll}
	lim := NewBrowserLimiter()
	now := time.Unix(1_000_000, 0)
	lim.now = func() time.Time { return now }
	in := func(sandbox, raw string) BrowserInput {
		return BrowserInput{Request: BrowserRequest{Sandbox: sandbox, URL: raw}, Policy: fp, Approvals: true, Limiter: lim}
	}
	for i := range 3 {
		if d := Decide(context.Background(), in("box", "http://bad/")); d.Action != BrowserActionDeny || strings.Contains(d.Reason, "too many") {
			t.Fatalf("bad URL %d: %s %q", i, d.Action, d.Reason)
		}
	}
	for i := range BrowserRateLimit {
		if d := Decide(context.Background(), in("box", "https://example.com/")); d.Action != BrowserActionAsk {
			t.Fatalf("URL %d: %s %q", i, d.Action, d.Reason)
		}
	}
	d := Decide(context.Background(), in("box", "https://example.com/"))
	if d.Action != BrowserActionDeny || d.Reason != reasonRateLimit {
		t.Fatalf("URL over the limit: %s %q", d.Action, d.Reason)
	}
	if n := len(fp.requests()); n != BrowserRateLimit {
		t.Errorf("%d policy requests, want %d", n, BrowserRateLimit)
	}
	if d := Decide(context.Background(), in("other", "https://example.com/")); d.Action != BrowserActionAsk {
		t.Errorf("another sandbox: %s %q", d.Action, d.Reason)
	}
	now = now.Add(BrowserRateWindow)
	if d := Decide(context.Background(), in("box", "https://example.com/")); d.Action != BrowserActionAsk {
		t.Errorf("after the window: %s %q", d.Action, d.Reason)
	}
}

func TestBrowserLimiter(t *testing.T) {
	lim := NewBrowserLimiter()
	now := time.Unix(5_000, 0)
	lim.now = func() time.Time { return now }
	for i := range BrowserRateLimit {
		if !lim.Allow("a") {
			t.Fatalf("URL %d refused", i)
		}
		now = now.Add(time.Second)
	}
	if lim.Allow("a") {
		t.Fatal("URL over the limit allowed")
	}
	// The first URL leaves the window 1 minute after it came.
	now = time.Unix(5_000, 0).Add(BrowserRateWindow)
	if !lim.Allow("a") {
		t.Fatal("URL after the window refused")
	}
	if lim.Allow("a") {
		t.Fatal("second URL after the window allowed")
	}
	lim.Forget("a")
	if !lim.Allow("a") {
		t.Fatal("URL after Forget refused")
	}
	// Many sandboxes: old entries go.
	for i := range maxLimiterSandboxes + 10 {
		lim.Allow("s" + string(rune('a'+i%26)) + strings.Repeat("x", i/26))
	}
	now = now.Add(2 * BrowserRateWindow)
	lim.Allow("last")
	lim.mu.Lock()
	n := len(lim.hits)
	lim.mu.Unlock()
	if n > 2 {
		t.Errorf("%d sandboxes kept, want at most 2", n)
	}
}

func TestBrowserGrants(t *testing.T) {
	var g BrowserGrants
	if g.Has("box", "example.com") {
		t.Fatal("empty grants have a host")
	}
	if g.Grant("", "example.com") || g.Grant("box", "") {
		t.Fatal("Grant with no sandbox or host")
	}
	if !g.Grant("box", "Example.COM.") || !g.Has("box", "example.com") || !g.Has("box", "EXAMPLE.com") {
		t.Fatal("Grant is not case-insensitive")
	}
	if g.Has("other", "example.com") {
		t.Fatal("a grant of one sandbox works for another")
	}
	for i := 1; i < MaxBrowserGrants; i++ {
		if !g.Grant("box", "h"+strings.Repeat("x", i)+".example") {
			t.Fatalf("grant %d refused", i)
		}
	}
	if g.Grant("box", "one-more.example") {
		t.Fatal("grant over the limit allowed")
	}
	if !g.Grant("box", "example.com") {
		t.Fatal("a host that has a grant is refused at the limit")
	}
	g.Forget("box")
	if g.Has("box", "example.com") {
		t.Fatal("Forget kept the grant")
	}
	if !g.Grant("box", "one-more.example") {
		t.Fatal("grant after Forget refused")
	}
}

// writePolicy starts a real policy engine with the file.
func writePolicy(t *testing.T, text string, approvals bool) *policy.Engine {
	t.Helper()
	path := filepath.Join(t.TempDir(), "policy.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := policy.NewEngine(policy.Options{Path: path, Approvals: func() bool { return approvals }})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// The policy check is an HTTP check: an HTTP deny rule on the path denies
// the URL, also a login URL, and also in a percent-encoded form.
func TestDecideRealPolicy(t *testing.T) {
	anthropic := mustProvider(t, ProviderAnthropic)
	e := writePolicy(t, `default: deny-all
rules:
  - allow: network
    hosts: ["example.com", "claude.com", "platform.claude.com"]
  - deny: http
    hosts: ["example.com"]
    paths: ["/secret/**"]
    id: no-secret
  - deny: http
    hosts: ["platform.claude.com"]
    paths: ["/oauth/**"]
    id: no-console
  - deny: network
    hosts: ["blocked.example.com"]
    id: blocked
`, true)
	login := loginURL(t, anthropic, "http://localhost:45678/callback")
	console := strings.Replace(login, "https://claude.com/cai/", "https://platform.claude.com/", 1)
	tests := []struct {
		name   string
		url    string
		action BrowserAction
		rule   string
		login  bool
	}{
		{"login", login, BrowserActionOpen, "", true},
		{"login on a denied path", console, BrowserActionDeny, "no-console", false},
		{"denied path", "https://example.com/secret/key", BrowserActionDeny, "no-secret", false},
		{"denied path, encoded", "https://example.com/%73ecret/key", BrowserActionDeny, "no-secret", false},
		{"denied path, dot segments", "https://example.com/public/../secret/key", BrowserActionDeny, "no-secret", false},
		{"denied path, encoded dots", "https://example.com/public/%2e%2e/secret/key", BrowserActionDeny, "no-secret", false},
		{"other path asks", "https://example.com/public", BrowserActionAsk, "", false},
		{"denied host", "https://blocked.example.com/", BrowserActionDeny, "blocked", false},
		{"no rule asks", "https://unknown.example.org/", BrowserActionAsk, policy.RulePresetDefault, false},
		{"loopback name", "https://localhost/", BrowserActionDeny, policy.RulePrivateAddress, false},
		{"loopback address", "https://127.0.0.1/", BrowserActionDeny, policy.RulePrivateAddress, false},
		{"private address", "https://10.1.2.3/", BrowserActionDeny, policy.RulePrivateAddress, false},
		{"metadata address", "https://169.254.169.254/latest", BrowserActionDeny, policy.RulePrivateAddress, false},
		{"v6 loopback", "https://[::1]/", BrowserActionDeny, policy.RulePrivateAddress, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(context.Background(), BrowserInput{
				Request:   BrowserRequest{Sandbox: "box", Services: []string{"anthropic"}, URL: tt.url},
				Policy:    e,
				Approvals: true,
				Limiter:   NewBrowserLimiter(),
			})
			if d.Action != tt.action || d.Login != tt.login {
				t.Fatalf("Decide = %s login=%v (%s, rule %s), want %s login=%v", d.Action, d.Login, d.Reason, d.RuleID, tt.action, tt.login)
			}
			if tt.rule != "" && d.RuleID != tt.rule {
				t.Errorf("rule %q, want %q", d.RuleID, tt.rule)
			}
		})
	}
}

func TestBrowserDecisionEvent(t *testing.T) {
	anthropic := mustProvider(t, ProviderAnthropic)
	login := loginURL(t, anthropic, "http://localhost:45678/callback")
	fp := &fakePolicy{d: allowAll}
	d := Decide(context.Background(), BrowserInput{
		Request: BrowserRequest{Sandbox: "box", Services: []string{"anthropic"}, URL: login},
		Policy:  fp,
	})
	if !d.Login {
		t.Fatalf("not a login URL: %s", d.Reason)
	}
	for _, outcome := range []string{events.OAuthBrowserOpened, events.OAuthBrowserDenied, events.OAuthBrowserAsked, events.OAuthBrowserNotOpened} {
		ev := d.Event("box", outcome)
		if ev.Sandbox != "box" || ev.Decision != outcome || ev.Host != "claude.com" || ev.Path != "/cai/oauth/authorize" || !ev.Login || ev.RedirectPort != 45678 || ev.Reason != d.Reason {
			t.Errorf("%s: event %+v", outcome, ev)
		}
		wantURL := ""
		if outcome == events.OAuthBrowserNotOpened {
			wantURL = d.URL.String()
		}
		if ev.URL != wantURL {
			t.Errorf("%s: URL %q, want %q", outcome, ev.URL, wantURL)
		}
	}

	// Another URL never has the URL in the event.
	d = Decide(context.Background(), BrowserInput{
		Request:   BrowserRequest{Sandbox: "box", URL: "https://example.com/x?token=abc"},
		Policy:    fp,
		Approvals: true,
	})
	if ev := d.Event("box", events.OAuthBrowserNotOpened); ev.URL != "" || ev.Login || ev.RedirectPort != 0 {
		t.Errorf("event %+v", ev)
	}

	// A manual login URL has no redirect port.
	d = Decide(context.Background(), BrowserInput{
		Request: BrowserRequest{Sandbox: "box", Services: []string{"anthropic"}, URL: loginURL(t, anthropic, anthropic.ManualRedirectURL)},
		Policy:  fp,
	})
	if ev := d.Event("box", events.OAuthBrowserOpened); !ev.Login || ev.RedirectPort != 0 {
		t.Errorf("manual event %+v", ev)
	}
}

// The log values never have the query of the URL.
func TestBrowserLogValues(t *testing.T) {
	anthropic := mustProvider(t, ProviderAnthropic)
	login := loginURL(t, anthropic, "http://localhost:45678/callback")
	d := Decide(context.Background(), BrowserInput{
		Request: BrowserRequest{Sandbox: "box", Services: []string{"anthropic"}, URL: login},
		Policy:  &fakePolicy{d: allowAll},
	})
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	log.Info("decision", "d", d, "a", d.Authorize, "r", BrowserRequest{Sandbox: "box", URL: login})
	out := buf.String()
	for _, bad := range []string{"state-value", testChallenge, "client_id", anthropic.ClientID} {
		if strings.Contains(out, bad) {
			t.Errorf("the log has %q: %s", bad, out)
		}
	}
	if !strings.Contains(out, "claude.com") || !strings.Contains(out, "45678") {
		t.Errorf("the log has no host or port: %s", out)
	}
}

// Decide with fake providers, as a test with fake servers uses them.
func TestDecideFakeProviders(t *testing.T) {
	p := mustProvider(t, ProviderOpenAI)
	p.AuthorizeURLs = []string{"https://auth.fake.test/oauth/authorize"}
	raw := loginURL(t, p, "http://localhost:3000/auth/callback")
	in := BrowserInput{
		Request:   BrowserRequest{Sandbox: "box", Services: []string{"openai"}, URL: raw},
		Providers: ProviderList{p},
		Policy:    &fakePolicy{d: allowAll},
	}
	if d := Decide(context.Background(), in); d.Action != BrowserActionOpen || !d.Login {
		t.Fatalf("Decide = %s %q", d.Action, d.Reason)
	}
	// The built-in provider does not know the fake URL.
	in.Providers = nil
	in.Approvals = true
	if d := Decide(context.Background(), in); d.Action != BrowserActionAsk || d.Login {
		t.Fatalf("Decide with the built-in providers = %s %q", d.Action, d.Reason)
	}
}

func FuzzParseBrowserURL(f *testing.F) {
	for _, s := range []string{
		"https://claude.com/cai/oauth/authorize?code=true&client_id=x",
		"HTTPS://Example.COM:443/a/../b/%2e%2e/c?q=a b",
		"https://[::1]/",
		"https://127.1/",
		"https://user@host/",
		`https://a.com\@b.com/`,
		"https://a.com/#x",
		"https://xn--bcher-kva.example/",
		"https://bücher.example/",
		"https://a.com/?q=%zz",
		"https://%61.com/",
		"https://a.com:/",
		"https://a.com./p?",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		u, err := ParseBrowserURL(raw)
		if err != nil {
			if !errors.Is(err, ErrBrowserURL) {
				t.Fatalf("error %v is not ErrBrowserURL", err)
			}
			if raw != "" && len(raw) > 12 && strings.Contains(err.Error(), raw) {
				t.Fatalf("the error quotes the URL")
			}
			return
		}
		s := u.String()
		if len(s) > MaxBrowserURL || !strings.HasPrefix(s, "https://") {
			t.Fatalf("canonical form %q", s)
		}
		if u.User != nil || u.Fragment != "" || u.Port() != "" || u.Opaque != "" || strings.ContainsAny(s, "# \\\"<>`{}|^") {
			t.Fatalf("canonical form %q breaks a rule", s)
		}
		for i := 0; i < len(s); i++ {
			if s[i] <= 0x20 || s[i] >= 0x7f {
				t.Fatalf("canonical form %q has byte %#x", s, s[i])
			}
		}
		if u.Host != strings.ToLower(u.Host) || strings.HasSuffix(u.Host, ".") || strings.Contains(u.Host, "%") {
			t.Fatalf("host %q", u.Host)
		}
		for _, seg := range strings.Split(u.EscapedPath(), "/") {
			if dotSegment(seg) != 0 {
				t.Fatalf("path %q has a dot segment", u.EscapedPath())
			}
		}
		again, err := ParseBrowserURL(s)
		if err != nil || again.String() != s {
			t.Fatalf("the canonical form %q does not read back: %v", s, err)
		}
	})
}

func FuzzMatchAuthorize(f *testing.F) {
	anthropic := mustProvider(f, ProviderAnthropic)
	openai := mustProvider(f, ProviderOpenAI)
	f.Add(loginURL(f, anthropic, "http://localhost:45678/callback"))
	f.Add(loginURL(f, anthropic, anthropic.ManualRedirectURL))
	f.Add(loginURL(f, openai, "http://127.0.0.1:1455/auth/callback"))
	f.Add(loginURL(f, openai, "http://[::1]:1457/auth/callback"))
	f.Add(loginURL(f, anthropic, "http://evil.com:4567/callback"))
	f.Add(loginURL(f, anthropic, "http://localhost:4567/callback") + "&prompt=none")
	f.Add(loginURL(f, anthropic, "http://localhost:4567/callback") + "&state=x")
	f.Add(strings.Replace(loginURL(f, anthropic, "http://localhost:4567/callback"), "scope=", "scope=org%3Adesktop_config+new%3Ascope+", 1))
	f.Add("https://claude.com/cai/oauth/authorize?client_id=x")
	providers := []Provider{anthropic, openai}
	f.Fuzz(func(t *testing.T, raw string) {
		u, err := ParseBrowserURL(raw)
		if err != nil {
			return
		}
		for _, p := range providers {
			a, ok := p.MatchAuthorize(u)
			if !ok {
				continue
			}
			q, err := url.ParseQuery(u.RawQuery)
			if err != nil {
				t.Fatalf("%s accepts a query that does not parse", p.Name)
			}
			if !p.IsAuthorizeURL(u.Hostname(), u.EscapedPath()) {
				t.Fatalf("%s accepts another URL", p.Name)
			}
			for k, v := range q {
				if !slices.Contains(p.AuthorizeParams, k) || len(v) != 1 {
					t.Fatalf("%s accepts the parameter %q", p.Name, k)
				}
			}
			if q.Get("client_id") != p.ClientID || a.ClientID != p.ClientID || a.Provider != p.Name {
				t.Fatalf("%s accepts another client ID", p.Name)
			}
			if q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || !validChallenge(q.Get("code_challenge")) {
				t.Fatalf("%s accepts a bad PKCE request", p.Name)
			}
			if a.Manual {
				if a.RedirectURI != p.ManualRedirectURL || a.RedirectPort != 0 {
					t.Fatalf("manual redirect %+v", a)
				}
				continue
			}
			if a.RedirectPort < 1024 || !slices.Contains([]string{"localhost", "127.0.0.1", "[::1]"}, a.RedirectHost) ||
				!slices.Contains(p.RedirectPaths, a.RedirectPath) {
				t.Fatalf("loopback redirect %+v", a)
			}
			r, err := url.Parse(a.RedirectURI)
			if err != nil || r.Scheme != "http" || r.User != nil || r.RawQuery != "" || r.Fragment != "" {
				t.Fatalf("redirect URI %q", a.RedirectURI)
			}
			if len(a.Scopes) == 0 || len(a.Scopes) > maxScopes {
				t.Fatalf("%s accepts %d scopes", p.Name, len(a.Scopes))
			}
			for _, s := range a.Scopes {
				if s == "" || len(s) > maxScopeLen || !visibleASCII(s) {
					t.Fatalf("%s accepts the scope %q", p.Name, s)
				}
				if p.knowsScope(s) == slices.Contains(a.UnknownScopes, s) {
					t.Fatalf("%s: the scope %q is known and unknown", p.Name, s)
				}
			}
		}
	})
}
