package tui

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestUsage checks the view of the tokens and the cost: from the Sandboxes
// tab for all sandboxes, and from the details for one sandbox.
func TestUsage(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(sandbox("shop", "claude", api.SandboxStateRunning, ""))
	tok := func(in, out, read int64) api.UsageTokens {
		return api.UsageTokens{Input: in, Output: out, CacheRead: read, Total: in + out + read}
	}
	h.srv.SetUsage(api.UsageReport{
		Items: []api.UsageItem{
			{Sandbox: ptr("shop"), SandboxId: ptr("s1"), Agent: ptr("claude"), Model: ptr("test-large"), Provider: ptr("anthropic"), Requests: 12, Tokens: tok(1200, 34_000, 5_600_000), CostUsd: ptr(1.234)},
			{Sandbox: ptr("old\x1b[2J"), SandboxId: ptr("s2"), Agent: ptr("codex"), Model: ptr("test-mini"), Provider: ptr("openai"), Removed: ptr(true), Requests: 3, Tokens: tok(100, 0, 0), SubscriptionTokens: 100},
		},
		Total:  api.UsageItem{Requests: 15, Tokens: tok(1300, 34_000, 5_600_000), SubscriptionTokens: 100, CostUsd: ptr(1.234)},
		Unread: []api.UsageUnread{{SandboxId: "s1", Sandbox: "shop", Provider: "openai"}},
	})
	h.start()
	h.waitReady()
	h.press("u")
	h.waitText("5.6M")
	h.goldenSub("sandboxes")
	if q := h.srv.UsageQuery(); q.Sandbox != nil || !q.Since.Equal(h.clock.now().Add(-30*24*time.Hour)) {
		t.Errorf("query %+v", q)
	}
	h.press("b")
	h.waitText("test-large")
	h.press("p")
	h.waitText("in all days, for each model")
	h.waitFor("the query", func(*model) bool {
		q := h.srv.UsageQuery()
		return q.Since == nil && *q.By == api.UsageGroupModel
	})

	h.press("esc", "enter")
	h.waitText("Backend     gvisor")
	h.press("u")
	h.waitText("of shop in the last 30 days, for each model")
	h.waitFor("the query", func(*model) bool {
		q := h.srv.UsageQuery()
		return q.Sandbox != nil && *q.Sandbox == "shop" && *q.By == api.UsageGroupModel
	})
}

// TestUsageColumns checks that the table fits on a narrow screen.
func TestUsageColumns(t *testing.T) {
	name := strings.Repeat("long-name-", 8)
	i := api.UsageItem{Sandbox: &name, SandboxId: ptr("s"), Agent: ptr("claude"), Requests: 1234, CostUsd: ptr(12345.6),
		Tokens: api.UsageTokens{Input: 1_234_567, Output: 1_234_567, CacheRead: 1_234_567_890, CacheWrite: 1_234_567, Total: 1_238_271_591}}
	e := newEnv(t.Context(), withDefaults(Options{Getenv: func(string) string { return "" }}))
	e.bodyHeight = 10
	v := newUsageView(e, "")
	v.last = &usageMsg{rep: &api.UsageReport{Items: []api.UsageItem{i}, Total: i}}
	for w := 1; w < 140; w++ {
		out := v.view(w, 10)
		for _, l := range strings.Split(out, "\n") {
			if width(l) > w {
				t.Fatalf("%d cells: a line of %d cells: %q", w, width(l), l)
			}
		}
		if w >= 60 && (!strings.Contains(out, "$12345.60") || !strings.Contains(out, "long-name")) {
			t.Fatalf("%d cells: no cost or no name:\n%s", w, out)
		}
	}
}

// oldDaemon answers as a daemon that does not know the endpoint.
type oldDaemon struct{}

func (oldDaemon) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusNotFound, Request: r, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"code":"not_found","message":"no API endpoint GET /v1/usage"}`))}, nil
}

// TestUsageOldDaemon checks the text for a daemon that has no usage
// endpoint.
func TestUsageOldDaemon(t *testing.T) {
	c, err := client.New("unix:///old.sock", client.WithHTTPClient(&http.Client{Transport: oldDaemon{}}))
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t.Context(), withDefaults(Options{Client: c, Getenv: func(string) string { return "" }}))
	v := newUsageView(e, "")
	v.update(v.load()())
	if out := v.view(200, 10); !strings.Contains(out, "counts no tokens. Update the daemon, and start it again.") {
		t.Errorf("view: %q", out)
	}
}
