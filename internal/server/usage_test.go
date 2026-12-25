package server

import (
	"net/http"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/usage"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestUsage(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "sb-1", Name: "box"})
	h.expectError(http.StatusNotImplemented, "not_implemented", "GET", "/v1/usage", nil)

	st, err := usage.Open(t.TempDir(), usage.Options{Settings: func() config.Usage {
		return config.Usage{Prices: map[string]config.ModelPrice{"test-large-1": {Input: 2}}, Budget: config.Budget{Tokens: 5, Period: config.BudgetDay}}
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h.srv.opts.Usage = st
	add := func(id, name, host string, billing string, in int64) {
		e, ok := usage.Detect(host, "POST", "/v1/messages")
		if !ok {
			t.Fatal("not a model API")
		}
		st.Add(usage.Sandbox{ID: id, Name: name, Agent: "claude"}, e, billing, usage.Answer{Model: "test-large-1", Tokens: usage.Tokens{Input: in}, Complete: true})
	}
	add("sb-1", "box", "api.anthropic.com", usage.BillingAPI, 1_000_000)
	add("sb-gone", "old", "api.anthropic.com", usage.BillingSubscription, 100)
	st.AddUnread(usage.Sandbox{ID: "sb-gone", Name: "old"}, "api.openai.com")

	var rep api.UsageReport
	h.expect(http.StatusOK, "GET", "/v1/usage?since=2020-01-01T00:00:00Z", nil, &rep)
	if len(rep.Items) != 2 || rep.By != api.UsageGroupSandbox || rep.Since == nil || rep.PricesDate != nil {
		t.Fatalf("report %+v", rep)
	}
	first, gone := rep.Items[0], rep.Items[1]
	if deref(first.Sandbox) != "box" || first.Removed != nil || first.CostUsd == nil || *first.CostUsd != 2 || first.Tokens.Total != 1_000_000 {
		t.Errorf("first item %+v", first)
	}
	if deref(gone.Sandbox) != "old" || !deref(gone.Removed) || gone.CostUsd != nil || gone.SubscriptionTokens != 100 {
		t.Errorf("item of the removed sandbox %+v", gone)
	}
	if rep.Total.Requests != 2 || len(rep.Unread) != 1 || rep.Unread[0].Provider != "openai" {
		t.Errorf("total %+v, unread %+v", rep.Total, rep.Unread)
	}
	rep = api.UsageReport{}
	h.expect(http.StatusOK, "GET", "/v1/usage?by=model&sandbox=box", nil, &rep)
	if len(rep.Items) != 1 || deref(rep.Items[0].Model) != "test-large-1" || rep.Items[0].Sandbox != nil {
		t.Errorf("by model %+v", rep.Items)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/usage?by=week", nil)

	var b api.BudgetStatus
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box/budget", nil, &b)
	if b.Source != api.BudgetStatusSourceSettings || !b.Exceeded || b.Blocked || b.Until == nil || *b.Budget.Action != api.BudgetActionAlert {
		t.Errorf("budget of the settings %+v", b)
	}
	b = api.BudgetStatus{}
	h.expect(http.StatusOK, "PUT", "/v1/sandboxes/box/budget", map[string]any{"cost_usd": 1.5, "action": "block"}, &b)
	if b.Source != api.BudgetStatusSourceSandbox || !b.Blocked || b.UsedCostUsd != 2 || b.Budget.Tokens != nil || b.Since != nil {
		t.Errorf("budget of the sandbox %+v", b)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/sandboxes/box/budget", map[string]any{"tokens": -1})
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/sandboxes/none/budget", nil)
	b = api.BudgetStatus{}
	h.expect(http.StatusOK, "DELETE", "/v1/sandboxes/box/budget", nil, &b)
	if b.Source != api.BudgetStatusSourceSettings || b.Budget.Tokens == nil || *b.Budget.Tokens != 5 {
		t.Errorf("budget after the reset %+v", b)
	}
}
