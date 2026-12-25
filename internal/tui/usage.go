package tui

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/internal/usage"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// usageMsg is the result of a read of the usage.
type usageMsg struct {
	v   *usageView
	seq int
	rep *api.UsageReport
	err error
	at  time.Time
}

// usagePeriods are the times that the key p selects. Zero means all.
var usagePeriods = []struct {
	name string
	d    time.Duration
}{
	{"the last 30 days", 30 * 24 * time.Hour},
	{"all days", 0},
	{"the last 24 hours", 24 * time.Hour},
	{"the last 7 days", 7 * 24 * time.Hour},
}

// usageGroups are the groups that the key b selects.
var usageGroups = []api.UsageGroup{api.UsageGroupSandbox, api.UsageGroupModel, api.UsageGroupDay}

// usageView shows the tokens and the estimated cost of the agents, as
// sandpit usage does. It opens on top of the Sandboxes tab for all
// sandboxes, and on top of the details of a sandbox for that sandbox.
type usageView struct {
	e       *env
	sandbox string
	groups  []api.UsageGroup
	group   int
	period  int

	// seq is the number of the last read. An older result is dropped, for
	// example after a second change of the group.
	seq  int
	last *usageMsg
	nav  listNav

	move                navKeys
	groupKey, periodKey key.Binding
}

func newUsageView(e *env, sandbox string) *usageView {
	v := &usageView{e: e, sandbox: sandbox, groups: usageGroups, move: newNavKeys(),
		groupKey:  key.NewBinding(key.WithKeys("b"), key.WithHelp("b", "group")),
		periodKey: key.NewBinding(key.WithKeys("p"), key.WithHelp("p", "time")),
	}
	if sandbox != "" {
		v.groups = usageGroups[1:]
	}
	return v
}

func (v *usageView) title() string { return "Usage" }

func (v *usageView) init() tea.Cmd { return v.load() }

func (v *usageView) keys() []key.Binding {
	return []key.Binding{v.move.up, v.move.down, v.groupKey, v.periodKey}
}

func (v *usageView) fullKeys() []key.Binding {
	return append(v.move.all(), v.groupKey, v.periodKey)
}

// load returns the command that reads the usage.
func (v *usageView) load() tea.Cmd {
	v.seq++
	seq, c, ctx, now := v.seq, v.e.c, v.e.ctx, v.e.o.Now
	p := &api.GetUsageParams{By: ptrTo(v.groups[v.group])}
	if v.sandbox != "" {
		p.Sandbox = ptrTo(v.sandbox)
	}
	if d := usagePeriods[v.period].d; d > 0 {
		p.Since = ptrTo(now().Add(-d))
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		rep, err := c.Usage(ctx, p)
		return usageMsg{v: v, seq: seq, rep: rep, err: err, at: now()}
	}
}

func (v *usageView) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case usageMsg:
		if msg.v != v || msg.seq != v.seq || v.e.ctx.Err() != nil {
			return nil
		}
		if client.IsUnknownCall(msg.err) {
			msg.err = errors.New("this version of the daemon counts no tokens. Update the daemon, and start it again")
		}
		v.last = &msg
		v.fix()
	case refreshMsg:
		return v.load()
	case tea.WindowSizeMsg:
		v.fix()
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, v.groupKey):
			v.group = (v.group + 1) % len(v.groups)
		case key.Matches(msg, v.periodKey):
			v.period = (v.period + 1) % len(usagePeriods)
		default:
			keys, _ := v.rows()
			v.nav.key(msg, v.move, keys, v.listHeight())
			return nil
		}
		return v.load()
	}
	return nil
}

func (v *usageView) fix() {
	keys, _ := v.rows()
	v.nav.fix(keys, v.listHeight())
}

// notes are the lines below the table: what the numbers do not have. An
// empty line comes first.
func (v *usageView) notes() []string {
	if v.last == nil || v.last.rep == nil {
		return nil
	}
	var out []string
	for _, n := range usage.Notes(v.last.rep) {
		if len(out) == 0 {
			out = append(out, "")
		}
		out = append(out, wrap(termtext.OneLine(n, maxErrorText), max(v.e.bodyWidth-2, 10))...)
	}
	return out
}

// listHeight is the number of rows on the screen: the body less the header,
// the total and the notes. The notes never take more than half of it.
func (v *usageView) listHeight() int {
	h := v.e.bodyHeight
	return max(h-2-min(len(v.notes()), h/2), 1)
}

// usageRow has the cells of a line: the name, the second name, and the
// numbers.
type usageRow struct {
	name, second string
	cells        []string
}

// usageHead are the names of the number columns.
var usageHead = []string{"REQUESTS", "INPUT", "OUTPUT", "CACHE R", "CACHE W", "TOTAL", "COST"}

func usageCells(name, second string, i *api.UsageItem) usageRow {
	n := usage.FormatTokens
	return usageRow{termtext.OneLine(name, maxText), termtext.OneLine(second, maxText), []string{
		strconv.FormatInt(i.Requests, 10), n(i.Tokens.Input), n(i.Tokens.Output), n(i.Tokens.CacheRead), n(i.Tokens.CacheWrite), n(i.Tokens.Total),
		usage.FormatCost(i.CostUsd, i.UnpricedModels != nil && len(*i.UnpricedModels) > 0, i.SubscriptionTokens > 0),
	}}
}

// rows returns the lines of the table and their keys for the selection.
func (v *usageView) rows() (keys []string, rows []usageRow) {
	if v.last == nil || v.last.rep == nil {
		return nil, nil
	}
	for n := range v.last.rep.Items {
		if n == maxRows {
			break
		}
		i := &v.last.rep.Items[n]
		var name, second, id string
		switch v.last.rep.By {
		case api.UsageGroupModel:
			name, second = orEmpty(i.Model), orEmpty(i.Provider)
			id = second + " " + name
			if name == "" {
				name = "(no name)"
			}
		case api.UsageGroupDay:
			name = orEmpty(i.Day)
			id = name
		default:
			name, second, id = orEmpty(i.Sandbox), orEmpty(i.Agent), orEmpty(i.SandboxId)
			if i.Removed != nil && *i.Removed {
				second += " (removed)"
			}
		}
		keys, rows = append(keys, id), append(rows, usageCells(name, second, i))
	}
	return keys, rows
}

func (v *usageView) view(w, h int) string {
	st := v.e.st
	switch {
	case v.last == nil:
		return "  Reading the usage…"
	case v.last.err != nil:
		return st.bad.Render(truncate("  Cannot read the usage: "+termtext.OneLine(v.last.err.Error(), maxErrorText)+".", w))
	}
	keys, rows := v.rows()
	var out []string
	if len(rows) == 0 {
		out = append(out, truncate("  No usage in "+usagePeriods[v.period].name+". Sandpit counts the tokens when an agent gets answers from a model.", w))
	} else {
		out = v.table(keys, rows, w)
	}
	for _, l := range v.notes() {
		if l != "" {
			l = st.faint.Render(truncate("  "+l, w))
		}
		out = append(out, l)
	}
	return strings.Join(out[:min(len(out), h)], "\n")
}

// table returns the lines of the header, the rows on the screen and the
// total.
func (v *usageView) table(keys []string, rows []usageRow, w int) []string {
	st, rep := v.e.st, v.last.rep
	first := map[api.UsageGroup]string{api.UsageGroupModel: "MODEL", api.UsageGroupDay: "DAY"}[rep.By]
	second := map[api.UsageGroup]string{api.UsageGroupModel: "PROVIDER", api.UsageGroupDay: ""}[rep.By]
	if first == "" {
		first, second = "SANDBOX", "AGENT"
	}
	head := usageRow{first, second, usageHead}
	total := usageCells("TOTAL", "", &rep.Total)
	all := append([]usageRow{head, total}, rows...)
	names, seconds, cols := 0, 0, make([]int, len(usageHead))
	for _, r := range all {
		names, seconds = max(names, width(r.name)), max(seconds, width(r.second))
		for i, c := range r.cells {
			cols[i] = max(cols[i], width(c))
		}
	}
	// On a narrow screen, the numbers stay and the names get shorter. Then
	// the parts of the total go away.
	show := []bool{true, true, true, true, true, true, true}
	free := func() int {
		n := w - 2
		for i, c := range cols {
			if show[i] {
				n -= c + 2
			}
		}
		return n
	}
	for _, i := range []int{4, 3, 2, 1, 0} {
		if free() < minName {
			show[i] = false
		}
	}
	f := max(free(), 1)
	seconds = min(seconds, max(f-minName-1, 0))
	names = min(names, max(f-seconds-1, 1))
	line := func(marker string, r usageRow) string {
		s := marker + pad(r.name, names)
		if seconds > 0 {
			s += " " + pad(r.second, seconds)
		}
		for i, c := range r.cells {
			if show[i] {
				s += "  " + padLeft(c, cols[i])
			}
		}
		return truncate(s, w)
	}
	out := []string{st.header.Render(line("  ", head))}
	sel := v.nav.index(keys)
	end := min(v.nav.offset+v.listHeight(), len(rows))
	for i := min(v.nav.offset, end); i < end; i++ {
		if i == sel {
			out = append(out, st.selected.Render(line("> ", rows[i])))
		} else {
			out = append(out, line("  ", rows[i]))
		}
	}
	return append(out, st.header.Render(line("  ", total)))
}

func (v *usageView) info() string {
	s := "Tokens and estimated cost"
	if v.sandbox != "" {
		s += " of " + termtext.OneLine(v.sandbox, maxText)
	}
	return s + " in " + usagePeriods[v.period].name + ", for each " + string(v.groups[v.group]) + "."
}

var _ fullKeyer = (*usageView)(nil)
