package usage

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/hosttest"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

type alertList []string

func (a *alertList) Alert(sandbox string, e events.Alert) {
	*a = append(*a, sandbox+": "+e.Message)
}

var (
	box1 = Sandbox{ID: "id1", Name: "shop", Agent: "claude"}
	box2 = Sandbox{ID: "id2", Name: "blog", Agent: "codex"}
	epA  = Endpoint{Provider: "anthropic", Format: FormatAnthropic, known: true}
	epO  = Endpoint{Provider: "openai", Format: FormatOpenAI, known: true}
)

func reply(model string, in, out int64) Answer {
	return Answer{Model: model, Tokens: Tokens{Input: in, Output: out}, Complete: true}
}

func openStore(t *testing.T, dir string, set *config.Usage, c *clock, al *alertList) *Store {
	t.Helper()
	s, err := Open(dir, Options{Settings: func() config.Usage { return *set }, Alerts: al, Now: c.now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func newClock() *clock {
	return &clock{time.Date(2026, 3, 10, 22, 30, 0, 0, time.FixedZone("test", 3*3600+1800))}
}

func TestReport(t *testing.T) {
	c, set, dir := newClock(), &config.Usage{}, t.TempDir()
	read := 0.5
	set.Prices = map[string]config.ModelPrice{"test-large*": {Input: 4, Output: 20, CacheRead: &read}, "test-large-9": {Input: 1000}}
	s := openStore(t, dir, set, c, &alertList{})
	big := reply("test-large-1", 1e6, 1e5)
	big.Tokens.CacheRead = 2e6
	s.Add(box1, epA, BillingAPI, big)
	s.Add(box1, epA, BillingAPI, Answer{Model: "test-large-1", Tokens: Tokens{Input: 5}})
	s.Add(box2, epO, BillingSubscription, reply("test-mini", 100, 10))
	c.t = c.t.Add(2 * time.Hour) // the next day in this time zone, but not in UTC
	s.Add(box2, epO, BillingAPI, reply("maker/test-large-1", 1e6, 0))
	s.Add(box2, epO, BillingAPI, reply("test-other", 50, 0))
	s.AddUnread(box1, "api.openai.com")
	s.AddUnread(box1, "example.com")
	s.Add(box1, Endpoint{Provider: ProviderOther, Format: FormatOpenAI}, BillingAPI, Answer{Model: "x"}) // not a model API
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, dir, set, c, &alertList{}) // the numbers survive

	get := func(q Query) Report {
		t.Helper()
		r, err := s.Report(q)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	short := func(r Report) (out []string) {
		for _, i := range append(r.Items, r.Total) {
			out = append(out, fmt.Sprintf("%s%s%s%s%s req=%d/%d total=%d sub=%d $%.2f %v", i.Sandbox, i.Agent, i.Provider, i.Model, i.Day, i.Requests, i.Incomplete, i.Tokens.Total(), i.SubscriptionTokens, i.CostUSD, i.Unpriced))
		}
		return out
	}
	total := " req=5/1 total=4100165 sub=110 $11.00 [test-other]"
	for _, tt := range []struct {
		q    Query
		want []string
	}{
		{Query{}, []string{"shopclaude req=2/1 total=3100005 sub=0 $7.00 []", "blogcodex req=3/0 total=1000160 sub=110 $4.00 [test-other]", total}},
		{Query{By: ByDay}, []string{"2026-03-10 req=3/1 total=3100115 sub=110 $7.00 []", "2026-03-11 req=2/0 total=1000050 sub=0 $4.00 [test-other]", total}},
		{Query{By: ByAgent, Sandbox: "blog"}, []string{"codex req=3/0 total=1000160 sub=110 $4.00 [test-other]", " req=3/0 total=1000160 sub=110 $4.00 [test-other]"}},
		{Query{By: ByModel, Sandbox: "id2", Since: c.t.Add(-10 * time.Minute)}, []string{"openaimaker/test-large-1 req=1/0 total=1000000 sub=0 $4.00 []", "openaitest-other req=1/0 total=50 sub=0 $0.00 [test-other]", " req=2/0 total=1000050 sub=0 $4.00 [test-other]"}},
	} {
		if got := short(get(tt.q)); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%+v:\n got %q\nwant %q", tt.q, got, tt.want)
		}
	}
	r := get(Query{})
	if want := []Unread{{"id1", "shop", "openai"}}; !reflect.DeepEqual(r.Unread, want) || r.PricesDate != "" {
		t.Errorf("unread %+v, date %q", r.Unread, r.PricesDate)
	}
	// A new price also changes the past, and the table has a date.
	set.Prices = nil
	s.prices = Prices{Date: "2026-01-02", Models: map[string]config.ModelPrice{"test-large-1": {Input: 1, Output: 1}}}
	if r := get(Query{}); math.Abs(r.Total.CostUSD-4.1) > 0.01 || r.PricesDate != "2026-01-02" {
		t.Errorf("cost %v, date %q", r.Total.CostUSD, r.PricesDate)
	}
}

func TestFilesOnDisk(t *testing.T) {
	c, set, dir := newClock(), &config.Usage{}, t.TempDir()
	for _, name := range []string{"2024-01-01.json", "2026-03-10.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{damaged"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := openStore(t, dir, set, c, &alertList{})
	for i := range maxModels + 20 {
		s.Add(box1, epO, BillingAPI, reply(fmt.Sprintf("made-up-%d", i), 1, 0))
	}
	if err := s.flush(); err != nil {
		t.Fatal(err)
	}
	list, _ := os.ReadDir(dir)
	var names []string
	for _, e := range list {
		names = append(names, e.Name())
	}
	// The old day is gone, and the damaged file of today is still there.
	if len(names) != 2 || names[0] != "2026-03-10.json" || !strings.HasPrefix(names[1], "2026-03-10.json.damaged") {
		t.Errorf("files: %q", names)
	}
	hosttest.CheckMode(t, filepath.Join(dir, "2026-03-10.json"), 0o600)
	r, err := s.Report(Query{By: ByModel})
	if err != nil || len(r.Items) != maxModels+1 || r.Total.Requests != maxModels+20 {
		t.Errorf("%d models, %d requests, %v", len(r.Items), r.Total.Requests, err)
	}
	// Only the present day stays in memory.
	c.t = c.t.AddDate(0, 0, 1)
	s.Add(box1, epO, BillingAPI, reply("test-mini", 1, 0))
	if err := s.flush(); err != nil || len(s.days) != 1 {
		t.Errorf("%d days in memory, %v", len(s.days), err)
	}
	if r, _ := s.Report(Query{}); r.Total.Requests != maxModels+21 {
		t.Errorf("%d requests", r.Total.Requests)
	}
}

func TestBudget(t *testing.T) {
	c, set, dir, al := newClock(), &config.Usage{}, t.TempDir(), &alertList{}
	set.Budget = config.Budget{Tokens: 1000, Period: config.BudgetDay, Action: config.BudgetBlock}
	s := openStore(t, dir, set, c, al)
	use := func(n int64) { s.Add(box1, epA, BillingSubscription, reply("test-large-1", n, 0)) }
	alerts := func(want ...string) {
		t.Helper()
		if len(*al) != len(want) {
			t.Fatalf("alerts: %q, want %q", *al, want)
		}
		for i, w := range want {
			if !strings.HasPrefix((*al)[i], w) {
				t.Errorf("alert %q, want %q", (*al)[i], w)
			}
		}
		*al = nil
	}
	use(790)
	alerts()
	use(110)
	alerts("shop: The sandbox shop used 90% of its budget (900 of 1k tokens today). To change")
	use(50)
	alerts()
	if err := s.Check(box1); err != nil {
		t.Fatalf("a budget that is not used blocks: %v", err)
	}
	use(100)
	alerts("shop: The sandbox shop used its budget (1.1k of 1k tokens today). Sandpit refuses its requests to model APIs until 2026-03-11 00:00.")
	use(100)
	alerts()
	var be *BudgetError
	if err := s.Check(box1); !errors.As(err, &be) || !strings.HasSuffix(err.Error(), "until 2026-03-11 00:00. To change the budget, run on the host: sandpit usage budget shop") {
		t.Fatalf("Check: %v", err)
	}
	if err := s.Check(box2); err != nil {
		t.Errorf("the budget of one sandbox blocks another one: %v", err)
	}

	// A restart keeps the use, and does not tell the user again.
	_ = s.Close()
	s = openStore(t, dir, set, c, al)
	if err := s.Check(box1); err == nil {
		t.Error("a restart of the daemon forgets the use")
	}
	use(1)
	alerts()

	// The budget of the sandbox wins, also after a restart. The use before
	// it counts.
	if err := s.SetBudget("id1", config.Budget{Tokens: 1300, Action: config.BudgetBlock}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s = openStore(t, dir, set, c, al)
	if st := s.Budget("id1"); st.From != BudgetFromSandbox || st.UsedTokens != 1151 || st.Period != config.BudgetTotal || st.Blocked() {
		t.Errorf("status: %+v", st)
	}
	if err := s.SetBudget("id1", config.Budget{Action: "stop"}); err == nil {
		t.Error("a bad action is accepted")
	}
	// No limit turns the budget of the settings off.
	if err := s.SetBudget("id1", config.Budget{}); err != nil || s.Check(box1) != nil {
		t.Errorf("a budget with no limit blocks: %v", err)
	}
	use(5) // counts also with no limit
	if err := s.ResetBudget("id1"); err != nil {
		t.Fatal(err)
	}
	if st := s.Budget("id1"); st.From != BudgetFromSettings || st.UsedTokens != 1156 || !st.Blocked() {
		t.Errorf("status: %+v", st)
	}
	c.t = c.t.Add(3 * time.Hour)
	if err := s.Check(box1); err != nil {
		t.Errorf("the budget blocks on the next day: %v", err)
	}
	alerts()
	use(1000)
	alerts("shop: The sandbox shop used its budget")
}

// TestAddTogether adds answers of one sandbox at the same time while its
// budget gives an alert. The race detector looks at the rows.
func TestAddTogether(t *testing.T) {
	al := &countAlerts{}
	set := config.Usage{Budget: config.Budget{Tokens: 1}}
	s, err := Open(t.TempDir(), Options{Settings: func() config.Usage { return set }, Alerts: al})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for i := range 20 {
		box := Sandbox{ID: fmt.Sprint("id", i), Name: "shop", Agent: "claude"}
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() { s.Add(box, epA, BillingAPI, reply("test-large-1", 10, 1)) })
		}
		wg.Wait()
	}
	if n := al.n.Load(); n != 20 {
		t.Errorf("%d alerts, want one for each sandbox", n)
	}
}

// countAlerts counts the alerts of more than one goroutine.
type countAlerts struct{ n atomic.Int64 }

func (c *countAlerts) Alert(string, events.Alert) { c.n.Add(1) }

func TestCostBudget(t *testing.T) {
	c, set, al := newClock(), &config.Usage{}, &alertList{}
	set.Prices = map[string]config.ModelPrice{"test-large-1": {Input: 10}}
	set.Budget = config.Budget{CostUSD: 2, Tokens: 1e9}
	s := openStore(t, t.TempDir(), set, c, al)
	s.Add(box1, epA, BillingSubscription, reply("test-large-1", 1e6, 0)) // costs nothing
	s.Add(box1, epA, BillingAPI, reply("test-new", 10, 0))
	s.Add(box1, epA, BillingAPI, reply("test-new", 10, 0))
	s.Add(box1, epA, BillingAPI, reply("test-large-1", 250_000, 0))
	if len(*al) != 2 || !strings.Contains((*al)[0], "does not count the model test-new, because Sandpit has no price for it") ||
		!strings.Contains((*al)[1], "used its budget (about $2.50 of $2.00). To change") {
		t.Errorf("alerts: %q", *al)
	}
	if err := s.Check(box1); err != nil {
		t.Errorf("a budget that only alerts blocks: %v", err)
	}
}

func TestDamagedBudgets(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, budgetsFile), []byte(`{"version":1,"sandboxes":{"a":{"action":"nothing"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, Options{}); err == nil || !strings.Contains(err.Error(), "correct or remove the file") {
		t.Errorf("Open: %v", err)
	}
}

func TestDefaultPrices(t *testing.T) {
	p, err := ParsePrices(pricesFile)
	if err != nil || p.Date == "" {
		t.Errorf("%+v, %v", p, err)
	}
	for _, bad := range []string{"", "models: {}", "date: 2026-01-01\nmodels: {a: {input: -1}}", "date: 2026-01-01\nmodels: {'a*b': {input: 1}}", "date: 2026-01-01\nmodel: {}"} {
		if _, err := ParsePrices([]byte(bad)); err == nil {
			t.Errorf("the table %q is accepted", bad)
		}
	}
}

func TestFormatTokens(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1k", 12345: "12.3k", 999_960: "1M", 4_600_000: "4.6M", 2e9: "2G"} {
		if got := FormatTokens(n); got != want {
			t.Errorf("%d: got %q, want %q", n, got, want)
		}
	}
}
