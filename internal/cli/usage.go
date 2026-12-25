package cli

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/usage"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// sandpit usage: the tokens and the estimated cost of the agents
// (internal/usage).

func (a *app) usageCmd() *cobra.Command {
	var since, by, sandbox string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "usage",
		Short: "Show the tokens and the estimated cost of the agents",
		Long: `Usage shows how many tokens the agents used, and what they cost.

The gateway of Sandpit counts the tokens in the answers of the model APIs. It
stores only numbers and names, and no text of a request or an answer. The
numbers stay after you remove a sandbox. INPUT has no tokens of the cache of
the provider, and OUTPUT includes the reasoning.

COST is an estimate. It comes from the price table of Sandpit and from
usage.prices in settings.yaml. The invoice of the provider can be different.
A request with the login of a subscription has tokens and no cost.

--since takes a time such as 24h or 7d, a date such as 2026-01-31, or "all".
Sandpit counts in whole hours and keeps the numbers for 400 days.`,
		Example: `  sandpit usage
  sandpit usage --since 24h --by model
  sandpit usage --by day --sandbox claude-my-app
  sandpit usage --since all --json`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p := &api.GetUsageParams{}
			if by != "" {
				g := api.UsageGroup(by)
				if !g.Valid() {
					return usagef(cmd, "--by must be sandbox, agent, model or day, not %q", by)
				}
				p.By = &g
			}
			from, err := usageSince(since, time.Now())
			if err != nil {
				return usagef(cmd, "--since: %v", err)
			}
			if !from.IsZero() {
				p.Since = &from
			}
			if sandbox != "" {
				p.Sandbox = &sandbox
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			rep, err := c.Usage(cmd.Context(), p)
			if err != nil {
				return noUsageError(err)
			}
			if asJSON || a.jsonOut() {
				return a.printJSON(rep)
			}
			return a.printUsage(rep)
		},
	}
	cmd.Flags().StringVar(&since, "since", "30d", "the start of the time: 24h, 7d, a date such as 2026-01-31, or all")
	cmd.Flags().StringVar(&by, "by", "sandbox", "one line for each: sandbox, agent, model or day")
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "count only this sandbox (a name or an ID; the sandbox can be removed already)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the usage as JSON (the same as --format json)")
	cmd.AddCommand(a.usageBudgetCmd())
	return cmd
}

// noUsageError explains the error of a daemon that does not know the usage
// endpoints.
func noUsageError(err error) error {
	if client.IsUnknownCall(err) {
		return &cmdError{msg: "this version of the daemon counts no tokens", hint: "Update the daemon, and start it again."}
	}
	return err
}

// usageSince reads the value of --since. Zero means all.
func usageSince(s string, now time.Time) (time.Time, error) {
	if s == "" || s == "all" {
		return time.Time{}, nil
	}
	if d, err := parseAge(s); err == nil {
		return now.Add(-d), nil
	}
	t, err := parseSince(s, now)
	if err != nil {
		return time.Time{}, errors.New("use a time such as 24h or 7d, a date such as 2026-01-31, or all")
	}
	return t, nil
}

// usageName returns the cells of the group of an item.
func usageName(by api.UsageGroup, i api.UsageItem) []string {
	switch by {
	case api.UsageGroupAgent:
		return []string{str(i.Agent)}
	case api.UsageGroupModel:
		if str(i.Model) == "" {
			return []string{"(no name)", str(i.Provider)}
		}
		return []string{str(i.Model), str(i.Provider)}
	case api.UsageGroupDay:
		return []string{str(i.Day)}
	}
	name := str(i.Sandbox)
	if i.Removed != nil && *i.Removed {
		name += " (removed)"
	}
	return []string{name, str(i.Agent)}
}

func (a *app) printUsage(rep *api.UsageReport) error {
	if len(rep.Items) == 0 {
		a.infof("No usage. Sandpit counts the tokens when an agent in a sandbox gets answers from a model.")
		a.usageNotes(rep)
		return nil
	}
	head := map[api.UsageGroup][]string{
		api.UsageGroupAgent: {"AGENT"}, api.UsageGroupModel: {"MODEL", "PROVIDER"}, api.UsageGroupDay: {"DAY"},
	}[rep.By]
	if head == nil {
		head = []string{"SANDBOX", "AGENT"}
	}
	t := newTable(a.out, append(head, "REQUESTS", "INPUT", "OUTPUT", "CACHE READ", "CACHE WRITE", "TOTAL", "COST")...)
	row := func(name []string, i api.UsageItem) {
		n := usage.FormatTokens
		cost := usage.FormatCost(i.CostUsd, i.UnpricedModels != nil && len(*i.UnpricedModels) > 0, i.SubscriptionTokens > 0)
		t.row(append(name, fmt.Sprint(i.Requests), n(i.Tokens.Input), n(i.Tokens.Output), n(i.Tokens.CacheRead), n(i.Tokens.CacheWrite), n(i.Tokens.Total), cost)...)
	}
	for _, i := range rep.Items {
		row(usageName(rep.By, i), i)
	}
	if len(rep.Items) > 1 {
		row(append([]string{"TOTAL"}, make([]string, len(head)-1)...), rep.Total)
	}
	if err := t.flush(); err != nil {
		return err
	}
	a.usageNotes(rep)
	return nil
}

// usageNotes tells what the numbers do not have.
func (a *app) usageNotes(rep *api.UsageReport) {
	if a.quiet {
		return
	}
	for _, n := range usage.Notes(rep) {
		a.infof("%s", clean(n))
	}
}

func (a *app) usageBudgetCmd() *cobra.Command {
	var tokens, period, action string
	var cost float64
	var none, reset bool
	cmd := &cobra.Command{
		Use:   "budget NAME",
		Short: "Show or change the budget of a sandbox",
		Long: `Budget shows the budget of a sandbox and its use. With an option, it changes
the budget.

A budget has a limit for the tokens, for the estimated cost, or for both. The
tokens include those of the cache. Sandpit sends an alert when the agent used
80% and 100% of the budget. With --action block, Sandpit then also refuses
more requests to the model APIs, and the agent shows the reason. An answer
that already started goes on, so the use can be a bit over the budget.

A cost budget counts only requests with an API key and a known price. For the
login of a subscription, use --tokens.

An option changes only its part of the budget. The budget of a sandbox wins
over usage.budget in settings.yaml, which applies to each other sandbox.`,
		Example: `  sandpit usage budget claude-my-app
  sandpit usage budget claude-my-app --tokens 20M --period day
  sandpit usage budget claude-my-app --cost 10 --action block
  sandpit usage budget claude-my-app --none`,
		Args:              exactArgs(1, "one sandbox NAME"),
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			fs := cmd.Flags()
			change := fs.Changed("tokens") || fs.Changed("cost") || fs.Changed("period") || fs.Changed("action")
			if none && reset || (none || reset) && change {
				return usagef(cmd, "--none and --reset work only alone")
			}
			var limit config.TokenCount
			if fs.Changed("tokens") {
				var err error
				if limit, err = config.ParseTokenCount(tokens); err != nil {
					return usagef(cmd, "--tokens: %v", err)
				}
			}
			if err := (config.Budget{Tokens: limit, CostUSD: cost, Period: period, Action: action}).Validate("--"); err != nil {
				return usagef(cmd, "%s", strings.Replace(err.Error(), "--cost_usd", "--cost", 1))
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx, name := cmd.Context(), args[0]
			var st *api.BudgetStatus
			switch {
			case none:
				st, err = c.SetSandboxBudget(ctx, name, api.Budget{})
			case reset:
				st, err = c.ResetSandboxBudget(ctx, name)
			default:
				st, err = c.SandboxBudget(ctx, name)
				if err != nil || !change {
					break
				}
				b := st.Budget
				if fs.Changed("tokens") {
					b.Tokens = ptr(int64(limit))
				}
				if fs.Changed("cost") {
					b.CostUsd = &cost
				}
				if period != "" {
					b.Period = ptr(api.BudgetPeriod(period))
				}
				if action != "" {
					b.Action = ptr(api.BudgetAction(action))
				}
				st, err = c.SetSandboxBudget(ctx, name, b)
			}
			if err != nil {
				return noUsageError(err)
			}
			if a.jsonOut() {
				return a.printJSON(st)
			}
			return a.printBudget(name, st)
		},
	}
	fs := cmd.Flags()
	fs.StringVar(&tokens, "tokens", "", "the largest number of tokens, for example 500k or 20M; 0 means no limit")
	fs.Float64Var(&cost, "cost", 0, "the largest estimated cost in US dollars; 0 means no limit")
	fs.StringVar(&period, "period", "", "when the budget starts again: day, month or total (never)")
	fs.StringVar(&action, "action", "", "what happens after the budget: alert or block")
	fs.BoolVar(&none, "none", false, "no budget for this sandbox, also when the settings have one")
	fs.BoolVar(&reset, "reset", false, "use the budget of the settings again")
	return cmd
}

func (a *app) printBudget(name string, st *api.BudgetStatus) error {
	t := newTable(a.out, "SANDBOX", "TOKENS", "COST", "PERIOD", "ACTION", "FROM", "STATE")
	limit := func(used, max string, on bool) string {
		if !on {
			max = "no limit"
		}
		return used + " of " + max
	}
	b := st.Budget
	tokens, cost := int64(0), 0.0
	if b.Tokens != nil {
		tokens = *b.Tokens
	}
	if b.CostUsd != nil {
		cost = *b.CostUsd
	}
	state := "ok"
	switch {
	case st.Blocked:
		state = "blocked"
	case st.Exceeded:
		state = "used"
	case !st.Limited:
		state = "no budget"
	}
	period, action := "", ""
	if b.Period != nil {
		period = string(*b.Period)
	}
	if b.Action != nil && st.Limited {
		action = string(*b.Action)
	}
	t.row(name, limit(usage.FormatTokens(st.UsedTokens), usage.FormatTokens(tokens), tokens > 0),
		limit(fmt.Sprintf("$%.2f", st.UsedCostUsd), fmt.Sprintf("$%.2f", cost), cost > 0), period, action, string(st.Source), state)
	if err := t.flush(); err != nil {
		return err
	}
	if st.Until != nil && st.Limited {
		a.infof("The budget starts again at %s.", st.Until.Local().Format("2006-01-02 15:04"))
	}
	if cost > 0 && len(st.UnpricedModels) > 0 {
		a.warnf("the cost budget does not count these models, because Sandpit has no price for them: %s. Add their prices to usage.prices in settings.yaml, or use --tokens.", clean(strings.Join(st.UnpricedModels, ", ")))
	}
	return nil
}
