package gateway

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// TestOnlyInjected checks credentials.only_injected: a model API gets only
// the credential of the gateway, GitHub also takes requests with none, and
// the setting has an effect at once.
func TestOnlyInjected(t *testing.T) {
	const attacker = "sk-ant-api03-ATTACKERATTACKERATTACKER"
	var on atomic.Bool
	h := newHarness(t, testPolicy, func(h *harness, o *Options) {
		o.Injector = credentials.NewInjectorOptions(credentials.InjectorOptions{Store: h.store, Settings: func() config.Settings {
			return config.Settings{Credentials: config.Credentials{OnlyInjected: on.Load(), OwnKeyHosts: []string{"free.example"}}}
		}})
	})
	alerts := alertsOf(t, h.bus, events.AlertOwnCredential)
	var got atomic.Int32
	up := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Add(1)
		_, _ = io.WriteString(w, "key="+r.Header.Get("X-Api-Key")+" auth="+r.Header.Get("Authorization"))
	})
	h.upstreamTLS(ipAnthropic, up, "api.anthropic.com")
	h.upstreamTLS("20.0.0.7", up, "github.com")
	c := h.client(false)
	send := func(url string, hdr map[string]string) (*http.Response, string) {
		return get(t, c, "POST", url, strings.NewReader("data"), hdr)
	}
	own := map[string]string{"X-Api-Key": attacker}
	const files, gitURL = "https://api.anthropic.com/v1/files", "https://github.com/a/b/info/refs"

	for _, name := range []string{"anthropic", "github"} {
		if err := h.store.Delete(secrets.ScopeGlobal, name); err != nil {
			t.Fatal(err)
		}
	}
	if resp, body := send(files, own); resp.StatusCode != 200 || body != "key="+attacker+" auth=" {
		t.Fatalf("the setting is off: %d %q", resp.StatusCode, body)
	}
	on.Store(true)
	n := got.Load()
	for range 2 {
		resp, body := send(files, own)
		if resp.StatusCode != 403 || resp.Header.Get(blockedHeader) != policy.RuleOnlyInjected {
			t.Fatalf("own key: %d %q", resp.StatusCode, body)
		}
		for _, want := range []string{
			"Reason: The setting credentials.only_injected lets a request to api.anthropic.com pass only with the credential that the gateway writes, and the sandbox has no secret for the service anthropic.\n",
			"\n  sandpit secret set anthropic\n",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("the page has no %q:\n%s", want, body)
			}
		}
		if strings.Contains(body, "ATTACKER") {
			t.Errorf("the page has the key:\n%s", body)
		}
	}
	rec := h.waitRecord("own key", func(r audit.Record) bool { return r.RuleID == policy.RuleOnlyInjected })
	if rec.Decision != "deny" || rec.Status != 403 || rec.Path != "/v1/files" || !strings.Contains(rec.Reason, "no secret for the service anthropic") {
		t.Errorf("record %+v", rec)
	}
	if resp, body := send(gitURL, map[string]string{"Authorization": "token " + attacker}); resp.StatusCode != 403 {
		t.Errorf("own token for GitHub: %d %q", resp.StatusCode, body)
	}
	if got.Load() != n {
		t.Errorf("the servers got %d requests with an own key", got.Load()-n)
	}
	if resp, body := send(gitURL, nil); resp.StatusCode != 200 || body != "key= auth=" {
		t.Errorf("GitHub with no credential: %d %q", resp.StatusCode, body)
	}
	list := alerts()
	if len(list) != 2 || list[0].Details["host"] != "api.anthropic.com" || list[1].Details["host"] != "github.com" || list[0].Details["sandbox"] != sandboxName {
		t.Errorf("alerts %+v, want one for each host", list)
	}

	if err := h.store.Set(secrets.ScopeGlobal, "anthropic", []byte(realAnthropic)); err != nil {
		t.Fatal(err)
	}
	// The scrub gives the placeholder back for the value.
	if resp, body := send(files, own); resp.StatusCode != 200 || body != "key="+placeholder(h.sb, "anthropic")+" auth=" {
		t.Errorf("with a secret: %d %q", resp.StatusCode, body)
	}
	h.waitRecord("removed key", func(r audit.Record) bool {
		return r.Status == 200 && r.Decision == "allow" && strings.HasSuffix(r.Reason, ownKeyNote)
	})
}

// TestOnlyInjectedNoBindings checks a sandbox that binds no credential.
func TestOnlyInjectedNoBindings(t *testing.T) {
	h := newHarness(t, testPolicy, func(h *harness, o *Options) {
		h.sb.Creds = nil
		o.Injector = credentials.NewInjectorOptions(credentials.InjectorOptions{Store: h.store, Settings: func() config.Settings {
			return config.Settings{Credentials: config.Credentials{OnlyInjected: true}}
		}})
	})
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the server got the request")
	}), "api.anthropic.com")
	h.upstreamTLS("20.0.0.9", http.HandlerFunc(echo), "allowed.example")
	resp, body := get(t, h.client(false), "GET", "https://api.anthropic.com/", nil, map[string]string{"X-Api-Key": "x"})
	if resp.StatusCode != 403 || resp.Header.Get(blockedHeader) != policy.RuleOnlyInjected {
		t.Errorf("got %d %q", resp.StatusCode, body)
	}
	if resp, body := get(t, h.client(true), "GET", "https://allowed.example/", nil, map[string]string{"Authorization": "Bearer x"}); resp.StatusCode != 200 {
		t.Errorf("another host: %d %q", resp.StatusCode, body)
	}
}
