package services

import (
	"context"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/usage"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// UsageService shows the tokens and the estimated cost of the agents, and
// changes the budgets.
type UsageService struct {
	d *Deps
}

// UsageData is a usage report with the sentences that go below it.
type UsageData struct {
	Report *api.UsageReport `json:"report"`
	// Notes tell what the numbers do not have, for example models with no
	// price. Show them with the numbers: a cost is only an estimate.
	Notes []string `json:"notes"`
}

// Report returns the usage. Empty parameters give all days, with one item
// for each sandbox.
func (s *UsageService) Report(ctx context.Context, p api.GetUsageParams) (*UsageData, error) {
	if p.By != nil && !p.By.Valid() {
		return nil, invalidf("the group must be sandbox, agent, model or day")
	}
	if p.Sandbox != nil {
		if err := checkID("sandbox", *p.Sandbox); err != nil {
			return nil, err
		}
	}
	rep, err := s.d.Client.Usage(ctx, &p)
	if err != nil {
		return nil, usageError(err)
	}
	notes := usage.Notes(rep)
	if notes == nil {
		notes = []string{}
	}
	return &UsageData{Report: rep, Notes: notes}, nil
}

// Budget returns the budget of a sandbox and its use.
func (s *UsageService) Budget(ctx context.Context, sandbox string) (*api.BudgetStatus, error) {
	if err := checkID("sandbox", sandbox); err != nil {
		return nil, err
	}
	st, err := s.d.Client.SandboxBudget(ctx, sandbox)
	return st, usageError(err)
}

// SetBudget gives a sandbox its own budget. A budget with no limit turns the
// budget of the settings off for the sandbox.
func (s *UsageService) SetBudget(ctx context.Context, sandbox string, b api.Budget) (*api.BudgetStatus, error) {
	if err := checkID("sandbox", sandbox); err != nil {
		return nil, err
	}
	var c config.Budget
	if b.Tokens != nil {
		c.Tokens = config.TokenCount(*b.Tokens)
	}
	if b.CostUsd != nil {
		c.CostUSD = *b.CostUsd
	}
	if b.Period != nil {
		c.Period = string(*b.Period)
	}
	if b.Action != nil {
		c.Action = string(*b.Action)
	}
	if err := c.Validate(""); err != nil {
		return nil, invalidf("the budget is not valid: %v", err)
	}
	st, err := s.d.Client.SetSandboxBudget(ctx, sandbox, b)
	return st, usageError(err)
}

// ResetBudget removes the budget of the sandbox itself, so that the budget
// of the settings applies.
func (s *UsageService) ResetBudget(ctx context.Context, sandbox string) (*api.BudgetStatus, error) {
	if err := checkID("sandbox", sandbox); err != nil {
		return nil, err
	}
	st, err := s.d.Client.ResetSandboxBudget(ctx, sandbox)
	return st, usageError(err)
}

// usageError explains the error of a daemon that does not know the usage
// endpoints.
func usageError(err error) error {
	if client.IsUnknownCall(err) {
		return &Error{Code: client.CodeNotImplemented, Message: "this version of the daemon counts no tokens", Hint: "Update the daemon, and start it again."}
	}
	return err
}
