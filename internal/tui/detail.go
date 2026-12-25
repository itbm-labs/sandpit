package tui

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/cloneinfo"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func init() {
	openDetail = func(e *env, sandbox string) tab { return newDetailView(e, sandbox) }
}

// The parts (sub-tabs) of the detail view.
const (
	partInfo = iota
	partNetwork
	partPorts
	partCheckpoints
	partChanges
	partMCP
)

// partNames are the names of the parts, in the order of the sub-tab line.
var partNames = []string{"Info", "Network", "Ports", "Checkpoints", "Changes", "MCP"}

// portsMsg is the result of a list of the published ports of a sandbox.
type portsMsg struct {
	v    *detailView
	list []api.Port
	err  error
}

// displayMsg is the result of a read of the display of a sandbox.
type displayMsg struct {
	v   *detailView
	d   *api.SandboxDisplay
	err error
}

// detailKeys are the keys of the detail view.
type detailKeys struct {
	next, prev                         key.Binding
	attach, resume, shell, start, stop key.Binding
	usage                              key.Binding
	// parts shows next and prev as one item of the short help. The view
	// does not use it to match keys.
	parts key.Binding
}

// detailView shows one sandbox in parts: Info (the fields of the sandbox),
// Network (the network log of the sandbox), Ports (the published ports),
// Checkpoints (the saved states of the sandbox), Changes (the changes that
// wait in review mode) and MCP (the MCP servers).
type detailView struct {
	e       *env
	name    string
	part    int
	log     *logView
	cps     *checkpointsPart
	changes *changesPart
	mcp     *mcpPart

	ports        []api.Port
	portsLoaded  bool
	portsLoading bool
	portsAgain   bool
	portsErr     error
	portsNav     listNav
	portKeys     portKeys
	// portForm asks for a port to publish, or is nil.
	portForm *form
	// stream is the state of the event stream at the last list of the
	// ports.
	stream *streamState
	keyMap detailKeys

	// disp is the last display state of a sandbox with a display, or nil.
	disp        *api.SandboxDisplay
	dispLoading bool
}

func newDetailView(e *env, name string) *detailView {
	v := &detailView{e: e, name: name, log: newLogView(e, name, 1), cps: newCheckpointsPart(e, name),
		changes: newChangesPart(e, name), mcp: newMCPPart(e, name), portKeys: newPortKeys()}
	attach := attachSandbox != nil && e.o.Attach != nil
	v.keyMap = detailKeys{
		next:   key.NewBinding(key.WithKeys("right", "l"), key.WithHelp("→/l", "next part")),
		prev:   key.NewBinding(key.WithKeys("left", "h"), key.WithHelp("←/h", "previous part")),
		attach: key.NewBinding(key.WithKeys("a"), key.WithHelp("a", "attach"), key.WithDisabled()),
		resume: key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "continue"), key.WithDisabled()),
		shell:  key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "shell"), key.WithDisabled()),
		start:  key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "start")),
		stop:   key.NewBinding(key.WithKeys("S"), key.WithHelp("S", "stop")),
		usage:  key.NewBinding(key.WithKeys("u"), key.WithHelp("u", "tokens and cost")),
		parts:  key.NewBinding(key.WithKeys("left", "right", "h", "l"), key.WithHelp("←/→", "part")),
	}
	v.keyMap.attach.SetEnabled(attach)
	v.keyMap.resume.SetEnabled(attach)
	v.keyMap.shell.SetEnabled(attach)
	return v
}

// title is the name of the sandbox. The tab bar cleans it.
func (v *detailView) title() string { return v.name }

func (v *detailView) init() tea.Cmd {
	return tea.Batch(v.log.init(), v.loadPorts(), v.loadDisplay(), v.cps.load(), v.mcp.load())
}

// capturing tells that the form of a port reads text.
func (v *detailView) capturing() bool { return v.portForm != nil }

// keys returns the keys for the short help.
func (v *detailView) keys() []key.Binding {
	if v.portForm != nil {
		return v.portForm.keys()
	}
	k := v.keyMap
	out := []key.Binding{k.parts}
	switch v.part {
	case partInfo:
		out = append(out, k.attach, k.resume, k.shell, k.start, k.stop)
	case partNetwork:
		out = append(out, v.log.keys()...)
	case partCheckpoints:
		out = append(out, v.cps.keys()...)
	case partPorts:
		out = append(out, v.portKeys.publish, v.portKeys.rm)
	case partChanges:
		out = append(out, v.changes.keys()...)
	case partMCP:
		out = append(out, v.mcp.keys()...)
	}
	return out
}

func (v *detailView) fullKeys() []key.Binding {
	k := v.keyMap
	out := []key.Binding{k.prev, k.next}
	switch v.part {
	case partInfo:
		out = append(out, k.attach, k.resume, k.shell, k.start, k.stop, k.usage)
	case partNetwork:
		out = append(out, v.log.fullKeys()...)
	case partCheckpoints:
		out = append(out, v.cps.fullKeys()...)
	case partPorts:
		out = append(out, append(v.portKeys.nav.all(), v.portKeys.publish, v.portKeys.rm)...)
	case partChanges:
		out = append(out, v.changes.fullKeys()...)
	case partMCP:
		out = append(out, v.mcp.fullKeys()...)
	}
	return out
}

// setFilter filters the network log and the changes of the sandbox.
func (v *detailView) setFilter(text string) {
	v.log.setFilter(text)
	v.changes.setFilter(text)
}

// loadPorts returns the command that lists the published ports. When a
// list runs, the view lists again at its end.
func (v *detailView) loadPorts() tea.Cmd {
	if v.portsLoading {
		v.portsAgain = true
		return nil
	}
	v.portsLoading = true
	v.stream = v.e.stream
	c, ctx, name := v.e.c, v.e.ctx, v.name
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		list, err := c.ListPorts(ctx, name)
		return portsMsg{v: v, list: list, err: err}
	}
}

// loadDisplay returns the command that reads the display of a running
// sandbox with a display. It returns nil for another sandbox, and while a
// read runs.
func (v *detailView) loadDisplay() tea.Cmd {
	r := v.row()
	if v.dispLoading || r == nil || r.sb.Display == nil || r.sb.State != api.SandboxStateRunning {
		return nil
	}
	v.dispLoading = true
	c, ctx, name := v.e.c, v.e.ctx, v.name
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		d, err := c.SandboxDisplay(ctx, name)
		return displayMsg{v: v, d: d, err: err}
	}
}

func (v *detailView) update(msg tea.Msg) tea.Cmd {
	var cmds []tea.Cmd
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		return v.key(msg)
	case tea.PasteMsg:
		if v.portForm != nil {
			v.portForm.paste(msg.Content)
		}
	case portsMsg:
		if msg.v == v {
			cmds = append(cmds, v.setPorts(msg))
		}
	case portsChangedMsg:
		if msg.v == v {
			cmds = append(cmds, v.loadPorts())
		}
	case displayMsg:
		if msg.v == v {
			v.dispLoading = false
			v.disp = msg.d
			if msg.err != nil {
				v.disp = nil
			}
		}
	case eventsMsg:
		if v.portEvent(msg.events) {
			cmds = append(cmds, v.loadPorts())
		}
		if v.displayEvent(msg.events) {
			cmds = append(cmds, v.loadDisplay())
		}
	case refreshMsg:
		cmds = append(cmds, v.loadPorts(), v.loadDisplay())
	case sandboxesMsg:
		if s := v.e.stream; s != nil && s.up && s != v.stream {
			cmds = append(cmds, v.loadPorts())
		}
		// Read the display again until the VNC server is ready or failed.
		if v.disp == nil || v.disp.State == api.SandboxDisplayStateStarting || v.disp.State == api.SandboxDisplayStateOff {
			cmds = append(cmds, v.loadDisplay())
		}
	}
	// The parts get each message that is not a key.
	cmds = append(cmds, v.log.update(msg), v.cps.update(msg), v.changes.update(msg, v.part == partChanges), v.mcp.update(msg))
	return tea.Batch(cmds...)
}

// portEvent tells if a batch has a port.state event of the sandbox.
func (v *detailView) portEvent(evs []api.Event) bool {
	for _, ev := range evs {
		if ev.Type != events.TypePortState {
			continue
		}
		name, _ := ev.Data["sandbox"].(string)
		if name == v.name || ev.Sandbox != nil && *ev.Sandbox == v.name {
			return true
		}
	}
	return false
}

// displayEvent tells if a batch has a display event of the sandbox.
func (v *detailView) displayEvent(evs []api.Event) bool {
	for _, ev := range evs {
		if ev.Type != events.TypeDisplayConnected && ev.Type != events.TypeDisplayDisconnected {
			continue
		}
		name, _ := ev.Data["sandbox"].(string)
		if name == v.name || ev.Sandbox != nil && *ev.Sandbox == v.name {
			return true
		}
	}
	return false
}

// setPorts keeps the result of a list of the ports.
func (v *detailView) setPorts(msg portsMsg) tea.Cmd {
	v.portsLoading = false
	var next tea.Cmd
	if v.portsAgain {
		v.portsAgain = false
		next = v.loadPorts()
	}
	v.portsErr = msg.err
	if msg.err != nil {
		return next
	}
	list := msg.list
	sort.SliceStable(list, func(i, j int) bool { return list[i].HostPort < list[j].HostPort })
	if len(list) > maxRows {
		list = list[:maxRows]
	}
	v.ports, v.portsLoaded = list, true
	v.portsNav.fix(v.portKeysOf(), v.portsHeight())
	return next
}

// row returns the row of the sandbox, or nil when the last list does not
// have it.
func (v *detailView) row() *row {
	if i := v.e.find("", v.name); i >= 0 {
		return &v.e.rows[i]
	}
	return nil
}

func (v *detailView) key(k tea.KeyPressMsg) tea.Cmd {
	if v.portForm != nil {
		closed, cmd := v.portForm.key(k)
		if closed {
			v.portForm = nil
		}
		return cmd
	}
	km := v.keyMap
	switch {
	case key.Matches(k, km.next):
		return v.show((v.part + 1) % len(partNames))
	case key.Matches(k, km.prev):
		return v.show((v.part + len(partNames) - 1) % len(partNames))
	}
	switch v.part {
	case partNetwork:
		return v.log.update(k)
	case partCheckpoints:
		return v.cps.key(k)
	case partPorts:
		return v.portsKey(k)
	case partChanges:
		return v.changes.key(k)
	case partMCP:
		return v.mcp.key(k)
	case partInfo:
		return v.infoKey(k)
	}
	return nil
}

// show shows a part.
func (v *detailView) show(part int) tea.Cmd {
	v.part = part
	if part == partChanges {
		return v.changes.open()
	}
	return nil
}

// infoKey handles a key of the Info part.
func (v *detailView) infoKey(k tea.KeyPressMsg) tea.Cmd {
	km := v.keyMap
	r := v.row()
	if r == nil {
		return nil
	}
	name := termtext.OneLine(v.name, maxText)
	switch {
	case key.Matches(k, km.usage):
		return openView(newUsageView(v.e, v.name))
	case key.Matches(k, km.attach) && km.attach.Enabled():
		return attachSandbox(v.e, v.name, SessionAgent)
	case key.Matches(k, km.resume) && km.resume.Enabled():
		return attachSandbox(v.e, v.name, SessionContinue)
	case key.Matches(k, km.shell) && km.shell.Enabled():
		return attachSandbox(v.e, v.name, SessionShell)
	case key.Matches(k, km.start):
		if r.sb.State == api.SandboxStateRunning {
			v.e.setStatus(name + " is already running.")
			return nil
		}
		return (&sandboxesTab{e: v.e}).run(actStart, v.name)
	case key.Matches(k, km.stop):
		if r.sb.State == api.SandboxStateStopped {
			v.e.setStatus(name + " is already stopped.")
			return nil
		}
		return (&sandboxesTab{e: v.e}).run(actStop, v.name)
	}
	return nil
}

func (v *detailView) view(w, h int) string {
	st := v.e.st
	parts := []string{" "}
	for i, n := range partNames {
		if i == v.part {
			parts = append(parts, st.tabActive.Render("["+n+"]"))
		} else {
			parts = append(parts, st.tabIdle.Render(" "+n+" "))
		}
	}
	bar := strings.Join(parts, " ")
	var body string
	switch v.part {
	case partInfo:
		body = v.infoView(w, h-1)
	case partNetwork:
		body = v.log.view(w, h-1)
	case partPorts:
		body = v.portsView(w, h-1)
	case partCheckpoints:
		body = v.cps.view(w, h-1)
	case partChanges:
		body = v.changes.view(w, h-1)
	case partMCP:
		body = v.mcp.view(w, h-1)
	}
	return bar + "\n" + body
}

// infoView renders the fields of the sandbox.
func (v *detailView) infoView(w, h int) string {
	r := v.row()
	if r == nil {
		if !v.e.loaded {
			return "  Loading the sandbox…"
		}
		return "  The sandbox " + termtext.OneLine(v.name, maxText) + " is not there any more. Press Esc to go back."
	}
	sb := r.sb
	st := v.e.st
	var lines []string
	add := func(label, value string) {
		if value == "" || len(lines) >= h {
			return
		}
		lines = append(lines, truncate("  "+pad(label, 11)+" "+value, w))
	}
	state := termtext.OneLine(string(sb.State), maxText)
	add("Name", termtext.OneLine(sb.Name, maxText))
	add("ID", termtext.OneLine(sb.Id, maxText))
	if len(lines) < h {
		lines = append(lines, truncate("  "+pad("State", 11)+" ", w)+st.state(sb.State).Render(state))
	}
	add("Agent", termtext.OneLine(sb.Agent, maxText))
	act, msg := v.e.activityFields(&sb)
	add("Activity", act)
	add("Message", msg)
	add("Backend", termtext.OneLine(sb.Backend, maxText))
	add("Template", termtext.OneLine(sb.Template.Ref, maxText))
	add("Mode", termtext.OneLine(string(sb.Mode), maxText))
	if sb.Workspace != nil && *sb.Workspace != "" {
		add("Workspace", truncateLeft(termtext.OneLine(*sb.Workspace, maxText), max(w-14, 10)))
	}
	if wt := sb.Worktree; wt != nil {
		add("Worktree", "branch "+termtext.OneLine(wt.Branch, maxText)+" of "+termtext.OneLine(wt.Repository, maxText))
	}
	if sb.SharedWith != nil && len(*sb.SharedWith) > 0 {
		add("Shared", "with "+termtext.OneLine(strings.Join(*sb.SharedWith, ", "), maxErrorText)+" (the same folder)")
	}
	add("Created", localTime(sb.CreatedAt).Format("2006-01-02 15:04"))
	if sb.StartedAt != nil && sb.State == api.SandboxStateRunning {
		add("Started", localTime(*sb.StartedAt).Format("2006-01-02 15:04"))
	}
	if c := sb.Resources.Cpus; c != nil && *c > 0 {
		add("CPUs", strconv.Itoa(*c))
	}
	add("CPU use", cpuText(r))
	add("Memory", memoryText(sb))
	if sb.DiskUsageBytes != nil {
		disk := humanSize(*sb.DiskUsageBytes)
		if sb.Resources.DiskBytes != nil && *sb.Resources.DiskBytes > 0 {
			disk += " of " + humanSize(*sb.Resources.DiskBytes)
		}
		add("Disk", disk)
	}
	if sb.Ports != nil && len(*sb.Ports) > 0 {
		add("Ports", count(len(*sb.Ports), "published port", "published ports"))
	}
	if sb.Display != nil {
		add("Display", displayText(sb, v.disp))
	}
	if sb.Review != nil && sb.Review.Pending > 0 {
		add("Review", count(sb.Review.Pending, "change waits", "changes wait"))
	}
	if sb.Checkpoints != nil && *sb.Checkpoints > 0 {
		add("Checkpoints", strconv.Itoa(*sb.Checkpoints))
	}
	if f := sb.ForkedFrom; f != nil {
		from := termtext.OneLine(f.Name, maxText)
		if f.Checkpoint != nil {
			from += ", checkpoint " + termtext.OneLine(*f.Checkpoint, maxText)
		}
		add("Forked from", from)
	}
	add("MCP", v.mcp.summary())
	if cl := sb.Clone; cl != nil {
		if s := cloneinfo.Short(derefInt(cl.UnfetchedCommits)+derefInt(cl.UnmergedCommits), derefInt(cl.UncommittedFiles), derefInt(cl.Stashes)); s != "" {
			add("Clone", s+" to take")
		}
	}
	if g := sb.Guard; g != nil && g.Open > 0 {
		for i := range g.Alerts {
			if i == maxAlertRows {
				break
			}
			add("Alert", alertText(&g.Alerts[i]))
		}
		if more := g.Open - min(len(g.Alerts), maxAlertRows); more > 0 {
			add("Alert", count(more, "more alert", "more alerts")+", see: sandpit guard ls "+termtext.OneLine(sb.Name, maxText))
		}
	}
	if sb.Kit != nil && len(sb.Kit.Refs) > 0 {
		add("Kits", termtext.OneLine(strings.Join(sb.Kit.Refs, ", "), maxErrorText))
	}
	if sb.Labels != nil && len(*sb.Labels) > 0 {
		var kv []string
		for k, val := range *sb.Labels {
			kv = append(kv, k+"="+val)
		}
		sort.Strings(kv)
		add("Labels", termtext.OneLine(strings.Join(kv, ", "), maxErrorText))
	}
	if sb.Warnings != nil {
		for _, warn := range *sb.Warnings {
			add("Warning", termtext.OneLine(warn, maxErrorText))
		}
	}
	if sb.Error != nil && *sb.Error != "" {
		add("Error", termtext.OneLine(*sb.Error, maxErrorText))
	}
	return strings.Join(lines, "\n")
}

// maxAlertRows limits the alerts of the guards that the Info part shows.
const maxAlertRows = 3

// alertText names the file or the value of an alert, what happened, and the
// command that shows the change. The command comes first, because a narrow
// terminal cuts the end of the row.
func alertText(al *api.GuardAlert) string {
	what := ""
	if al.Path != nil {
		what = *al.Path
	}
	if al.Key != nil && *al.Key != "" {
		what = *al.Key + " in " + what
	}
	action := "changed"
	switch al.Action {
	case "removed", "restored", "moved":
		action = al.Action
	case "failed":
		action = "not checked"
	}
	return "sandpit guard show " + termtext.OneLine(al.Id, maxText) + ": " + action + " " + termtext.OneLine(what, maxErrorText)
}

// displayText tells the screen size and the state of the display of a
// sandbox. For a running sandbox, it also gives the command that shows the
// screen. d is the last display state, or nil.
func displayText(sb api.Sandbox, d *api.SandboxDisplay) string {
	s := fmt.Sprintf("%dx%d", sb.Display.Width, sb.Display.Height)
	if sb.State != api.SandboxStateRunning {
		return s + ", off until the sandbox starts"
	}
	if d != nil {
		switch d.State {
		case api.SandboxDisplayStateReady:
			s += ", ready"
		case api.SandboxDisplayStateStarting:
			s += ", starting"
		case api.SandboxDisplayStateFailed:
			s += ", failed"
		}
		if d.Viewers > 0 {
			s += ", " + count(d.Viewers, "viewer", "viewers")
		}
	}
	return s + ": sandpit display " + termtext.OneLine(sb.Name, maxText)
}

// cpuText tells the use of CPU of a sandbox, in percent of its CPUs.
func cpuText(r *row) string {
	if r.cpu == nil {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", *r.cpu)
}

// memoryText tells the use of memory of a sandbox.
func memoryText(sb api.Sandbox) string {
	used := "-"
	if sb.MemoryUsageBytes != nil && sb.State == api.SandboxStateRunning {
		used = humanSize(*sb.MemoryUsageBytes)
	}
	if m := sb.Resources.MemoryBytes; m != nil && *m > 0 {
		return used + " of " + humanSize(*m)
	}
	return used
}

// portsView renders the published ports of the sandbox.
func (v *detailView) portsView(w, h int) string {
	st := v.e.st
	if v.portForm != nil {
		return v.portForm.view(st, w, h)
	}
	cells := func(marker, host, guest, proto, state, conns, msg string) string {
		return marker + pad(host, 22) + " " + pad(guest, 6) + " " + pad(proto, 5) + " " + pad(state, 10) + " " + padLeft(conns, 5) + " " + msg
	}
	lines := []string{st.header.Render(truncate(strings.TrimRight(cells(portMarker(false), "HOST", "GUEST", "PROTO", "STATE", "CONNS", "ERROR"), " "), w))}
	switch {
	case !v.portsLoaded && v.portsErr != nil:
		return strings.Join(append(lines, "  Cannot list the ports: "+termtext.OneLine(v.portsErr.Error(), maxErrorText)), "\n")
	case !v.portsLoaded:
		return strings.Join(append(lines, "  Loading the ports…"), "\n")
	case len(v.ports) == 0:
		return strings.Join(append(lines, "  No published ports. Press p to publish one."), "\n")
	}
	sel := v.portsNav.index(v.portKeysOf())
	for i := v.portsNav.offset; i < len(v.ports) && len(lines) < h; i++ {
		p := v.ports[i]
		proto := "tcp"
		if p.Protocol != nil {
			proto = termtext.OneLine(string(*p.Protocol), maxText)
		}
		state := "-"
		if p.State != nil {
			state = termtext.OneLine(string(*p.State), maxText)
		}
		conns := "-"
		if p.Connections != nil {
			conns = strconv.Itoa(*p.Connections)
		}
		line := strings.TrimRight(cells(portMarker(i == sel), portHost(p), strconv.Itoa(p.GuestPort), proto, state, conns, termtext.OneLine(orEmpty(p.Error), maxErrorText)), " ")
		if i == sel {
			lines = append(lines, st.selected.Render(pad(line, w)))
			continue
		}
		lines = append(lines, truncate(line, w))
	}
	return strings.Join(lines, "\n")
}

func (v *detailView) info() string {
	switch v.part {
	case partChanges:
		return v.changes.info()
	case partMCP:
		return v.mcp.info()
	case partNetwork:
		return v.log.info()
	case partPorts:
		if !v.portsLoaded {
			return ""
		}
		return count(len(v.ports), "published port", "published ports") + "."
	case partCheckpoints:
		return v.cps.info()
	}
	r := v.row()
	if r == nil {
		return ""
	}
	name := termtext.OneLine(v.name, maxText)
	if why := problem(&r.sb); why != "" {
		return name + ": " + why
	}
	return name + " is " + termtext.OneLine(string(r.sb.State), maxText) + "."
}

var (
	_ filterer  = (*detailView)(nil)
	_ fullKeyer = (*detailView)(nil)
	_ inputter  = (*detailView)(nil)
)
