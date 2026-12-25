package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/recordrule"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func init() { registerTab(3, newNetworkTab) }

// maxRecordJSON is the largest network.decision event, as JSON, that the
// log reads. The log drops a larger event.
const maxRecordJSON = 64 << 10

// displayZone is the time zone of the times on the screen. Nil is the
// local time zone. The tests set it.
var displayZone *time.Location

// localTime returns t in the time zone of the screen.
func localTime(t time.Time) time.Time {
	if displayZone != nil {
		return t.In(displayZone)
	}
	return t.Local()
}

// logRow is one record of the network log.
type logRow struct {
	// key identifies the record. Two copies of one record (from the
	// history and from an event) have the same key.
	key string
	r   api.NetworkRecord
}

// logKeys are the keys of the network log.
type logKeys struct {
	up, down, pageUp, pageDown, home, end key.Binding
	follow, blocked, details              key.Binding
	allow, allowAll, deny, denyAll        key.Binding
	// allowHelp and denyHelp show two keys in one item of the short
	// help. The view does not use them to match keys.
	allowHelp, denyHelp key.Binding
}

// logLoadedMsg is the result of a read of the history of the network log.
type logLoadedMsg struct {
	v       *logView
	gen     int
	records []api.NetworkRecord
	err     error
}

// logView is the network log: the Network tab (all sandboxes), and the
// Network part of the detail of a sandbox (one sandbox). It reads the
// history from the daemon (PolicyLog), and then adds each network.decision
// event. It keeps at most maxRows records: when a new record comes, the
// oldest goes.
type logView struct {
	e *env
	// sandbox is the name of the sandbox of the log, or "" for all
	// sandboxes.
	sandbox string
	// reserve is the number of lines of the body that the view does not
	// get, for example the sub-tab line of the detail view.
	reserve int

	rows []logRow
	// seen counts the keys of rows.
	seen map[string]int

	// loading tells that a read of the history runs. gen is the number of
	// the last read: the view ignores the result of an older read.
	loading bool
	loaded  bool
	gen     int
	// early are the records of events that came while a read ran. The
	// view adds them after the history.
	early []api.NetworkRecord
	err   error
	// stream is the state of the event stream at the last read.
	stream *streamState
	// stale tells that the view must read the history again when it
	// follows again: the event stream connected again while the view did
	// not follow.
	stale bool

	// follow tells that new records show at once. When the user stops
	// the follow, new records wait in held.
	follow  bool
	held    []api.NetworkRecord
	dropped int
	// blocked shows only the records with the decision deny.
	blocked bool
	// details shows the full selected record under the table.
	details bool
	filter  string

	// cursor is the key of the selected record, and pos its index in
	// the visible rows. tail tells that the last row is selected: then
	// the selection moves to each new record.
	cursor string
	pos    int
	tail   bool
	offset int

	keyMap logKeys
}

func newNetworkTab(e *env) tab { return newLogView(e, "", 0) }

func newLogView(e *env, sandbox string, reserve int) *logView {
	v := &logView{e: e, sandbox: sandbox, reserve: reserve, seen: map[string]int{}, follow: true, tail: true}
	v.keyMap = logKeys{
		up:       key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", "up")),
		down:     key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", "down")),
		pageUp:   key.NewBinding(key.WithKeys("pgup"), key.WithHelp("pgup", "page up")),
		pageDown: key.NewBinding(key.WithKeys("pgdown"), key.WithHelp("pgdown", "page down")),
		home:     key.NewBinding(key.WithKeys("home", "g"), key.WithHelp("g", "first")),
		end:      key.NewBinding(key.WithKeys("end", "G"), key.WithHelp("G", "last")),
		follow:   key.NewBinding(key.WithKeys("f"), key.WithHelp("f", "pause")),
		blocked:  key.NewBinding(key.WithKeys("b"), key.WithHelp("b", "blocked only")),
		details:  key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "details")),
		allow:    key.NewBinding(key.WithKeys("a"), key.WithHelp("a", "allow for sandbox")),
		allowAll: key.NewBinding(key.WithKeys("A"), key.WithHelp("A", "allow for all")),
		deny:     key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "deny for sandbox")),
		denyAll:  key.NewBinding(key.WithKeys("D"), key.WithHelp("D", "deny for all")),
		// The short help shows a and A, and d and D, as one item.
		allowHelp: key.NewBinding(key.WithKeys("a", "A"), key.WithHelp("a/A", "allow")),
		denyHelp:  key.NewBinding(key.WithKeys("d", "D"), key.WithHelp("d/D", "deny")),
	}
	return v
}

func (v *logView) title() string { return "Network" }

func (v *logView) init() tea.Cmd { return v.load() }

// keys returns the keys for the short help. The full help also shows the
// movement keys, and each rule key with its scope. The detail of a sandbox
// has keys of its own, so its short help has no room for the key b.
func (v *logView) keys() []key.Binding {
	k := v.keyMap
	out := []key.Binding{k.details, k.allowHelp, k.denyHelp, k.follow}
	if v.sandbox == "" {
		out = append(out, k.blocked)
	}
	return out
}

func (v *logView) fullKeys() []key.Binding {
	k := v.keyMap
	return []key.Binding{k.up, k.down, k.pageUp, k.pageDown, k.home, k.end, k.details, k.allow, k.allowAll, k.deny, k.denyAll, k.follow, k.blocked}
}

func (v *logView) setFilter(text string) {
	v.filter = text
	v.fix()
}

// load returns the command that reads the history of the log.
func (v *logView) load() tea.Cmd {
	v.gen++
	v.loading = true
	v.stale = false
	v.stream = v.e.stream
	p := &api.GetPolicyLogParams{Limit: ptrTo(maxRows)}
	if v.sandbox != "" {
		s := v.sandbox
		p.Sandbox = &s
	}
	if v.blocked {
		d := api.GetPolicyLogParamsDecisionDeny
		p.Decision = &d
	}
	gen, c, ctx := v.gen, v.e.c, v.e.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		recs, err := c.PolicyLog(ctx, p)
		return logLoadedMsg{v: v, gen: gen, records: recs, err: err}
	}
}

func (v *logView) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case logLoadedMsg:
		if msg.v == v && msg.gen == v.gen {
			v.setHistory(msg)
		}
	case eventsMsg:
		v.addEvents(msg.events)
	case refreshMsg:
		return v.load()
	case sandboxesMsg:
		// The app lists the sandboxes after each new connection of the
		// event stream. Events can be lost while the stream is down, so
		// read the history again.
		if s := v.e.stream; s != nil && s.up && s != v.stream {
			if !v.follow {
				v.stream, v.stale = s, true
				return nil
			}
			return v.load()
		}
	case tea.WindowSizeMsg:
		v.fix()
	case tea.KeyPressMsg:
		return v.key(msg)
	}
	return nil
}

// setHistory keeps the result of a read of the history. The records of
// the events that came during the read follow the history.
func (v *logView) setHistory(msg logLoadedMsg) {
	v.loading = false
	v.loaded = true
	v.err = msg.err
	if msg.err != nil {
		if v.e.ctx.Err() == nil {
			v.e.setError("Cannot read the network log", msg.err)
		}
		for _, r := range v.early {
			v.add(r)
		}
		v.early = nil
		v.fix()
		return
	}
	recs := msg.records
	if len(recs) > maxRows {
		recs = recs[len(recs)-maxRows:]
	}
	all := make([]api.NetworkRecord, 0, len(recs)+len(v.early))
	all = append(all, recs...)
	all = append(all, v.early...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].Time.Before(all[j].Time) })
	v.rows, v.seen = nil, map[string]int{}
	for _, r := range all {
		if v.match(r) {
			v.add(r)
		}
	}
	v.early, v.held, v.dropped = nil, nil, 0
	v.fix()
}

// addEvents adds the records of the network.decision events.
func (v *logView) addEvents(evs []api.Event) {
	for _, ev := range evs {
		r, ok := recordOfEvent(ev)
		if !ok || !v.match(r) {
			continue
		}
		switch {
		case v.loading:
			v.early = appendRing(v.early, r, nil)
		case !v.follow:
			v.held = appendRing(v.held, r, &v.dropped)
		default:
			v.add(r)
		}
	}
	v.fix()
}

// appendRing appends r and keeps at most maxRows records. It adds each
// record that it drops to dropped, when dropped is not nil.
func appendRing(list []api.NetworkRecord, r api.NetworkRecord, dropped *int) []api.NetworkRecord {
	if len(list) >= maxRows {
		list = append(list[:0], list[1:]...)
		if dropped != nil {
			*dropped++
		}
	}
	return append(list, r)
}

// match tells if a record is for the log: the sandbox of the log, and a
// deny when the log shows blocked records only.
func (v *logView) match(r api.NetworkRecord) bool {
	if v.sandbox != "" && r.Sandbox != v.sandbox {
		return false
	}
	return !v.blocked || r.Decision == api.NetworkRecordDecisionDeny
}

// add adds a record as the newest row, unless the log has it. When the log
// has maxRows rows, the oldest row goes.
func (v *logView) add(r api.NetworkRecord) {
	k := recordKey(r)
	if v.seen[k] > 0 {
		return
	}
	if len(v.rows) >= maxRows {
		old := v.rows[0].key
		if v.seen[old]--; v.seen[old] <= 0 {
			delete(v.seen, old)
		}
		v.rows = append(v.rows[:0], v.rows[1:]...)
	}
	v.rows = append(v.rows, logRow{key: k, r: r})
	v.seen[k]++
}

// recordKey identifies a record.
func recordKey(r api.NetworkRecord) string {
	return fmt.Sprintf("%d|%s|%s|%s|%d|%s|%s|%s", r.Time.UnixNano(), r.Sandbox, r.Host, orEmpty(r.Ip), r.Port, r.PathType, r.Decision, r.RuleId)
}

// recordOfEvent returns the record of a network.decision event. It drops
// a record that is too large, or that has no host and no address.
func recordOfEvent(ev api.Event) (api.NetworkRecord, bool) {
	if ev.Type != events.TypeNetworkDecision || ev.Data == nil {
		return api.NetworkRecord{}, false
	}
	b, err := json.Marshal(ev.Data)
	if err != nil || len(b) > maxRecordJSON {
		return api.NetworkRecord{}, false
	}
	var r api.NetworkRecord
	if err := json.Unmarshal(b, &r); err != nil || r.Host == "" && orEmpty(r.Ip) == "" {
		return api.NetworkRecord{}, false
	}
	return r, true
}

// orEmpty returns *s, or "" when s is nil.
func orEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ptrTo returns a pointer to v.
func ptrTo[T any](v T) *T { return &v }

func (v *logView) key(k tea.KeyPressMsg) tea.Cmd {
	km := v.keyMap
	switch {
	case key.Matches(k, km.up):
		v.move(-1)
	case key.Matches(k, km.down):
		v.move(1)
	case key.Matches(k, km.pageUp):
		v.move(-v.listHeight())
	case key.Matches(k, km.pageDown):
		v.move(v.listHeight())
	case key.Matches(k, km.home):
		v.move(-maxRows)
	case key.Matches(k, km.end):
		v.move(maxRows)
	case key.Matches(k, km.follow):
		return v.toggleFollow()
	case key.Matches(k, km.blocked):
		v.blocked = !v.blocked
		v.rows, v.seen, v.early, v.held, v.dropped = nil, map[string]int{}, nil, nil, 0
		v.loaded, v.tail, v.cursor = false, true, ""
		v.setKeyHelp()
		return v.load()
	case key.Matches(k, km.details):
		v.details = !v.details
		v.setKeyHelp()
		v.fix()
	case key.Matches(k, km.allow):
		return v.ruleKey(recordrule.Allow, recordrule.ScopeSandbox)
	case key.Matches(k, km.allowAll):
		return v.ruleKey(recordrule.Allow, recordrule.ScopeGlobal)
	case key.Matches(k, km.deny):
		return v.ruleKey(recordrule.Deny, recordrule.ScopeSandbox)
	case key.Matches(k, km.denyAll):
		return v.ruleKey(recordrule.Deny, recordrule.ScopeGlobal)
	}
	return nil
}

// toggleFollow stops the follow, or follows again. The records that came
// while the view did not follow show now.
func (v *logView) toggleFollow() tea.Cmd {
	v.follow = !v.follow
	v.setKeyHelp()
	if !v.follow {
		return nil
	}
	if v.stale || v.dropped > 0 {
		// Records are lost: read the history again.
		v.held, v.dropped = nil, 0
		v.tail = true
		return v.load()
	}
	for _, r := range v.held {
		v.add(r)
	}
	v.held = nil
	v.tail = true
	v.fix()
	return nil
}

// setKeyHelp sets the help of the keys f, b and enter for the state of the
// view.
func (v *logView) setKeyHelp() {
	if v.details {
		v.keyMap.details.SetHelp("enter", "hide details")
	} else {
		v.keyMap.details.SetHelp("enter", "details")
	}
	if v.follow {
		v.keyMap.follow.SetHelp("f", "pause")
	} else {
		v.keyMap.follow.SetHelp("f", "follow")
	}
	if v.blocked {
		v.keyMap.blocked.SetHelp("b", "all records")
	} else {
		v.keyMap.blocked.SetHelp("b", "blocked only")
	}
}

// ruleKey shows the rule for the selected record, and asks before it adds
// the rule.
func (v *logView) ruleKey(decision, scope string) tea.Cmd {
	row := v.selected()
	if row == nil {
		return nil
	}
	rule, err := recordrule.Rule(recordrule.FromNetworkRecord(row.r, decision, scope))
	if err != nil {
		// The error of Rule has no text from the guest.
		v.e.setError("Cannot make a rule from this record", err)
		return nil
	}
	v.e.ask(rulePrompt(v.e, rule))
	return nil
}

// rulePrompt returns the question before a rule from the network log is
// added. The question shows the exact rule.
func rulePrompt(e *env, rule api.PolicyRuleCreate) prompt {
	verb := "Allow"
	if rule.Decision == api.RuleDecisionDeny {
		verb = "Deny"
	}
	// maxErrorText keeps the full host and port of a host name of the
	// largest length: the prompt shows the exact rule.
	target := termtext.OneLine(strings.Join(rule.Hosts, ", "), maxErrorText)
	scope, ruleScope := "all sandboxes", "global (all sandboxes)"
	if rule.Sandbox != nil {
		scope = "the sandbox " + termtext.OneLine(*rule.Sandbox, maxText)
		ruleScope = scope
	}
	lines := []string{
		"Rule: " + strings.ToLower(verb) + " network to " + target,
		"Scope: " + ruleScope,
		"",
		"The rule is for this exact host and port. It has no wildcard.",
	}
	if rule.Sandbox == nil {
		lines = append(lines, "A global rule changes the policy of each sandbox.")
	}
	done := "Added the rule: " + strings.ToLower(verb) + " " + target + " for " + scope + "."
	c, ctx := e.c, e.ctx
	return prompt{
		question: verb + " " + target + " for " + scope + "?",
		lines:    lines,
		yesLabel: "add the rule",
		yes: func() tea.Msg {
			ctx, cancel := context.WithTimeout(ctx, callTimeout)
			defer cancel()
			if _, err := c.CreatePolicyRule(ctx, rule); err != nil {
				return errorMsg{what: "Cannot add the rule", err: err}
			}
			return statusMsg{text: done}
		},
	}
}

// visible returns the rows that match the filter.
func (v *logView) visible() []logRow {
	if v.filter == "" {
		return v.rows
	}
	f := strings.ToLower(v.filter)
	var out []logRow
	for _, r := range v.rows {
		if strings.Contains(strings.ToLower(v.searchText(r.r)), f) {
			out = append(out, r)
		}
	}
	return out
}

// searchText is the text of a record that the filter searches.
func (v *logView) searchText(r api.NetworkRecord) string {
	return strings.Join([]string{
		termtext.OneLine(r.Sandbox, maxText), string(r.Decision), recordTarget(r),
		string(r.PathType), termtext.OneLine(r.RuleId, maxText), recordDetails(r),
	}, " ")
}

// index returns the index of the selected row in rows. rows must not be
// empty.
func (v *logView) index(rows []logRow) int {
	if v.tail {
		return len(rows) - 1
	}
	for i, r := range rows {
		if r.key == v.cursor {
			return i
		}
	}
	return min(max(v.pos, 0), len(rows)-1)
}

// selected returns the selected row, or nil.
func (v *logView) selected() *logRow {
	rows := v.visible()
	if len(rows) == 0 {
		return nil
	}
	r := rows[v.index(rows)]
	return &r
}

// listHeight is the number of rows on the screen: the body less the
// lines of the container, the header of the table and the details.
func (v *logView) listHeight() int {
	h := v.e.bodyHeight - v.reserve
	return max(h-1-v.detailHeight(h), 1)
}

// maxRecordLines is the largest height of the details of a record, with the
// line above them.
const maxRecordLines = 14

// detailHeight is the number of lines of the details in a view of h lines.
// It does not depend on the record, so that the table does not move when
// the user selects another record.
func (v *logView) detailHeight(h int) int {
	if !v.details {
		return 0
	}
	return min(maxRecordLines, h/2)
}

// fix keeps the cursor on a row that exists, and on the screen.
func (v *logView) fix() {
	rows := v.visible()
	if len(rows) == 0 {
		v.offset = 0
		return
	}
	i := v.index(rows)
	v.cursor, v.pos = rows[i].key, i
	h := v.listHeight()
	if i < v.offset {
		v.offset = i
	}
	if i >= v.offset+h {
		v.offset = i - h + 1
	}
	v.offset = max(min(v.offset, len(rows)-h), 0)
}

// move moves the cursor by n rows.
func (v *logView) move(n int) {
	rows := v.visible()
	if len(rows) == 0 {
		return
	}
	i := min(max(v.index(rows)+n, 0), len(rows)-1)
	v.cursor, v.pos = rows[i].key, i
	v.tail = i == len(rows)-1
	v.fix()
}

// Widths of the columns of the log.
const (
	colTime     = 8
	colDecision = 8
	colPath     = 11
	minTarget   = 16
	maxTarget   = 40
	minDetails  = 12
)

// logColumns are the widths of the columns that change. A width of 0
// hides the column.
type logColumns struct {
	sandbox, target, rule, details int
}

func (v *logView) columns(rows []logRow, w int) logColumns {
	c := logColumns{target: minTarget, rule: 4}
	if v.sandbox == "" {
		c.sandbox = 7
	}
	for _, r := range rows {
		if v.sandbox == "" {
			c.sandbox = max(c.sandbox, width(termtext.OneLine(r.r.Sandbox, 16)))
		}
		c.target = max(c.target, width(recordTarget(r.r)))
		c.rule = max(c.rule, width(termtext.OneLine(r.r.RuleId, 16)))
	}
	c.target = min(c.target, maxTarget)
	fixed := func() int {
		n := colMarker + colTime + 1 + colDecision + 1 + c.target + 1 + colPath + 1
		if c.sandbox > 0 {
			n += c.sandbox + 1
		}
		if c.rule > 0 {
			n += c.rule + 1
		}
		return n
	}
	if w-fixed() < minDetails {
		c.rule = 0
	}
	if w-fixed() < minDetails {
		c.target = max(minTarget, c.target-(minDetails-(w-fixed())))
	}
	c.details = max(w-fixed(), 0)
	return c
}

// cells returns the cells of one line of the table.
func (c logColumns) cells(marker, at, sandbox, decision, target, path, rule, details string) []string {
	out := []string{pad(marker, colMarker) + pad(at, colTime)}
	if c.sandbox > 0 {
		out = append(out, pad(sandbox, c.sandbox))
	}
	out = append(out, pad(decision, colDecision), pad(target, c.target), pad(path, colPath))
	if c.rule > 0 {
		out = append(out, pad(rule, c.rule))
	}
	if c.details > 0 {
		out = append(out, truncate(details, c.details))
	}
	return out
}

func (v *logView) view(w, h int) string {
	st := v.e.st
	rows := v.visible()
	c := v.columns(rows, w-1)
	head := strings.Join(c.cells("", "TIME", "SANDBOX", "DECISION", "TARGET", "PATH", "RULE", "DETAILS"), " ")
	lines := []string{st.header.Render(truncate(strings.TrimRight(head, " "), w))}
	switch {
	case !v.loaded && v.loading:
		lines = append(lines, "  Reading the network log…")
	case len(v.rows) == 0 && v.err != nil:
		lines = append(lines, "  Cannot read the network log. Press r to try again.")
	case len(v.rows) == 0 && v.blocked:
		lines = append(lines, "  No blocked connections.")
	case len(v.rows) == 0:
		lines = append(lines, "  No network records.")
	case len(rows) == 0:
		lines = append(lines, "  No record matches the filter.")
	}
	if len(rows) > 0 {
		sel := v.index(rows)
		dh := v.detailHeight(h)
		end := min(v.offset+max(h-1-dh, 0), len(rows))
		for i := v.offset; i < end; i++ {
			lines = append(lines, v.rowLine(rows[i].r, c, i == sel, w))
		}
		if dh > 1 {
			for len(lines) < h-dh {
				lines = append(lines, "")
			}
			lines = append(lines, st.faint.Render(st.rule(w)))
			detail := v.recordLines(rows[sel].r, w)
			if len(detail) > dh-1 {
				detail = append(detail[:dh-2:dh-2], st.warn.Render(truncate(" … More details do not fit. To see them, run: sandpit policy log --wide", w)))
			}
			lines = append(lines, detail...)
		}
	}
	return strings.Join(lines, "\n")
}

// recordLines render all fields of a record. The most important fields come
// first, because a low screen cuts the last ones. All text is clean, and
// each line has at most w cells.
func (v *logView) recordLines(r api.NetworkRecord, w int) []string {
	st := v.e.st
	var out []string
	add := func(label, text string, style func(...string) string) {
		if text == "" {
			return
		}
		for i, l := range wrap(text, max(w-14, 10)) {
			if i > 0 {
				label = ""
			}
			l = truncate(" "+pad(label, 12)+" "+l, w)
			if style != nil {
				l = style(l)
			}
			out = append(out, l)
		}
	}
	// A host name of the largest length fits.
	target := termtext.OneLine(recordHost(r), maxErrorText)
	if r.Port != 0 {
		target += ":" + strconv.Itoa(r.Port)
	}
	add("Target", target, nil)
	decision, style := termtext.OneLine(string(r.Decision), maxText), st.good.Render
	if r.Decision == api.NetworkRecordDecisionDeny {
		style = st.bad.Render
	}
	if k := termtext.OneLine(orEmpty(r.Kind), maxText); k != "" && k != "network" {
		decision += " (" + k + ")"
	}
	add("Decision", decision, style)
	if r.Count != nil {
		text := count(*r.Count, "record", "records")
		if r.Since != nil {
			text += " since " + localTime(*r.Since).Format("2006-01-02 15:04:05")
		}
		add("Stands for", text, nil)
	}
	add("Reason", termtext.OneLine(orEmpty(r.Reason), maxErrorText), nil)
	add("Rule", termtext.OneLine(r.RuleId, maxErrorText), nil)
	if g := recordrule.AllowGroup(r); g != "" {
		cmd := "sandpit policy allow group " + g
		if sb := termtext.OneLine(r.Sandbox, maxText); sb != "" {
			cmd += " --sandbox " + sb
		}
		// The reason names the group.
		add("Group", "To allow the group "+g+", run: "+cmd, nil)
	}
	if m := termtext.OneLine(orEmpty(r.Method), maxText); m != "" {
		text := strings.TrimSpace(m + " " + termtext.OneLine(orEmpty(r.Path), maxURLText))
		if r.Status != nil {
			text += " (status " + strconv.Itoa(*r.Status) + ")"
		}
		add("Request", text, nil)
	}
	mcp := []string{termtext.OneLine(orEmpty(r.McpServer), maxText), termtext.OneLine(orEmpty(r.McpMethod), maxText), termtext.OneLine(orEmpty(r.McpTool), maxText)}
	add("MCP", strings.Join(strings.Fields(strings.Join(mcp, " ")), " "), nil)
	if r.BytesSent != nil || r.BytesReceived != nil {
		n := func(p *int64) string {
			if p == nil {
				return "-"
			}
			return humanSize(*p)
		}
		add("Bytes", "sent "+n(r.BytesSent)+", received "+n(r.BytesReceived), nil)
	}
	at := localTime(r.Time).Format("2006-01-02 15:04:05")
	if r.DurationMs != nil {
		at += ", took " + (time.Duration(*r.DurationMs) * time.Millisecond).String()
	}
	add("Time", at, nil)
	add("Sandbox", termtext.OneLine(r.Sandbox, maxText), nil)
	conn := termtext.OneLine(string(r.PathType), maxText)
	if ip := termtext.OneLine(orEmpty(r.Ip), maxText); ip != "" && r.Host != "" {
		conn += ", address " + ip
	}
	add("Connection", conn, nil)
	return out
}

// rowLine renders one record.
func (v *logView) rowLine(r api.NetworkRecord, c logColumns, selected bool, w int) string {
	st := v.e.st
	marker := ""
	if selected {
		marker = ">"
	}
	rule := termtext.OneLine(r.RuleId, maxText)
	if rule == "" {
		rule = "-"
	}
	cells := c.cells(marker, localTime(r.Time).Format("15:04:05"), termtext.OneLine(r.Sandbox, maxText),
		termtext.OneLine(string(r.Decision), colDecision), recordTarget(r), termtext.OneLine(string(r.PathType), colPath),
		rule, recordDetails(r))
	line := strings.Join(cells, " ")
	switch {
	case selected:
		return st.selected.Render(pad(line, w))
	case width(line) > w:
		// A narrow screen: the columns do not fit. Cut the line, with no
		// colours.
		return truncate(strings.TrimRight(line, " "), w)
	}
	i := 1
	if c.sandbox > 0 {
		i = 2
	}
	if r.Decision == api.NetworkRecordDecisionDeny {
		cells[i] = st.bad.Render(cells[i])
	} else {
		cells[i] = st.good.Render(cells[i])
	}
	return strings.TrimRight(strings.Join(cells, " "), " ")
}

// recordTarget returns the host and the port of a record, or the address
// and the port when the record has no host name. The text is clean.
func recordTarget(r api.NetworkRecord) string {
	host := termtext.OneLine(recordHost(r), maxText)
	if r.Port == 0 {
		return host
	}
	return host + ":" + strconv.Itoa(r.Port)
}

// recordHost returns the host of a record, or its address when it has no
// host name. The text can come from the guest: clean it.
func recordHost(r api.NetworkRecord) string {
	if r.Host != "" {
		return r.Host
	}
	if ip := orEmpty(r.Ip); strings.Contains(ip, ":") {
		return "[" + ip + "]"
	}
	return orEmpty(r.Ip)
}

// recordDetails returns the details of a record, as sandpit policy log
// shows them: the method, the path and the status of an HTTP request, the
// kind, and the reason of a deny. The text is clean.
func recordDetails(r api.NetworkRecord) string {
	var details []string
	if m := orEmpty(r.Method); m != "" {
		d := m + " " + orEmpty(r.Path)
		if r.Status != nil {
			d += " " + strconv.Itoa(*r.Status)
		}
		details = append(details, d)
	}
	if k := orEmpty(r.Kind); k != "" && k != "network" {
		details = append(details, k)
	}
	// The reason of a summary record has its count.
	if reason := orEmpty(r.Reason); reason != "" && (r.Decision == api.NetworkRecordDecisionDeny || r.Count != nil) {
		details = append(details, reason)
	}
	return termtext.OneLine(strings.Join(details, "; "), maxErrorText)
}

func (v *logView) info() string {
	if !v.loaded {
		return ""
	}
	s := count(len(v.rows), "record", "records")
	if v.blocked {
		s += " (blocked only)"
	}
	if v.follow {
		s += ". Following the log."
	} else {
		s += fmt.Sprintf(". Paused: %s wait.", count(len(v.held)+v.dropped, "new record", "new records"))
	}
	if v.filter != "" {
		s += fmt.Sprintf(" Filter %q: %d shown.", v.filter, len(v.visible()))
	}
	return s
}

var (
	_ filterer  = (*logView)(nil)
	_ fullKeyer = (*logView)(nil)
)
