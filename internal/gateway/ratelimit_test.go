package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// rateSettings gives settings with a credentials.rate_limits map that a
// test can change while the gateway runs.
type rateSettings struct {
	mu     sync.Mutex
	limits map[string]config.RateLimit
}

func (s *rateSettings) set(t *testing.T, limits map[string]string) {
	t.Helper()
	m := map[string]config.RateLimit{}
	for k, v := range limits {
		r, err := config.ParseRateLimit(v)
		if err != nil {
			t.Fatal(err)
		}
		m[k] = r
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limits = m
}

func (s *rateSettings) get() config.Settings {
	st := config.Defaults()
	s.mu.Lock()
	defer s.mu.Unlock()
	st.Credentials.RateLimits = s.limits
	return st
}

// TestCredentialRateLimit checks a binding over its rate limit: the guest
// gets 429 with Retry-After, the upstream gets no request, the record is a
// deny with the rule builtin:credential-rate-limit, and one alert goes to
// the bus. A change of the settings has an effect at the next request.
func TestCredentialRateLimit(t *testing.T) {
	settings := &rateSettings{}
	settings.set(t, map[string]string{"github": "2/m"})
	h := newHarness(t, testPolicy, func(h *harness, o *Options) {
		o.Injector = credentials.NewInjectorOptions(credentials.InjectorOptions{
			Store: h.store,
			RateLimits: credentials.NewRateLimiter(credentials.RateLimitOptions{
				Settings: settings.get,
				Alerts:   h.bus,
			}),
		})
	})
	evs, stop := h.bus.Subscribe(events.Filter{})
	var mu sync.Mutex
	var seen []string
	var alerts []events.Alert
	done := make(chan struct{})
	go func() {
		defer close(done)
		for e := range evs {
			b, _ := json.Marshal(e)
			mu.Lock()
			seen = append(seen, string(b))
			if a, ok := e.Data.(events.Alert); ok && a.Kind == events.AlertCredentialRate {
				alerts = append(alerts, a)
			}
			mu.Unlock()
		}
	}()

	var upstream atomic.Int32
	var badAuth atomic.Value
	h.upstreamTLS(ipGitHubAPI, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.Add(1)
		if a := r.Header.Get("Authorization"); a != "Bearer "+realGitHub {
			badAuth.Store(a)
		}
		echo(w, r)
	}), "api.github.com")
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(echo), "api.anthropic.com")
	c := h.client(true)
	ph := placeholder(h.sb, "github")
	auth := map[string]string{"Authorization": "Bearer " + ph}

	for i := 1; i <= 2; i++ {
		resp, body := get(t, c, "GET", "https://api.github.com/user", nil, auth)
		if resp.StatusCode != 200 {
			t.Fatalf("request %d: %d %s", i, resp.StatusCode, body)
		}
	}
	resp, body := get(t, c, "GET", "https://api.github.com/user", nil, auth)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third request: %d %s", resp.StatusCode, body)
	}
	if ra := resp.Header.Get("Retry-After"); ra == "" || ra == "0" || strings.HasPrefix(ra, "-") {
		t.Errorf("Retry-After %q", ra)
	}
	if !strings.Contains(body, policy.RuleCredentialRateLimit) || !strings.Contains(body, "github") || !strings.Contains(body, "2/m") {
		t.Errorf("body %q", body)
	}
	if n := upstream.Load(); n != 2 {
		t.Errorf("the upstream got %d requests, want 2", n)
	}
	if v := badAuth.Load(); v != nil {
		t.Errorf("the upstream got Authorization %.12q", v)
	}

	// A request over the limit still has the limit of the other binding.
	resp, body = get(t, c, "GET", "https://api.anthropic.com/v1/models", nil, map[string]string{"X-Api-Key": placeholder(h.sb, "anthropic")})
	if resp.StatusCode != 200 {
		t.Errorf("anthropic: %d %s", resp.StatusCode, body)
	}

	deny := h.waitRecord("rate limit deny", func(r audit.Record) bool {
		return r.Decision == string(policy.Deny) && r.RuleID == policy.RuleCredentialRateLimit
	})
	if deny.Status != http.StatusTooManyRequests || deny.Host != "api.github.com" || !strings.Contains(deny.Reason, "github") || !strings.Contains(deny.Reason, "rate limit") {
		t.Errorf("record %+v", deny)
	}
	if n := len(h.records(func(r audit.Record) bool { return r.Host == "api.github.com" && r.Status == 200 })); n != 2 {
		t.Errorf("%d allowed records, want 2", n)
	}

	// A fourth request in the same minute gets 429 again, but no new
	// alert.
	if resp, _ := get(t, c, "GET", "https://api.github.com/user", nil, auth); resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("fourth request: %d", resp.StatusCode)
	}

	// A larger limit has an effect at the next request. The bucket keeps
	// its two used requests, so one more request goes.
	settings.set(t, map[string]string{"github": "3/m"})
	if resp, body := get(t, c, "GET", "https://api.github.com/user", nil, auth); resp.StatusCode != 200 {
		t.Errorf("after the change to 3/m: %d %s", resp.StatusCode, body)
	}
	if resp, _ := get(t, c, "GET", "https://api.github.com/user", nil, auth); resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("over 3/m: %d", resp.StatusCode)
	}
	// The limit is the same through the proxy port.
	if resp, _ := get(t, h.proxyClient(), "GET", "https://api.github.com/user", nil, auth); resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Errorf("over 3/m through the proxy: %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	// No limit: each request goes.
	settings.set(t, nil)
	if resp, body := get(t, c, "GET", "https://api.github.com/user", nil, auth); resp.StatusCode != 200 {
		t.Errorf("with no limit: %d %s", resp.StatusCode, body)
	}
	if n := upstream.Load(); n != 4 {
		t.Errorf("the upstream got %d requests, want 4", n)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := len(alerts)
		mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	var recs []string
	for _, r := range h.records(func(audit.Record) bool { return true }) {
		b, _ := json.Marshal(r)
		recs = append(recs, string(b))
	}
	if err := h.log.Close(); err != nil {
		t.Fatal(err)
	}
	stop()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(alerts) != 1 {
		t.Fatalf("%d credential-rate alerts, want 1: %+v", len(alerts), alerts)
	}
	a := alerts[0]
	if a.Details["sandbox"] != sandboxName || a.Details["binding"] != "github" || a.Details["limit"] != "2/m" || a.Details["host"] != "api.github.com:443" {
		t.Errorf("alert %+v", a)
	}
	texts := strings.Join(seen, "\n") + "\n" + strings.Join(recs, "\n") + "\n" + body
	for _, s := range []string{realGitHub, ph, realAnthropic} {
		if strings.Contains(texts, s) {
			t.Errorf("a record, an event or the answer has the value %.12q", s)
		}
	}
}
