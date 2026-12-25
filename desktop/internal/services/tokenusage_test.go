package services

import (
	"context"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func TestTokenUsage(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	sb := e.srv.AddSandbox(api.Sandbox{Name: "shop", Agent: "claude"})
	e.srv.SetUsage(api.UsageReport{
		Items: []api.UsageItem{{Sandbox: ptr("shop"), SandboxId: ptr(sb.Id), Requests: 2, SubscriptionTokens: 100, Tokens: api.UsageTokens{Input: 100, Total: 100}}},
		Total: api.UsageItem{Requests: 2, SubscriptionTokens: 100, Tokens: api.UsageTokens{Input: 100, Total: 100}},
	})
	got, err := e.set.Usage.Report(ctx, api.GetUsageParams{By: ptr(api.UsageGroupModel), Sandbox: ptr("shop")})
	if err != nil || got.Report.Total.Tokens.Total != 100 || len(got.Notes) != 1 {
		t.Fatalf("Report = %+v, %v", got, err)
	}
	if q := e.srv.UsageQuery(); *q.By != api.UsageGroupModel || *q.Sandbox != "shop" {
		t.Errorf("query %+v", q)
	}
	for _, p := range []api.GetUsageParams{{By: ptr(api.UsageGroup("week"))}, {Sandbox: ptr("a\u202eb")}} {
		if _, err := e.set.Usage.Report(ctx, p); errCode(err) != CodeInvalid {
			t.Errorf("Report(%+v) = %v, want invalid_argument", p, err)
		}
	}

	if _, err := e.set.Usage.SetBudget(ctx, "shop", api.Budget{Tokens: ptr(int64(-1))}); errCode(err) != CodeInvalid {
		t.Errorf("SetBudget with a negative limit = %v", err)
	}
	st, err := e.set.Usage.SetBudget(ctx, "shop", api.Budget{Tokens: ptr(int64(1000)), Action: ptr(api.BudgetActionBlock)})
	if err != nil || !st.Limited || st.Source != api.BudgetStatusSourceSandbox {
		t.Errorf("SetBudget = %+v, %v", st, err)
	}
	if st, err = e.set.Usage.ResetBudget(ctx, "shop"); err != nil || st.Limited {
		t.Errorf("ResetBudget = %+v, %v", st, err)
	}
	if st, err = e.set.Usage.Budget(ctx, "shop"); err != nil || st.Source != api.BudgetStatusSourceSettings {
		t.Errorf("Budget = %+v, %v", st, err)
	}

	old := &client.Error{Status: 404, Code: client.CodeNotFound, Message: "no API endpoint GET /v1/usage"}
	if err := usageError(old); errCode(err) != client.CodeNotImplemented {
		t.Errorf("an old daemon: %v", err)
	}
}
