package config

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Usage configures the count of the tokens of the agents and its budget.
type Usage struct {
	// Prices maps a model to its prices. A name with "*" at the end stands
	// for each model that starts with it. These prices win over the price
	// table of Sandpit.
	Prices map[string]ModelPrice `yaml:"prices,omitempty" json:"prices,omitempty"`
	// Budget is the budget of each sandbox that has none of its own.
	Budget Budget `yaml:"budget,omitempty" json:"budget"`
}

// ModelPrice has the prices of a model in US dollars for one million tokens.
type ModelPrice struct {
	Input  float64 `yaml:"input" json:"input"`
	Output float64 `yaml:"output" json:"output"`
	// CacheRead is the price of the tokens from the cache of the provider.
	// Nil means Input.
	CacheRead *float64 `yaml:"cache_read,omitempty" json:"cache_read,omitempty"`
	// CacheWrite is the price of the tokens that go to the cache. Nil means
	// Input.
	CacheWrite *float64 `yaml:"cache_write,omitempty" json:"cache_write,omitempty"`
	// CacheWrite1h is CacheWrite for a cache time of one hour. Nil means
	// CacheWrite.
	CacheWrite1h *float64 `yaml:"cache_write_1h,omitempty" json:"cache_write_1h,omitempty"`
}

// Budget is a limit for the tokens or the money of a sandbox.
type Budget struct {
	// Tokens is the largest number of tokens, also those of the cache. 0
	// means no limit.
	Tokens TokenCount `yaml:"tokens,omitempty" json:"tokens,omitempty"`
	// CostUSD is the largest estimated cost in US dollars. 0 means no limit.
	CostUSD float64 `yaml:"cost_usd,omitempty" json:"cost_usd,omitempty"`
	// Period is BudgetDay, BudgetMonth or BudgetTotal. Empty means
	// BudgetTotal.
	Period string `yaml:"period,omitempty" json:"period,omitempty"`
	// Action is BudgetAlert or BudgetBlock. Empty means BudgetAlert.
	Action string `yaml:"action,omitempty" json:"action,omitempty"`
}

// The values of Budget.Period and Budget.Action.
const (
	// BudgetDay and BudgetMonth start again at midnight, and at the first
	// day of the month, in the time zone of the daemon.
	BudgetDay   = "day"
	BudgetMonth = "month"
	// BudgetTotal is the whole life of the sandbox.
	BudgetTotal = "total"

	// BudgetAlert tells the user and changes nothing.
	BudgetAlert = "alert"
	// BudgetBlock also refuses more requests to the model APIs.
	BudgetBlock = "block"
)

// Limits of the usage keys.
const (
	// MaxPrices is the largest number of usage.prices.
	MaxPrices = 512
	// maxPrice is the largest price for one million tokens.
	maxPrice = 100_000
	// MaxTokenCount and MaxBudgetCost are the largest limits of a budget.
	MaxTokenCount = 1_000_000_000_000_000
	MaxBudgetCost = 1_000_000_000
)

// Limited tells if the budget has a limit.
func (b Budget) Limited() bool { return b.Tokens > 0 || b.CostUSD > 0 }

// WithDefaults returns the budget with a period and an action.
func (b Budget) WithDefaults() Budget {
	if b.Period == "" {
		b.Period = BudgetTotal
	}
	if b.Action == "" {
		b.Action = BudgetAlert
	}
	return b
}

// Validate checks the budget. key is the name of the budget in the error,
// with a dot at the end, or empty.
func (b Budget) Validate(key string) error {
	if b.Tokens < 0 || b.Tokens > MaxTokenCount {
		return fmt.Errorf("%stokens must be from 0 to %d, not %d", key, int64(MaxTokenCount), int64(b.Tokens))
	}
	if !(b.CostUSD >= 0 && b.CostUSD <= MaxBudgetCost) { // also not a number
		return fmt.Errorf("%scost_usd must be from 0 to %d, not %v", key, MaxBudgetCost, b.CostUSD)
	}
	switch b.Period {
	case "", BudgetDay, BudgetMonth, BudgetTotal:
	default:
		return fmt.Errorf("%speriod must be %s, %s or %s, not %q", key, BudgetDay, BudgetMonth, BudgetTotal, shortText(b.Period))
	}
	switch b.Action {
	case "", BudgetAlert, BudgetBlock:
	default:
		return fmt.Errorf("%saction must be %s or %s, not %q", key, BudgetAlert, BudgetBlock, shortText(b.Action))
	}
	return nil
}

func (u Usage) validate() error {
	if len(u.Prices) > MaxPrices {
		return fmt.Errorf("usage.prices has %d entries; the limit is %d", len(u.Prices), MaxPrices)
	}
	if err := ValidatePrices("usage.prices", u.Prices); err != nil {
		return err
	}
	return u.Budget.Validate("usage.budget.")
}

// ValidatePrices checks a price table. key is its name in the error.
func ValidatePrices(key string, prices map[string]ModelPrice) error {
	for _, m := range slices.Sorted(maps.Keys(prices)) {
		if name := strings.TrimSuffix(m, "*"); m == "" || len(m) > 100 || strings.ContainsAny(name, "* \t\r\n") {
			return fmt.Errorf("%s[%q] is not the name of a model; use the name, or its start and \"*\"", key, shortText(m))
		}
		p := prices[m]
		for _, v := range []struct {
			key string
			v   *float64
		}{{"input", &p.Input}, {"output", &p.Output}, {"cache_read", p.CacheRead}, {"cache_write", p.CacheWrite}, {"cache_write_1h", p.CacheWrite1h}} {
			if v.v != nil && !(*v.v >= 0 && *v.v <= maxPrice) {
				return fmt.Errorf("%s[%q].%s must be from 0 to %d US dollars for one million tokens, not %v", key, m, v.key, maxPrice, *v.v)
			}
		}
	}
	return nil
}

// TokenCount is a number of tokens. In the settings, it can have the unit k,
// M or G, for example 20M.
type TokenCount int64

// ParseTokenCount reads "20000", "500k", "1.5M" or "2G".
func ParseTokenCount(s string) (TokenCount, error) {
	t := strings.TrimSpace(s)
	unit := 1.0
	if t != "" {
		switch t[len(t)-1] {
		case 'k', 'K':
			unit = 1e3
		case 'm', 'M':
			unit = 1e6
		case 'g', 'G':
			unit = 1e9
		}
	}
	if unit > 1 {
		t = t[:len(t)-1]
	}
	v, err := strconv.ParseFloat(t, 64)
	if v *= unit; err != nil || strings.Trim(t, "0123456789.") != "" || v > MaxTokenCount || v != math.Trunc(v) {
		return 0, fmt.Errorf("bad number of tokens %q; use for example 500k or 20M", shortText(s))
	}
	return TokenCount(v), nil
}

// UnmarshalYAML reads a number of tokens such as "20M".
func (c *TokenCount) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	v, err := ParseTokenCount(s)
	if err != nil {
		return atLine(n, err)
	}
	*c = v
	return nil
}
