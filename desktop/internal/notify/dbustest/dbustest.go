// Package dbustest runs a private D-Bus session bus for tests, with a fake
// notification server (org.freedesktop.Notifications) and a fake tray
// watcher (org.kde.StatusNotifierWatcher). Only tests import it.
//
// StartBus starts dbus-daemon with a minimal configuration in a temporary
// folder. When dbus-daemon is not installed, it skips the test, unless the
// environment variable SANDPIT_TEST_REQUIRE_DBUS is 1.
package dbustest

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

// config is the configuration of the private bus. Each connection can own
// each name and send each message.
const config = `<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <type>session</type>
  <listen>unix:path=%s</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>
`

// StartBus starts a private session bus and returns its address. The bus
// stops at the end of the test.
func StartBus(t testing.TB) string {
	t.Helper()
	bin, err := exec.LookPath("dbus-daemon")
	if err != nil {
		if os.Getenv("SANDPIT_TEST_REQUIRE_DBUS") == "1" {
			t.Fatalf("dbus-daemon is not installed: %v", err)
		}
		t.Skip("dbus-daemon is not installed")
	}
	// A short folder: the path of a Unix socket has at most 107 bytes.
	dir, err := os.MkdirTemp("", "dbus")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "bus")
	cfg := filepath.Join(dir, "bus.conf")
	if err := os.WriteFile(cfg, fmt.Appendf(nil, config, sock), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "--config-file="+cfg, "--nofork", "--nopidfile", "--print-address=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	// dbus-daemon writes warnings, for example about the file limit of
	// root. Show them only when the test fails.
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() && stderr.Len() > 0 {
			t.Logf("dbus-daemon: %s", stderr.String())
		}
	})
	addr := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(out).ReadString('\n')
		addr <- strings.TrimSpace(line)
	}()
	select {
	case a := <-addr:
		if a == "" {
			t.Fatal("dbus-daemon printed no address")
		}
		return a
	case <-time.After(10 * time.Second):
		t.Fatal("dbus-daemon did not start")
	}
	return ""
}

// Connect makes a new connection to the bus at addr. It closes at the end
// of the test.
func Connect(t testing.TB, addr string) *dbus.Conn {
	t.Helper()
	conn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatalf("connect to the test bus: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// Notify is one Notify call to the fake notification server.
type Notify struct {
	ID       uint32
	AppName  string
	Replaces uint32
	Summary  string
	Body     string
	Actions  []string
	Hints    map[string]dbus.Variant
	Timeout  int32
}

// Notifications is a fake notification server.
type Notifications struct {
	conn *dbus.Conn
	caps []string

	mu     sync.Mutex
	next   uint32
	calls  []Notify
	closed []uint32
}

// NewNotifications exports a fake notification server on a new
// connection to the bus at addr, with the capabilities caps (for example
// "actions" and "body-markup").
func NewNotifications(t testing.TB, addr string, caps ...string) *Notifications {
	t.Helper()
	conn := Connect(t, addr)
	n := &Notifications{conn: conn, caps: caps}
	if err := conn.Export(n, "/org/freedesktop/Notifications", "org.freedesktop.Notifications"); err != nil {
		t.Fatal(err)
	}
	reply, err := conn.RequestName("org.freedesktop.Notifications", dbus.NameFlagDoNotQueue)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("own the notification server name: %v, %v", reply, err)
	}
	return n
}

// GetCapabilities implements the server method.
func (n *Notifications) GetCapabilities() ([]string, *dbus.Error) {
	return n.caps, nil
}

// GetServerInformation implements the server method.
func (n *Notifications) GetServerInformation() (string, string, string, string, *dbus.Error) {
	return "fake", "sandpit", "1.0", "1.2", nil
}

// Notify implements the server method. It records the call.
func (n *Notifications) Notify(app string, replaces uint32, icon, summary, body string, actions []string,
	hints map[string]dbus.Variant, timeout int32) (uint32, *dbus.Error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	id := replaces
	if id == 0 {
		n.next++
		id = n.next
	}
	n.calls = append(n.calls, Notify{ID: id, AppName: app, Replaces: replaces, Summary: summary, Body: body,
		Actions: actions, Hints: hints, Timeout: timeout})
	return id, nil
}

// CloseNotification implements the server method. It records the call.
func (n *Notifications) CloseNotification(id uint32) *dbus.Error {
	n.mu.Lock()
	n.closed = append(n.closed, id)
	n.mu.Unlock()
	return nil
}

// Calls returns the Notify calls.
func (n *Notifications) Calls() []Notify {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]Notify(nil), n.calls...)
}

// ClosedIDs returns the IDs of the CloseNotification calls.
func (n *Notifications) ClosedIDs() []uint32 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]uint32(nil), n.closed...)
}

// WaitCalls waits until the server has at least count Notify calls, and
// returns them.
func (n *Notifications) WaitCalls(t testing.TB, count int) []Notify {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if c := n.Calls(); len(c) >= count {
			return c
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the server got %d Notify calls, want %d", len(n.Calls()), count)
	return nil
}

// Invoke sends the signal ActionInvoked for the notification id.
func (n *Notifications) Invoke(id uint32, action string) error {
	return n.conn.Emit("/org/freedesktop/Notifications", "org.freedesktop.Notifications.ActionInvoked", id, action)
}

// Close sends the signal NotificationClosed for the notification id.
func (n *Notifications) Close(id uint32, reason uint32) error {
	return n.conn.Emit("/org/freedesktop/Notifications", "org.freedesktop.Notifications.NotificationClosed", id, reason)
}

// Watcher is a fake tray watcher (org.kde.StatusNotifierWatcher).
type Watcher struct {
	conn  *dbus.Conn
	props *prop.Properties

	mu    sync.Mutex
	items []string
}

// NewWatcher exports a fake tray watcher on a new connection to the bus at
// addr. hostRegistered is the value of its property
// IsStatusNotifierHostRegistered: true when a tray shows the items.
func NewWatcher(t testing.TB, addr string, hostRegistered bool) *Watcher {
	t.Helper()
	conn := Connect(t, addr)
	w := &Watcher{conn: conn}
	const iface = "org.kde.StatusNotifierWatcher"
	const path = "/StatusNotifierWatcher"
	if err := conn.Export(w, path, iface); err != nil {
		t.Fatal(err)
	}
	props, err := prop.Export(conn, path, map[string]map[string]*prop.Prop{
		iface: {
			"IsStatusNotifierHostRegistered": {Value: hostRegistered, Writable: false, Emit: prop.EmitTrue},
			"RegisteredStatusNotifierItems":  {Value: []string{}, Writable: false, Emit: prop.EmitTrue},
			"ProtocolVersion":                {Value: int32(0), Writable: false, Emit: prop.EmitTrue},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	w.props = props
	reply, err := conn.RequestName(iface, dbus.NameFlagDoNotQueue)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("own the watcher name: %v, %v", reply, err)
	}
	return w
}

// RegisterStatusNotifierItem implements the watcher method.
func (w *Watcher) RegisterStatusNotifierItem(sender dbus.Sender, service string) *dbus.Error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.items = append(w.items, string(sender)+service)
	return nil
}

// RegisterStatusNotifierHost implements the watcher method.
func (w *Watcher) RegisterStatusNotifierHost(service string) *dbus.Error {
	return nil
}

// Items returns the registered items.
func (w *Watcher) Items() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.items...)
}

// WaitName waits until a name has an owner on the bus of conn.
func WaitName(ctx context.Context, conn *dbus.Conn, name string) error {
	for {
		var has bool
		if err := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.NameHasOwner", 0, name).Store(&has); err != nil {
			return err
		}
		if has {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
