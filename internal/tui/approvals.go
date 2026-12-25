package tui

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func init() { registerTab(2, newApprovalsTab) }

// Messages of the Approvals tab.
type (
	// approvalsMsg is the result of a list of the approvals.
	approvalsMsg struct {
		t    *approvalsTab
		list []api.Approval
		// state is the state of the approvals of connections.
		state approvalState
		err   error
	}
	// approvalsSetMsg is the result of a change of the approvals of
	// connections.
	approvalsSetMsg struct {
		t    *approvalsTab
		done string
		err  error
	}
	// answerAskMsg asks the tab to answer an approval. The yes answer of
	// a question sends it.
	answerAskMsg struct {
		t        *approvalsTab
		ap       api.Approval
		decision api.ApprovalAnswerDecision
		scope    api.ApprovalAnswerScope
	}
	// answerMsg is the result of an answer to an approval.
	answerMsg struct {
		t    *approvalsTab
		id   string
		done string
		err  error
	}
)

// approvalKeys are the keys of the Approvals tab.
type approvalKeys struct {
	up, down, pageUp, pageDown, home, end key.Binding
	once, sandbox, always, deny           key.Binding
	// toggle turns the approvals of connections on or off.
	toggle key.Binding
}

// approvalState tells if the daemon asks about a connection that no rule
// matches.
type approvalState struct {
	// known is false when the dashboard could not read the state.
	known   bool
	enabled bool
	// orgOff tells that the organisation policy turns the approvals off.
	orgOff  bool
	timeout time.Duration
}

// approvalsTab lists the approvals that wait for an answer, and answers
// them with the scopes of the API.
type approvalsTab struct {
	e      *env
	list   []api.Approval
	total  int
	loaded bool
	state  approvalState
	// listing tells that a list call runs, and again that the tab must
	// list again at its end.
	listing bool
	again   bool
	// stream is the state of the event stream at the last list.
	stream *streamState
	// busy holds the IDs of the approvals with an answer that runs.
	busy map[string]bool

	// cursor is the ID of the selected approval, and pos its index in
	// the visible rows.
	cursor string
	pos    int
	offset int
	filter string
	keyMap approvalKeys
}

func newApprovalsTab(e *env) tab {
	t := &approvalsTab{e: e, busy: map[string]bool{}}
	t.keyMap = approvalKeys{
		up:       key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", "up")),
		down:     key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", "down")),
		pageUp:   key.NewBinding(key.WithKeys("pgup"), key.WithHelp("pgup", "page up")),
		pageDown: key.NewBinding(key.WithKeys("pgdown"), key.WithHelp("pgdown", "page down")),
		home:     key.NewBinding(key.WithKeys("home", "g"), key.WithHelp("g", "first")),
		end:      key.NewBinding(key.WithKeys("end", "G"), key.WithHelp("G", "last")),
		once:     key.NewBinding(key.WithKeys("enter", "o"), key.WithHelp("enter/o", "allow once")),
		sandbox:  key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "allow for sandbox")),
		always:   key.NewBinding(key.WithKeys("A"), key.WithHelp("A", "allow always")),
		deny:     key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "deny")),
		toggle:   key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "turn approvals on"), key.WithDisabled()),
	}
	return t
}

// title shows the number of approvals that wait.
func (t *approvalsTab) title() string {
	if t.total > 0 {
		return fmt.Sprintf("Approvals (%d)", t.total)
	}
	return "Approvals"
}

func (t *approvalsTab) init() tea.Cmd { return t.load() }

// keys returns the keys for the short help: the keys that answer a request,
// or the key that turns the approvals on or off when no request waits. The
// full help shows all keys.
func (t *approvalsTab) keys() []key.Binding {
	k := t.keyMap
	if len(t.list) == 0 && t.state.known {
		return []key.Binding{k.toggle}
	}
	return []key.Binding{k.once, k.sandbox, k.always, k.deny}
}

func (t *approvalsTab) fullKeys() []key.Binding {
	k := t.keyMap
	return []key.Binding{k.up, k.down, k.pageUp, k.pageDown, k.home, k.end, k.once, k.sandbox, k.always, k.deny, k.toggle}
}

func (t *approvalsTab) setFilter(text string) {
	t.filter = text
	t.fix()
}

// load returns the command that lists the approvals. When a list runs, the
// tab lists again at its end.
func (t *approvalsTab) load() tea.Cmd {
	if t.listing {
		t.again = true
		return nil
	}
	t.listing = true
	t.stream = t.e.stream
	c, ctx := t.e.c, t.e.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		list, err := c.ListApprovals(ctx)
		return approvalsMsg{t: t, list: list, state: readApprovalState(ctx, c), err: err}
	}
}

// readApprovalState reads the state of the approvals of connections. An
// error is not important: then the tab does not show the state.
func readApprovalState(ctx context.Context, c *client.Client) approvalState {
	pol, err := c.GetPolicy(ctx)
	if err != nil {
		return approvalState{}
	}
	s := approvalState{known: true, enabled: pol.Approvals.Enabled, timeout: time.Duration(pol.Approvals.TimeoutSeconds) * time.Second}
	if org, err := c.OrgPolicy(ctx); err == nil && org.State == api.OrgPolicyStateActive && org.Approvals != nil {
		s.orgOff = *org.Approvals == api.OrgSwitchOff
	}
	return s
}

// setState keeps the state of the approvals, and sets the help of the key
// that changes it.
func (t *approvalsTab) setState(s approvalState) {
	if !s.known {
		return
	}
	t.state = s
	help := "turn approvals on"
	if s.enabled {
		help = "turn approvals off"
	}
	t.keyMap.toggle.SetHelp("t", help)
	t.keyMap.toggle.SetEnabled(!s.orgOff)
}

// offText tells that the approvals of connections are off, or returns "".
func (s approvalState) offText() string {
	switch {
	case !s.known:
		return ""
	case s.orgOff:
		return "The organisation policy turns the approvals of connections off."
	case !s.enabled:
		return "Approvals of connections are off."
	}
	return ""
}

// togglePrompt returns the question before a change of the approvals of
// connections.
func (t *approvalsTab) togglePrompt() prompt {
	s := t.state
	on := !s.enabled
	p := prompt{
		question: "Turn on the approvals of connections?",
		lines: []string{
			fmt.Sprintf("A connection that no rule matches then waits %s for your answer.", s.timeout),
			"With no answer, the daemon denies it. This applies to all sandboxes.",
		},
		yesLabel: "turn on",
	}
	done := "Approvals of connections are on."
	if !on {
		p = prompt{
			question: "Turn off the approvals of connections?",
			lines:    []string{"The daemon then denies a connection that no rule allows, and does not ask.", "This applies to all sandboxes."},
			yesLabel: "turn off",
		}
		done = "Approvals of connections are off."
	}
	c, ctx := t.e.c, t.e.ctx
	p.yes = func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		_, err := c.UpdatePolicy(ctx, api.PolicyUpdate{Approvals: &api.ApprovalSettings{Enabled: on, TimeoutSeconds: int(s.timeout / time.Second)}})
		return approvalsSetMsg{t: t, done: done, err: err}
	}
	return p
}

func (t *approvalsTab) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case approvalsMsg:
		if msg.t == t {
			return t.setList(msg)
		}
	case approvalsSetMsg:
		if msg.t != t {
			return nil
		}
		if msg.err != nil {
			t.e.setError("Cannot change the approvals", msg.err)
		} else {
			t.e.setStatus(msg.done)
		}
		return t.load()
	case answerAskMsg:
		if msg.t == t {
			return t.answer(msg.ap, msg.decision, msg.scope)
		}
	case answerMsg:
		if msg.t != t {
			return nil
		}
		delete(t.busy, msg.id)
		if msg.err != nil {
			t.e.status = ""
			t.e.setError("Cannot answer the approval", msg.err)
		} else {
			t.e.status = msg.done
		}
		return t.load()
	case eventsMsg:
		for _, ev := range msg.events {
			if strings.HasPrefix(ev.Type, "approval.") {
				return t.load()
			}
		}
	case refreshMsg:
		return t.load()
	case sandboxesMsg:
		// Events can be lost while the event stream is down.
		if s := t.e.stream; s != nil && s.up && s != t.stream {
			return t.load()
		}
	case tea.WindowSizeMsg:
		t.fix()
	case tea.KeyPressMsg:
		return t.key(msg)
	}
	return nil
}

// setList keeps the result of a list.
func (t *approvalsTab) setList(msg approvalsMsg) tea.Cmd {
	t.listing = false
	var next tea.Cmd
	if t.again {
		t.again = false
		next = t.load()
	}
	if msg.err != nil {
		if t.e.ctx.Err() == nil {
			t.e.setError("Cannot list the approvals", msg.err)
		}
		return next
	}
	list := msg.list
	sort.SliceStable(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	t.total = len(list)
	if len(list) > maxRows {
		list = list[:maxRows]
	}
	t.list = list
	t.loaded = true
	t.setState(msg.state)
	t.fix()
	return next
}

// visible returns the approvals that match the filter.
func (t *approvalsTab) visible() []api.Approval {
	if t.filter == "" {
		return t.list
	}
	f := strings.ToLower(t.filter)
	var out []api.Approval
	for _, ap := range t.list {
		text := termtext.OneLine(ap.Sandbox, maxText) + " " + approvalKindOf(ap) + " " + approvalRequest(ap)
		if strings.Contains(strings.ToLower(text), f) {
			out = append(out, ap)
		}
	}
	return out
}

// index returns the index of the selected approval in list. list must not
// be empty.
func (t *approvalsTab) index(list []api.Approval) int {
	for i, ap := range list {
		if ap.Id == t.cursor {
			return i
		}
	}
	return min(max(t.pos, 0), len(list)-1)
}

// selected returns the selected approval, or nil.
func (t *approvalsTab) selected() *api.Approval {
	list := t.visible()
	if len(list) == 0 {
		return nil
	}
	ap := list[t.index(list)]
	return &ap
}

// tableHeight is the number of approvals on the screen. The detail of the
// selected approval takes the lower part of the body.
func (t *approvalsTab) tableHeight() int {
	return max((t.e.bodyHeight-1)/2, 1)
}

func (t *approvalsTab) fix() {
	list := t.visible()
	if len(list) == 0 {
		t.offset = 0
		return
	}
	i := t.index(list)
	t.cursor, t.pos = list[i].Id, i
	h := t.tableHeight()
	if i < t.offset {
		t.offset = i
	}
	if i >= t.offset+h {
		t.offset = i - h + 1
	}
	t.offset = max(min(t.offset, len(list)-h), 0)
}

func (t *approvalsTab) move(n int) {
	list := t.visible()
	if len(list) == 0 {
		return
	}
	i := min(max(t.index(list)+n, 0), len(list)-1)
	t.cursor = list[i].Id
	t.fix()
}

func (t *approvalsTab) key(k tea.KeyPressMsg) tea.Cmd {
	km := t.keyMap
	switch {
	case key.Matches(k, km.up):
		t.move(-1)
		return nil
	case key.Matches(k, km.down):
		t.move(1)
		return nil
	case key.Matches(k, km.pageUp):
		t.move(-t.tableHeight())
		return nil
	case key.Matches(k, km.pageDown):
		t.move(t.tableHeight())
		return nil
	case key.Matches(k, km.home):
		t.move(-maxRows)
		return nil
	case key.Matches(k, km.end):
		t.move(maxRows)
		return nil
	case key.Matches(k, km.toggle):
		t.e.ask(t.togglePrompt())
		return nil
	}
	ap := t.selected()
	if ap == nil {
		return nil
	}
	kind := approvalKindOf(*ap)
	switch {
	case key.Matches(k, km.once):
		return t.answer(*ap, api.ApprovalAnswerDecisionAllow, api.ApprovalAnswerScopeOnce)
	case key.Matches(k, km.sandbox):
		if kind == string(api.ApprovalKindKit) {
			t.e.setStatus("A kit approval has no sandbox scope. Press o to allow once, or A to allow always.")
			return nil
		}
		return t.answer(*ap, api.ApprovalAnswerDecisionAllow, api.ApprovalAnswerScopeSandbox)
	case key.Matches(k, km.always):
		switch kind {
		case string(api.ApprovalKindSSHSign):
			t.e.setStatus("An SSH signature cannot be allowed always. Press o to allow once, or s to allow for the sandbox.")
			return nil
		case string(api.ApprovalKindBrowser):
			t.e.setStatus("A browser request cannot be allowed always. Press o to allow once, or s to allow for the sandbox.")
			return nil
		}
		t.e.ask(t.alwaysPrompt(*ap))
		return nil
	case key.Matches(k, km.deny):
		return t.answer(*ap, api.ApprovalAnswerDecisionDeny, api.ApprovalAnswerScopeOnce)
	}
	return nil
}

// alwaysPrompt returns the question before an allow with the scope
// always. It shows the warning of the approval, and for kits, each
// permission that the allow gives.
func (t *approvalsTab) alwaysPrompt(ap api.Approval) prompt {
	var question string
	var lines []string
	if approvalKindOf(ap) == string(api.ApprovalKindKit) {
		question = "Allow the kits " + approvalRequest(ap) + " always?"
		lines = append(lines, "Sandpit stores a grant for these kits. A new sandbox with the same kits does not ask again.")
		kit := kitLines(ap.Kit)
		if len(kit) > maxPromptKitLines {
			more := len(kit) - (maxPromptKitLines - 1)
			kit = append(kit[:maxPromptKitLines-1:maxPromptKitLines-1],
				fmt.Sprintf("… and %s. To see all of them, run: sandpit approvals", count(more, "more line", "more lines")))
		}
		lines = append(lines, kit...)
	} else {
		// The question can be too long for the box: this line shows the
		// full host and port.
		question = "Allow " + approvalRequest(ap) + " always?"
		lines = append(lines, "Sandpit adds a global allow rule for "+approvalRequest(ap)+". Each sandbox can then connect to it.")
	}
	if w := termtext.OneLine(orEmpty(ap.Warning), maxErrorText); w != "" {
		lines = append(lines, "Warning: "+w)
	}
	ask := answerAskMsg{t: t, ap: ap, decision: api.ApprovalAnswerDecisionAllow, scope: api.ApprovalAnswerScopeAlways}
	return prompt{
		question: question,
		lines:    lines,
		yesLabel: "allow always",
		yes:      func() tea.Msg { return ask },
	}
}

// answer returns the command that answers an approval.
func (t *approvalsTab) answer(ap api.Approval, decision api.ApprovalAnswerDecision, scope api.ApprovalAnswerScope) tea.Cmd {
	if t.busy[ap.Id] {
		t.e.setStatus("An answer to this approval is on its way.")
		return nil
	}
	t.busy[ap.Id] = true
	what := approvalRequest(ap)
	var done string
	switch {
	case decision == api.ApprovalAnswerDecisionDeny:
		done = "Denied " + what + "."
	case scope == api.ApprovalAnswerScopeSandbox:
		done = "Allowed " + what + " for the sandbox " + termtext.OneLine(ap.Sandbox, maxText) + "."
	case scope == api.ApprovalAnswerScopeAlways:
		done = "Allowed " + what + " always."
	default:
		done = "Allowed " + what + " once."
	}
	c, ctx, id := t.e.c, t.e.ctx, ap.Id
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		_, err := c.AnswerApproval(ctx, id, api.ApprovalAnswer{Decision: decision, Scope: &scope})
		return answerMsg{t: t, id: id, done: done, err: err}
	}
}

// Columns of the approvals table.
const (
	colKind    = 9
	colExpires = 10
)

// Limits of the text of an approval on the screen.
const (
	// maxURLText is the largest number of characters of the URL of a
	// browser request in the details. The details show the full URL up to
	// this limit, because an allow opens it.
	maxURLText = 2048
	// maxPromptKitLines is the largest number of lines about the
	// permissions of kits in the question before an allow always.
	maxPromptKitLines = 8
)

func (t *approvalsTab) view(w, h int) string {
	st := t.e.st
	list := t.visible()
	sbW := minName
	for _, ap := range list {
		sbW = max(sbW, width(termtext.OneLine(ap.Sandbox, maxName)))
	}
	sbW = min(sbW, maxName)
	reqW := max(w-1-(colMarker+sbW+1+colKind+1+colExpires+1), 10)
	cells := func(marker, sb, kind, req, exp string) string {
		return pad(marker, colMarker) + pad(sb, sbW) + " " + pad(kind, colKind) + " " + pad(req, reqW) + " " + exp
	}
	lines := []string{st.header.Render(truncate(cells("", "SANDBOX", "KIND", "REQUEST", "EXPIRES"), w))}
	switch {
	case !t.loaded:
		return strings.Join(append(lines, "  Loading the approvals…"), "\n")
	case len(t.list) == 0:
		lines = append(lines, "  No approvals wait.")
		if off := t.state.offText(); off != "" {
			lines = append(lines, "", truncate("  "+off, w), truncate("  The daemon denies a connection that no rule allows, and does not ask.", w))
			if !t.state.orgOff {
				lines = append(lines, truncate("  To turn them on, press t.", w))
			}
		}
		return strings.Join(lines, "\n")
	case len(list) == 0:
		return strings.Join(append(lines, "  No approval matches the filter."), "\n")
	}
	sel := t.index(list)
	end := min(t.offset+t.tableHeight(), len(list))
	for i := t.offset; i < end; i++ {
		ap := list[i]
		marker := ""
		if i == sel {
			marker = ">"
		}
		line := cells(marker, termtext.OneLine(ap.Sandbox, maxText), approvalKindOf(ap), approvalRequest(ap), t.expires(ap))
		if i == sel {
			lines = append(lines, st.selected.Render(pad(truncate(line, w), w)))
		} else {
			lines = append(lines, truncate(strings.TrimRight(line, " "), w))
		}
	}
	lines = append(lines, st.faint.Render(st.rule(w)))
	detail := t.detailLines(list[sel], w)
	if room := h - len(lines); len(detail) > room && room > 0 {
		// Tell that the details do not fit, so that the user does not
		// answer with a part of them.
		detail = append(detail[:room-1:room-1], st.warn.Render(truncate(" … More details do not fit on the screen. To see them, run: sandpit approvals", w)))
	}
	for _, l := range detail {
		if len(lines) >= h {
			break
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n")
}

// expires tells when an approval expires.
func (t *approvalsTab) expires(ap api.Approval) string {
	left := ap.ExpiresAt.Sub(t.e.o.Now()).Round(time.Second)
	if left <= 0 {
		return "expired"
	}
	return "in " + left.String()
}

// detailLines render the detail of an approval: what it asks for, who
// asks, and the warning. All text from the daemon is cleaned, and each
// line has at most w cells.
func (t *approvalsTab) detailLines(ap api.Approval, w int) []string {
	st := t.e.st
	var out []string
	add := func(label, text string) {
		if text == "" {
			return
		}
		for i, l := range wrap(text, max(w-14, 10)) {
			if i == 0 {
				out = append(out, truncate(" "+pad(label, 12)+" "+l, w))
			} else {
				out = append(out, truncate(" "+strings.Repeat(" ", 13)+l, w))
			}
		}
	}
	kind := approvalKindOf(ap)
	if kind == string(api.ApprovalKindBrowser) {
		// An allow opens this URL, so the details show all of it.
		add("URL", termtext.OneLine(browserURL(ap), maxURLText))
	} else {
		add("Request", approvalRequest(ap))
	}
	add("Sandbox", termtext.OneLine(ap.Sandbox, maxText))
	add("Kind", kind)
	if p := ap.Process; p != nil {
		proc := termtext.OneLine(orEmpty(p.Command), maxText)
		if p.Pid != nil {
			proc += " (" + strconv.Itoa(*p.Pid) + ")"
		}
		if u := termtext.OneLine(orEmpty(p.User), maxText); u != "" {
			proc += ", user " + u
		}
		add("Process", strings.TrimSpace(proc))
	}
	switch kind {
	case string(api.ApprovalKindNetwork):
		if ap.PathType != nil {
			add("Path", termtext.OneLine(string(*ap.PathType), maxText))
		}
		if ip := orEmpty(ap.Ip); ip != "" && ap.Host != "" {
			add("Address", termtext.OneLine(ip, maxText))
		}
	case string(api.ApprovalKindSSHSign):
		if s := ap.Ssh; s != nil {
			add("Key", termtext.OneLine(strings.TrimSpace(orEmpty(s.KeyComment)+" "+orEmpty(s.KeyType)+" "+orEmpty(s.KeyFingerprint)), maxText))
			add("Host key", termtext.OneLine(orEmpty(s.ServerHostKey), maxText))
		}
	case string(api.ApprovalKindBrowser):
		if b := ap.Browser; b != nil && b.Login {
			add("Login", "yes: the URL looks like a login page")
		}
	case string(api.ApprovalKindKit):
		if k := ap.Kit; k != nil {
			add("Kits", termtext.OneLine(k.Identity, maxText))
			if k.Refs != nil && len(*k.Refs) > 0 {
				add("References", termtext.OneLine(strings.Join(*k.Refs, ", "), maxErrorText))
			}
			for _, l := range kitLines(k) {
				out = append(out, truncate(" "+l, w))
			}
		}
	}
	if warn := termtext.OneLine(orEmpty(ap.Warning), maxErrorText); warn != "" {
		for _, l := range wrap("Warning: "+warn, max(w-2, 10)) {
			out = append(out, st.warn.Render(" "+l))
		}
	}
	return out
}

// kitTypePrefix is the namespace of the capability types of the Kit
// Specification. The dashboard shows the types without it.
const kitTypePrefix = "com.docker.sandbox/"

// kitLines tell each permission that an allow of a kit approval gives, and
// the optional capabilities. The text comes from the kits, so each line is
// cleaned.
func kitLines(k *api.KitApproval) []string {
	if k == nil {
		return nil
	}
	var out []string
	for _, wd := range k.Widenings {
		line := wd.Kind
		if wd.Type != "" {
			line += " (" + strings.TrimPrefix(wd.Type, kitTypePrefix) + ")"
		}
		if d := orEmpty(wd.Detail); d != "" {
			line += ": " + d
		}
		out = append(out, "New: "+termtext.OneLine(line, maxErrorText))
		if warn := orEmpty(wd.Warning); warn != "" {
			out = append(out, "  Warning: "+termtext.OneLine(warn, maxErrorText))
		}
	}
	if k.Optional != nil && len(*k.Optional) > 0 {
		var types []string
		for _, c := range *k.Optional {
			s := strings.TrimPrefix(c.Type, kitTypePrefix)
			if n := orEmpty(c.Name); n != "" {
				s += " (" + n + ")"
			}
			types = append(types, s)
		}
		out = append(out, "Optional: "+termtext.OneLine(strings.Join(types, ", "), maxErrorText))
	}
	if k.RetainedVolumes != nil {
		for _, v := range *k.RetainedVolumes {
			line := v.Path + " (volume " + v.Name
			if v.UsedBytes != nil && *v.UsedBytes >= 0 {
				line += ", " + humanSize(*v.UsedBytes)
			}
			out = append(out, "Kept volume: "+termtext.OneLine(line+")", maxErrorText))
		}
	}
	return out
}

// approvalKindOf returns the kind of an approval. An approval with no kind
// is a network approval.
func approvalKindOf(ap api.Approval) string {
	if ap.Kind == nil || *ap.Kind == "" {
		return string(api.ApprovalKindNetwork)
	}
	return termtext.OneLine(string(*ap.Kind), colKind)
}

// approvalRequest tells what an approval asks for, in short and clean: the
// host and the port of a connection, the key and the purpose of an SSH
// signature, the URL of a browser request, or the name of the kits.
func approvalRequest(ap api.Approval) string {
	var s string
	switch approvalKindOf(ap) {
	case string(api.ApprovalKindSSHSign):
		s = sshRequest(ap.Ssh)
	case string(api.ApprovalKindBrowser):
		s = browserURL(ap)
	case string(api.ApprovalKindKit):
		s = "unknown kits"
		if k := ap.Kit; k != nil {
			switch {
			case orEmpty(k.DisplayName) != "":
				s = *k.DisplayName
			case k.Identity != "":
				s = k.Identity
			}
		}
	default:
		host := ap.Host
		if host == "" {
			host = orEmpty(ap.Ip)
		}
		s = host
		if ap.Port != 0 {
			host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
			s = net.JoinHostPort(host, strconv.Itoa(ap.Port))
		}
	}
	// maxErrorText keeps the full host and port of a host name of the
	// largest length.
	return termtext.OneLine(s, maxErrorText)
}

// browserURL returns the URL of a browser request, not cleaned.
func browserURL(ap api.Approval) string {
	switch b := ap.Browser; {
	case b != nil && b.Url != "":
		return b.Url
	case b != nil && b.Host != "":
		return "https://" + b.Host + b.Path
	case ap.Host != "":
		return "https://" + ap.Host
	}
	return "an unknown URL"
}

// sshRequest names the key and the purpose of an SSH signature, for
// example "SSH key me@laptop for login as git".
func sshRequest(s *api.SSHSignRequest) string {
	if s == nil {
		return "an unknown SSH key"
	}
	k := "an unknown SSH key"
	switch comment, fp := orEmpty(s.KeyComment), orEmpty(s.KeyFingerprint); {
	case comment != "":
		k = "SSH key " + comment
	case fp != "":
		k = "SSH key " + fp
	}
	purpose := "an unknown purpose"
	switch orEmpty(s.Purpose) {
	case "ssh-auth":
		purpose = "login"
		if u := orEmpty(s.User); u != "" {
			purpose += " as " + u
		}
	case "sshsig":
		purpose = "signature"
		if ns := orEmpty(s.Namespace); ns != "" {
			purpose += " in namespace " + ns
		}
	}
	return k + " for " + purpose
}

func (t *approvalsTab) info() string {
	if !t.loaded {
		return ""
	}
	s := count(t.total, "approval waits", "approvals wait")
	if t.total > len(t.list) {
		s += fmt.Sprintf(" (the dashboard shows the first %d)", len(t.list))
	}
	if t.filter != "" {
		s += fmt.Sprintf(". Filter %q: %d shown", t.filter, len(t.visible()))
	}
	s += "."
	if off := t.state.offText(); off != "" {
		s += " " + off
	}
	return s
}

var (
	_ filterer  = (*approvalsTab)(nil)
	_ fullKeyer = (*approvalsTab)(nil)
)
