package usage

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/config"
)

// pricesFile is the price table of this version of Sandpit. Its comment
// tells the format.
//
//go:embed prices.yaml
var pricesFile []byte

// Prices is a price table.
type Prices struct {
	// Date is the day when somebody last compared the table with the pages
	// of the providers.
	Date string `yaml:"date"`
	// Models maps a model, or the start of its name and "*", to its prices.
	Models map[string]config.ModelPrice `yaml:"models"`
}

// ParsePrices reads a price table.
func ParsePrices(data []byte) (Prices, error) {
	var p Prices
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return Prices{}, fmt.Errorf("the price table is not valid: %w", err)
	}
	if _, err := time.Parse(time.DateOnly, p.Date); err != nil {
		return Prices{}, errors.New("the price table has no date")
	}
	return p, config.ValidatePrices("models", p.Models)
}

// DefaultPrices returns the price table of this version of Sandpit.
func DefaultPrices() Prices {
	p, err := ParsePrices(pricesFile)
	if err != nil {
		panic("usage: " + err.Error()) // a test reads the file
	}
	return p
}

// price returns the price of a model. The settings win over the table. The
// name of a model can have the name of its maker before a slash.
func price(model string, settings, table map[string]config.ModelPrice) (p config.ModelPrice, own, ok bool) {
	if model == "" {
		return p, false, false
	}
	names := []string{model}
	if i := strings.LastIndexByte(model, '/'); i >= 0 {
		names = append(names, model[i+1:])
	}
	for i, t := range []map[string]config.ModelPrice{settings, table} {
		for _, n := range names {
			if p, ok := lookup(n, t); ok {
				return p, i == 0, true
			}
		}
	}
	return p, false, false
}

// lookup finds the exact name, or the longest start of the name.
func lookup(model string, t map[string]config.ModelPrice) (config.ModelPrice, bool) {
	if p, ok := t[model]; ok {
		return p, true
	}
	best := ""
	for k := range t {
		start, ok := strings.CutSuffix(k, "*")
		if ok && strings.HasPrefix(model, start) && len(k) > len(best) {
			best = k
		}
	}
	p, ok := t[best]
	return p, ok
}

// cost returns the price of the tokens in US dollars.
func cost(t Tokens, p config.ModelPrice) float64 {
	or := func(v *float64, other float64) float64 {
		if v != nil {
			return *v
		}
		return other
	}
	write := or(p.CacheWrite, p.Input)
	sum := float64(t.Input)*p.Input +
		float64(t.Output)*p.Output +
		float64(t.CacheRead)*or(p.CacheRead, p.Input) +
		float64(t.CacheWrite-t.CacheWrite1h)*write +
		float64(t.CacheWrite1h)*or(p.CacheWrite1h, write)
	return sum / 1e6
}
