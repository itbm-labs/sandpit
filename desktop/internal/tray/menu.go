package tray

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/desktop/internal/security"
	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// MaxMenuSandboxes is the most sandboxes in the tray menu. The sandboxes
// whose agent waits for the user come first, then the running ones.
const MaxMenuSandboxes = 15

// maxLabel is the longest part of a menu label that comes from the
// daemon, in bytes.
const maxLabel = 48

// MenuItem is one item of the tray menu. package app makes the native
// menu from it.
type MenuItem struct {
	// Label is the text of the item. It is clean (see MenuLabel).
	Label string
	// Disabled shows the item, but the user cannot select it.
	Disabled bool
	// Separator makes the item a line between two groups.
	Separator bool
	// Submenu holds the items of a submenu.
	Submenu []MenuItem
	// Action runs when the user selects the item. It runs on a goroutine
	// of its own.
	Action func()
}

// Actions are the things that the tray menu can do.
type Actions struct {
	// ShowMain shows the main window at a route, for example "/settings".
	ShowMain func(route string)
	// ShowApprovals shows the approvals that wait: the approval window,
	// or the Approvals view of the main window.
	ShowApprovals func()
	// OpenFolder opens the workspace folder of a sandbox.
	OpenFolder func(id string)
	// Start and Stop start and stop a sandbox.
	Start func(id string)
	Stop  func(id string)
	// Quit ends the app. The daemon keeps running.
	Quit func()
}

// menuState is the data of the menu.
type menuState struct {
	connected bool
	sandboxes []api.Sandbox
	pending   int
}

// MenuLabel makes a text from the daemon safe for a menu label on the OS
// goos: it removes control characters and bidi controls (see
// security.CleanText) and cuts the text to 48 bytes. The menus of Linux
// (dbusmenu) read "_" as the mark of an access key, so MenuLabel doubles
// it there. The menus of Windows read "&" in the same way, so MenuLabel
// doubles it there.
func MenuLabel(s, goos string) string {
	s = security.CleanText(s, maxLabel)
	switch goos {
	case "linux":
		s = strings.ReplaceAll(s, "_", "__")
	case "windows":
		s = strings.ReplaceAll(s, "&", "&&")
	}
	return s
}

func isRunning(sb api.Sandbox) bool {
	return sb.State == api.SandboxStateRunning
}

// countRunning returns the number of running sandboxes.
func countRunning(list []api.Sandbox) int {
	n := 0
	for _, sb := range list {
		if isRunning(sb) {
			n++
		}
	}
	return n
}

// agentState returns what the agent of a running sandbox does now, or ""
// when it is not known. An older daemon does not tell it.
func agentState(sb api.Sandbox) agentstate.State {
	if sb.AgentStatus == nil || !isRunning(sb) {
		return ""
	}
	return agentstate.State(sb.AgentStatus.State)
}

// countWaiting returns the number of sandboxes whose agent waits for the
// user.
func countWaiting(list []api.Sandbox) int {
	n := 0
	for _, sb := range list {
		if agentState(sb).Waiting() {
			n++
		}
	}
	return n
}

// compareMenu orders the sandboxes of the menu. An agent that waits for a
// permission is first, then one that waits for an answer, and the longest
// wait is first. Then come the other running sandboxes by name, then the
// rest by name.
func compareMenu(a, b api.Sandbox) int {
	group := func(sb api.Sandbox) int {
		switch st := agentState(sb); {
		case st.Waiting():
			return st.Rank() - 10
		case isRunning(sb):
			return 0
		}
		return 1
	}
	if c := cmp.Compare(group(a), group(b)); c != 0 {
		return c
	}
	if agentState(a).Waiting() {
		if c := a.AgentStatus.Since.Compare(b.AgentStatus.Since); c != 0 {
			return c
		}
	}
	return cmp.Compare(a.Name, b.Name)
}

// menuSandboxes returns the sandboxes of the menu in the order of
// compareMenu, at most MaxMenuSandboxes.
func menuSandboxes(list []api.Sandbox) []api.Sandbox {
	out := slices.Clone(list)
	slices.SortStableFunc(out, compareMenu)
	if len(out) > MaxMenuSandboxes {
		out = out[:MaxMenuSandboxes]
	}
	return out
}

// summaryText returns the status line of the menu.
func summaryText(st menuState) string {
	if !st.connected {
		return "The daemon does not run"
	}
	running := countRunning(st.sandboxes)
	stopped := len(st.sandboxes) - running
	switch {
	case len(st.sandboxes) == 0:
		return "No sandboxes"
	case stopped == 0:
		return fmt.Sprintf("%d running", running)
	}
	return fmt.Sprintf("%d running, %d stopped", running, stopped)
}

// Tooltip returns the tooltip of the tray icon, for example "Sandpit: 2
// running, 1 agent waits for you, 1 approval waits".
func Tooltip(connected bool, running, waiting, pending int) string {
	if !connected {
		return "Sandpit: the daemon does not run"
	}
	s := fmt.Sprintf("Sandpit: %d running", running)
	switch {
	case waiting == 1:
		s += ", 1 agent waits for you"
	case waiting > 1:
		s += fmt.Sprintf(", %d agents wait for you", waiting)
	}
	switch {
	case pending == 1:
		s += ", 1 approval waits"
	case pending > 1:
		s += fmt.Sprintf(", %d approvals wait", pending)
	}
	return s
}

// buildMenu returns the items of the tray menu.
func buildMenu(st menuState, a Actions, goos string) []MenuItem {
	items := []MenuItem{{Label: summaryText(st), Disabled: true}}
	approvals := "Approvals…"
	if st.pending > 0 {
		approvals = fmt.Sprintf("Approvals (%d)…", st.pending)
	}
	items = append(items, MenuItem{Label: approvals, Action: a.ShowApprovals})
	if st.connected && len(st.sandboxes) > 0 {
		items = append(items, MenuItem{Separator: true})
		for _, sb := range menuSandboxes(st.sandboxes) {
			items = append(items, sandboxItem(sb, a, goos))
		}
		if more := len(st.sandboxes) - MaxMenuSandboxes; more > 0 {
			items = append(items, MenuItem{
				Label:  fmt.Sprintf("%d more sandboxes…", more),
				Action: func() { call1(a.ShowMain, "/sandboxes") },
			})
		}
	}
	items = append(items,
		MenuItem{Separator: true},
		MenuItem{Label: "Open Sandpit", Action: func() { call1(a.ShowMain, "/sandboxes") }},
		MenuItem{Label: "Settings", Action: func() { call1(a.ShowMain, "/settings") }},
		MenuItem{Separator: true},
		MenuItem{Label: "Quit Sandpit", Action: a.Quit},
	)
	return items
}

// sandboxItem returns the submenu of one sandbox: open a terminal, open
// the folder, and start or stop.
func sandboxItem(sb api.Sandbox, a Actions, goos string) MenuItem {
	id := sb.Id
	name := sb.Name
	if name == "" {
		name = sb.Id
	}
	label := MenuLabel(name, goos) + " (" + stateLabel(sb, goos) + ")"
	running := isRunning(sb)
	sub := []MenuItem{
		{
			Label:    "Open terminal",
			Disabled: !running,
			Action:   func() { call1(a.ShowMain, "/sandboxes/"+id+"/terminal") },
		},
		{Label: "Open folder", Action: func() { call1(a.OpenFolder, id) }},
	}
	switch sb.State {
	case api.SandboxStateRunning:
		sub = append(sub, MenuItem{Label: "Stop", Action: func() { call1(a.Stop, id) }})
	case api.SandboxStateStopped, api.SandboxStateError:
		sub = append(sub, MenuItem{Label: "Start", Action: func() { call1(a.Start, id) }})
	}
	return MenuItem{Label: label, Submenu: sub}
}

// stateLabel is the state in the label of a sandbox: what its agent does,
// for example "waits for input", else the state of the sandbox. A question
// mark tells that the state of the agent is a guess. The label has no
// time, because each new label makes a new menu.
func stateLabel(sb api.Sandbox, goos string) string {
	if text := agentState(sb).Label(); text != "" {
		if sb.AgentStatus.Guess {
			text += "?"
		}
		return text
	}
	return MenuLabel(string(sb.State), goos)
}

func call1(fn func(string), arg string) {
	if fn != nil {
		fn(arg)
	}
}

// menuKey returns a text that changes when the visible menu changes, so
// that the controller rebuilds the menu only then.
func menuKey(items []MenuItem) string {
	var b strings.Builder
	var walk func([]MenuItem, int)
	walk = func(list []MenuItem, depth int) {
		for _, it := range list {
			fmt.Fprintf(&b, "%d|%q|%v|%v|%v\n", depth, it.Label, it.Disabled, it.Separator, it.Action != nil)
			walk(it.Submenu, depth+1)
		}
	}
	walk(items, 0)
	return b.String()
}
