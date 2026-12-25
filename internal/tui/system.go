package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/agentdef/agentapi"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func init() { registerTab(6, newSystemTab) }

// systemMsg is the result of a read of the daemon: its information, its
// health, its agents, its use of disk space and its settings. Each call has
// its own error.
type systemMsg struct {
	t        *systemTab
	info     *api.SystemInfo
	health   *api.Health
	agents   []api.AgentInfo
	df       *api.DiskUsage
	settings *api.DaemonSettings

	infoErr, healthErr, agentsErr, dfErr, settingsErr error

	at time.Time
}

// systemKeys are the keys of the System tab.
type systemKeys struct {
	nav navKeys
}

// systemTab shows the daemon: the information of sandpit system info, the
// health, the agents of sandpit agent ls, the use of disk space of sandpit
// df and the settings. It reads them when it starts and when the user presses r.
type systemTab struct {
	e       *env
	last    *systemMsg
	reading bool
	again   bool
	stream  *streamState
	offset  int
	keyMap  systemKeys
}

func newSystemTab(e *env) tab {
	return &systemTab{e: e, keyMap: systemKeys{nav: newNavKeys()}}
}

func (t *systemTab) title() string { return "System" }

func (t *systemTab) init() tea.Cmd { return t.load() }

func (t *systemTab) keys() []key.Binding {
	k := t.keyMap.nav
	return []key.Binding{k.up, k.down}
}

func (t *systemTab) fullKeys() []key.Binding { return t.keyMap.nav.all() }

// load returns the command that reads the daemon. The five calls run at
// the same time. When a read runs, the tab reads again at its end.
func (t *systemTab) load() tea.Cmd {
	if t.reading {
		t.again = true
		return nil
	}
	t.reading = true
	t.stream = t.e.stream
	c, ctx, now := t.e.c, t.e.ctx, t.e.o.Now
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		msg := systemMsg{t: t}
		var wg sync.WaitGroup
		wg.Add(5)
		go func() { defer wg.Done(); msg.info, msg.infoErr = c.SystemInfo(ctx) }()
		go func() { defer wg.Done(); msg.health, msg.healthErr = c.Health(ctx) }()
		go func() { defer wg.Done(); msg.agents, msg.agentsErr = c.ListAgents(ctx, false) }()
		go func() { defer wg.Done(); msg.df, msg.dfErr = c.DiskUsage(ctx) }()
		go func() { defer wg.Done(); msg.settings, msg.settingsErr = c.DaemonSettings(ctx) }()
		wg.Wait()
		msg.at = now()
		return msg
	}
}

func (t *systemTab) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case systemMsg:
		if msg.t != t {
			return nil
		}
		t.reading = false
		if t.e.ctx.Err() != nil {
			return nil
		}
		m := msg
		t.last = &m
		t.fix()
		if t.again {
			t.again = false
			return t.load()
		}
	case refreshMsg:
		return t.load()
	case sandboxesMsg:
		if s := t.e.stream; s != nil && s.up && s != t.stream {
			return t.load()
		}
	case tea.WindowSizeMsg:
		t.fix()
	case tea.KeyPressMsg:
		t.key(msg)
	}
	return nil
}

// key scrolls the text.
func (t *systemTab) key(k tea.KeyPressMsg) {
	km := t.keyMap.nav
	h := t.e.bodyHeight
	switch {
	case key.Matches(k, km.up):
		t.offset--
	case key.Matches(k, km.down):
		t.offset++
	case key.Matches(k, km.pageUp):
		t.offset -= h
	case key.Matches(k, km.pageDown):
		t.offset += h
	case key.Matches(k, km.home):
		t.offset = 0
	case key.Matches(k, km.end):
		t.offset = maxRows
	}
	t.fix()
}

// fix keeps the scroll offset in the text. Each line is cut at the width
// of the screen, so the width does not change the number of lines.
func (t *systemTab) fix() {
	n := len(t.lines())
	t.offset = max(min(t.offset, n-t.e.bodyHeight), 0)
}

// sysLine is one line of the text: a section head, or a label and a
// value. style is "", "good", "warn" or "bad".
type sysLine struct {
	head  string
	label string
	value string
	style string
}

// lines returns the text of the tab. All text from the daemon is cleaned.
func (t *systemTab) lines() []sysLine {
	m := t.last
	if m == nil {
		return nil
	}
	var out []sysLine
	head := func(s string) {
		if len(out) > 0 {
			out = append(out, sysLine{})
		}
		out = append(out, sysLine{head: s})
	}
	// row adds a line. It leaves out a line with no value.
	row := func(label, value, style string) {
		if value != "" {
			out = append(out, sysLine{label: label, value: value, style: style})
		}
	}
	failed := func(what string, err error) {
		row(what, "cannot read: "+termtext.OneLine(err.Error(), maxErrorText), "bad")
	}

	head("Daemon")
	switch {
	case m.healthErr != nil:
		failed("Health", m.healthErr)
	case m.health != nil && m.health.Status == api.Ok:
		row("Health", "ok", "good")
	case m.health != nil:
		row("Health", termtext.OneLine(string(m.health.Status), maxText), "bad")
	}
	if m.infoErr != nil {
		failed("Information", m.infoErr)
	}
	if info := m.info; info != nil {
		t.infoLines(info, row, head)
	}

	switch {
	case noAgents(m.agentsErr):
		// An older daemon, which does not tell its agents.
	case m.agentsErr != nil:
		head("Agents")
		failed("Agents", m.agentsErr)
	default:
		head("Agents")
		agentLines(m.agents, row)
	}

	head("Disk use")
	switch {
	case m.dfErr != nil:
		failed("Disk use", m.dfErr)
	case m.df != nil:
		df := m.df
		row("Templates", humanSize(df.TemplatesBytes), "")
		list := append([]api.SandboxUsage(nil), df.Sandboxes...)
		sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
		for i, s := range list {
			if i == maxRows {
				row("", fmt.Sprintf("and %d more sandboxes", len(list)-maxRows), "")
				break
			}
			size := humanSize(s.Bytes)
			if s.CheckpointBytes != nil && *s.CheckpointBytes > 0 {
				size += " and " + humanSize(*s.CheckpointBytes) + " of checkpoints"
			}
			row("Sandbox "+termtext.OneLine(s.Name, maxName), size, "")
		}
		if df.PackageCacheBytes != nil && *df.PackageCacheBytes > 0 {
			row("Package caches", humanSize(*df.PackageCacheBytes), "")
		}
		if df.TaskBytes != nil && *df.TaskBytes > 0 {
			row("Tasks", humanSize(*df.TaskBytes), "")
		}
		if df.MirrorBytes != nil {
			row("Registry mirror", humanSize(*df.MirrorBytes), "")
		}
		row("Total", humanSize(df.TotalBytes), "")
	}

	head("Settings")
	switch {
	case m.settingsErr != nil:
		failed("Settings", m.settingsErr)
	case m.settings != nil:
		t.settingsLines(m.settings, row)
	}
	return out
}

// noAgents tells that the daemon does not have the call that lists the
// agents.
func noAgents(err error) bool {
	var e *client.Error
	return errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusMethodNotAllowed || e.Status == http.StatusNotImplemented)
}

// agentLines add one line for each agent. The text of an agent file can come
// from the internet.
func agentLines(list []api.AgentInfo, row func(label, value, style string)) {
	for i, ag := range list {
		if i == maxRows {
			row("", fmt.Sprintf("and %d more agents", len(list)-maxRows), "")
			break
		}
		name := termtext.OneLine(ag.Name, maxName)
		if ag.Error != nil {
			row(name, "the agent file is not valid: "+termtext.OneLine(*ag.Error, maxErrorText), "bad")
			continue
		}
		row(name, pad(agentapi.SourceText(ag), 11)+agentapi.TemplateText(ag), "")
	}
}

// infoLines add the lines of the system information.
func (t *systemTab) infoLines(info *api.SystemInfo, row func(label, value, style string), head func(string)) {
	ver := termtext.OneLine(info.Version, maxText)
	if c := termtext.OneLine(orEmpty(info.Commit), maxText); c != "" {
		ver += " (" + c + ")"
	}
	row("Version", ver, "")
	row("OS/arch", termtext.OneLine(info.Os+"/"+info.Arch, maxText), "")
	if info.Pid != nil {
		row("PID", strconv.Itoa(*info.Pid), "")
	}
	if info.Uid != nil {
		row("UID", strconv.Itoa(*info.Uid), "")
	}
	row("User SID", termtext.OneLine(orEmpty(info.UserSid), maxText), "")
	row("API address", termtext.OneLine(orEmpty(info.ApiAddress), maxText), "")
	row("Daemon ID", termtext.OneLine(orEmpty(info.DaemonId), maxText), "")
	if ca := info.Client; ca != nil {
		s := string(ca.Scope) + " over " + string(ca.Transport)
		switch {
		case orEmpty(ca.TokenName) != "":
			s += " (token " + orEmpty(ca.TokenName) + ")"
		case orEmpty(ca.CertificateSubject) != "":
			s += " (certificate " + orEmpty(ca.CertificateSubject) + ")"
		}
		row("Access", termtext.OneLine(s, maxText), "")
	}
	total, running := info.SandboxesTotal, info.SandboxesRunning
	if t.e.loaded {
		// The list of the sandboxes is newer than the information.
		total, running = t.e.total, 0
		for _, r := range t.e.rows {
			if r.sb.State == api.SandboxStateRunning {
				running++
			}
		}
	}
	row("Sandboxes", fmt.Sprintf("%d (%d running)", total, running), "")

	head("Backends")
	row("Default", termtext.OneLine(info.DefaultBackend, maxText), "")
	for i, b := range info.Backends {
		if i == maxRows {
			break
		}
		s, style := "available", "good"
		if !b.Available {
			s, style = "not available", "warn"
			if r := termtext.OneLine(orEmpty(b.Reason), maxErrorText); r != "" {
				s += ": " + r
			}
		}
		if b.Limited != nil && len(*b.Limited) > 0 {
			s += " (limited: " + termtext.OneLine(strings.Join(*b.Limited, ", "), maxErrorText) + ")"
		}
		row(termtext.OneLine(b.Name, maxName), s, style)
	}

	head("Policy and services")
	row("Preset", termtext.OneLine(string(info.Preset), maxText), "")
	if info.Approvals.Enabled {
		row("Approvals", fmt.Sprintf("on (%d s timeout)", info.Approvals.TimeoutSeconds), "")
	} else {
		row("Approvals", "off", "")
	}
	if o := info.OrgPolicy; o != nil {
		s, style := termtext.OneLine(string(o.State), maxText), ""
		if n := termtext.OneLine(orEmpty(o.Name), maxText); n != "" {
			s = n + ": " + s
		}
		switch o.State {
		case "invalid", "expired":
			style = "bad"
		}
		row("Organisation policy", s, style)
	}
	row("Secret store", termtext.OneLine(info.SecretStore, maxText), "")
	if mi := info.Mirror; mi != nil {
		s := "off"
		if mi.Enabled {
			s = "on at " + termtext.OneLine(mi.Url, maxText)
		}
		if mi.MaxBytes > 0 {
			s += fmt.Sprintf("; cache %s of %s", humanSize(mi.Bytes), humanSize(mi.MaxBytes))
		} else {
			s += "; no cache"
		}
		row("Registry mirror", s, "")
	}
	if mc := info.Mcp; mc != nil {
		s := "off for new sandboxes"
		if mc.Gateway {
			s = "on for new sandboxes"
		}
		row("MCP gateway", s+"; "+count(mc.Servers, "server definition", "server definitions"), "")
	}
	if a := info.SshAgent; a != nil {
		if a.Available {
			row("SSH agent", "available at "+termtext.OneLine(orEmpty(a.Socket), maxText), "")
		} else {
			s := "not available"
			if e := termtext.OneLine(orEmpty(a.Error), maxErrorText); e != "" {
				s += ": " + e
			}
			row("SSH agent", s, "")
		}
	}
	if v := termtext.OneLine(orEmpty(info.KitSpecVersion), maxText); v != "" {
		row("Kit spec", v, "")
	}

	if len(info.Paths) > 0 {
		head("Paths")
		keys := make([]string, 0, len(info.Paths))
		for k := range info.Paths {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for i, k := range keys {
			if i == maxRows {
				break
			}
			row(termtext.OneLine(k, maxName), termtext.OneLine(info.Paths[k], maxText), "")
		}
	}
}

// settingsLines add the lines of the daemon settings.
func (t *systemTab) settingsLines(s *api.DaemonSettings, row func(label, value, style string)) {
	row("File", termtext.OneLine(s.File, maxText), "")
	row("Backend", termtext.OneLine(s.Backend, maxText), "")
	r := s.Resources
	cpus := "default"
	if r.Cpus != nil && *r.Cpus > 0 {
		cpus = strconv.Itoa(*r.Cpus)
	}
	row("CPUs", cpus, "")
	size := func(p *int64) string {
		if p == nil || *p <= 0 {
			return "default"
		}
		return humanSize(*p)
	}
	row("Memory", size(r.MemoryBytes), "")
	row("Disk", size(r.DiskBytes), "")
	if s.McpGateway != nil {
		g := "off for new sandboxes"
		if *s.McpGateway {
			g = "on for new sandboxes"
		}
		row("MCP gateway", g, "")
	}
	row("Template base", termtext.OneLine(orEmpty(s.TemplatesBaseImage), maxText), "")
	if s.Agents != nil {
		names := make([]string, 0, len(*s.Agents))
		for n := range *s.Agents {
			names = append(names, n)
		}
		sort.Strings(names)
		for i, n := range names {
			if i == maxRows {
				break
			}
			row("Agent "+termtext.OneLine(n, maxName), termtext.OneLine((*s.Agents)[n], maxText), "")
		}
	}
}

// systemLabelWidth is the width of the labels.
const systemLabelWidth = 22

func (t *systemTab) view(w, h int) string {
	if t.last == nil {
		return "  Reading the daemon…"
	}
	st := t.e.st
	all := t.lines()
	var out []string
	end := min(t.offset+h, len(all))
	for _, l := range all[min(t.offset, end):end] {
		switch {
		case l.head != "":
			out = append(out, st.header.Render(truncate(" "+l.head, w)))
		case l.value == "":
			out = append(out, "")
		default:
			line := truncate("   "+pad(truncate(l.label, systemLabelWidth), systemLabelWidth)+" "+l.value, w)
			switch l.style {
			case "good":
				line = st.good.Render(line)
			case "warn":
				line = st.warn.Render(line)
			case "bad":
				line = st.bad.Render(line)
			}
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func (t *systemTab) info() string {
	m := t.last
	if m == nil {
		return ""
	}
	s := "Read at " + localTime(m.at).Format("15:04:05") + ". Press r to read again."
	if n := len(t.lines()); n > t.e.bodyHeight {
		s += fmt.Sprintf(" Lines %d-%d of %d.", t.offset+1, min(t.offset+t.e.bodyHeight, n), n)
	}
	return s
}

var _ fullKeyer = (*systemTab)(nil)
