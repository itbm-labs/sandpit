// Package usage counts the tokens of the agents, and estimates their cost.
//
// The gateway gives each answer of a model API to NewBody or NewSocket.
// These read the token numbers from the stream while it goes to the guest,
// with a parser that keeps no text (scan.go, answer.go). Detect knows the
// APIs. A Store adds the numbers up for each hour, sandbox, agent, provider
// and model, and keeps them in one file for each day. It also keeps the
// budgets of the sandboxes, and tells the gateway when a sandbox used its
// budget.
//
// The store holds only numbers and names: of sandboxes, agents, providers and
// models. It never holds a prompt, an answer, a path or a credential.
//
// A cost is an estimate. It comes from the tokens and a price table when
// somebody asks for it (prices.go), so a new price also changes the cost of
// the past.
package usage

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
)

const (
	// flushDelay is the time between a change and its write to the disk. A
	// crash of the daemon loses at most this time.
	flushDelay = 5 * time.Second
	// keepDays is the age of the oldest day file.
	keepDays = 400
	// maxDayFile is the largest day file that the store reads.
	maxDayFile = 64 << 20
	// maxModels is the largest number of models of one sandbox on one day.
	// A server that the guest selected can make up names.
	maxModels = 100

	dayFileEnd  = ".json"
	budgetsFile = "budgets.json"
	fileVersion = 1
)

// Sandbox names the sandbox of a request.
type Sandbox struct{ ID, Name, Agent string }

// rowKey selects a row of a day.
type rowKey struct {
	Hour      int64  `json:"hour"` // the start of the hour, in Unix seconds
	SandboxID string `json:"sandbox_id"`
	Agent     string `json:"agent,omitempty"`
	Provider  string `json:"provider"`
	Model     string `json:"model,omitempty"`
	Billing   string `json:"billing,omitempty"`
}

// counts are the numbers of a row.
type counts struct {
	// Requests are the requests with an answer.
	Requests int64 `json:"requests,omitempty"`
	// Incomplete are the requests whose answer had no numbers, or not the
	// last ones.
	Incomplete int64 `json:"incomplete,omitempty"`
	// Unread are the connections and requests to a model API that the
	// gateway cannot read.
	Unread int64 `json:"unread,omitempty"`
	Tokens
}

func (c *counts) add(o counts) {
	c.Requests += o.Requests
	c.Incomplete += o.Incomplete
	c.Unread += o.Unread
	c.Tokens.Add(o.Tokens)
}

// row is one line of a day file.
type row struct {
	rowKey
	// Sandbox is the name of the sandbox.
	Sandbox string `json:"sandbox"`
	counts
}

func (r row) valid() bool {
	t := r.Tokens
	for _, n := range []int64{r.Requests, r.Incomplete, r.Unread, t.Input, t.Output, t.CacheRead, t.CacheWrite, t.CacheWrite1h, t.Reasoning} {
		if n < 0 || n > 1<<53 {
			return false
		}
	}
	return r.SandboxID != ""
}

type dayFile struct {
	Version int   `json:"version"`
	Rows    []row `json:"rows"`
}

// day has the rows of one day (UTC) in memory.
type day struct {
	rows  map[rowKey]*row
	dirty bool
}

// Options configure Open.
type Options struct {
	// Settings returns the usage settings now.
	Settings func() config.Usage
	// Alerts gets the alerts of the budgets. *events.Bus satisfies it.
	Alerts interface {
		Alert(sandbox string, a events.Alert)
	}
	Logger *slog.Logger
	// Now returns the time. Nil means time.Now.
	Now func() time.Time
}

// Store adds the tokens up. Its methods are safe for concurrent use.
type Store struct {
	dir    string
	o      Options
	prices Prices

	flushMu sync.Mutex // orders the writes of the files

	mu      sync.Mutex
	days    map[string]*day
	budgets map[string]config.Budget
	spent   map[string]*spent
	timer   *time.Timer
	closed  bool
}

// Open opens the store in dir, and makes the folder if necessary.
func Open(dir string, o Options) (*Store, error) {
	if o.Settings == nil {
		o.Settings = func() config.Usage { return config.Usage{} }
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("make the folder of the usage: %w", err)
	}
	s := &Store{dir: dir, o: o, prices: DefaultPrices(), days: map[string]*day{}, budgets: map[string]config.Budget{}, spent: map[string]*spent{}}
	if err := s.loadBudgets(); err != nil {
		return nil, err
	}
	s.prune()
	return s, nil
}

// Close writes the last numbers.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.mu.Unlock()
	return s.flush()
}

// Add counts one request with the answer a.
func (s *Store) Add(sb Sandbox, e Endpoint, billing string, a Answer) {
	if e.Format == FormatNone {
		s.add(row{rowKey: rowKey{SandboxID: sb.ID, Agent: sb.Agent, Provider: e.Provider}, Sandbox: sb.Name, counts: counts{Unread: 1}})
		return
	}
	if !e.known && a.Tokens.Total() == 0 {
		return // the path looks like a model API, but the answer does not
	}
	c := counts{Requests: 1, Tokens: a.Tokens}
	if !a.Complete {
		c.Incomplete = 1
	}
	s.add(row{
		rowKey:  rowKey{SandboxID: sb.ID, Agent: sb.Agent, Provider: e.Provider, Model: cmp.Or(a.Model, e.Model), Billing: billing},
		Sandbox: sb.Name, counts: c,
	})
}

// AddUnread counts a connection to host that the gateway does not decrypt,
// when host is a model API.
func (s *Store) AddUnread(sb Sandbox, host string) {
	if p := ProviderOf(host); p != "" {
		s.Add(sb, Endpoint{Provider: p}, "", Answer{})
	}
}

func (s *Store) add(r row) {
	if r.SandboxID == "" {
		return
	}
	now := s.o.Now()
	r.Hour = time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), 0, 0, 0, now.Location()).Unix()

	s.mu.Lock()
	// The state of the budget comes first: it must not have the new row.
	b := s.budgetLocked(r.SandboxID)
	sp := s.spent[r.SandboxID]
	if b.Limited() {
		sp = s.spentLocked(r.SandboxID, b, now)
	}
	d := s.dayLocked(dayOf(r.Hour))
	if _, ok := d.rows[r.rowKey]; !ok && r.Model != "" && d.models(r.SandboxID, r.Model) >= maxModels {
		r.Model = ""
	}
	if old := d.rows[r.rowKey]; old != nil {
		old.Sandbox = r.Sandbox
		old.add(r.counts)
	} else {
		// The row of the map changes with the next request, and the alerts
		// below use r with no lock.
		own := r
		d.rows[r.rowKey] = &own
	}
	d.dirty = true
	if s.timer == nil && !s.closed {
		s.timer = time.AfterFunc(flushDelay, func() {
			if err := s.flush(); err != nil {
				s.o.Logger.Warn("cannot write the usage of the agents", "error", err)
			}
		})
	}
	var alerts []events.Alert
	if sp != nil {
		sp.add(r.Model, r.Billing, r.Tokens)
	}
	if b.Limited() {
		alerts = s.lookLocked(r.Sandbox, sp, b)
	}
	s.mu.Unlock()

	for _, a := range alerts {
		s.o.Logger.Warn("usage: "+a.Message, "sandbox", r.Sandbox)
		if s.o.Alerts != nil {
			s.o.Alerts.Alert(r.Sandbox, a)
		}
	}
}

// models counts the models of a sandbox, without model.
func (d *day) models(sandbox, model string) int {
	seen := map[string]bool{}
	for k := range d.rows {
		if k.SandboxID == sandbox && k.Model != model {
			seen[k.Model] = true
		}
	}
	return len(seen)
}

// dayOf returns the name of the day of an hour.
func dayOf(hour int64) string { return time.Unix(hour, 0).UTC().Format(time.DateOnly) }

// dayLocked returns the rows of a day. It reads the file of the day at the
// first use. The caller holds s.mu.
func (s *Store) dayLocked(name string) *day {
	if d := s.days[name]; d != nil {
		return d
	}
	d := &day{rows: map[rowKey]*row{}}
	path := filepath.Join(s.dir, name+dayFileEnd)
	rows, err := readDay(path)
	if err != nil {
		// Keep the file: the next write would replace it.
		s.o.Logger.Warn("a usage file is damaged; Sandpit starts a new one", "path", path, "error", err)
		_ = os.Rename(path, path+".damaged")
	}
	for _, r := range rows {
		d.rows[r.rowKey] = &r
	}
	s.days[name] = d
	return d
}

// readDay reads a day file. A file that does not exist has no rows.
func readDay(path string) ([]row, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxDayFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxDayFile {
		return nil, errors.New("the file is too large")
	}
	var df dayFile
	if err := json.Unmarshal(data, &df); err != nil {
		return nil, err
	}
	if df.Version != fileVersion {
		return nil, fmt.Errorf("version %d is not known", df.Version)
	}
	return slices.DeleteFunc(df.Rows, func(r row) bool { return !r.valid() }), nil
}

// flush writes the days that changed.
func (s *Store) flush() error {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	s.mu.Lock()
	s.timer = nil
	files := map[string]dayFile{}
	for name, d := range s.days {
		if d.dirty {
			d.dirty = false
			files[name] = dayFile{Version: fileVersion, Rows: d.list()}
		}
	}
	s.mu.Unlock()

	var errs []error
	for name, df := range files {
		data, err := json.Marshal(df)
		if err == nil {
			err = writeFile(filepath.Join(s.dir, name+dayFileEnd), data)
		}
		if err != nil {
			errs = append(errs, err)
			s.mu.Lock()
			s.days[name].dirty = true
			s.mu.Unlock()
		}
	}
	// Only the present day stays in memory.
	today, old := dayOf(s.o.Now().Unix()), false
	s.mu.Lock()
	for name, d := range s.days {
		if name != today && !d.dirty {
			delete(s.days, name)
			old = true
		}
	}
	s.mu.Unlock()
	if old {
		s.prune()
	}
	return errors.Join(errs...)
}

func (d *day) list() []row {
	rows := make([]row, 0, len(d.rows))
	for _, r := range d.rows {
		rows = append(rows, *r)
	}
	slices.SortFunc(rows, func(a, b row) int {
		return cmp.Or(cmp.Compare(a.Hour, b.Hour), cmp.Compare(a.SandboxID, b.SandboxID), cmp.Compare(a.Provider, b.Provider), cmp.Compare(a.Model, b.Model), cmp.Compare(a.Billing, b.Billing))
	})
	return rows
}

// dayFiles returns the days that have a file, the oldest one first.
func (s *Store) dayFiles() ([]string, error) {
	list, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range list {
		name, ok := strings.CutSuffix(e.Name(), dayFileEnd)
		if _, err := time.Parse(time.DateOnly, name); ok && err == nil && e.Type().IsRegular() {
			out = append(out, name)
		}
	}
	return out, nil
}

// prune removes the files that are too old.
func (s *Store) prune() {
	list, _ := s.dayFiles()
	oldest := s.o.Now().UTC().AddDate(0, 0, -keepDays).Format(time.DateOnly)
	for _, name := range list {
		if name < oldest {
			if err := os.Remove(filepath.Join(s.dir, name+dayFileEnd)); err != nil {
				s.o.Logger.Warn("cannot remove an old usage file", "error", err)
			}
		}
	}
}

// each calls f for each row since the hour of since. mem has the days that
// are in memory.
func (s *Store) each(since time.Time, mem map[string][]row, f func(row)) error {
	names, err := s.dayFiles()
	if err != nil {
		return fmt.Errorf("read the usage: %w", err)
	}
	first := ""
	if !since.IsZero() {
		since = time.Date(since.Year(), since.Month(), since.Day(), since.Hour(), 0, 0, 0, since.Location())
		first = since.UTC().Format(time.DateOnly)
	}
	for name := range mem {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, name := range names {
		if name < first {
			continue
		}
		rows, ok := mem[name]
		if !ok {
			if rows, err = readDay(filepath.Join(s.dir, name+dayFileEnd)); err != nil {
				s.o.Logger.Warn("a usage file is damaged; its numbers are missing", "day", name, "error", err)
				continue
			}
		}
		for _, r := range rows {
			if since.IsZero() || r.Hour >= since.Unix() {
				f(r)
			}
		}
	}
	return nil
}

// memLocked returns a copy of the days in memory. The caller holds s.mu.
func (s *Store) memLocked() map[string][]row {
	mem := map[string][]row{}
	for name, d := range s.days {
		mem[name] = d.list()
	}
	return mem
}

// writeFile replaces a file, so that a crash leaves the old or the new one.
func writeFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if serr := f.Sync(); err == nil {
		err = serr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
