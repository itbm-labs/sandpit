package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUsageSettings(t *testing.T) {
	load := func(text string) (Settings, error) {
		path := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	s, err := load("usage:\n  prices:\n    example-large*: {input: 4, output: 20, cache_read: 0.4}\n  budget: {tokens: 1.5M, cost_usd: 10, period: day, action: block}\n")
	if err != nil {
		t.Fatal(err)
	}
	if p := s.Usage.Prices["example-large*"]; p.Input != 4 || p.CacheRead == nil || *p.CacheRead != 0.4 || p.CacheWrite != nil {
		t.Errorf("price: %+v", p)
	}
	if b := s.Usage.Budget; b != (Budget{Tokens: 1_500_000, CostUSD: 10, Period: BudgetDay, Action: BudgetBlock}) || !b.Limited() {
		t.Errorf("budget: %+v", b)
	}
	if b := Defaults().Usage.Budget; b.Limited() || b.WithDefaults() != (Budget{Period: BudgetTotal, Action: BudgetAlert}) {
		t.Errorf("default budget: %+v", b)
	}
	for text, want := range map[string]string{
		"budget: {tokens: -5}":                "bad number of tokens",
		"budget: {tokens: 1.5}":               "bad number of tokens",
		"budget: {tokens: many}":              "bad number of tokens",
		"budget: {cost_usd: -1}":              "usage.budget.cost_usd",
		"budget: {cost_usd: .nan}":            "usage.budget.cost_usd",
		"budget: {period: week}":              "usage.budget.period",
		"budget: {action: stop}":              "usage.budget.action",
		"prices: {'a*b': {input: 1}}":         "is not the name of a model",
		"prices: {a: {input: 1, output: -1}}": `usage.prices["a"].output`,
	} {
		if _, err := load("usage: {" + text + "}\n"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", text, err, want)
		}
	}
}
