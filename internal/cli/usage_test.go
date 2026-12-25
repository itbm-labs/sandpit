package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func usageReport() api.UsageReport {
	tok := func(in, out, read int64) api.UsageTokens {
		return api.UsageTokens{Input: in, Output: out, CacheRead: read, Total: in + out + read}
	}
	return api.UsageReport{
		Items: []api.UsageItem{
			{Sandbox: ptr("shop"), SandboxId: ptr("s1"), Agent: ptr("claude"), Requests: 12, Tokens: tok(1200, 34_000, 5_600_000), CostUsd: ptr(1.234), UnpricedModels: &[]string{"test-new"}},
			{Sandbox: ptr("old\x1b[2J"), SandboxId: ptr("s2"), Agent: ptr("codex"), Removed: ptr(true), Requests: 3, Tokens: tok(100, 0, 0), SubscriptionTokens: 100},
		},
		Total: api.UsageItem{Requests: 15, IncompleteRequests: 2, Tokens: tok(1300, 34_000, 5_600_000), SubscriptionTokens: 100, CostUsd: ptr(1.234), UnpricedModels: &[]string{"test-new"}},
		Unread: []api.UsageUnread{
			{SandboxId: "s1", Sandbox: "shop", Provider: "openai"}, {SandboxId: "s2", Sandbox: "old", Provider: "openai"}, {SandboxId: "s3", Sandbox: "k", Provider: "kiro"},
		},
		PricesDate: ptr("2026-01-02"),
	}
}

func TestUsage(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "usage")
	if h.out() != "" || !strings.Contains(h.errs(), "No usage.") {
		t.Errorf("with no usage: %q, %q", h.out(), h.errs())
	}
	if q := h.srv.UsageQuery(); q.Since == nil || time.Since(*q.Since).Round(time.Hour) != 30*24*time.Hour || *q.By != api.UsageGroupSandbox || q.Sandbox != nil {
		t.Errorf("query %+v", q)
	}

	h.srv.SetUsage(usageReport())
	h.mustRun(0, "usage", "--since", "all", "--sandbox", "shop")
	if q := h.srv.UsageQuery(); q.Since != nil || *q.Sandbox != "shop" {
		t.Errorf("query %+v", q)
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(h.out()), "\n") {
		lines = append(lines, strings.Join(strings.Fields(l), " "))
	}
	want := []string{
		"SANDBOX AGENT REQUESTS INPUT OUTPUT CACHE READ CACHE WRITE TOTAL COST",
		"shop claude 12 1.2k 34k 5.6M 0 5.6M $1.23 + ?",
		`old\x1b[2J (removed) codex 3 100 0 0 0 100 subscription`,
		"TOTAL - 15 1.3k 34k 5.6M 0 5.6M $1.23 + ?",
	}
	if got := strings.Join(lines, "\n"); got != strings.Join(want, "\n") {
		t.Errorf("table:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	for _, w := range []string{
		"The costs are estimates, not an invoice. The price table of Sandpit is from 2026-01-02.",
		"Sandpit has no price for test-new.",
		"A subscription paid for 100 tokens.",
		"2 of 15 requests did not give all their numbers",
		"The traffic of shop and old to openai is missing. Sandpit reads it only when it holds the credential",
		"The traffic of k to kiro is missing. The answers of kiro have no numbers",
	} {
		if !strings.Contains(h.errs(), w) {
			t.Errorf("no %q in %q", w, h.errs())
		}
	}

	h.mustRun(0, "usage", "--by", "model", "--since", "2026-01-31", "--format", "json")
	if q := h.srv.UsageQuery(); *q.By != api.UsageGroupModel || q.Since.Local().Format(time.DateOnly) != "2026-01-31" || !strings.Contains(h.out(), `"cache_read": 5600000`) {
		t.Errorf("query %+v, output %s", q, h.out())
	}
	h.mustRun(125, "usage", "--by", "week")
	h.mustRun(125, "usage", "--since", "yesterday")
	if !strings.Contains(h.errs(), "a date such as 2026-01-31") {
		t.Errorf("stderr %q", h.errs())
	}
}

func TestUsageBudget(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "shop", Agent: "claude", State: api.SandboxStateRunning})
	h.mustRun(0, "usage", "budget", "shop")
	if !strings.Contains(h.out(), "no budget") || !strings.Contains(h.out(), "settings") {
		t.Errorf("no budget: %q", h.out())
	}
	h.mustRun(0, "usage", "budget", "shop", "--tokens", "20M", "--period", "day")
	h.mustRun(0, "usage", "budget", "shop", "--cost", "10", "--action", "block") // keeps the tokens
	if got := strings.Join(strings.Fields(h.out()), " "); !strings.HasSuffix(got, "shop 0 of 20M $0.00 of $10.00 day block sandbox ok") {
		t.Errorf("budget: %q", got)
	}
	h.mustRun(0, "usage", "budget", "shop", "--none")
	if !strings.Contains(h.out(), "no budget") || !strings.Contains(h.out(), " sandbox ") {
		t.Errorf("--none: %q", h.out())
	}
	h.mustRun(0, "usage", "budget", "shop", "--reset")
	if !strings.Contains(h.out(), "settings") {
		t.Errorf("--reset: %q", h.out())
	}
	for _, args := range [][]string{{"--none", "--tokens", "1"}, {"--tokens", "many"}, {"--cost", "-1"}, {"--action", "stop"}} {
		h.mustRun(125, append([]string{"usage", "budget", "shop"}, args...)...)
	}
	h.mustRun(125, "usage", "budget", "none")
}
