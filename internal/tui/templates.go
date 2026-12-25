package tui

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func init() { registerTab(5, newTemplatesTab) }

const (
	// maxTemplateRef is the largest number of bytes of a template
	// reference in the pull form.
	maxTemplateRef = 1024
	// maxPulls is the largest number of pulls that the dashboard starts
	// and follows at the same time.
	maxPulls = 4
	// maxTemplateOps is the largest number of template operations that the
	// tab follows: its own pulls, and the operations of other clients.
	maxTemplateOps = 16
)

// Messages of the Templates tab.
type (
	// templatesMsg is the result of a list of the templates.
	templatesMsg struct {
		t    *templatesTab
		list []api.Template
		err  error
	}
	// templateDoneMsg is the result of a remove of a template.
	templateDoneMsg struct {
		t    *templatesTab
		done string
		what string
		err  error
	}
	// opCheckMsg is the state of an operation of another client that the
	// tab read again (see checkOps).
	opCheckMsg struct {
		t   *templatesTab
		id  string
		op  *api.Operation
		err error
	}
	// pullMsg is a change of a pull that the tab started: a new state or
	// progress text, or the end.
	pullMsg struct {
		j *pullJob
		// op is the last state of the operation, or nil before the daemon
		// accepts the pull.
		op    *api.Operation
		ended bool
		err   error
	}
)

// pullJob is a pull that the tab started. A command (run) asks the daemon
// to pull and waits for the end of the operation. It keeps the last state
// of the operation, and next gives each change to the tab.
type pullJob struct {
	t *templatesTab
	// ref is the reference that the user typed.
	ref  string
	wake chan struct{}

	mu    sync.Mutex
	op    *api.Operation
	ended bool
	err   error
}

func newPullJob(t *templatesTab, ref string) *pullJob {
	return &pullJob{t: t, ref: ref, wake: make(chan struct{}, 1)}
}

func (j *pullJob) signal() {
	select {
	case j.wake <- struct{}{}:
	default:
	}
}

// set keeps a new state of the operation. client.Wait calls it.
func (j *pullJob) set(op api.Operation) {
	j.mu.Lock()
	j.op = &op
	j.mu.Unlock()
	j.signal()
}

// finish keeps the end of the pull.
func (j *pullJob) finish(op *api.Operation, err error) {
	j.mu.Lock()
	if op != nil {
		j.op = op
	}
	j.ended, j.err = true, err
	j.mu.Unlock()
	j.signal()
}

// run asks the daemon to pull the template, and waits for the end of the
// operation. The wait ends when the dashboard quits: the daemon continues
// the pull.
func (j *pullJob) run(ctx context.Context, c *client.Client) tea.Cmd {
	return func() tea.Msg {
		start, cancel := context.WithTimeout(ctx, callTimeout)
		op, err := c.PullTemplate(start, j.ref)
		cancel()
		if err != nil {
			j.finish(nil, err)
			return nil
		}
		j.set(*op)
		j.finish(c.Wait(ctx, op.Id, client.OnProgress(j.set)))
		return nil
	}
}

// next returns a command that waits for the next change of the pull.
func (j *pullJob) next(ctx context.Context) tea.Cmd {
	return func() tea.Msg {
		select {
		case <-ctx.Done():
			return nil
		case <-j.wake:
		}
		j.mu.Lock()
		defer j.mu.Unlock()
		return pullMsg{j: j, op: j.op, ended: j.ended, err: j.err}
	}
}

// templateOp is a template operation that the tab shows with its
// progress: a pull that the tab started (job is not nil), or an operation
// of another client that an event tells about.
type templateOp struct {
	job *pullJob
	// id is the ID of the operation, or "" before the daemon accepts the
	// pull.
	id string
	// kind, target, state and progress are clean.
	kind     string
	target   string
	state    string
	progress string
}

// text describes the operation on one line, for example "Pulling
// alpine:3: copying layers".
func (o *templateOp) text() string {
	verb := "Pulling"
	switch o.kind {
	case string(api.OperationKindTemplateImport):
		verb = "Importing"
	case string(api.OperationKindTemplateSave):
		verb = "Saving"
	}
	s := verb + " " + o.target + ": "
	switch {
	case o.progress != "":
		return s + o.progress
	case o.id == "", o.state == string(api.OperationStatePending):
		return s + "waiting for the daemon"
	}
	return s + "started"
}

// templateKeys are the keys of the Templates tab.
type templateKeys struct {
	nav      navKeys
	pull, rm key.Binding
}

// templatesTab lists the templates on the host. It pulls a template and
// shows the progress of the operation, and removes a template after a
// question.
type templatesTab struct {
	e       *env
	list    []api.Template
	total   int
	loaded  bool
	failed  bool
	listing bool
	again   bool
	stream  *streamState
	nav     listNav
	filter  string
	keyMap  templateKeys
	form    *form
	// ops are the template operations that run now, in the order of
	// their start.
	ops []*templateOp
}

func newTemplatesTab(e *env) tab {
	t := &templatesTab{e: e}
	t.keyMap = templateKeys{
		nav:  newNavKeys(),
		pull: key.NewBinding(key.WithKeys("p"), key.WithHelp("p", "pull")),
		rm:   key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "remove")),
	}
	return t
}

func (t *templatesTab) title() string { return "Templates" }

func (t *templatesTab) init() tea.Cmd { return t.load() }

func (t *templatesTab) capturing() bool { return t.form != nil }

func (t *templatesTab) keys() []key.Binding {
	if t.form != nil {
		return t.form.keys()
	}
	return []key.Binding{t.keyMap.pull, t.keyMap.rm}
}

func (t *templatesTab) fullKeys() []key.Binding {
	k := t.keyMap
	return append(k.nav.all(), k.pull, k.rm)
}

func (t *templatesTab) setFilter(text string) {
	t.filter = text
	t.fix()
}

// load returns the command that lists the templates. When a list runs,
// the tab lists again at its end.
func (t *templatesTab) load() tea.Cmd {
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
		list, err := c.ListTemplates(ctx)
		return templatesMsg{t: t, list: list, err: err}
	}
}

func (t *templatesTab) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case templatesMsg:
		if msg.t == t {
			return t.setList(msg)
		}
	case templateDoneMsg:
		if msg.t != t {
			return nil
		}
		if msg.err != nil {
			t.e.status = ""
			t.e.setError(msg.what, msg.err)
		} else {
			t.e.status = msg.done
		}
		return t.load()
	case pullMsg:
		if msg.j.t == t {
			return t.setPull(msg)
		}
	case opCheckMsg:
		if msg.t == t {
			return t.setCheck(msg)
		}
	case eventsMsg:
		changed := t.addEvents(msg.events)
		t.fix()
		if changed {
			return t.load()
		}
	case refreshMsg:
		return tea.Batch(t.load(), t.checkOps())
	case sandboxesMsg:
		if s := t.e.stream; s != nil && s.up && s != t.stream {
			// A new connection after an earlier one: events can be lost
			// while the stream is down.
			if t.stream != nil {
				return tea.Batch(t.load(), t.checkOps())
			}
			return t.load()
		}
	case tea.PasteMsg:
		if t.form != nil {
			t.form.paste(msg.Content)
		}
	case tea.WindowSizeMsg:
		t.fix()
	case tea.KeyPressMsg:
		return t.key(msg)
	}
	return nil
}

// setList keeps the result of a list.
func (t *templatesTab) setList(msg templatesMsg) tea.Cmd {
	t.listing = false
	var next tea.Cmd
	if t.again {
		t.again = false
		next = t.load()
	}
	if msg.err != nil {
		if t.e.ctx.Err() == nil {
			t.failed = true
			t.e.setError("Cannot list the templates", msg.err)
		}
		return next
	}
	list := msg.list
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Ref != list[j].Ref {
			return list[i].Ref < list[j].Ref
		}
		return list[i].Id < list[j].Id
	})
	t.total = len(list)
	if len(list) > maxRows {
		list = list[:maxRows]
	}
	t.list = list
	t.loaded, t.failed = true, false
	t.fix()
	return next
}

// setPull shows a change of a pull of the tab.
func (t *templatesTab) setPull(msg pullMsg) tea.Cmd {
	j := msg.j
	i := t.opIndex(func(o *templateOp) bool { return o.job == j })
	if i < 0 {
		return nil
	}
	o := t.ops[i]
	if op := msg.op; op != nil {
		if o.id == "" {
			// An event can tell about the pull before the answer of the
			// daemon: show the operation once.
			t.dropOp(op.Id)
		}
		o.id = op.Id
		o.state = string(op.State)
		o.progress = termtext.OneLine(orEmpty(op.Progress), maxText)
	}
	if !msg.ended {
		return j.next(t.e.ctx)
	}
	// dropOp can have moved the operation: remove it by its job.
	t.ops = slices.DeleteFunc(t.ops, func(o *templateOp) bool { return o.job == j })
	t.fix()
	ref := termtext.OneLine(j.ref, maxText)
	if msg.err != nil {
		if t.e.ctx.Err() == nil {
			t.e.status = ""
			t.e.setError("Cannot pull "+ref, msg.err)
		}
		return t.load()
	}
	done := "Pulled " + ref + "."
	if msg.op != nil && msg.op.Template != nil {
		tp := msg.op.Template
		done = fmt.Sprintf("Pulled %s (%s, %s).", termtext.OneLine(tp.Ref, maxText), termtext.OneLine(shortDigest(tp.Digest), maxText), humanSize(templateDisk(tp)))
	}
	t.e.status = done
	return t.load()
}

// opIndex returns the index of the first operation for which f is true,
// or -1.
func (t *templatesTab) opIndex(f func(*templateOp) bool) int {
	for i, o := range t.ops {
		if f(o) {
			return i
		}
	}
	return -1
}

// checkOps returns the command that reads the operations of other clients
// again. The event of the end of an operation can be lost while the event
// stream is down. Without it, the operation would stay on the screen.
func (t *templatesTab) checkOps() tea.Cmd {
	c, ctx := t.e.c, t.e.ctx
	var cmds []tea.Cmd
	for _, o := range t.ops {
		if o.job != nil || o.id == "" {
			continue
		}
		id := o.id
		cmds = append(cmds, func() tea.Msg {
			ctx, cancel := context.WithTimeout(ctx, callTimeout)
			defer cancel()
			op, err := c.GetOperation(ctx, id)
			return opCheckMsg{t: t, id: id, op: op, err: err}
		})
	}
	return tea.Batch(cmds...)
}

// setCheck keeps the state of an operation of another client that the tab
// read again. An operation that ended, or that the daemon does not know any
// more, goes away. After another error, the operation stays.
func (t *templatesTab) setCheck(msg opCheckMsg) tea.Cmd {
	i := t.opIndex(func(o *templateOp) bool { return o.job == nil && o.id == msg.id })
	switch {
	case i < 0:
		return nil
	case msg.err != nil && !client.IsNotFound(msg.err):
		return nil
	case msg.err == nil && msg.op.State != api.OperationStateSucceeded && msg.op.State != api.OperationStateFailed:
		o := t.ops[i]
		o.state, o.progress = string(msg.op.State), termtext.OneLine(orEmpty(msg.op.Progress), maxText)
		return nil
	}
	t.ops = append(t.ops[:i], t.ops[i+1:]...)
	t.fix()
	return t.load()
}

// dropOp removes the operation of another client with the ID id.
func (t *templatesTab) dropOp(id string) {
	if i := t.opIndex(func(o *templateOp) bool { return o.job == nil && o.id == id }); i >= 0 {
		t.ops = append(t.ops[:i], t.ops[i+1:]...)
	}
}

// addEvents follows the template operations of other clients, for
// example sandpit template pull. It tells if the list of the templates can
// have changed: a template operation ended, or a sandbox that uses a
// template came or went.
func (t *templatesTab) addEvents(evs []api.Event) (changed bool) {
	for _, ev := range evs {
		switch ev.Type {
		case events.TypeSandboxState:
			if state, _ := ev.Data["state"].(string); state == "removed" {
				changed = true
			}
		case events.TypeOperation:
			if t.addOp(ev.Data) {
				changed = true
			}
		}
	}
	return changed
}

// addOp follows one operation event. It tells if the operation ended and
// can change the list.
func (t *templatesTab) addOp(data map[string]any) bool {
	str := func(k string) string {
		s, _ := data[k].(string)
		return termtext.OneLine(s, maxText)
	}
	id, kind, state := str("id"), str("kind"), str("state")
	ended := state == string(api.OperationStateSucceeded) || state == string(api.OperationStateFailed)
	switch api.OperationKind(kind) {
	case api.OperationKindTemplatePull, api.OperationKindTemplateImport, api.OperationKindTemplateSave:
	case api.OperationKindSandboxCreate, api.OperationKindSandboxImport, api.OperationKindSandboxRecreate, api.OperationKindSandboxFork:
		// A new sandbox can pull its template, and makes it in use.
		return ended && state == string(api.OperationStateSucceeded)
	default:
		return false
	}
	if id == "" {
		return false
	}
	if t.opIndex(func(o *templateOp) bool { return o.job != nil && o.id == id }) >= 0 {
		// The tab follows its own pull with client.Wait.
		return false
	}
	i := t.opIndex(func(o *templateOp) bool { return o.job == nil && o.id == id })
	if ended {
		if i >= 0 {
			t.ops = append(t.ops[:i], t.ops[i+1:]...)
		}
		return state == string(api.OperationStateSucceeded)
	}
	if i < 0 {
		if len(t.ops) >= maxTemplateOps {
			return false
		}
		t.ops = append(t.ops, &templateOp{id: id, kind: kind, target: str("target")})
		i = len(t.ops) - 1
	}
	o := t.ops[i]
	o.state, o.progress = state, str("progress")
	return false
}

// templateKey identifies a template in the list.
func templateKey(tp api.Template) string { return tp.Id }

// visible returns the templates that match the filter.
func (t *templatesTab) visible() []api.Template {
	if t.filter == "" {
		return t.list
	}
	f := strings.ToLower(t.filter)
	var out []api.Template
	for _, tp := range t.list {
		text := strings.Join([]string{
			termtext.OneLine(tp.Ref, maxText), termtext.OneLine(tp.Id, maxText),
			termtext.OneLine(orEmpty(tp.Agent), maxText), termtext.OneLine(tp.Digest, maxText),
		}, " ")
		if strings.Contains(strings.ToLower(text), f) {
			out = append(out, tp)
		}
	}
	return out
}

func (t *templatesTab) keysOf(list []api.Template) []string {
	keys := make([]string, len(list))
	for i, tp := range list {
		keys[i] = templateKey(tp)
	}
	return keys
}

// selected returns the selected template, or nil.
func (t *templatesTab) selected() *api.Template {
	list := t.visible()
	if len(list) == 0 {
		return nil
	}
	tp := list[t.nav.index(t.keysOf(list))]
	return &tp
}

// opLines is the number of lines of the operations above the table.
func (t *templatesTab) opLines() int {
	if len(t.ops) == 0 {
		return 0
	}
	return min(len(t.ops), maxPulls) + 1
}

// tableHeight is the number of templates on the screen. The operations
// take the top of the body, and the details of the selected template take
// the lower part.
func (t *templatesTab) tableHeight() int {
	return max((t.e.bodyHeight-t.opLines()-1)/2, 1)
}

func (t *templatesTab) fix() { t.nav.fix(t.keysOf(t.visible()), t.tableHeight()) }

func (t *templatesTab) key(k tea.KeyPressMsg) tea.Cmd {
	if t.form != nil {
		closed, cmd := t.form.key(k)
		if closed {
			t.form = nil
		}
		return cmd
	}
	km := t.keyMap
	if t.nav.key(k, km.nav, t.keysOf(t.visible()), t.tableHeight()) {
		return nil
	}
	switch {
	case key.Matches(k, km.pull):
		if t.pulls() >= maxPulls {
			t.e.setStatus(fmt.Sprintf("The dashboard runs at most %d pulls at the same time. Wait for a pull to end.", maxPulls))
			return nil
		}
		t.form = t.pullForm()
	case key.Matches(k, km.rm):
		tp := t.selected()
		if tp == nil {
			return nil
		}
		if tp.InUse {
			t.e.setStatus("A sandbox uses " + templateName(*tp) + ". Remove the sandboxes that use it first.")
			return nil
		}
		t.e.ask(t.removePrompt(*tp))
	}
	return nil
}

// pulls returns the number of pulls of the tab that run now.
func (t *templatesTab) pulls() int {
	n := 0
	for _, o := range t.ops {
		if o.job != nil {
			n++
		}
	}
	return n
}

// pullForm returns the form that asks for the reference of a pull.
func (t *templatesTab) pullForm() *form {
	ref := &textField{
		label: "Image",
		hint:  "An image reference, for example registry.example.com/team/codex:1, or oci-layout:/path[:tag], or docker-archive:/path.tar on the host of the daemon.",
		max:   maxTemplateRef,
		check: func(b []byte) string {
			if len(b) == 0 {
				return "Type an image reference."
			}
			return ""
		},
	}
	return &form{
		title:       "Pull a template",
		lines:       []string{"The daemon pulls the image and keeps it as a template. The tab shows the progress."},
		submitLabel: "pull",
		fields:      []*textField{ref},
		submit:      func(v [][]byte) tea.Cmd { return t.startPull(string(v[0])) },
	}
}

// startPull starts a pull and follows its operation.
func (t *templatesTab) startPull(ref string) tea.Cmd {
	j := newPullJob(t, ref)
	t.ops = append(t.ops, &templateOp{job: j, kind: string(api.OperationKindTemplatePull), target: termtext.OneLine(ref, maxText)})
	t.fix()
	ctx := t.e.ctx
	return tea.Batch(j.run(ctx, t.e.c), j.next(ctx))
}

// templateName names a template for the screen: its reference, or its ID
// when it has no reference. The text is clean.
func templateName(tp api.Template) string {
	if tp.Ref != "" {
		return termtext.OneLine(tp.Ref, maxText)
	}
	return termtext.OneLine(tp.Id, maxText)
}

// templateDisk returns the disk space of a template.
func templateDisk(tp *api.Template) int64 {
	disk, _ := tp.Space()
	return disk
}

// removePrompt returns the question before the remove of a template.
func (t *templatesTab) removePrompt(tp api.Template) prompt {
	id := tp.Id
	name := templateName(tp)
	c, ctx := t.e.c, t.e.ctx
	disk, shared := tp.Space()
	lines := []string{"Sandpit removes the template from this host and frees " + humanSize(disk-shared) + "."}
	if shared > 0 {
		lines = append(lines, "It keeps "+humanSize(shared)+" that other templates also use.")
	}
	return prompt{
		question: "Remove the template " + name + "?",
		lines:    append(lines, "To use it again, pull it again."),
		yesLabel: "remove",
		yes: func() tea.Msg {
			ctx, cancel := context.WithTimeout(ctx, callTimeout)
			defer cancel()
			if err := c.DeleteTemplate(ctx, id); err != nil {
				return templateDoneMsg{t: t, what: "Cannot remove the template " + name, err: err}
			}
			return templateDoneMsg{t: t, done: "Removed the template " + name + "."}
		},
	}
}

// shortDigest returns the start of a digest, for example
// "sha256:0123456789ab".
func shortDigest(d string) string {
	const n = len("sha256:") + 12
	if len(d) > n {
		return d[:n]
	}
	return d
}

// Widths of the columns of the templates table.
const (
	colTemplateID = 12
	colSize       = 10
	colPulled     = 16
	colInUse      = 6
	minRef        = 16
	maxRef        = 48
	minAgent      = 5
	maxAgent      = 12
)

func (t *templatesTab) view(w, h int) string {
	if t.form != nil {
		return t.form.view(t.e.st, w, h)
	}
	st := t.e.st
	var lines []string
	if len(t.ops) > 0 {
		shown := min(len(t.ops), maxPulls)
		for _, o := range t.ops[:shown] {
			lines = append(lines, st.warn.Render(truncate(" "+o.text(), w)))
		}
		if more := len(t.ops) - shown; more > 0 {
			lines[len(lines)-1] = st.warn.Render(truncate(fmt.Sprintf(" %s and %d more", t.ops[shown-1].text(), more), w))
		}
		lines = append(lines, "")
	}
	list := t.visible()
	refW, agentW := minRef, minAgent
	for _, tp := range list {
		refW = max(refW, width(templateName(tp)))
		agentW = max(agentW, width(termtext.OneLine(orEmpty(tp.Agent), maxText)))
	}
	refW, agentW = min(refW, maxRef), min(agentW, maxAgent)
	cells := func(marker, ref, id, agent, size, pulled, inUse string) string {
		return pad(marker, colMarker) + pad(truncate(ref, refW), refW) + " " + pad(truncate(id, colTemplateID), colTemplateID) + " " +
			pad(truncate(agent, agentW), agentW) + " " + padLeft(size, colSize) + "  " + pad(pulled, colPulled) + " " + inUse
	}
	lines = append(lines, st.header.Render(truncate(cells("", "REFERENCE", "ID", "AGENT", "SIZE", "PULLED", "IN USE"), w)))
	switch {
	case !t.loaded && t.failed:
		return strings.Join(append(lines, "  Cannot list the templates. Press r to try again."), "\n")
	case !t.loaded:
		return strings.Join(append(lines, "  Loading the templates…"), "\n")
	case len(t.list) == 0:
		return strings.Join(append(lines, "  No templates. Press p to pull one, or run: sandpit template pull REF"), "\n")
	case len(list) == 0:
		return strings.Join(append(lines, "  No template matches the filter."), "\n")
	}
	keys := t.keysOf(list)
	sel := t.nav.index(keys)
	end := min(t.nav.offset+t.tableHeight(), len(list))
	for i := t.nav.offset; i < end; i++ {
		tp := list[i]
		marker := ""
		if i == sel {
			marker = ">"
		}
		inUse := "no"
		if tp.InUse {
			inUse = "yes"
		}
		line := cells(marker, templateName(tp), termtext.OneLine(tp.Id, maxText), termtext.OneLine(orEmpty(tp.Agent), maxText),
			humanSize(templateDisk(&tp)), localTime(tp.PulledAt).Format("2006-01-02 15:04"), inUse)
		if i == sel {
			lines = append(lines, st.selected.Render(pad(truncate(line, w), w)))
		} else {
			lines = append(lines, truncate(strings.TrimRight(line, " "), w))
		}
	}
	lines = append(lines, st.faint.Render(st.rule(w)))
	for _, l := range t.detailLines(list[sel], w) {
		if len(lines) >= h {
			break
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n")
}

// detailLines render the details of a template. All text from the daemon
// is cleaned, and each line has at most w cells.
func (t *templatesTab) detailLines(tp api.Template, w int) []string {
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
	add("Reference", termtext.OneLine(tp.Ref, maxText))
	if tp.Refs != nil {
		for _, ref := range *tp.Refs {
			if ref != tp.Ref {
				add("Other name", termtext.OneLine(ref, maxText))
			}
		}
	}
	add("ID", termtext.OneLine(tp.Id, maxText))
	add("Digest", termtext.OneLine(tp.Digest, maxText))
	add("Agent", termtext.OneLine(orEmpty(tp.Agent), maxText))
	disk, shared := tp.Space()
	size := humanSize(disk)
	if shared > 0 {
		size += ", of which other templates share " + humanSize(shared)
	}
	add("Size", size)
	if tp.BaseDiskBytes != nil {
		add("Base disk", humanSize(*tp.BaseDiskBytes))
	}
	add("Workdir", termtext.OneLine(orEmpty(tp.Workdir), maxText))
	add("Pulled", localTime(tp.PulledAt).Format("2006-01-02 15:04:05"))
	if tp.InUse {
		add("In use", "yes: a sandbox uses the template")
	} else {
		add("In use", "no")
	}
	if tp.Labels != nil && len(*tp.Labels) > 0 {
		labels := make([]string, 0, len(*tp.Labels))
		for k, v := range *tp.Labels {
			labels = append(labels, termtext.OneLine(k, maxText)+"="+termtext.OneLine(v, maxText))
		}
		sort.Strings(labels)
		add("Labels", termtext.OneLine(strings.Join(labels, ", "), maxErrorText))
	}
	return out
}

func (t *templatesTab) info() string {
	if t.form != nil {
		return "Type the image reference. Esc cancels."
	}
	if !t.loaded {
		return ""
	}
	s := count(t.total, "template", "templates") + "."
	if n := t.pulls(); n > 0 {
		s += " " + count(n, "pull runs", "pulls run") + "."
	}
	if t.total > len(t.list) {
		s += fmt.Sprintf(" The dashboard shows the first %d.", len(t.list))
	}
	if t.filter != "" {
		s += fmt.Sprintf(" Filter %q: %d shown.", t.filter, len(t.visible()))
	}
	return s
}

var (
	_ filterer  = (*templatesTab)(nil)
	_ fullKeyer = (*templatesTab)(nil)
	_ inputter  = (*templatesTab)(nil)
)
