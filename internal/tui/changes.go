package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
)

const (
	// changesTimeout limits a call that reads or writes the changes of a
	// sandbox. The daemon reads all the changed files for it.
	changesTimeout = 2 * time.Minute
	// maxExpect is the largest number of digests of an apply request. The
	// daemon takes at most 8 MiB.
	maxExpect = 20000
	// changeDetailLines is the number of lines under the list of changes.
	changeDetailLines = 4
)

// Messages of the Changes part.
type (
	// changesMsg is the result of a list of the changes of a sandbox.
	changesMsg struct {
		p    *changesPart
		diff *api.ReviewDiff
		err  error
	}
	// changesRunMsg starts an apply or a discard after the question.
	changesRunMsg struct {
		p     *changesPart
		doing string
		run   tea.Cmd
	}
	// changesDoneMsg is the end of an apply or a discard. The result is a
	// message of its own, because the user can close the view before.
	changesDoneMsg struct {
		p *changesPart
		// ok tells that the daemon wrote or discarded something.
		ok bool
	}
)

// changeKeys are the keys of the Changes part.
type changeKeys struct {
	nav                              navKeys
	patch, mark, all, apply, discard key.Binding
}

// changesPart is the Changes part of the detail view. For a sandbox in
// review mode, it lists the changes that wait, shows the patch of a file,
// and applies or discards the selected changes. For the other modes, it
// tells which command shows the changes. The paths and the reasons come
// from the guest, so they are untrusted.
type changesPart struct {
	e       *env
	sandbox string
	diff    *api.ReviewDiff
	loading bool
	again   bool
	err     error
	// marked are the paths that the user selected.
	marked map[string]bool
	// running tells that an apply or a discard runs.
	running bool
	filter  string
	nav     listNav
	keyMap  changeKeys
}

func newChangesPart(e *env, sandbox string) *changesPart {
	return &changesPart{e: e, sandbox: sandbox, marked: map[string]bool{}, keyMap: changeKeys{
		nav:     newNavKeys(),
		patch:   key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "patch")),
		mark:    key.NewBinding(key.WithKeys("space"), key.WithHelp("space", "select")),
		all:     key.NewBinding(key.WithKeys("*"), key.WithHelp("*", "select all or none")),
		apply:   key.NewBinding(key.WithKeys("a"), key.WithHelp("a", "apply")),
		discard: key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "discard")),
	}}
}

// row returns the sandbox of the part, or nil.
func (p *changesPart) row() *api.Sandbox {
	if i := p.e.find("", p.sandbox); i >= 0 {
		return &p.e.rows[i].sb
	}
	return nil
}

// reviewMode tells if the sandbox is in review mode.
func (p *changesPart) reviewMode() bool {
	sb := p.row()
	return sb != nil && sb.Mode == api.Review
}

func (p *changesPart) keys() []key.Binding {
	if !p.reviewMode() {
		return nil
	}
	k := p.keyMap
	return []key.Binding{k.patch, k.mark, k.all, k.apply, k.discard}
}

func (p *changesPart) fullKeys() []key.Binding {
	if !p.reviewMode() {
		return nil
	}
	return append(p.keyMap.nav.all(), p.keys()...)
}

func (p *changesPart) setFilter(text string) {
	p.filter = text
	p.fix()
}

// open returns the command that lists the changes when the part shows for
// the first time. The daemon reads the files of the sandbox for a list, so
// the detail view does not list them before.
func (p *changesPart) open() tea.Cmd {
	if p.diff != nil || p.loading {
		return nil
	}
	return p.load()
}

// load returns the command that lists the changes. When a list runs, the
// part lists again at its end.
func (p *changesPart) load() tea.Cmd {
	if !p.reviewMode() {
		return nil
	}
	if p.loading {
		p.again = true
		return nil
	}
	p.loading = true
	c, ctx := p.e.c, p.e.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, changesTimeout)
		defer cancel()
		d, err := c.SandboxDiff(ctx, p.sandbox, nil)
		return changesMsg{p: p, diff: d, err: err}
	}
}

// update handles a message that is not a key. shown tells that the part is
// on the screen.
func (p *changesPart) update(msg tea.Msg, shown bool) tea.Cmd {
	switch msg := msg.(type) {
	case changesMsg:
		if msg.p == p {
			return p.setDiff(msg)
		}
	case changesRunMsg:
		if msg.p == p {
			p.running = true
			p.e.setStatus(msg.doing + "…")
			return msg.run
		}
	case changesDoneMsg:
		if msg.p == p {
			p.running = false
			if msg.ok {
				p.marked = map[string]bool{}
			}
			return p.load()
		}
	case eventsMsg:
		if !p.running && p.reviewEvent(msg.events) {
			return p.reload(shown)
		}
	case refreshMsg:
		return p.reload(shown)
	case sandboxesMsg:
		// The first list of the sandboxes tells the mode.
		if shown {
			if p.err == nil {
				return p.open()
			}
		}
	case tea.WindowSizeMsg:
		p.fix()
	}
	return nil
}

// reload lists the changes again when the part is on the screen. Else the
// part lists them when it shows again.
func (p *changesPart) reload(shown bool) tea.Cmd {
	if shown {
		return p.load()
	}
	if !p.loading {
		p.diff, p.err = nil, nil
	}
	return nil
}

// reviewEvent tells if another client applied or discarded changes of the
// sandbox.
func (p *changesPart) reviewEvent(evs []api.Event) bool {
	return slices.ContainsFunc(evs, func(ev api.Event) bool {
		return ev.Type == events.TypeReview && ev.Sandbox != nil && *ev.Sandbox == p.sandbox
	})
}

func (p *changesPart) setDiff(msg changesMsg) tea.Cmd {
	p.loading = false
	var next tea.Cmd
	if p.again {
		p.again = false
		next = p.load()
	}
	if p.err = msg.err; msg.err != nil {
		return next
	}
	p.diff = msg.diff
	// Keep the selection of the changes that are still there.
	marked := map[string]bool{}
	for _, ch := range p.diff.Changes {
		if p.marked[ch.Path] {
			marked[ch.Path] = true
		}
	}
	p.marked = marked
	p.fix()
	return next
}

// visible returns the changes that match the filter, at most maxRows.
func (p *changesPart) visible() []api.ReviewChange {
	if p.diff == nil {
		return nil
	}
	list := p.diff.Changes
	if p.filter != "" {
		f := strings.ToLower(p.filter)
		list = slices.DeleteFunc(slices.Clone(list), func(ch api.ReviewChange) bool {
			return !strings.Contains(strings.ToLower(ch.Path), f)
		})
	}
	return list[:min(len(list), maxRows)]
}

func (p *changesPart) keysOf(list []api.ReviewChange) []string {
	keys := make([]string, len(list))
	for i, ch := range list {
		keys[i] = ch.Path
	}
	return keys
}

// tableHeight is the number of changes on the screen: the body less the
// line of the parts, the header, the rule and the details.
func (p *changesPart) tableHeight() int { return max(p.e.bodyHeight-3-changeDetailLines, 1) }

func (p *changesPart) fix() { p.nav.fix(p.keysOf(p.visible()), p.tableHeight()) }

// selected returns the change of the cursor, or nil.
func (p *changesPart) selected() *api.ReviewChange {
	list := p.visible()
	if len(list) == 0 {
		return nil
	}
	return &list[p.nav.index(p.keysOf(list))]
}

// chosen returns the changes that apply and discard work on: the changes
// that the user selected, or the change of the cursor. A folder selects all
// the changes in it, because the daemon does the same.
func (p *changesPart) chosen() []api.ReviewChange {
	if p.diff == nil {
		return nil
	}
	set := p.marked
	if len(set) == 0 {
		cur := p.selected()
		if cur == nil {
			return nil
		}
		set = map[string]bool{cur.Path: true}
	}
	var out []api.ReviewChange
	for _, ch := range p.diff.Changes {
		if set[ch.Path] || inFolder(ch.Path, set) {
			out = append(out, ch)
		}
	}
	return out
}

// inFolder tells if a parent folder of path is in set.
func inFolder(path string, set map[string]bool) bool {
	for i := strings.LastIndexByte(path, '/'); i > 0; i = strings.LastIndexByte(path[:i], '/') {
		if set[path[:i]] {
			return true
		}
	}
	return false
}

func (p *changesPart) key(k tea.KeyPressMsg) tea.Cmd {
	km := p.keyMap
	if !p.reviewMode() {
		return nil
	}
	list := p.visible()
	if p.nav.key(k, km.nav, p.keysOf(list), p.tableHeight()) {
		return nil
	}
	cur := p.selected()
	if cur == nil {
		return nil
	}
	switch {
	case key.Matches(k, km.patch):
		var seen []api.ReviewExpect
		in := map[string]bool{cur.Path: true}
		for _, ch := range p.diff.Changes {
			if ch.Path == cur.Path || inFolder(ch.Path, in) {
				seen = append(seen, expectOf(ch))
			}
		}
		return openView(newPatchView(p.e, p.sandbox, cur.Path, seen))
	case key.Matches(k, km.mark):
		if p.marked[cur.Path] {
			delete(p.marked, cur.Path)
		} else {
			p.marked[cur.Path] = true
		}
		// The next change, so that the key selects one after the other.
		p.nav.key(tea.KeyPressMsg{Code: tea.KeyDown}, km.nav, p.keysOf(list), p.tableHeight())
	case key.Matches(k, km.all):
		all := true
		for _, ch := range list {
			all = all && p.marked[ch.Path]
		}
		for _, ch := range list {
			if all {
				delete(p.marked, ch.Path)
			} else {
				p.marked[ch.Path] = true
			}
		}
	case key.Matches(k, km.apply):
		return p.ask(false)
	case key.Matches(k, km.discard):
		return p.ask(true)
	}
	return nil
}

func expectOf(ch api.ReviewChange) api.ReviewExpect {
	return api.ReviewExpect{Path: ch.Path, OldDigest: ch.OldDigest, NewDigest: ch.NewDigest}
}

// ask shows the question before an apply or a discard of the chosen
// changes.
func (p *changesPart) ask(discard bool) tea.Cmd {
	list := p.chosen()
	name := termtext.OneLine(p.sandbox, maxText)
	switch {
	case p.running:
		p.e.setStatus("Another apply or discard runs. Wait for its end.")
		return nil
	case len(list) > maxExpect:
		p.e.setStatus(fmt.Sprintf("The dashboard handles at most %d changes at the same time. Select fewer, or run: sandpit apply %s", maxExpect, name))
		return nil
	}
	var refused, conflicts []api.ReviewChange
	for _, ch := range list {
		switch {
		case orEmpty(ch.Refused) != "":
			refused = append(refused, ch)
		case orEmpty(ch.Conflict) != "":
			conflicts = append(conflicts, ch)
		}
	}
	n := count(len(list), "change", "changes")
	if discard {
		p.e.ask(prompt{
			question: "Discard " + n + "?",
			lines: append(changeNames(list),
				"The changes leave the list, and you cannot apply them later. The files of the host do not change."),
			yesLabel: "discard",
			yes:      p.run(list, true, false),
		})
		return nil
	}
	if len(refused) == len(list) {
		p.e.setStatus("Sandpit never applies " + n + ": " + termtext.OneLine(orEmpty(refused[0].Refused), maxErrorText) + ". Press d to discard.")
		return nil
	}
	pr := prompt{
		question: "Apply " + n + "?",
		lines:    append(changeNames(list), "Sandpit writes to the folder "+termtext.OneLine(p.diff.Workspace, maxText)+" of the host."),
		yesLabel: "apply",
		yes:      p.run(list, false, len(conflicts) > 0),
	}
	if len(refused) > 0 {
		pr.lines = append(pr.lines, "Sandpit refuses "+count(len(refused), "change", "changes")+" of them.")
	}
	if len(conflicts) > 0 {
		pr.yesLabel = "overwrite"
		pr.lines = append(pr.lines, "Conflict with the host: "+pathText(conflicts[0].Path)+": "+termtext.OneLine(orEmpty(conflicts[0].Conflict), maxErrorText)+".")
		if more := len(conflicts) - 1; more > 0 {
			pr.lines = append(pr.lines, count(more, "more change is", "more changes are")+" in conflict.")
		}
		pr.lines = append(pr.lines, "Sandpit then writes over the version of the host.")
	}
	p.e.ask(pr)
	return nil
}

// maxChangeNames is the number of paths that a question shows.
const maxChangeNames = 5

// changeNames gives the paths of the changes for a question.
func changeNames(list []api.ReviewChange) []string {
	var out []string
	for i, ch := range list {
		if i == maxChangeNames-1 && len(list) > maxChangeNames {
			return append(out, fmt.Sprintf("and %d more", len(list)-i))
		}
		out = append(out, changeKind(ch.Kind)+" "+pathText(ch.Path))
	}
	return out
}

// pathText returns a path from the guest for the screen, as git and sandpit
// diff show it.
func pathText(path string) string { return truncateLeft(review.QuotePath(path), maxText) }

// run returns the command that applies or discards the changes list. The
// request has the digests of the list that the user saw. The daemon then
// does nothing with a change that is not the same any more.
func (p *changesPart) run(list []api.ReviewChange, discard, overwrite bool) tea.Cmd {
	in := map[string]bool{}
	for _, ch := range list {
		in[ch.Path] = true
	}
	paths, expect := []string{}, []api.ReviewExpect{}
	for _, ch := range list {
		// A path selects all the changes in it.
		if !inFolder(ch.Path, in) {
			paths = append(paths, ch.Path)
		}
		expect = append(expect, expectOf(ch))
	}
	req := api.ReviewApply{Paths: &paths, Expect: &expect}
	if discard {
		req.Discard = &discard
	}
	if overwrite {
		req.Overwrite = &overwrite
	}
	c, ctx, workspace := p.e.c, p.e.ctx, termtext.OneLine(p.diff.Workspace, maxText)
	what, doing := "Cannot apply the changes", "Applying "
	if discard {
		what, doing = "Cannot discard the changes", "Discarding "
	}
	call := func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, changesTimeout)
		defer cancel()
		res, err := c.ApplySandboxChanges(ctx, p.sandbox, req)
		if err != nil {
			return bothMsg(changesDoneMsg{p: p}, errorMsg{what: what, err: err})
		}
		text, ok := applyText(res, discard, workspace)
		if !ok {
			return bothMsg(changesDoneMsg{p: p, ok: res.Applied > 0}, errorMsg{what: what, err: textError(text)})
		}
		return bothMsg(changesDoneMsg{p: p, ok: true}, statusMsg{text: text})
	}
	run := changesRunMsg{p: p, doing: doing + count(len(list), "change", "changes"), run: call}
	return func() tea.Msg { return run }
}

// bothMsg gives two messages to the program: done for the part of a view,
// and result for the app, which shows it also when the view is closed.
func bothMsg(done, result tea.Msg) tea.Msg {
	return tea.Batch(func() tea.Msg { return done }, func() tea.Msg { return result })()
}

// textError is an error with a text for the user.
type textError string

func (e textError) Error() string { return string(e) }

// applyText tells the result of an apply or a discard. ok is false when the
// daemon did not do all of it.
func applyText(res *api.ReviewApplyResult, discard bool, workspace string) (text string, ok bool) {
	verb, where := "Applied ", " to "+workspace
	if discard {
		verb, where = "Discarded ", ""
	}
	text = verb + count(res.Applied, "change", "changes") + where + "."
	first := func(st api.ReviewApplyItemStatus) string {
		for _, it := range res.Items {
			if it.Status == st {
				s := pathText(it.Path)
				if r := orEmpty(it.Reason); r != "" {
					s += ": " + termtext.OneLine(r, maxErrorText)
				}
				return s
			}
		}
		return ""
	}
	if res.Conflicts > 0 {
		if res.Applied == 0 {
			text = "the sandbox or the host changed after you read the list, so Sandpit wrote nothing."
		} else {
			text += " " + count(res.Conflicts, "change is", "changes are") + " not the same any more."
		}
		return text + " Press r and examine " + first(api.ReviewApplyItemStatusConflict), false
	}
	if res.Refused > 0 && !discard {
		return text + " Sandpit refused " + first(api.ReviewApplyItemStatusRefused), res.Applied > 0
	}
	return text, true
}

// changeKind returns the word for the kind of a change.
func changeKind(k api.ReviewChangeKind) string {
	switch k {
	case api.ReviewChangeKindAdded:
		return "added"
	case api.ReviewChangeKindModified:
		return "modified"
	case api.ReviewChangeKindDeleted:
		return "deleted"
	case api.ReviewChangeKindTypeChanged:
		return "new type"
	}
	return termtext.OneLine(string(k), colChange)
}

// changeNote returns the mark of a change that needs attention.
func changeNote(ch api.ReviewChange) string {
	switch {
	case orEmpty(ch.Refused) != "":
		return "refused"
	case orEmpty(ch.Conflict) != "":
		return "conflict"
	case ch.Notes != nil && len(*ch.Notes) > 0:
		return "check"
	}
	return ""
}

// Widths of the columns of the changes.
const (
	colMark   = 3
	colChange = 8
	colNote   = 8
)

func (p *changesPart) view(w, h int) string {
	st := p.e.st
	sb := p.row()
	switch {
	case sb == nil && !p.e.loaded:
		return "  Loading the sandbox…"
	case sb == nil:
		return "  The sandbox is not there any more. Press Esc to go back."
	case sb.Mode != api.Review:
		return modeChanges(sb, w)
	case p.diff == nil && p.err != nil:
		return paragraphs(w, "Cannot list the changes: "+termtext.OneLine(p.err.Error(), maxErrorText), "Press r to try again.")
	case p.diff == nil:
		return "  Loading the changes…"
	}
	cells := func(marker, mark, kind, note, path string) string {
		return pad(marker, colMarker) + pad(mark, colMark) + " " + pad(kind, colChange) + " " + pad(note, colNote) + " " + path
	}
	lines := []string{st.header.Render(truncate(cells("", "SEL", "CHANGE", "NOTE", "PATH"), w))}
	list := p.visible()
	switch {
	case len(p.diff.Changes) == 0:
		return strings.Join(append(lines, "  No changes. The sandbox has the same files as the host."), "\n")
	case len(list) == 0:
		return strings.Join(append(lines, "  No change matches the filter."), "\n")
	}
	keys := p.keysOf(list)
	sel := p.nav.index(keys)
	end := min(p.nav.offset+p.tableHeight(), len(list))
	pathW := max(w-width(cells("", "", "", "", "")), 10)
	for i := p.nav.offset; i < end; i++ {
		ch := list[i]
		marker, mark := "", "[ ]"
		if i == sel {
			marker = ">"
		}
		if p.marked[ch.Path] || inFolder(ch.Path, p.marked) {
			mark = "[x]"
		}
		note := changeNote(ch)
		line := truncate(cells(marker, mark, changeKind(ch.Kind), note, truncateLeft(review.QuotePath(ch.Path), pathW)), w)
		switch {
		case i == sel:
			line = st.selected.Render(pad(line, w))
		case note == "refused":
			line = st.bad.Render(line)
		case note == "conflict":
			line = st.warn.Render(line)
		}
		lines = append(lines, line)
	}
	lines = append(lines, st.faint.Render(st.rule(w)))
	for _, l := range p.detailLines(list[sel], w) {
		if len(lines) >= h {
			break
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n")
}

// detailLines tell what the user must know about a change.
func (p *changesPart) detailLines(ch api.ReviewChange, w int) []string {
	text := []string{pathText(ch.Path)}
	if r := orEmpty(ch.Refused); r != "" {
		text = append(text, "Sandpit never applies this change: "+termtext.OneLine(r, maxErrorText))
	} else if c := orEmpty(ch.Conflict); c != "" {
		text = append(text, "Conflict with the host: "+termtext.OneLine(c, maxErrorText))
	}
	if ch.Notes != nil && len(*ch.Notes) > 0 {
		text = append(text, "Check: "+termtext.OneLine(strings.Join(*ch.Notes, ", "), maxErrorText))
	}
	return strings.Split(paragraphs(w, text...), "\n")
}

// paragraphs wraps texts to w cells, with an indent of two cells.
func paragraphs(w int, texts ...string) string {
	var out []string
	for _, t := range texts {
		for _, l := range wrap(t, max(w-3, 10)) {
			out = append(out, "  "+l)
		}
	}
	return strings.Join(out, "\n")
}

// modeChanges tells how to see the changes of a sandbox that is not in
// review mode.
func modeChanges(sb *api.Sandbox, w int) string {
	name := termtext.OneLine(sb.Name, maxText)
	quote := func(s string) string { return termtext.OneLine(termtext.ShellWord(s), maxErrorText) }
	switch sb.Mode {
	case api.Clone:
		text := []string{"The sandbox works in a clone of the repository, so the host has no changes to apply."}
		if cl := sb.Clone; cl != nil {
			text = append(text, "To get its commits, run:", "git -C "+quote(cl.Source)+" fetch "+quote(cl.Remote))
		}
		return paragraphs(w, text...)
	case api.Mountless:
		return paragraphs(w, "The sandbox has no folder of the host. To copy a file from it, run:", "sandpit cp "+name+":PATH .")
	}
	text := []string{"The sandbox writes to the folder of the host directly, so there is nothing to apply."}
	if ws := orEmpty(sb.Workspace); ws != "" {
		text = append(text, "In a Git repository, see the changes with:", "git -C "+quote(ws)+" diff")
	}
	return paragraphs(w, append(text, "To examine the changes before they reach the host, make a sandbox in review mode.")...)
}

func (p *changesPart) info() string {
	if !p.reviewMode() || p.diff == nil {
		return ""
	}
	s := count(len(p.diff.Changes), "change", "changes")
	if n := len(p.marked); n > 0 {
		s += fmt.Sprintf(", %d selected", n)
	}
	s += "."
	if p.diff.Truncated != nil && *p.diff.Truncated {
		s += " The daemon cannot list them all. To see the others, run: sandpit diff " + termtext.OneLine(p.sandbox, maxText) + " PATH"
	} else if len(p.diff.Changes) > maxRows && p.filter == "" {
		s += fmt.Sprintf(" The dashboard shows the first %d.", maxRows)
	}
	if p.err != nil {
		s = "Cannot list the changes again: " + termtext.OneLine(p.err.Error(), maxErrorText)
	} else if p.loading {
		s += " Reading the changes again…"
	}
	return s
}
