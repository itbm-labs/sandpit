//go:build e2e

package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// rateLimitSettings returns the settings key credentials.rate_limits with
// one limit.
func rateLimitSettings(binding, limit string) map[string]any {
	return map[string]any{"credentials": map[string]any{"rate_limits": map[string]any{binding: limit}}}
}

// TestCredentialRateLimit checks the rate limit of a credential binding
// against FakeNet: a custom secret with the limit 2/m. The third request
// in the minute gets HTTP 429 with Retry-After, and FakeNet sees two
// requests. The policy log has a deny record with the rule
// builtin:credential-rate-limit, and a credential-rate alert goes out. A
// larger limit has an effect after a reload of the settings.
func TestCredentialRateLimit(t *testing.T) {
	d, f := netDaemon(t, rateLimitSettings("tok", "2/m"))
	events := collectEvents(t, d, "alert")

	real := fakeSecret("e2e-rate-")
	d.setCustom(t, "tok", real, "--host", "example.com", "--env", "TOK")
	ws := NewWorkspace(t)
	sb := d.CreateShell(t, ws)
	name := sb.Name
	d.addRule(t, "allow", "network", "example.com", "--sandbox", name)
	ph := strings.TrimSpace(d.Sh(t, name, `printf '%s' "$TOK"`))
	if !customPlaceholderRE.MatchString(ph) {
		t.Fatalf("TOK in the guest is %q, want a placeholder", ph)
	}

	get := func(n int) fetch {
		return fetch{URL: fmt.Sprintf("https://example.com/get?n=%d", n), Headers: []string{"Authorization: Bearer $TOK"}}
	}
	// A request with no placeholder does not count.
	d.wantStatus(t, name, fetch{URL: "https://example.com/get?n=0"}, http.StatusOK)
	d.wantStatus(t, name, get(1), http.StatusOK)
	d.wantStatus(t, name, get(2), http.StatusOK)
	// BusyBox wget shows no header of an error status: the raw page below
	// has the Retry-After header.
	d.wantStatus(t, name, get(3), http.StatusTooManyRequests)
	withValue := 0
	for _, r := range f.RequestsTo("example.com") {
		if r.Header.Get("Authorization") == "Bearer "+real {
			withValue++
		}
		if strings.Contains(r.Query.Get("n"), "3") {
			t.Errorf("FakeNet got the request over the limit")
		}
	}
	if n := len(f.RequestsTo("example.com")); n != 3 || withValue != 2 {
		t.Errorf("FakeNet got %d requests, %d with the value; want 3 and 2", n, withValue)
	}

	// The page of the gateway names the rule and the limit.
	page := d.Raw(t, name, "gateway.sandpit.internal", proxyPort,
		httpRequest("GET", "https://example.com/raw", "example.com", "Authorization: Bearer "+ph))
	if !strings.HasPrefix(page, "HTTP/1.1 429 ") || !strings.Contains(page, "Rule:   builtin:credential-rate-limit\n") ||
		!strings.Contains(page, "tok") || !strings.Contains(page, "2/m") || !strings.Contains(strings.ToLower(page), "\nretry-after: ") {
		t.Errorf("want a 429 page with the rule, the binding, the limit and Retry-After; got:\n%s", page)
	}
	if strings.Contains(page, real) || strings.Contains(page, ph) {
		t.Errorf("the 429 page has the value or the placeholder")
	}

	rec := d.waitRecord(t, name, recordMatch{Host: "example.com", Decision: "deny", RuleID: "builtin:credential-rate-limit", Status: http.StatusTooManyRequests})
	if !strings.Contains(str(rec.Reason), "tok") || !strings.Contains(str(rec.Reason), "2/m") {
		t.Errorf("the reason of the record does not name the binding and the limit: %q", str(rec.Reason))
	}
	Poll(t, recordTimeout, "a credential-rate alert", func() error {
		evs, _ := events.events()
		for _, ev := range evs {
			det, _ := ev.Data["details"].(map[string]any)
			if ev.Type == "alert" && ev.Sandbox != nil && *ev.Sandbox == name && ev.Data["kind"] == "credential-rate" &&
				det["binding"] == "tok" && det["limit"] == "2/m" {
				return nil
			}
		}
		return fmt.Errorf("no alert yet")
	})

	// A larger limit has an effect after a reload. The bucket keeps its
	// used requests, so one more request goes.
	d.WriteSettings(t, mergeMaps(f.Settings(), rateLimitSettings("tok", "3/m")))
	d.Reload(t)
	d.wantStatus(t, name, get(4), http.StatusOK)

	_, raw := events.events()
	logJSON := d.MustRun(t, "--format", "json", "policy", "log", "--sandbox", name, "--limit", "5000").Stdout
	for what, s := range map[string]string{"events": strings.Join(raw, "\n"), "policy log": logJSON} {
		if strings.Contains(s, real) || strings.Contains(s, ph) {
			t.Errorf("the %s have the value or the placeholder", what)
		}
	}
	alerts := 0
	evs, _ := events.events()
	for _, ev := range evs {
		if ev.Type == "alert" && ev.Data["kind"] == "credential-rate" {
			alerts++
		}
	}
	if alerts != 1 {
		t.Errorf("%d credential-rate alerts, want 1 in the minute", alerts)
	}
}
