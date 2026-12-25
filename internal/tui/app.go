// Package tui is the terminal dashboard of Sandpit (sandpit tui).
//
// The dashboard is a Bubble Tea program. It gets all its data from the
// daemon API, as the CLI and the desktop app do:
//
//   - one event stream (GET /v1/events) for live changes, for example a
//     sandbox that starts or stops;
//   - a list of the sandboxes with their use of CPU and memory
//     (GET /v1/sandboxes?usage=true) at a fixed interval (Options.Refresh).
//
// The dashboard gives the events to its tabs at most 10 times a second.
//
// Names, paths, host names and messages from the daemon can come from a
// guest. The dashboard shows each such text only after termtext cleans it.
//
// With NO_COLOR set to a value that is not empty, or with TERM=dumb, the
// dashboard writes no colours and no other text attributes.
//
// # Tabs and views
//
// Each tab (Sandboxes, Approvals, Network, Secrets, Templates, System,
// Tasks) is in a file of its own, and registers itself with registerTab in
// an init function. A view, for example the detail of a sandbox, opens on
// top of a tab, and Esc closes it. A tab or a view asks a yes or no question
// with ask (confirm.go). The shared data and the API client are in env
// (data.go).
package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"golang.org/x/term"

	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Refresh intervals of the use of CPU and memory.
const (
	// DefaultRefresh is the default of Options.Refresh.
	DefaultRefresh = 2 * time.Second
	// MinRefresh is the shortest Options.Refresh. A shorter value gives
	// MinRefresh.
	MinRefresh = 500 * time.Millisecond
)

// ErrInterrupted is the error of Run when the dashboard stops at an
// interrupt signal (SIGINT) that does not come from the keyboard.
var ErrInterrupted = tea.ErrInterrupted

// Options configure the dashboard.
type Options struct {
	// Client is the API client. It is necessary.
	Client *client.Client
	// Stdin and Stdout are the terminal. Nil gives os.Stdin and
	// os.Stdout. Run does not check that they are a terminal: the caller
	// does.
	Stdin  io.Reader
	Stdout io.Writer
	// Getenv reads an environment variable. Nil gives os.Getenv. The
	// dashboard reads NO_COLOR and TERM. Run also gives these two values
	// to Bubble Tea, which selects the colours of the terminal with them.
	Getenv func(string) string
	// Attach attaches the terminal to a session of a sandbox. The dashboard
	// gives the terminal to Attach, and takes it back when Attach returns.
	// Nil turns off the keys that attach.
	Attach func(ctx context.Context, sandbox string, s Session) error
	// OpenEditor opens a sandbox in an editor. As for Attach, the
	// dashboard gives the terminal to OpenEditor, and takes it back when
	// OpenEditor returns. An error that wraps ErrQuit or ErrInterrupted
	// stops the dashboard, as for Attach. Nil turns off the key that opens
	// an editor.
	OpenEditor func(ctx context.Context, sandbox string) error
	// Create turns on the key that creates a sandbox. Nil turns it off.
	Create *CreateOptions
	// DetachKeys names the keys that end an attach, for example "Ctrl-P
	// Ctrl-Q". Empty means that no keys do.
	DetachKeys string
	// Sandbox, when it is not empty, is the sandbox that the dashboard
	// shows first.
	Sandbox string
	// Refresh is the time between two reads of the use of CPU and memory.
	// Zero gives DefaultRefresh.
	Refresh time.Duration
	// Now returns the current time. Nil gives time.Now. It must be safe
	// for concurrent use.
	Now func() time.Time
}

// withDefaults fills the fields of o that are empty.
func withDefaults(o Options) Options {
	if o.Stdin == nil {
		o.Stdin = os.Stdin
	}
	if o.Stdout == nil {
		o.Stdout = os.Stdout
	}
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	switch {
	case o.Refresh == 0:
		o.Refresh = DefaultRefresh
	case o.Refresh < MinRefresh:
		o.Refresh = MinRefresh
	}
	return o
}

// Run shows the dashboard on the terminal of o until the user quits or ctx
// ends. It returns nil when the user quits.
func Run(ctx context.Context, o Options) error {
	if o.Client == nil {
		return errors.New("tui: no API client")
	}
	o = withDefaults(o)
	m := newModel(ctx, o)
	defer m.e.cancel()
	opts := []tea.ProgramOption{tea.WithContext(ctx), tea.WithInput(o.Stdin), tea.WithOutput(o.Stdout),
		tea.WithEnvironment(programEnv(os.Environ(), o.Getenv))}
	if m.e.st.plain {
		// No SGR sequence at all, also for the parts that Bubble Tea
		// draws.
		opts = append(opts, tea.WithColorProfile(colorprofile.NoTTY))
	}
	if !isTerminal(o.Stdout) {
		// Bubble Tea cannot get the size of a screen that is not a
		// terminal.
		opts = append(opts, tea.WithWindowSize(defaultWidth, defaultHeight))
	}
	_, err := tea.NewProgram(m, opts...).Run()
	if errors.Is(err, tea.ErrProgramKilled) && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// programEnv returns the environment of the Bubble Tea program: environ,
// with the values of getenv for NO_COLOR and TERM. Bubble Tea reads the
// environment of the process when it gets no other. It then has no colours
// in a process with no TERM, also when getenv gives a terminal with colours.
func programEnv(environ []string, getenv func(string) string) []string {
	names := []string{"NO_COLOR", "TERM"}
	env := slices.DeleteFunc(slices.Clone(environ), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(names, k)
	})
	for _, k := range names {
		if v := getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// NewModel returns the model of the dashboard, for tests with a Bubble Tea
// test program. The model stops its event stream when it quits.
func NewModel(o Options) tea.Model {
	return newModel(context.Background(), withDefaults(o))
}

// tab is one tab of the dashboard. A view (on top of a tab) has the same
// methods.
type tab interface {
	// title is the name of the tab in the tab bar, or the name of a view
	// after its tab. The name of a view can have text from the daemon,
	// for example a sandbox name: the tab bar cleans it.
	title() string
	// init returns the first command of the tab.
	init() tea.Cmd
	// update handles a message. The app gives a key message only to the
	// view on top, or to the active tab when no view is open. It gives
	// each other message to all tabs and views.
	update(msg tea.Msg) tea.Cmd
	// view renders the body in w × h cells. Each line must have at most
	// w cells, and the body at most h lines.
	view(w, h int) string
	// keys returns the key bindings of the tab, for the help.
	keys() []key.Binding
	// info returns the text of the info line, or "". The text must be
	// clean.
	info() string
}

// filterer is a tab or a view that the key / filters. The app reads the
// text and gives it to setFilter after each change.
type filterer interface {
	setFilter(text string)
}

// fullKeyer is a tab or a view that has more keys for the full help (key
// ?) than for the help line.
type fullKeyer interface {
	fullKeys() []key.Binding
}

// inputter is a tab or a view that reads text now, for example a secret
// value. While capturing returns true, the app gives it all keys except
// Ctrl-C.
type inputter interface {
	capturing() bool
}

// capturing tells if t is an inputter that reads text now.
func capturing(t tab) bool {
	in, ok := t.(inputter)
	return ok && in.capturing()
}

// tabSpec is a tab that a file registers.
type tabSpec struct {
	// order is the place in the tab bar: 1 Sandboxes, 2 Approvals,
	// 3 Network, 4 Secrets, 5 Templates, 6 System, 7 Tasks.
	order int
	make  func(*env) tab
}

var tabSpecs []tabSpec

// registerTab adds a tab. Call it from an init function.
func registerTab(order int, make func(*env) tab) {
	tabSpecs = append(tabSpecs, tabSpec{order: order, make: make})
}

// openDetail, when it is not nil, returns the detail view of a sandbox.
// The file of the detail view sets it in an init function. Enter on a
// sandbox and Options.Sandbox use it.
var openDetail func(e *env, sandbox string) tab

// attachSandbox, when it is not nil, returns the command that attaches the
// terminal to a sandbox with Options.Attach. The file of the attach sets it
// in an init function.
var attachSandbox func(e *env, sandbox string, s Session) tea.Cmd

// Messages of the app.
type (
	// openViewMsg opens a view on top of the active tab.
	openViewMsg struct{ v tab }
	// closeViewMsg closes the view on top.
	closeViewMsg struct{}
	// inspectMsg runs a function on the model in the event loop. Tests
	// use it to read the model with no data race.
	inspectMsg func(*model)
)

// openView returns a command that opens a view on top of the active tab.
func openView(v tab) tea.Cmd { return func() tea.Msg { return openViewMsg{v: v} } }

// globalKeys are the keys of the whole dashboard.
type globalKeys struct {
	quit, help, next, prev, number, refresh, filter, back key.Binding
}

func newGlobalKeys() globalKeys {
	return globalKeys{
		quit:    key.NewBinding(key.WithKeys("q", "ctrl+c"), key.WithHelp("q", "quit")),
		help:    key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "help")),
		next:    key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "next tab")),
		prev:    key.NewBinding(key.WithKeys("shift+tab"), key.WithHelp("shift+tab", "previous tab")),
		number:  key.NewBinding(key.WithKeys("1", "2", "3", "4", "5", "6", "7", "8", "9"), key.WithHelp("1-9", "go to a tab")),
		refresh: key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "refresh")),
		filter:  key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "filter")),
		back:    key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "back")),
	}
}

// model is the Bubble Tea model of the dashboard.
type model struct {
	e      *env
	tabs   []tab
	active int
	// views are open on top of the active tab. The last one is on top.
	views []tab
	// showHelp shows the full help instead of the body.
	showHelp bool
	// filtering tells that the user types a filter now. filters holds
	// the filter text of each tab and view.
	filtering bool
	filters   map[tab]string
	keys      globalKeys
	help      help.Model
	width     int
	height    int
	// shown tells that Options.Sandbox was used.
	shown bool
}

func newModel(ctx context.Context, o Options) *model {
	e := newEnv(ctx, o)
	specs := append([]tabSpec(nil), tabSpecs...)
	sort.SliceStable(specs, func(i, j int) bool { return specs[i].order < specs[j].order })
	m := &model{e: e, keys: newGlobalKeys(), help: help.New(), filters: map[tab]string{}}
	m.help.Styles = e.st.help
	e.bodyHeight, e.bodyWidth = m.bodyHeight(), defaultWidth
	e.idle = func(t tab) bool {
		return m.top() == t && !capturing(t) && !m.filtering && !m.showHelp && e.prompt == nil
	}
	for _, s := range specs {
		m.tabs = append(m.tabs, s.make(e))
	}
	return m
}

// Init starts the event stream, the first list of the sandboxes and the
// timer of the next list.
func (m *model) Init() tea.Cmd {
	m.e.feed.start(m.e.ctx, m.e.c)
	cmds := []tea.Cmd{m.e.feed.next(m.e.ctx), m.e.list(), m.e.tick()}
	for _, t := range m.tabs {
		cmds = append(cmds, t.init())
	}
	return tea.Batch(cmds...)
}

// top returns the view on top, or the active tab.
func (m *model) top() tab {
	if n := len(m.views); n > 0 {
		return m.views[n-1]
	}
	if len(m.tabs) == 0 {
		return nil
	}
	return m.tabs[m.active]
}

// all returns all tabs and views.
func (m *model) all() []tab {
	return append(append([]tab(nil), m.tabs...), m.views...)
}

// broadcast gives a message to all tabs and views.
func (m *model) broadcast(msg tea.Msg) tea.Cmd {
	var cmds []tea.Cmd
	for _, t := range m.all() {
		cmds = append(cmds, t.update(msg))
	}
	return tea.Batch(cmds...)
}

// quit stops the event stream and the program.
func (m *model) quit() tea.Cmd {
	m.e.cancel()
	return tea.Quit
}

// Update handles a message.
func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case inspectMsg:
		msg(m)
		return m, nil
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.e.bodyHeight = m.bodyHeight()
		m.e.bodyWidth, _ = m.size()
		m.help.SetWidth(msg.Width)
		return m, m.broadcast(msg)
	case tea.KeyPressMsg:
		return m, m.key(msg)
	case tickMsg:
		return m, tea.Batch(m.e.list(), m.e.tick())
	case sandboxesMsg:
		cmd := m.e.setSandboxes(msg)
		if msg.err == nil && m.e.banner != "" && strings.HasPrefix(m.e.banner, "Cannot list the sandboxes") {
			m.e.banner = ""
		}
		cmds := []tea.Cmd{cmd, m.broadcast(msg)}
		if !m.shown && m.e.loaded {
			m.shown = true
			cmds = append(cmds, m.showFirst())
		}
		return m, tea.Batch(cmds...)
	case feedMsg:
		cmds := []tea.Cmd{m.e.feed.next(m.e.ctx)}
		// The feed dropped events: the rows can be wrong.
		relist := msg.over
		if msg.state != nil {
			wasUp := m.e.stream != nil && m.e.stream.up
			m.e.stream = msg.state
			// Events can be lost while the stream is down, and before
			// its first connection: the first list can come before the
			// stream sends events.
			relist = relist || msg.state.up && !wasUp
		}
		if len(msg.events) > 0 {
			m.e.noteAlerts(msg.events)
			if m.e.applyEvents(msg.events) {
				relist = true
			}
			cmds = append(cmds, m.broadcast(eventsMsg{events: msg.events}))
		}
		if relist {
			cmds = append(cmds, m.e.list())
		}
		return m, tea.Batch(cmds...)
	case actionMsg:
		if msg.err != nil {
			m.e.status = ""
			m.e.setError("Cannot "+msg.verb.String()+" "+msg.sandbox, msg.err)
		} else {
			m.e.status = msg.verb.done() + " " + termtext.OneLine(msg.sandbox, maxText) + "."
		}
		return m, tea.Batch(m.e.list(), m.broadcast(msg))
	case startCheckpointMsg:
		return m, msg.start()
	case checkpointDoneMsg:
		if msg.err != nil {
			m.e.status = ""
			m.e.setError(msg.what, msg.err)
		} else {
			m.e.status = msg.done
		}
		return m, tea.Batch(m.e.list(), m.broadcast(msg))
	case statusMsg:
		m.e.status = msg.text
		return m, nil
	case errorMsg:
		m.e.setError(msg.what, msg.err)
		return m, nil
	case openViewMsg:
		m.views = append(m.views, msg.v)
		return m, msg.v.init()
	case closeViewMsg:
		m.closeView()
		return m, nil
	}
	return m, m.broadcast(msg)
}

// showFirst shows the sandbox of Options.Sandbox after the first list.
func (m *model) showFirst() tea.Cmd {
	name := m.e.o.Sandbox
	if name == "" {
		return nil
	}
	// Options.Sandbox is a name or an ID.
	i := m.e.find("", name)
	if i < 0 {
		i = m.e.find(name, "")
	}
	if i < 0 {
		m.e.setError("Cannot show the sandbox", fmt.Errorf("sandbox %q not found", name))
		return nil
	}
	name = m.e.rows[i].sb.Name
	if openDetail != nil {
		return openView(openDetail(m.e, name))
	}
	return m.broadcast(selectMsg{sandbox: name})
}

func (m *model) closeView() {
	if n := len(m.views); n > 0 {
		delete(m.filters, m.views[n-1])
		m.views = m.views[:n-1]
	}
}

// key handles a key.
func (m *model) key(k tea.KeyPressMsg) tea.Cmd {
	if k.String() == "ctrl+c" {
		return m.quit()
	}
	if m.e.prompt != nil {
		p := m.e.prompt
		done, cmd := p.key(k)
		if done {
			m.e.prompt = nil
		}
		return cmd
	}
	// A key hides the last result and the last error.
	m.e.status, m.e.banner = "", ""
	top := m.top()
	if m.filtering {
		return m.filterKey(k, top)
	}
	if capturing(top) {
		return top.update(k)
	}
	switch {
	case key.Matches(k, m.keys.quit):
		return m.quit()
	case m.showHelp && (key.Matches(k, m.keys.help) || key.Matches(k, m.keys.back)):
		m.showHelp = false
		return nil
	case key.Matches(k, m.keys.help):
		m.showHelp = true
		return nil
	case key.Matches(k, m.keys.next) && len(m.tabs) > 1:
		return m.switchTab((m.active + 1) % len(m.tabs))
	case key.Matches(k, m.keys.prev) && len(m.tabs) > 1:
		return m.switchTab((m.active + len(m.tabs) - 1) % len(m.tabs))
	case key.Matches(k, m.keys.number):
		n, _ := strconv.Atoi(k.String())
		if n >= 1 && n <= len(m.tabs) {
			return m.switchTab(n - 1)
		}
		return nil
	case key.Matches(k, m.keys.refresh):
		return tea.Batch(m.e.list(), m.broadcast(refreshMsg{}))
	case key.Matches(k, m.keys.filter):
		if f, ok := top.(filterer); ok {
			m.filtering = true
			f.setFilter(m.filters[top])
		}
		return nil
	case key.Matches(k, m.keys.back):
		switch {
		case len(m.views) > 0:
			m.closeView()
		case m.filters[top] != "":
			m.setFilter(top, "")
		}
		return nil
	}
	if m.showHelp || top == nil {
		return nil
	}
	return top.update(k)
}

// switchTab makes tab i active and closes the open views.
func (m *model) switchTab(i int) tea.Cmd {
	for len(m.views) > 0 {
		m.closeView()
	}
	m.active = i
	m.showHelp = false
	return nil
}

// filterKey handles a key while the user types a filter.
func (m *model) filterKey(k tea.KeyPressMsg, top tab) tea.Cmd {
	text := m.filters[top]
	switch k.String() {
	case "enter":
		m.filtering = false
		return nil
	case "esc":
		m.filtering = false
		m.setFilter(top, "")
		return nil
	case "backspace":
		if r := []rune(text); len(r) > 0 {
			m.setFilter(top, string(r[:len(r)-1]))
		}
		return nil
	case "ctrl+u":
		m.setFilter(top, "")
		return nil
	}
	if t := k.Text; t != "" && len([]rune(text)) < maxFilter {
		m.setFilter(top, text+termtext.OneLine(t, maxFilter))
	}
	return nil
}

// maxFilter is the largest number of characters of a filter.
const maxFilter = 64

func (m *model) setFilter(t tab, text string) {
	if text == "" {
		delete(m.filters, t)
	} else {
		m.filters[t] = text
	}
	if f, ok := t.(filterer); ok {
		f.setFilter(text)
	}
}

// bodyHeight returns the number of lines of the body: the screen less the
// tab bar, the rule, the info line and the help line.
func (m *model) bodyHeight() int {
	_, h := m.size()
	return max(h-4, 1)
}

// The size of the screen when the program cannot get it.
const (
	defaultWidth  = 80
	defaultHeight = 24
)

// size returns the size of the screen. Before the first window size
// message, it is defaultWidth × defaultHeight.
func (m *model) size() (w, h int) {
	w, h = m.width, m.height
	if w <= 0 || h <= 0 {
		return defaultWidth, defaultHeight
	}
	return w, h
}

// isTerminal tells if w is a terminal.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// View renders the screen.
func (m *model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	return v
}

// render returns the text of the screen.
func (m *model) render() string {
	w, h := m.size()
	st := m.e.st
	bh := m.bodyHeight()
	var body string
	switch top := m.top(); {
	case m.e.prompt != nil:
		body = m.e.prompt.view(st, w, bh)
	case m.showHelp:
		body = m.fullHelp(w, bh)
	case top != nil:
		body = top.view(w, bh)
	}
	lines := []string{m.tabBar(w), st.faint.Render(st.rule(w))}
	bodyLines := strings.Split(body, "\n")
	if len(bodyLines) > bh {
		bodyLines = bodyLines[:bh]
	}
	for len(bodyLines) < bh {
		bodyLines = append(bodyLines, "")
	}
	lines = append(lines, bodyLines...)
	lines = append(lines, m.infoLine(w), m.helpLine(w))
	if len(lines) > h {
		lines = lines[:h]
	}
	return strings.Join(lines, "\n")
}

// tabForm is the form of a tab that is not active in the tab bar.
type tabForm int

const (
	// tabWide has a space on each side of the name.
	tabWide tabForm = iota
	// tabTight has only the number and the name.
	tabTight
	// tabNumbers has only the number.
	tabNumbers
)

// tabBar renders the first line: the tabs, the open views, the state of
// the event stream and the time of the last list. When the line is too
// long for the screen, the bar leaves out the time of the last list, then
// the spaces around the names of the tabs, then the name Sandpit, then the
// state of the stream, and then shows only the number of each tab that is
// not active.
func (m *model) tabBar(w int) string {
	st := m.e.st
	type piece struct {
		text  string
		style lipgloss.Style
	}
	pieces := func(title bool, form tabForm) []piece {
		var out []piece
		if title {
			out = append(out, piece{"Sandpit", st.title})
		}
		for i, t := range m.tabs {
			label := strconv.Itoa(i+1) + " " + t.title()
			switch {
			case i == m.active:
				out = append(out, piece{"[" + label + "]", st.tabActive})
			case form == tabNumbers:
				out = append(out, piece{strconv.Itoa(i + 1), st.tabIdle})
			case form == tabTight:
				out = append(out, piece{label, st.tabIdle})
			default:
				out = append(out, piece{" " + label + " ", st.tabIdle})
			}
		}
		for _, v := range m.views {
			out = append(out, piece{"> " + termtext.OneLine(v.title(), maxText), st.tabIdle})
		}
		return out
	}
	stream := m.streamText()
	full := stream
	if !m.e.listedAt.IsZero() {
		full += " · updated " + m.e.listedAt.Format("15:04:05")
	}
	variants := []struct {
		sep   string
		title bool
		form  tabForm
		right string
	}{
		{"  ", true, tabWide, full},
		{"  ", true, tabWide, stream},
		{" ", true, tabWide, stream},
		{"  ", true, tabTight, stream},
		{"  ", false, tabTight, stream},
		{" ", false, tabTight, stream},
		{" ", false, tabTight, ""},
		{" ", false, tabNumbers, stream},
		{" ", false, tabNumbers, ""},
	}
	var plain string
	for _, v := range variants {
		plain = " "
		styled := " "
		for i, p := range pieces(v.title, v.form) {
			if i > 0 {
				plain += v.sep
				styled += v.sep
			}
			plain += p.text
			styled += p.style.Render(p.text)
		}
		if v.right == "" {
			if width(plain) <= w {
				return styled
			}
			continue
		}
		right := v.right + " "
		if gap := w - width(plain) - width(right); gap >= 1 {
			return styled + strings.Repeat(" ", gap) + st.faint.Render(right)
		}
	}
	return truncate(plain, w)
}

// streamText tells the state of the event stream.
func (m *model) streamText() string {
	switch s := m.e.stream; {
	case s == nil:
		return "connecting"
	case s.up:
		return "live"
	}
	return "reconnecting"
}

// infoLine renders the line above the help: the last error, else the
// filter that the user types, else the last result, else the text of the
// tab.
func (m *model) infoLine(w int) string {
	st := m.e.st
	top := m.top()
	switch {
	case m.e.banner != "":
		return st.errorText.Render(truncate(" "+m.e.banner, w))
	case m.filtering:
		return truncate(" Filter: "+m.filters[top]+"_", w)
	case m.e.status != "":
		return truncate(" "+m.e.status, w)
	case top != nil:
		return truncate(" "+top.info(), w)
	}
	return ""
}

// helpLine renders the short help of the keys that work now.
func (m *model) helpLine(w int) string {
	// keys can be too many for the line. last always shows.
	var keys, last []key.Binding
	switch top := m.top(); {
	case m.e.prompt != nil:
		keys = m.e.prompt.keys()
	case m.filtering:
		keys = []key.Binding{
			key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "keep the filter")),
			key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "clear the filter")),
		}
	case m.showHelp:
		keys = []key.Binding{m.keys.back, m.keys.quit}
	case capturing(top):
		// The tab reads text: only its own keys and Ctrl-C work.
		keys = enabled(top.keys())
		last = []key.Binding{key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "quit"))}
	default:
		if top != nil {
			keys = append(keys, enabled(top.keys())...)
		}
		if _, ok := top.(filterer); ok {
			keys = append(keys, m.keys.filter)
		}
		if len(m.views) > 0 {
			last = append(last, m.keys.back)
		}
		last = append(last, m.keys.help, m.keys.quit)
	}
	m.help.SetWidth(0) // No limit: the width of the whole text.
	all := m.help.ShortHelpView(slices.Concat(keys, last))
	if width(all) <= w-1 {
		return " " + all
	}
	if len(last) > 0 {
		// A narrow screen leaves out keys in the middle, so that a new user
		// still sees how to get help and how to quit.
		st := m.help.Styles
		sep := st.ShortSeparator.Inline(true).Render(m.help.ShortSeparator)
		tail := st.Ellipsis.Inline(true).Render(m.help.Ellipsis) + sep + m.help.ShortHelpView(last)
		for n := len(keys) - 1; n > 0; n-- {
			if s := m.help.ShortHelpView(keys[:n]) + sep + tail; width(s) <= w-1 {
				return " " + s
			}
		}
		keys = last
	}
	m.help.SetWidth(max(w-1, 1))
	return " " + m.help.ShortHelpView(keys)
}

// enabled returns the bindings that are on.
func enabled(keys []key.Binding) []key.Binding {
	var out []key.Binding
	for _, k := range keys {
		if k.Enabled() {
			out = append(out, k)
		}
	}
	return out
}

// fullHelp renders all keys: the keys of the tab, then the global keys.
func (m *model) fullHelp(w, h int) string {
	var tabKeys []key.Binding
	switch top := m.top().(type) {
	case fullKeyer:
		tabKeys = enabled(top.fullKeys())
	case tab:
		tabKeys = enabled(top.keys())
	}
	global := []key.Binding{m.keys.next, m.keys.prev, m.keys.number, m.keys.refresh, m.keys.filter, m.keys.back, m.keys.help, m.keys.quit}
	m.help.SetWidth(max(w-2, 1))
	text := m.help.FullHelpView([][]key.Binding{tabKeys, global})
	lines := strings.Split(text, "\n")
	out := []string{" " + m.e.st.header.Render("Keys")}
	for _, l := range lines {
		out = append(out, " "+l)
	}
	if len(out) > h {
		out = out[:h]
	}
	return strings.Join(out, "\n")
}
