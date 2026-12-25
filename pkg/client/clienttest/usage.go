package clienttest

import (
	"encoding/json"
	"net/http"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The usage of the agents. The fake gives UsageReport for each request, with
// the group and the time of the request, and keeps budgets in memory.

// UsageQuery returns the parameters of the last getUsage request.
func (s *Server) UsageQuery() api.GetUsageParams {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usageQuery
}

// SetUsage sets the answer to getUsage.
func (s *Server) SetUsage(r api.UsageReport) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usageReport = r
}

// SetUsageGroup sets the items of the report for one group, for example for
// each day. The other groups keep the items of SetUsage.
func (s *Server) SetUsageGroup(by api.UsageGroup, items ...api.UsageItem) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.usageItems == nil {
		s.usageItems = map[api.UsageGroup][]api.UsageItem{}
	}
	s.usageItems[by] = items
}

// SetSandboxDays sets the items of the report for the days of one sandbox. id
// is the ID of the sandbox. Without it, the report of a sandbox has the same
// items as the report of all sandboxes.
func (s *Server) SetSandboxDays(id string, items ...api.UsageItem) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sandboxDays == nil {
		s.sandboxDays = map[string][]api.UsageItem{}
	}
	s.sandboxDays[id] = items
}

// SetBudgetStatus sets the budget of a sandbox and its use. id is the ID of
// the sandbox.
func (s *Server) SetBudgetStatus(id string, st api.BudgetStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.budgets == nil {
		s.budgets = map[string]api.BudgetStatus{}
	}
	s.budgets[id] = st
}

// GetUsage implements api.ServerInterface.
func (s *Server) GetUsage(w http.ResponseWriter, _ *http.Request, params api.GetUsageParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usageQuery = params
	r := s.usageReport
	r.By, r.Since = api.UsageGroupSandbox, params.Since
	if params.By != nil {
		r.By = *params.By
	}
	if items, ok := s.usageItems[r.By]; ok {
		r.Items = items
	}
	if params.Sandbox != nil && r.By == api.UsageGroupDay {
		if items, ok := s.sandboxDays[*params.Sandbox]; ok {
			r.Items = items
		}
	}
	if r.Items == nil {
		r.Items = []api.UsageItem{}
	}
	if r.Unread == nil {
		r.Unread = []api.UsageUnread{}
	}
	writeJSON(w, http.StatusOK, r)
}

// changeBudget writes the budget of a sandbox after change.
func (s *Server) changeBudget(w http.ResponseWriter, key string, change func(*api.BudgetStatus)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(key)
	if sb == nil {
		notFound(w, "sandbox", key)
		return
	}
	st, ok := s.budgets[sb.Id]
	if !ok {
		st = api.BudgetStatus{Source: api.BudgetStatusSourceSettings}
	}
	if change != nil {
		change(&st)
	}
	b := &st.Budget
	if b.Period == nil {
		p := api.BudgetPeriodTotal
		b.Period = &p
	}
	if b.Action == nil {
		a := api.BudgetActionAlert
		b.Action = &a
	}
	st.Limited = b.Tokens != nil && *b.Tokens > 0 || b.CostUsd != nil && *b.CostUsd > 0
	if st.UnpricedModels == nil {
		st.UnpricedModels = []string{}
	}
	if s.budgets == nil {
		s.budgets = map[string]api.BudgetStatus{}
	}
	s.budgets[sb.Id] = st
	writeJSON(w, http.StatusOK, st)
}

// GetSandboxBudget implements api.ServerInterface.
func (s *Server) GetSandboxBudget(w http.ResponseWriter, _ *http.Request, id api.SandboxID) {
	s.changeBudget(w, id, nil)
}

// PutSandboxBudget implements api.ServerInterface.
func (s *Server) PutSandboxBudget(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	var b api.Budget
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", err.Error(), "")
		return
	}
	s.changeBudget(w, id, func(st *api.BudgetStatus) { st.Budget, st.Source = b, api.BudgetStatusSourceSandbox })
}

// DeleteSandboxBudget implements api.ServerInterface.
func (s *Server) DeleteSandboxBudget(w http.ResponseWriter, _ *http.Request, id api.SandboxID) {
	s.changeBudget(w, id, func(st *api.BudgetStatus) { st.Budget, st.Source = api.Budget{}, api.BudgetStatusSourceSettings })
}
