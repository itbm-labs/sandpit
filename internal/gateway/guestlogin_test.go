package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// allowPolicy is a network policy for the BROWSER URLs that allows each
// URL.
type allowPolicy struct{}

func (allowPolicy) Decide(context.Context, policy.Request) policy.Decision {
	return policy.Decision{Action: policy.Allow, RuleID: "browser"}
}

// loginRedirector is a fake of the redirect forwards of the sandbox
// manager. It counts the forwards that are open for each port.
type loginRedirector struct {
	mu    sync.Mutex
	open  map[uint16]int
	calls []string
}

func (r *loginRedirector) OpenRedirect(_ context.Context, sb string, port uint16, v6 bool) (func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.open[port]++
	r.calls = append(r.calls, sb+":"+itoa(int(port))+":"+map[bool]string{true: "v6", false: "v4"}[v6])
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			r.open[port]--
			r.mu.Unlock()
		})
	}, nil
}

func (r *loginRedirector) count(port uint16) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.open[port]
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// A guest login with the OAuth manager of the daemon: the BROWSER shim
// opens the authorize URL on the host with a redirect forward, the
// gateway takes the code exchange of the agent, the guest gets
// placeholders in its agent files, and the forward closes after the
// login. No event, log line or audit record shows a token, the code, the
// verifier or the state value.
func TestOAuthGuestLoginManager(t *testing.T) {
	logs := &safeBuffer{}
	up := &oauthProvider{valid: oaRefresh}
	redir := &loginRedirector{open: map[uint16]int{}}
	opened := make(chan string, 4)
	files := make(chan []agents.GuestFile, 4)
	var mgr *oauth.Manager
	h := newHarness(t, oauthPolicy, func(h *harness, o *Options) {
		if err := h.store.Delete(secrets.ScopeGlobal, "anthropic"); err != nil {
			t.Fatal(err)
		}
		creds, err := credentials.NewSandbox(sandboxName, []string{"anthropic", "openai", "github"})
		if err != nil {
			t.Fatal(err)
		}
		h.sb.Creds = creds
		logger := newTestLogger(logs)
		state, err := oauth.OpenState("")
		if err != nil {
			t.Fatal(err)
		}
		mgr, err = oauth.NewManager(oauth.Options{
			Store:      h.store,
			State:      state,
			HTTPClient: hostClient(h),
			Bus:        h.bus,
			Policy:     allowPolicy{},
			Opener: func(_ context.Context, u *url.URL) error {
				opened <- u.String()
				return nil
			},
			Redirector: redir,
			// The agent files of the sandbox manager, from the current
			// placeholders.
			AgentFiles: func(_ context.Context, sb string) error {
				gt, ok, err := mgr.GuestTokens(sb, "anthropic")
				if err != nil || !ok {
					t.Errorf("GuestTokens after the login: %v %v", ok, err)
					return err
				}
				ag, _ := agents.Lookup("claude")
				f, err := ag.AgentFiles(agents.GuestTokens{Access: gt.Access, Refresh: gt.Refresh, ExpiresAt: gt.ExpiresAt, Scopes: gt.Scopes})
				if err != nil {
					t.Error(err)
					return err
				}
				files <- f
				return nil
			},
			Logger:     logger,
			LoginGrace: 100 * time.Millisecond,
		})
		if err != nil {
			t.Fatal(err)
		}
		o.Injector = credentials.NewInjectorOptions(credentials.InjectorOptions{Store: h.store, OAuth: mgr.InjectorHooks()})
		o.OAuth = mgr.Proxy()
		o.Logger = logger
	})
	handler := http.HandlerFunc(up.serve)
	h.upstreamTLS(ipAnthropic, handler, "api.anthropic.com")
	h.upstreamTLS(ipPlatform, handler, "platform.claude.com", "console.anthropic.com")
	evs := collect(t, h.bus)

	// The agent opens the authorize URL with the BROWSER shim.
	p, _ := oauth.LookupProvider(oauth.ProviderAnthropic)
	authURL, err := p.AuthorizeURL("http://localhost:45678/callback", oaState, oauth.PKCEChallenge(oaVerifier))
	if err != nil {
		t.Fatal(err)
	}
	res := mgr.HandleBrowser(context.Background(), oauth.BrowserRequest{
		Sandbox:  sandboxName,
		Services: []string{"anthropic", "openai", "github"},
		URL:      authURL,
		Process:  approvals.ProcessInfo{PID: 40, Command: "claude", User: "agent"},
	})
	if !res.Opened || strings.Contains(res.Message, oaState) {
		t.Fatalf("HandleBrowser = %+v", res)
	}
	select {
	case u := <-opened:
		if !strings.Contains(u, "state="+oaState) || !strings.HasPrefix(u, "https://claude.com/cai/oauth/authorize?") {
			t.Errorf("opened %q", u)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the opener got no URL")
	}
	if redir.count(45678) != 1 {
		t.Fatalf("redirect forwards %d, calls %q", redir.count(45678), redir.calls)
	}
	if redir.calls[0] != sandboxName+":45678:v6" {
		t.Errorf("redirect calls %q", redir.calls)
	}

	// The browser on the host goes to the redirect forward, and the
	// agent exchanges the code through the gateway.
	c := h.client(false)
	resp, body := get(t, c, "POST", "https://platform.claude.com/v1/oauth/token", strings.NewReader(codeExchange()),
		map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 200 || !signedBy(resp, h.gwRoots) {
		t.Fatalf("code exchange: %d %s", resp.StatusCode, body)
	}
	checkNoOAuthSecret(t, "the answer", body)
	var tr struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
	}
	if err := json.Unmarshal([]byte(body), &tr); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tr.Access, "sk-ant-oat01-sandpit") {
		t.Fatalf("answer %+v", tr)
	}

	// The guest gets agent files with the placeholders of the login.
	select {
	case f := <-files:
		b, _ := json.Marshal(f)
		if !strings.Contains(string(b), tr.Access) || !strings.Contains(string(b), tr.Refresh) {
			t.Errorf("agent files %s, want the placeholders of the login", b)
		}
		checkNoOAuthSecret(t, "the agent files", string(b))
	case <-time.After(5 * time.Second):
		t.Fatal("no agent files after the login")
	}

	// The forward closes after the grace time.
	deadline := time.Now().Add(5 * time.Second)
	for redir.count(45678) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the redirect forward stays open after the login")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The API host gets the real token for the placeholder.
	resp, body = get(t, c, "POST", "https://api.anthropic.com/v1/messages", strings.NewReader("{}"),
		map[string]string{"Authorization": "Bearer " + tr.Access})
	if resp.StatusCode != 200 || body != "auth=Bearer "+tr.Access {
		t.Fatalf("API call: %d %q", resp.StatusCode, body)
	}
	up.mu.Lock()
	last := up.apiAuth[len(up.apiAuth)-1]
	up.mu.Unlock()
	if last != "Bearer "+oaAccess {
		t.Fatalf("the API host got %q", last)
	}

	var sawBrowser, sawLogin bool
	all := evs()
	for _, e := range all {
		if strings.Contains(e, `"type":"oauth.browser"`) && strings.Contains(e, `"decision":"opened"`) &&
			strings.Contains(e, `"redirect_port":45678`) && !strings.Contains(e, `"url"`) {
			sawBrowser = true
		}
		if strings.Contains(e, `"type":"oauth.login"`) && strings.Contains(e, `"state":"succeeded"`) {
			sawLogin = true
		}
	}
	if !sawBrowser || !sawLogin {
		t.Errorf("events: browser %v, login %v: %q", sawBrowser, sawLogin, all)
	}
	h.checkNoSecretAnywhere(t, logs, all)
	if strings.Contains(logs.String(), "code_challenge") {
		t.Error("the log shows the query of the login URL")
	}
}

// checkNoSecretAnywhere checks the audit file, the events and the log of
// a harness.
func (h *harness) checkNoSecretAnywhere(t *testing.T, logs *safeBuffer, evs []string) {
	t.Helper()
	oh := &oauthHarness{harness: h, logs: logs}
	oh.checkNoSecretAnywhere(t, evs, oauth.PKCEChallenge(oaVerifier))
}
