package tui

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Limits of the data of the dashboard.
const (
	// maxRows is the largest number of rows that a view keeps.
	maxRows = 1000
	// maxPending is the largest number of events that wait for the model.
	// When more events come, the feed drops the oldest, and the model
	// reads the sandboxes again.
	maxPending = 1000
	// batchEvery is the shortest time between two batches of events, so
	// the model gets events at most 10 times a second.
	batchEvery = 100 * time.Millisecond
	// maxText is the largest number of characters of one text field from
	// the daemon on the screen.
	maxText = 256
	// maxErrorText is the largest number of characters of an error.
	maxErrorText = 512
	// callTimeout limits a short API call, for example a list.
	callTimeout = 15 * time.Second
	// streamRetryMin and streamRetryMax limit the wait before a new
	// connection of the event stream.
	streamRetryMin = time.Second
	streamRetryMax = 30 * time.Second
)

// Messages of the data layer.
type (
	// tickMsg asks for a new read of the sandboxes and their use of CPU
	// and memory.
	tickMsg struct{}
	// sandboxesMsg is the result of a list of the sandboxes.
	sandboxesMsg struct {
		list []api.Sandbox
		err  error
		at   time.Time
	}
	// eventsMsg is a batch of events from the daemon. The app gives it to
	// every tab and view.
	eventsMsg struct {
		events []api.Event
	}
	// feedMsg is what the feed gives to the app: a batch of events, and a
	// change of the state of the event stream.
	feedMsg struct {
		events []api.Event
		// over tells that the feed dropped events.
		over bool
		// state is the new state of the stream, or nil.
		state *streamState
	}
	// refreshMsg asks each tab and view to read its data again (key r).
	refreshMsg struct{}
	// actionMsg is the result of an action on a sandbox.
	actionMsg struct {
		verb    action
		sandbox string
		err     error
	}
	// statusMsg sets the text of the info line.
	statusMsg struct{ text string }
	// errorMsg shows an error in the banner. A command of a tab or a
	// view returns it when a call fails.
	errorMsg struct {
		what string
		err  error
	}
)

// streamState is the state of the event stream.
type streamState struct {
	up  bool
	err error
}

// row is one sandbox of the list, with its use of CPU.
type row struct {
	sb api.Sandbox
	// cpu is the use of CPU in percent of the CPUs of the sandbox, or nil
	// when it is not known yet.
	cpu *float64
}

// env is the state that the tabs and views share: the client, the options,
// the styles and the data from the daemon. Only the event loop of the
// program changes it (Update), so it has no lock.
type env struct {
	ctx    context.Context
	cancel context.CancelFunc
	o      Options
	c      *client.Client
	st     *styles

	// rows are the sandboxes of the last list, in the order of
	// sortSandboxes.
	rows []row
	// total is the number of sandboxes of the last list, also those that
	// rows does not keep.
	total int
	// loaded tells that a list came at least once.
	loaded bool
	// listedAt is the time of the last list.
	listedAt time.Time
	// listing tells that a list call runs.
	listing bool
	// again tells that the app must list the sandboxes again when the
	// list call that runs ends.
	again bool
	cpu   *cpuSamples

	// stream is the state of the event stream, nil before the first
	// connection.
	stream *streamState
	feed   *feed

	// status is the result of the last action, for the info line.
	status string
	// banner is an error, or "".
	banner string
	// bodyHeight is the number of lines of the body of the screen, and
	// bodyWidth is the number of cells of a line.
	bodyHeight, bodyWidth int
	// prompt is a question that waits for an answer, or nil.
	prompt *prompt
	// idle tells if a tab is on the screen and the user types nothing, so
	// that a question of the tab does not take the keys of another input.
	idle func(tab) bool
}

func newEnv(ctx context.Context, o Options) *env {
	ctx, cancel := context.WithCancel(ctx)
	return &env{
		ctx:    ctx,
		cancel: cancel,
		o:      o,
		c:      o.Client,
		st:     newStyles(o.Getenv),
		cpu:    newCPUSamples(runtime.NumCPU()),
		feed:   newFeed(),
	}
}

// setStatus sets the info line.
func (e *env) setStatus(text string) { e.status = text }

// setError shows an error in the banner. The text of err can come from a
// guest, so it is cleaned.
func (e *env) setError(what string, err error) {
	e.banner = termtext.OneLine(what+": "+err.Error(), maxErrorText)
}

// list returns a command that lists the sandboxes with their use of CPU
// and memory. When a list runs, it lists again at its end.
func (e *env) list() tea.Cmd {
	if e.listing {
		e.again = true
		return nil
	}
	e.listing = true
	c, ctx, now := e.c, e.ctx, e.o.Now
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		usage := true
		list, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Usage: &usage})
		return sandboxesMsg{list: list, err: err, at: now()}
	}
}

// tick returns the command of the next read of the use of CPU and memory.
func (e *env) tick() tea.Cmd {
	return tea.Tick(e.o.Refresh, func(time.Time) tea.Msg { return tickMsg{} })
}

// setSandboxes keeps the result of a list. It returns a command when the
// app must list again.
func (e *env) setSandboxes(msg sandboxesMsg) tea.Cmd {
	e.listing = false
	var next tea.Cmd
	if e.again {
		e.again = false
		next = e.list()
	}
	if msg.err != nil {
		if e.ctx.Err() == nil {
			e.setError("Cannot list the sandboxes", msg.err)
		}
		return next
	}
	list := msg.list
	sortSandboxes(list)
	e.total = len(list)
	if len(list) > maxRows {
		list = list[:maxRows]
	}
	e.rows = e.cpu.rows(list, msg.at)
	e.loaded = true
	e.listedAt = msg.at
	return next
}

// find returns the index of the row of a sandbox ID or name, or -1.
func (e *env) find(id, name string) int {
	for i := range e.rows {
		if id != "" && e.rows[i].sb.Id == id || id == "" && e.rows[i].sb.Name == name {
			return i
		}
	}
	return -1
}

// applyEvents changes the rows for the sandbox.state and agent.state events
// of a batch. It tells if the batch names a sandbox that the rows do not
// have, so that the app must list the sandboxes again.
func (e *env) applyEvents(evs []api.Event) (unknown bool) {
	defer e.sortRows()
	for _, ev := range evs {
		if ev.Type == events.TypeAgentState {
			unknown = !e.setAgentStatus(ev) || unknown
			continue
		}
		if ev.Type != events.TypeSandboxState {
			continue
		}
		id, _ := ev.Data["id"].(string)
		name, _ := ev.Data["name"].(string)
		state, _ := ev.Data["state"].(string)
		msg, _ := ev.Data["error"].(string)
		i := e.find(id, name)
		// The last event of a removed sandbox has the state "removed".
		if state == "removed" {
			if i >= 0 {
				e.cpu.forget(e.rows[i].sb.Id)
				e.rows = append(e.rows[:i], e.rows[i+1:]...)
				e.total--
			}
			continue
		}
		if i < 0 {
			unknown = true
			continue
		}
		r := &e.rows[i]
		r.sb.State = api.SandboxState(state)
		r.sb.Error = nil
		if msg != "" {
			r.sb.Error = &msg
		}
		if r.sb.State != api.SandboxStateRunning {
			r.cpu = nil
			r.sb.MemoryUsageBytes = nil
			r.sb.AgentStatus = nil
			e.cpu.forget(r.sb.Id)
		}
	}
	return unknown
}

// cpuSamples turns the CPU time of each running sandbox into a use of CPU
// in percent, from two lists one after the other.
type cpuSamples struct {
	numCPU int
	last   map[string]cpuSample
}

type cpuSample struct {
	ns int64
	at time.Time
}

func newCPUSamples(numCPU int) *cpuSamples {
	if numCPU <= 0 {
		numCPU = 1
	}
	return &cpuSamples{numCPU: numCPU, last: map[string]cpuSample{}}
}

// rows makes the rows of a list taken at the time now, and keeps the
// samples for the next list. The use of CPU is in percent of the CPUs of
// the sandbox (or of the CPUs of this computer when the sandbox has no
// number of CPUs), from 0 to 100.
func (c *cpuSamples) rows(list []api.Sandbox, now time.Time) []row {
	seen := make(map[string]bool, len(list))
	out := make([]row, 0, len(list))
	for _, sb := range list {
		r := row{sb: sb}
		seen[sb.Id] = true
		if sb.CpuUsageNs == nil || sb.State != api.SandboxStateRunning {
			delete(c.last, sb.Id)
			out = append(out, r)
			continue
		}
		ns := *sb.CpuUsageNs
		if prev, ok := c.last[sb.Id]; ok && ns >= prev.ns && now.After(prev.at) {
			cpus := c.numCPU
			if sb.Resources.Cpus != nil && *sb.Resources.Cpus > 0 {
				cpus = *sb.Resources.Cpus
			}
			pct := float64(ns-prev.ns) / float64(now.Sub(prev.at).Nanoseconds()) * 100 / float64(cpus)
			pct = min(max(pct, 0), 100)
			r.cpu = &pct
		}
		if prev, ok := c.last[sb.Id]; !ok || now.After(prev.at) || ns < prev.ns {
			c.last[sb.Id] = cpuSample{ns: ns, at: now}
		}
		out = append(out, r)
	}
	for id := range c.last {
		if !seen[id] {
			delete(c.last, id)
		}
	}
	return out
}

// forget drops the sample of a sandbox.
func (c *cpuSamples) forget(id string) { delete(c.last, id) }

// feed reads the event stream of the daemon in its own goroutine, and gives
// the events to the model in batches (next). It connects again after an
// error, with Last-Event-ID, so that no event is lost while the daemon
// keeps it.
type feed struct {
	mu      sync.Mutex
	pending []api.Event
	over    bool
	state   *streamState
	// last is the time of the last batch, on the real clock.
	last time.Time
	wake chan struct{}
	once sync.Once
}

func newFeed() *feed { return &feed{wake: make(chan struct{}, 1)} }

// start starts the goroutine of the feed once.
func (f *feed) start(ctx context.Context, c *client.Client) {
	f.once.Do(func() { go f.run(ctx, c) })
}

func (f *feed) signal() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

func (f *feed) setState(up bool, err error) {
	f.mu.Lock()
	f.state = &streamState{up: up, err: err}
	f.mu.Unlock()
	f.signal()
}

func (f *feed) push(ev api.Event) {
	f.mu.Lock()
	if len(f.pending) >= maxPending {
		f.pending = append(f.pending[:0], f.pending[1:]...)
		f.over = true
	}
	f.pending = append(f.pending, ev)
	f.mu.Unlock()
	f.signal()
}

// run reads the event stream until ctx ends.
func (f *feed) run(ctx context.Context, c *client.Client) {
	lastID := ""
	retry := streamRetryMin
	for ctx.Err() == nil {
		s, err := c.Events(ctx, client.EventFilter{LastEventID: lastID, NoReconnect: true})
		if err == nil {
			f.setState(true, nil)
			retry = streamRetryMin
			for {
				ev, nerr := s.Next()
				if nerr != nil {
					err = nerr
					break
				}
				f.push(ev)
			}
			if id := s.LastEventID(); id != "" {
				lastID = id
			}
			s.Close()
		}
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, client.ErrStreamClosed) {
			err = errors.New("the event stream closed")
		}
		f.setState(false, err)
		t := time.NewTimer(retry)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		retry = min(retry*2, streamRetryMax)
	}
}

// next returns a command that waits for the next batch.
func (f *feed) next(ctx context.Context) tea.Cmd {
	return func() tea.Msg {
		select {
		case <-ctx.Done():
			return nil
		case <-f.wake:
		}
		f.mu.Lock()
		wait := time.Until(f.last.Add(batchEvery))
		f.mu.Unlock()
		if wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return nil
			case <-t.C:
			}
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		msg := feedMsg{events: f.pending, over: f.over, state: f.state}
		f.pending, f.over, f.state = nil, false, nil
		f.last = time.Now()
		return msg
	}
}
