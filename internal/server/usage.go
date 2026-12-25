package server

import (
	"net/http"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/usage"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// UsageService has the tokens of the agents and the budgets of the
// sandboxes. *usage.Store implements it.
type UsageService interface {
	Report(q usage.Query) (usage.Report, error)
	// Budget, SetBudget and ResetBudget take the ID of a sandbox.
	Budget(id string) usage.BudgetStatus
	SetBudget(id string, b config.Budget) error
	ResetBudget(id string) error
}

// usage returns the usage service, or writes an error.
func (s *server) usage(w http.ResponseWriter, r *http.Request) (UsageService, bool) {
	if s.opts.Usage == nil {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "this daemon counts no tokens"))
		return nil, false
	}
	return s.opts.Usage, true
}

// GetUsage implements api.ServerInterface.
func (s *server) GetUsage(w http.ResponseWriter, r *http.Request, params api.GetUsageParams) {
	svc, ok := s.usage(w, r)
	if !ok {
		return
	}
	by := api.UsageGroupSandbox
	if params.By != nil {
		if by = *params.By; !by.Valid() {
			s.writeError(w, r, invalid("by must be sandbox, agent, model or day"))
			return
		}
	}
	q := usage.Query{By: string(by), Sandbox: deref(params.Sandbox)}
	if params.Since != nil {
		q.Since = params.Since.Local()
	}
	rep, err := svc.Report(q)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := api.UsageReport{
		By: by, Since: params.Since, Total: apiUsageItem(rep.Total), PricesDate: ptrIf(rep.PricesDate),
		Items: make([]api.UsageItem, 0, len(rep.Items)), Unread: make([]api.UsageUnread, 0, len(rep.Unread)),
	}
	for _, i := range rep.Items {
		item := apiUsageItem(i)
		if i.SandboxID != "" && s.mgr != nil {
			if sb, err := s.mgr.Lookup(i.SandboxID); err != nil || sb == nil {
				gone := true
				item.Removed = &gone
			} else if sb.Name != "" {
				item.Sandbox = &sb.Name
			}
		}
		out.Items = append(out.Items, item)
	}
	for _, u := range rep.Unread {
		out.Unread = append(out.Unread, api.UsageUnread{SandboxId: u.SandboxID, Sandbox: u.Sandbox, Provider: u.Provider})
	}
	writeJSON(w, http.StatusOK, out)
}

func apiUsageItem(i usage.Item) api.UsageItem {
	t := i.Tokens
	out := api.UsageItem{
		SandboxId: ptrIf(i.SandboxID), Sandbox: ptrIf(i.Sandbox), Agent: ptrIf(i.Agent),
		Provider: ptrIf(i.Provider), Model: ptrIf(i.Model), Day: ptrIf(i.Day),
		Requests: i.Requests, IncompleteRequests: i.Incomplete, SubscriptionTokens: i.SubscriptionTokens,
		Tokens: api.UsageTokens{Input: t.Input, Output: t.Output, CacheRead: t.CacheRead, CacheWrite: t.CacheWrite, Reasoning: t.Reasoning, Total: t.Total()},
	}
	if i.Priced {
		out.CostUsd = &i.CostUSD
	}
	if len(i.Unpriced) > 0 {
		out.UnpricedModels = &i.Unpriced
	}
	return out
}

// budgetSandbox returns the usage service and the ID of a sandbox, or writes
// an error.
func (s *server) budgetSandbox(w http.ResponseWriter, r *http.Request, key string) (UsageService, string, bool) {
	svc, ok := s.usage(w, r)
	if !ok {
		return nil, "", false
	}
	m, ok := s.manager(w, r)
	if !ok {
		return nil, "", false
	}
	sb, err := m.Lookup(key)
	if err != nil {
		s.writeError(w, r, err)
		return nil, "", false
	}
	return svc, sb.ID, true
}

// GetSandboxBudget implements api.ServerInterface.
func (s *server) GetSandboxBudget(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	if svc, id, ok := s.budgetSandbox(w, r, id); ok {
		writeJSON(w, http.StatusOK, apiBudgetStatus(svc.Budget(id)))
	}
}

// PutSandboxBudget implements api.ServerInterface.
func (s *server) PutSandboxBudget(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	svc, id, ok := s.budgetSandbox(w, r, id)
	if !ok {
		return
	}
	var body api.Budget
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	b := config.Budget{Tokens: config.TokenCount(deref(body.Tokens)), CostUSD: deref(body.CostUsd), Period: string(deref(body.Period)), Action: string(deref(body.Action))}
	if err := b.Validate(""); err != nil {
		s.writeError(w, r, invalid("%s", err))
		return
	}
	if err := svc.SetBudget(id, b); err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiBudgetStatus(svc.Budget(id)))
}

// DeleteSandboxBudget implements api.ServerInterface.
func (s *server) DeleteSandboxBudget(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	svc, id, ok := s.budgetSandbox(w, r, id)
	if !ok {
		return
	}
	if err := svc.ResetBudget(id); err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiBudgetStatus(svc.Budget(id)))
}

func apiBudgetStatus(st usage.BudgetStatus) api.BudgetStatus {
	period, action := api.BudgetPeriod(st.Period), api.BudgetAction(st.Action)
	out := api.BudgetStatus{
		Budget:  api.Budget{Period: &period, Action: &action},
		Limited: st.Limited(), Source: api.BudgetStatusSource(st.From),
		UsedTokens: st.UsedTokens, UsedCostUsd: st.UsedCostUSD,
		Exceeded: st.Exceeded(), Blocked: st.Blocked(), UnpricedModels: st.Unpriced,
	}
	if st.Tokens > 0 {
		n := int64(st.Tokens)
		out.Budget.Tokens = &n
	}
	if st.CostUSD > 0 {
		out.Budget.CostUsd = &st.CostUSD
	}
	if !st.Since.IsZero() {
		since, until := st.Since.UTC(), st.Until.UTC()
		out.Since, out.Until = &since, &until
	}
	if out.UnpricedModels == nil {
		out.UnpricedModels = []string{}
	}
	return out
}
