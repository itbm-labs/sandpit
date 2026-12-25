package tui

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// mcpCheckTimeout limits a call that connects to each MCP server. The daemon
// takes up to 30 seconds.
const mcpCheckTimeout = 45 * time.Second

// mcpMsg is the result of a read of the MCP servers of a sandbox.
type mcpMsg struct {
	p     *mcpPart
	m     *api.SandboxMcp
	check bool
	err   error
}

// mcpPart is the MCP part of the detail view: the MCP servers that the
// sandbox can use, with their state and their last error. For a server that
// waits for the user, it shows the command that helps. The names and the
// errors can come from a server or from a project file, so they are
// untrusted.
type mcpPart struct {
	e       *env
	sandbox string
	m       *api.SandboxMcp
	loading bool
	again   bool
	// checking tells that the daemon connects to the servers now.
	checking bool
	err      error
	stream   *streamState
	nav      listNav
	navKeys  navKeys
	check    key.Binding
}

func newMCPPart(e *env, sandbox string) *mcpPart {
	return &mcpPart{e: e, sandbox: sandbox, navKeys: newNavKeys(),
		check: key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "connect and check"))}
}

func (p *mcpPart) keys() []key.Binding {
	return []key.Binding{p.navKeys.up, p.navKeys.down, p.check}
}

func (p *mcpPart) fullKeys() []key.Binding { return append(p.navKeys.all(), p.check) }

// load returns the command that reads the state of the servers. When a read
// runs, the part reads again at its end.
func (p *mcpPart) load() tea.Cmd {
	if p.loading {
		p.again = true
		return nil
	}
	p.loading = true
	p.stream = p.e.stream
	return p.read(false, callTimeout)
}

func (p *mcpPart) read(check bool, timeout time.Duration) tea.Cmd {
	c, ctx := p.e.c, p.e.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		m, err := c.SandboxMCP(ctx, p.sandbox, check)
		return mcpMsg{p: p, m: m, check: check, err: err}
	}
}

// update handles a message that is not a key.
func (p *mcpPart) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case mcpMsg:
		if msg.p == p {
			return p.set(msg)
		}
	case eventsMsg:
		if slices.ContainsFunc(msg.events, p.mine) {
			return p.load()
		}
	case refreshMsg:
		return p.load()
	case sandboxesMsg:
		if s := p.e.stream; s != nil && s.up && s != p.stream {
			return p.load()
		}
	case tea.WindowSizeMsg:
		p.fix()
	}
	return nil
}

// mine tells if an event is about an MCP server of the sandbox. The data has
// the ID of the sandbox.
func (p *mcpPart) mine(ev api.Event) bool {
	if ev.Type != events.TypeMCPServer {
		return false
	}
	id, _ := ev.Data["sandbox"].(string)
	i := p.e.find("", p.sandbox)
	return ev.Sandbox != nil && *ev.Sandbox == p.sandbox || i >= 0 && id == p.e.rows[i].sb.Id
}

func (p *mcpPart) set(msg mcpMsg) tea.Cmd {
	var next tea.Cmd
	if msg.check {
		p.checking = false
	} else {
		p.loading = false
		if p.again {
			p.again = false
			next = p.load()
		}
	}
	if msg.err != nil {
		if msg.check {
			p.e.setError("Cannot check the MCP servers", msg.err)
		} else {
			p.err = msg.err
		}
		return next
	}
	p.err = nil
	list := msg.m.Servers
	sort.SliceStable(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	msg.m.Servers = list[:min(len(list), maxRows)]
	p.m = msg.m
	p.fix()
	return next
}

func (p *mcpPart) servers() []api.McpServerStatus {
	if p.m == nil {
		return nil
	}
	return p.m.Servers
}

func (p *mcpPart) keysOf() []string {
	var keys []string
	for _, s := range p.servers() {
		keys = append(keys, s.Scope+"/"+s.Name)
	}
	return keys
}

// tableHeight is the number of servers on the screen: half of the body less
// the line of the parts, the header and the rule.
func (p *mcpPart) tableHeight() int { return max((p.e.bodyHeight-3)/2, 1) }

func (p *mcpPart) fix() { p.nav.fix(p.keysOf(), p.tableHeight()) }

func (p *mcpPart) key(k tea.KeyPressMsg) tea.Cmd {
	if p.nav.key(k, p.navKeys, p.keysOf(), p.tableHeight()) || !key.Matches(k, p.check) || len(p.servers()) == 0 {
		return nil
	}
	if i := p.e.find("", p.sandbox); i >= 0 && p.e.rows[i].sb.State != api.SandboxStateRunning {
		p.e.setStatus("The gateway connects to the servers of a sandbox that runs. Start the sandbox first.")
		return nil
	}
	if p.checking {
		return nil
	}
	p.checking = true
	return p.read(true, mcpCheckTimeout)
}

// mcpState returns the state of a server that counts for the user: the last
// known result of a server that is stopped, or its state now.
func mcpState(s api.McpServerStatus) (state, err string) {
	state, err = string(s.State), orEmpty(s.Error)
	if r := s.LastResult; r != nil && s.State == api.McpServerStatusStateStopped {
		state = string(r.State)
		if err == "" {
			err = orEmpty(r.Error)
		}
	}
	return state, err
}

// mcpCommand returns the command that helps with a server, or "". The name
// is quoted for the shell and clean.
func mcpCommand(s api.McpServerStatus) string {
	verb := ""
	switch state, _ := mcpState(s); state {
	case string(api.McpServerStatusStateNeedsApproval):
		verb = "approve"
	case string(api.McpServerStatusStateNeedsLogin):
		verb = "login"
	default:
		return ""
	}
	word := func(t string) string { return termtext.OneLine(termtext.ShellWord(t), maxText) }
	cmd := "sandpit mcp " + verb + " " + word(s.Name)
	if s.Scope != "" && s.Scope != "global" {
		cmd += " --sandbox " + word(s.Scope)
	}
	return cmd
}

// summary tells the number of servers and those that need the user, for the
// Info part. It is "" when the sandbox has no servers.
func (p *mcpPart) summary() string {
	list := p.servers()
	if len(list) == 0 {
		return ""
	}
	n := map[string]int{}
	for _, s := range list {
		state, _ := mcpState(s)
		n[state]++
	}
	out := count(len(list), "server", "servers")
	for _, x := range []struct{ state, one, many string }{
		{"needs_approval", "waits for approval", "wait for approval"},
		{"needs_login", "needs a login", "need a login"},
		{"failed", "failed", "failed"},
	} {
		if k := n[x.state]; k > 0 {
			out += ", " + count(k, x.one, x.many)
		}
	}
	return out
}

func (p *mcpPart) view(w, h int) string {
	st := p.e.st
	name := termtext.OneLine(p.sandbox, maxText)
	switch {
	case p.m == nil && p.err != nil:
		return paragraphs(w, "Cannot read the MCP servers: "+termtext.OneLine(p.err.Error(), maxErrorText), "Press r to try again.")
	case p.m == nil:
		return "  Loading the MCP servers…"
	case !p.m.Enabled:
		return paragraphs(w, "The MCP gateway is off for this sandbox, so its agent gets no MCP servers from Sandpit.")
	case len(p.m.Servers) == 0:
		return paragraphs(w, "The sandbox has no MCP servers. To add one, run:", "sandpit mcp add NAME URL --sandbox "+name)
	}
	list := p.m.Servers
	nameW := 12
	for _, s := range list {
		nameW = max(nameW, width(termtext.OneLine(s.Name, maxText)))
	}
	nameW = min(nameW, 32)
	cells := func(marker, name, scope, state, tools, last string) string {
		return pad(marker, colMarker) + pad(name, nameW) + " " + pad(scope, 8) + " " + pad(state, 14) + " " + padLeft(tools, 5) + "  " + last
	}
	lines := []string{st.header.Render(truncate(cells("", "NAME", "SCOPE", "STATE", "TOOLS", "LAST RESULT"), w))}
	keys := p.keysOf()
	sel := p.nav.index(keys)
	for i := p.nav.offset; i < min(p.nav.offset+p.tableHeight(), len(list)); i++ {
		s := list[i]
		marker, scope, last, tools := "", "sandbox", "-", s.Tools
		if i == sel {
			marker = ">"
		}
		if s.Scope == "global" {
			scope = s.Scope
		}
		if r := s.LastResult; r != nil {
			last = termtext.OneLine(string(r.State), maxText) + " " + localTime(r.At).Format("15:04:05")
			// A server that is stopped now has no tools in its state.
			tools = r.Tools
		}
		line := truncate(strings.TrimRight(cells(marker, termtext.OneLine(s.Name, maxText), scope, termtext.OneLine(string(s.State), maxText),
			strconv.Itoa(tools), last), " "), w)
		state, _ := mcpState(s)
		switch {
		case i == sel:
			line = st.selected.Render(pad(line, w))
		case state == "failed" || state == "denied":
			line = st.bad.Render(line)
		case strings.HasPrefix(state, "needs_"):
			line = st.warn.Render(line)
		}
		lines = append(lines, line)
	}
	lines = append(lines, st.faint.Render(st.rule(w)))
	for _, l := range mcpDetail(list[sel], w) {
		if len(lines) >= h {
			break
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n")
}

// mcpDetail renders the state of one server, the command first, because a
// long error can take all the other lines.
func mcpDetail(s api.McpServerStatus, w int) []string {
	state, err := mcpState(s)
	text := []string{termtext.OneLine(s.Name, maxText) + " (" + termtext.OneLine(string(s.Transport), maxText) + ")"}
	switch state {
	case "needs_approval":
		text = append(text, "The definition waits for your approval. Run:", mcpCommand(s))
	case "needs_login":
		text = append(text, "The server needs a login on the host. Run:", mcpCommand(s))
	case "denied":
		text = append(text, "A policy denies the server.")
	case "disabled":
		text = append(text, "The server is off for this sandbox.")
	}
	if err != "" {
		text = append(text, "Error: "+termtext.OneLine(err, maxErrorText))
	}
	return strings.Split(paragraphs(w, text...), "\n")
}

func (p *mcpPart) info() string {
	switch {
	case p.checking:
		return "Connecting to the MCP servers…"
	case p.m == nil:
		return ""
	case p.err != nil:
		return "Cannot read the MCP servers again: " + termtext.OneLine(p.err.Error(), maxErrorText)
	}
	s := p.summary()
	if s == "" {
		return fmt.Sprintf("%s.", count(0, "server", "servers"))
	}
	return s + "."
}
