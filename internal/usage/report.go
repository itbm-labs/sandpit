package usage

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The groups of a Report.
const (
	BySandbox = "sandbox"
	ByAgent   = "agent"
	ByModel   = "model"
	ByDay     = "day"
)

// Query selects the numbers of a Report.
type Query struct {
	// Since is the first hour. Zero means all.
	Since time.Time
	// Sandbox is the ID or the name of a sandbox. A name also selects the
	// removed sandboxes with this name. Empty means all.
	Sandbox string
	// By is the group of an item: BySandbox (also for ""), ByAgent, ByModel
	// or ByDay.
	By string
}

// Item is the usage of one group. The fields of the other groups are empty.
type Item struct {
	SandboxID, Sandbox string
	Agent              string
	Provider, Model    string
	Day                string // for example "2026-01-31"

	// Requests are the requests with an answer. Incomplete of them had no
	// numbers, or not the last ones.
	Requests, Incomplete int64
	Tokens               Tokens
	// SubscriptionTokens is the part of Tokens that a subscription paid.
	SubscriptionTokens int64
	// CostUSD is the estimate for the requests with an API key. Priced tells
	// that at least one of them has a price.
	CostUSD float64
	Priced  bool
	// Unpriced are the models that have no price, so that CostUSD does not
	// count them.
	Unpriced []string
}

// Unread tells that a sandbox used a provider whose numbers Sandpit cannot
// read.
type Unread struct{ SandboxID, Sandbox, Provider string }

// Report is the answer to a Query.
type Report struct {
	Items []Item
	Total Item
	// PricesDate is the date of the price table when a cost comes from it.
	PricesDate string
	Unread     []Unread
}

// Report adds the usage up.
func (s *Store) Report(q Query) (Report, error) {
	s.mu.Lock()
	mem := s.memLocked()
	s.mu.Unlock()

	var rep Report
	prices := s.o.Settings().Prices
	items := map[string]*Item{}
	unread := map[Unread]bool{}
	loc := s.o.Now().Location()
	err := s.each(q.Since, mem, func(r row) {
		if q.Sandbox != "" && q.Sandbox != r.SandboxID && q.Sandbox != r.Sandbox {
			return
		}
		if r.Unread > 0 {
			unread[Unread{r.SandboxID, r.Sandbox, r.Provider}] = true
		}
		if r.Requests == 0 {
			return
		}
		var it Item
		var key string
		switch q.By {
		case ByAgent:
			it.Agent, key = r.Agent, r.Agent
		case ByModel:
			it.Provider, it.Model, key = r.Provider, r.Model, r.Provider+" "+r.Model
		case ByDay:
			it.Day = time.Unix(r.Hour, 0).In(loc).Format(time.DateOnly)
			key = it.Day
		default:
			it.SandboxID, key = r.SandboxID, r.SandboxID
		}
		p := items[key]
		if p == nil {
			p = &it
			items[key] = p
		}
		if p.SandboxID != "" {
			p.Sandbox, p.Agent = r.Sandbox, r.Agent // the last ones
		}
		for _, i := range []*Item{p, &rep.Total} {
			i.Requests += r.Requests
			i.Incomplete += r.Incomplete
			i.Tokens.Add(r.Tokens)
		}
		if r.Tokens.Total() == 0 {
			return
		}
		if r.Billing != BillingAPI {
			p.SubscriptionTokens += r.Tokens.Total()
			rep.Total.SubscriptionTokens += r.Tokens.Total()
			return
		}
		mp, own, ok := price(r.Model, prices, s.prices.Models)
		for _, i := range []*Item{p, &rep.Total} {
			if ok {
				i.CostUSD, i.Priced = i.CostUSD+cost(r.Tokens, mp), true
			} else if !slices.Contains(i.Unpriced, r.Model) {
				i.Unpriced = append(i.Unpriced, r.Model)
			}
		}
		if ok && !own {
			rep.PricesDate = s.prices.Date
		}
	})
	if err != nil {
		return Report{}, err
	}
	for _, i := range items {
		slices.Sort(i.Unpriced)
		rep.Items = append(rep.Items, *i)
	}
	slices.Sort(rep.Total.Unpriced)
	slices.SortFunc(rep.Items, func(a, b Item) int {
		return cmp.Or(strings.Compare(a.Day, b.Day), cmp.Compare(b.Tokens.Total(), a.Tokens.Total()),
			strings.Compare(a.Sandbox+a.Agent+a.Provider+a.Model+a.SandboxID, b.Sandbox+b.Agent+b.Provider+b.Model+b.SandboxID))
	})
	for u := range unread {
		rep.Unread = append(rep.Unread, u)
	}
	slices.SortFunc(rep.Unread, func(a, b Unread) int {
		return cmp.Or(strings.Compare(a.Sandbox, b.Sandbox), strings.Compare(a.SandboxID, b.SandboxID), strings.Compare(a.Provider, b.Provider))
	})
	return rep, nil
}

// FormatCost writes the cost of an item for a table. cost is nil when no
// request has a price. unpriced tells that some tokens have no price, and
// subscription that a subscription paid some of them.
func FormatCost(cost *float64, unpriced, subscription bool) string {
	switch {
	case cost != nil:
		s := fmt.Sprintf("$%.2f", *cost)
		if *cost > 0 && *cost < 0.005 {
			s = "<$0.01"
		}
		if unpriced {
			s += " + ?"
		}
		return s
	case unpriced:
		return "no price"
	case subscription:
		return "subscription"
	}
	return "-"
}

// Reads tells if Sandpit can read the numbers of the provider name when the gateway
// decrypts its traffic.
func Reads(name string) bool {
	return slices.ContainsFunc(providers, func(p provider) bool { return p.name == name && !p.opaque })
}
