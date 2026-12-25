package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
)

// warnPart is the part of a budget that gives the first alert.
const warnPart = 0.8

// Where a budget comes from.
const (
	// BudgetFromSandbox is the budget of the sandbox itself.
	BudgetFromSandbox = "sandbox"
	// BudgetFromSettings is usage.budget of the settings.
	BudgetFromSettings = "settings"
)

// BudgetStatus is the budget of a sandbox, and how much of it is used.
type BudgetStatus struct {
	config.Budget
	// From is BudgetFromSandbox or BudgetFromSettings.
	From string
	// Since and Until are the start and the end of the period. They are zero
	// for a budget of the whole life of the sandbox.
	Since, Until time.Time
	// UsedTokens and UsedCostUSD are the use in the period.
	UsedTokens  int64
	UsedCostUSD float64
	// Unpriced are the models that the cost does not have, because Sandpit
	// knows no price for them.
	Unpriced []string
}

// used returns the used part of the budget: 1 is all of it.
func (b BudgetStatus) used() float64 {
	part := 0.0
	if b.Tokens > 0 {
		part = float64(b.UsedTokens) / float64(b.Tokens)
	}
	if b.CostUSD > 0 {
		part = max(part, b.UsedCostUSD/b.CostUSD)
	}
	return part
}

// Exceeded tells that the sandbox used its budget.
func (b BudgetStatus) Exceeded() bool { return b.Limited() && b.used() >= 1 }

// Blocked tells that the gateway refuses more requests to the model APIs.
func (b BudgetStatus) Blocked() bool { return b.Action == config.BudgetBlock && b.Exceeded() }

// text tells the use of the limit that is used most, for example
// "20.1M of 20M tokens today".
func (b BudgetStatus) text() string {
	s := fmt.Sprintf("%s of %s tokens", FormatTokens(b.UsedTokens), FormatTokens(int64(b.Tokens)))
	if b.CostUSD > 0 && (b.Tokens == 0 || b.UsedCostUSD/b.CostUSD > float64(b.UsedTokens)/float64(b.Tokens)) {
		s = fmt.Sprintf("about $%.2f of $%.2f", b.UsedCostUSD, b.CostUSD)
	}
	switch b.Period {
	case config.BudgetDay:
		s += " today"
	case config.BudgetMonth:
		s += " this month"
	}
	return s
}

// until tells when the budget starts again.
func (b BudgetStatus) until() string {
	if b.Until.IsZero() {
		return "until you change the budget"
	}
	return "until " + b.Until.Format("2006-01-02 15:04")
}

// BudgetError is the error of a request of a sandbox that used its budget.
// Its text has no data of the guest.
type BudgetError struct {
	Sandbox string
	Status  BudgetStatus
}

func (e *BudgetError) Error() string {
	return fmt.Sprintf("Sandpit stopped this request: the sandbox %s used its budget (%s). Sandpit refuses requests to model APIs %s. To change the budget, run on the host: sandpit usage budget %s",
		e.Sandbox, e.Status.text(), e.Status.until(), e.Sandbox)
}

// spent is the use of the budget of one sandbox in one period.
type spent struct {
	period string
	start  time.Time
	tokens map[spentKey]Tokens
	level  int             // 1: the first alert was sent; 2: the last one
	told   map[string]bool // the models with an alert about a missing price
}

type spentKey struct{ model, billing string }

func (s *spent) add(model, billing string, t Tokens) {
	k := spentKey{model, billing}
	sum := s.tokens[k]
	sum.Add(t)
	s.tokens[k] = sum
}

// periodOf returns the start and the end of the period at now.
func periodOf(period string, now time.Time) (start, end time.Time) {
	y, m, d := now.Date()
	switch period {
	case config.BudgetDay:
		return time.Date(y, m, d, 0, 0, 0, 0, now.Location()), time.Date(y, m, d+1, 0, 0, 0, 0, now.Location())
	case config.BudgetMonth:
		return time.Date(y, m, 1, 0, 0, 0, 0, now.Location()), time.Date(y, m+1, 1, 0, 0, 0, 0, now.Location())
	}
	return time.Time{}, time.Time{}
}

// budgetLocked returns the budget of a sandbox: its own one, or the one of
// the settings. The caller holds s.mu.
func (s *Store) budgetLocked(id string) config.Budget {
	if b, ok := s.budgets[id]; ok {
		return b.WithDefaults()
	}
	return s.o.Settings().Budget.WithDefaults()
}

// spentLocked returns the use of the sandbox in the present period. At the
// first use, and in a new period, it reads the store. The caller holds s.mu.
func (s *Store) spentLocked(id string, b config.Budget, now time.Time) *spent {
	start, _ := periodOf(b.Period, now)
	if sp := s.spent[id]; sp != nil && sp.period == b.Period && sp.start.Equal(start) {
		return sp
	}
	sp := &spent{period: b.Period, start: start, tokens: map[spentKey]Tokens{}, told: map[string]bool{}}
	if err := s.each(start, s.memLocked(), func(r row) {
		if r.SandboxID == id {
			sp.add(r.Model, r.Billing, r.Tokens)
		}
	}); err != nil {
		s.o.Logger.Warn("cannot read the use of a budget", "error", err)
	}
	// The user knows about the use before now.
	sp.level = level(s.statusOf(sp, b, now).used())
	s.spent[id] = sp
	return sp
}

func level(used float64) int {
	switch {
	case used >= 1:
		return 2
	case used >= warnPart:
		return 1
	}
	return 0
}

// statusOf adds up the tokens and the cost.
func (s *Store) statusOf(sp *spent, b config.Budget, now time.Time) BudgetStatus {
	st := BudgetStatus{Budget: b}
	st.Since, st.Until = periodOf(b.Period, now)
	settings := s.o.Settings().Prices
	for k, t := range sp.tokens {
		st.UsedTokens += t.Total()
		if k.billing != BillingAPI || t.Total() == 0 {
			continue
		}
		if p, _, ok := price(k.model, settings, s.prices.Models); ok {
			st.UsedCostUSD += cost(t, p)
		} else {
			st.Unpriced = append(st.Unpriced, k.model)
		}
	}
	slices.Sort(st.Unpriced)
	return st
}

// lookLocked returns the alerts for a new use of the budget. The caller
// holds s.mu.
func (s *Store) lookLocked(name string, sp *spent, b config.Budget) []events.Alert {
	st := s.statusOf(sp, b, s.o.Now())
	details := func(kv ...string) map[string]string {
		m := map[string]string{"sandbox": name, "period": b.Period, "action": b.Action, "used_tokens": fmt.Sprint(st.UsedTokens)}
		if b.CostUSD > 0 {
			m["used_cost_usd"] = fmt.Sprintf("%.4f", st.UsedCostUSD)
		}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	var out []events.Alert
	if n := level(st.used()); n > sp.level {
		msg := fmt.Sprintf("The sandbox %s used %.0f%% of its budget (%s).", name, math.Floor(st.used()*100), st.text())
		if n == 2 {
			msg = fmt.Sprintf("The sandbox %s used its budget (%s).", name, st.text())
			if b.Action == config.BudgetBlock {
				msg += fmt.Sprintf(" Sandpit refuses its requests to model APIs %s.", st.until())
			}
		}
		msg += " To change the budget, run: sandpit usage budget " + name
		out = append(out, events.Alert{Kind: events.AlertUsageBudget, Message: msg, Details: details("used", fmt.Sprintf("%.2f", st.used()))})
		sp.level = n
	} else {
		sp.level = n // a larger budget
	}
	if b.CostUSD > 0 {
		for _, m := range st.Unpriced {
			if sp.told[m] {
				continue
			}
			sp.told[m] = true
			out = append(out, events.Alert{
				Kind:    events.AlertUsageBudget,
				Message: fmt.Sprintf("The cost budget of the sandbox %s does not count the model %s, because Sandpit has no price for it. Add the price to usage.prices in the settings file.", name, modelLabel(m)),
				Details: details("model", m),
			})
		}
	}
	return out
}

func modelLabel(m string) string {
	if m == "" {
		return "with no name"
	}
	return m
}

// Check returns a *BudgetError when the sandbox used its budget and the
// budget blocks.
func (s *Store) Check(sb Sandbox) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.budgetLocked(sb.ID)
	if !b.Limited() || b.Action != config.BudgetBlock {
		return nil
	}
	now := s.o.Now()
	if st := s.statusOf(s.spentLocked(sb.ID, b, now), b, now); st.Blocked() {
		return &BudgetError{Sandbox: sb.Name, Status: st}
	}
	return nil
}

// Budget returns the budget of a sandbox and its use. A budget with no limit
// still tells the use of the whole life of the sandbox.
func (s *Store) Budget(id string) BudgetStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.o.Now()
	b := s.budgetLocked(id)
	st := s.statusOf(s.spentLocked(id, b, now), b, now)
	st.From = BudgetFromSettings
	if _, ok := s.budgets[id]; ok {
		st.From = BudgetFromSandbox
	}
	return st
}

// SetBudget gives a sandbox its own budget. A budget with no limit turns the
// budget of the settings off for the sandbox.
func (s *Store) SetBudget(id string, b config.Budget) error {
	if err := b.Validate(""); err != nil {
		return err
	}
	return s.changeBudgets(func(m map[string]config.Budget) { m[id] = b.WithDefaults() })
}

// ResetBudget removes the budget of a sandbox itself, so that the one of the
// settings applies.
func (s *Store) ResetBudget(id string) error {
	return s.changeBudgets(func(m map[string]config.Budget) { delete(m, id) })
}

func (s *Store) changeBudgets(f func(map[string]config.Budget)) error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	s.mu.Lock()
	next := maps.Clone(s.budgets)
	s.mu.Unlock()
	f(next)
	data, err := json.MarshalIndent(budgetFile{Version: fileVersion, Sandboxes: next}, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFile(filepath.Join(s.dir, budgetsFile), append(data, '\n')); err != nil {
		return fmt.Errorf("write the budgets: %w", err)
	}
	s.mu.Lock()
	s.budgets = next
	s.mu.Unlock()
	return nil
}

type budgetFile struct {
	Version   int                      `json:"version"`
	Sandboxes map[string]config.Budget `json:"sandboxes"`
}

func (s *Store) loadBudgets() error {
	path := filepath.Join(s.dir, budgetsFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var f budgetFile
	if err == nil {
		err = json.Unmarshal(data, &f)
	}
	if err == nil && f.Version != fileVersion {
		err = fmt.Errorf("version %d is not known", f.Version)
	}
	for id, b := range f.Sandboxes {
		if err == nil {
			err = b.Validate(id + ": ")
		}
	}
	if err != nil {
		// A budget that is not there must not look like one that is.
		return fmt.Errorf("read the budgets of the sandboxes in %s: %w; correct or remove the file", path, err)
	}
	if f.Sandboxes != nil {
		s.budgets = f.Sandboxes
	}
	return nil
}

// Watch forgets the budget of each sandbox that the bus reports as removed,
// until ctx ends. The usage of the sandbox stays. Run it in a goroutine of
// its own.
func (s *Store) Watch(ctx context.Context, bus *events.Bus) {
	sub := bus.SubscribeBuffered(events.Filter{Types: []string{events.TypeSandboxState}}, 256)
	defer sub.Close()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-sub.C:
			if !ok {
				return
			}
			var d struct {
				ID    string `json:"id"`
				State string `json:"state"`
			}
			data, err := json.Marshal(ev.Data)
			if err != nil || json.Unmarshal(data, &d) != nil || d.State != "removed" {
				continue
			}
			s.mu.Lock()
			delete(s.spent, d.ID)
			_, own := s.budgets[d.ID]
			s.mu.Unlock()
			if own {
				if err := s.ResetBudget(d.ID); err != nil {
					s.o.Logger.Warn("cannot forget the budget of a removed sandbox", "error", err)
				}
			}
		}
	}
}

// FormatTokens writes a number of tokens in a short form, for example "950",
// "12.3k" or "4.6M".
func FormatTokens(n int64) string {
	v, unit := float64(n), ""
	for _, u := range []string{"k", "M", "G", "T"} {
		if v < 999.95 {
			break
		}
		v, unit = v/1000, u
	}
	if unit == "" {
		return fmt.Sprint(n)
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") + unit
}
