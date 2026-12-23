//go:build desktope2e && linux

package e2e

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/itbm-labs/sandpit/desktop/internal/notify/dbustest"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The names of the tray item and its menu on the bus (StatusNotifierItem
// and dbusmenu).
const (
	itemIface = "org.kde.StatusNotifierItem"
	menuIface = "com.canonical.dbusmenu"
)

// trayItem is a client of the tray item of the app on the bus.
type trayItem struct {
	conn   *dbus.Conn
	sender string
	path   dbus.ObjectPath
}

// menuNode is an item of the tray menu.
type menuNode struct {
	ID       int32
	Label    string
	Enabled  bool
	Children []menuNode
}

// findTrayItem waits until the app registers its tray item with the
// watcher, and returns a client of the item.
func findTrayItem(t testing.TB, bus string, w *dbustest.Watcher) *trayItem {
	t.Helper()
	var item string
	poll(t, appStartWait, "the app registers its tray item", func() error {
		items := w.Items()
		if len(items) == 0 {
			return errors.New("no item")
		}
		item = items[0]
		return nil
	})
	// The watcher keeps the sender and the object path of the item.
	i := strings.IndexByte(item, '/')
	if i <= 0 {
		t.Fatalf("the tray item %q has no object path", item)
	}
	return &trayItem{conn: dbustest.Connect(t, bus), sender: item[:i], path: dbus.ObjectPath(item[i:])}
}

// prop reads a property of the tray item.
func (ti *trayItem) prop(name string) (dbus.Variant, error) {
	return ti.conn.Object(ti.sender, ti.path).GetProperty(itemIface + "." + name)
}

// tooltip returns the text of the tooltip of the tray item.
func (ti *trayItem) tooltip() (string, error) {
	v, err := ti.prop("ToolTip")
	if err != nil {
		return "", err
	}
	// The tooltip is (icon name, icon pixmaps, title, text).
	parts, ok := v.Value().([]any)
	if !ok || len(parts) != 4 {
		return "", fmt.Errorf("the tooltip has the type %s", v.Signature())
	}
	text, _ := parts[3].(string)
	return text, nil
}

// iconSize returns the number of pixmaps of the tray icon and the size of
// the largest one.
func (ti *trayItem) iconSize() (int, int, error) {
	v, err := ti.prop("IconPixmap")
	if err != nil {
		return 0, 0, err
	}
	pix, ok := v.Value().([][]any)
	if !ok {
		return 0, 0, fmt.Errorf("the icon has the type %s", v.Signature())
	}
	largest := 0
	for _, p := range pix {
		if len(p) != 3 {
			continue
		}
		w, _ := p[0].(int32)
		h, _ := p[1].(int32)
		data, _ := p[2].([]byte)
		if int(w)*int(h)*4 != len(data) {
			return 0, 0, fmt.Errorf("an icon of %dx%d has %d bytes", w, h, len(data))
		}
		largest = max(largest, int(w))
	}
	return len(pix), largest, nil
}

// menu reads the tray menu.
func (ti *trayItem) menu() (menuNode, error) {
	v, err := ti.prop("Menu")
	if err != nil {
		return menuNode{}, err
	}
	path, ok := v.Value().(dbus.ObjectPath)
	if !ok {
		return menuNode{}, fmt.Errorf("the menu path has the type %s", v.Signature())
	}
	var rev uint32
	var layout []any
	err = ti.conn.Object(ti.sender, path).Call(menuIface+".GetLayout", 0, int32(0), int32(-1), []string{}).Store(&rev, &layout)
	if err != nil {
		return menuNode{}, err
	}
	return parseMenuNode(layout)
}

// parseMenuNode converts a dbusmenu layout (ia{sv}av) into a menuNode.
func parseMenuNode(layout []any) (menuNode, error) {
	if len(layout) != 3 {
		return menuNode{}, fmt.Errorf("a menu item has %d fields", len(layout))
	}
	var n menuNode
	n.ID, _ = layout[0].(int32)
	n.Enabled = true
	if props, ok := layout[1].(map[string]dbus.Variant); ok {
		if l, ok := props["label"].Value().(string); ok {
			n.Label = l
		}
		if e, ok := props["enabled"].Value().(bool); ok {
			n.Enabled = e
		}
	}
	children, _ := layout[2].([]dbus.Variant)
	for _, c := range children {
		fields, ok := c.Value().([]any)
		if !ok {
			return n, fmt.Errorf("a menu child has the type %s", c.Signature())
		}
		child, err := parseMenuNode(fields)
		if err != nil {
			return n, err
		}
		n.Children = append(n.Children, child)
	}
	return n, nil
}

// find returns the item with a label on a path of labels.
func (n menuNode) find(labels ...string) (menuNode, bool) {
	cur := n
	for _, l := range labels {
		found := false
		for _, c := range cur.Children {
			if c.Label == l {
				cur, found = c, true
				break
			}
		}
		if !found {
			return menuNode{}, false
		}
	}
	return cur, true
}

// labels returns the labels of the children of n.
func (n menuNode) labels() []string {
	var out []string
	for _, c := range n.Children {
		out = append(out, c.Label)
	}
	return out
}

// click clicks the menu item on a path of labels.
func (ti *trayItem) click(t testing.TB, labels ...string) {
	t.Helper()
	m, err := ti.menu()
	if err != nil {
		t.Fatal(err)
	}
	item, ok := m.find(labels...)
	if !ok {
		t.Fatalf("the tray menu has no item %q: %q", labels, m.labels())
	}
	if !item.Enabled {
		t.Fatalf("the tray menu item %q is off", labels)
	}
	v, err := ti.prop("Menu")
	if err != nil {
		t.Fatal(err)
	}
	path, _ := v.Value().(dbus.ObjectPath)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	call := ti.conn.Object(ti.sender, path).CallWithContext(ctx, menuIface+".Event", 0,
		item.ID, "clicked", dbus.MakeVariant(int32(0)), uint32(time.Now().Unix()))
	if call.Err != nil {
		t.Fatalf("click %q: %v", labels, call.Err)
	}
}

// waitTooltip waits until the tooltip of the tray icon is want.
func (ti *trayItem) waitTooltip(t testing.TB, want string) {
	t.Helper()
	poll(t, 15*time.Second, "the tooltip "+want, func() error {
		got, err := ti.tooltip()
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("the tooltip is %q", got)
		}
		return nil
	})
}

// waitMenu waits until the tray menu has an item with a label on a path
// of labels, and returns the menu.
func (ti *trayItem) waitMenu(t testing.TB, labels ...string) menuNode {
	t.Helper()
	var m menuNode
	poll(t, 15*time.Second, fmt.Sprintf("the tray menu item %q", labels), func() error {
		var err error
		if m, err = ti.menu(); err != nil {
			return err
		}
		if _, ok := m.find(labels...); !ok {
			return fmt.Errorf("the menu is %q", m.labels())
		}
		return nil
	})
	return m
}

// TestDesktopTray checks the tray icon of the app on Linux: the app
// registers a StatusNotifierItem with the tray watcher of the session bus,
// with an icon, a tooltip and a menu. The menu items stop a sandbox, open
// a terminal, show the approvals and the main window, and quit the app.
func TestDesktopTray(t *testing.T) {
	bus := dbustest.StartBus(t)
	w := dbustest.NewWatcher(t, bus, true)
	dbustest.NewNotifications(t, bus, "actions", "body")
	f := newFake(t)
	addApproval(f, networkApproval("ap-tray-1", "pypi.org", "pip install requests"))
	a := StartApp(t, AppOptions{Host: f.Host(), Bus: bus})
	ti := findTrayItem(t, bus, w)

	title, err := ti.prop("Title")
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := title.Value().(string); s != "Sandpit" {
		t.Errorf("the title of the tray item is %q, want Sandpit", s)
	}
	ti.waitTooltip(t, "Sandpit: 2 running, 1 approval waits")
	n, size, err := ti.iconSize()
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 || size < 16 {
		t.Errorf("the tray icon has %d pixmaps, the largest %d pixels wide", n, size)
	}

	m := ti.waitMenu(t, "Approvals (1)…")
	want := []string{
		"2 running, 2 stopped", "Approvals (1)…",
		nameClaude + " (running)", nameCodex + " (running)", "gemini-docs (stopped)", "shell-scratch (stopped)",
		"Open Sandpit", "Settings", "Quit Sandpit",
	}
	for _, l := range want {
		if _, ok := m.find(l); !ok {
			t.Errorf("the tray menu has no item %q: %q", l, m.labels())
		}
	}
	if summary, _ := m.find("2 running, 2 stopped"); summary.Enabled {
		t.Errorf("the summary line of the tray menu is on")
	}
	if item, ok := m.find("gemini-docs (stopped)", "Open terminal"); !ok || item.Enabled {
		t.Errorf("the item Open terminal of a stopped sandbox: found %v, on %v; want off", ok, item.Enabled)
	}
	if _, ok := m.find("gemini-docs (stopped)", "Start"); !ok {
		t.Errorf("a stopped sandbox has no item Start")
	}

	// Stop stops the sandbox. The daemon sends an event, and the tray
	// shows the new state.
	ti.click(t, nameCodex+" (running)", "Stop")
	stopPath := "/v1/sandboxes/" + idCodex + "/stop"
	poll(t, 10*time.Second, "the tray stops the sandbox", func() error {
		if len(f.RequestsTo("POST", stopPath)) == 0 {
			return fmt.Errorf("no POST %s", stopPath)
		}
		return nil
	})
	// The fake daemon ends the stop only when a client asks for the state
	// of the operation, so the test ends it.
	setState(f, idCodex, api.SandboxStateStopped)
	f.Publish("sandbox.state", nameCodex, map[string]any{"id": idCodex, "state": "stopped"})
	ti.waitTooltip(t, "Sandpit: 1 running, 1 approval waits")
	ti.waitMenu(t, nameCodex+" (stopped)", "Start")

	// Open terminal shows the terminal of the sandbox in the main window.
	_ = a.hook.Hide("main")
	a.WaitWindow(t, "main", false, 5*time.Second)
	ti.click(t, nameClaude+" (running)", "Open terminal")
	a.WaitWindow(t, "main", true, 10*time.Second)
	var hash string
	a.EvalInto(t, "main", `await waitFor(() => $('[data-testid="screen-sandbox"]'), 10000, "the sandbox screen"); return location.hash;`, &hash)
	if hash != "#/sandboxes/"+idClaude+"/terminal" {
		t.Errorf("Open terminal shows %q", hash)
	}

	// Approvals shows the approval window.
	ti.click(t, "Approvals (1)…")
	a.WaitWindow(t, "approval", true, 10*time.Second)
	a.WaitPage(t, "approval")

	// Open Sandpit shows the main window with the sandboxes.
	_ = a.hook.Hide("main")
	a.WaitWindow(t, "main", false, 5*time.Second)
	ti.click(t, "Open Sandpit")
	a.WaitWindow(t, "main", true, 10*time.Second)
	a.EvalInto(t, "main", `await waitFor(() => $('[data-testid="screen-sandboxes"]'), 10000, "the sandboxes screen"); return location.hash;`, &hash)
	if hash != "#/sandboxes" {
		t.Errorf("Open Sandpit shows %q", hash)
	}

	// Quit Sandpit stops the app.
	ti.click(t, "Quit Sandpit")
	poll(t, 15*time.Second, "the app quits", func() error {
		if a.Running() {
			return errors.New("the app runs")
		}
		return nil
	})
}
