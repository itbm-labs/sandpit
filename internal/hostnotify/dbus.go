//go:build dragonfly || freebsd || linux || netbsd || openbsd

package hostnotify

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/godbus/dbus/v5"
)

// Names of the notification server (Desktop Notifications Specification
// 1.2).
const (
	serverName                 = "org.freedesktop.Notifications"
	serverPath dbus.ObjectPath = "/org/freedesktop/Notifications"
	busName                    = "org.freedesktop.DBus"
	appName                    = "Sandpit"
	// maxShown is the most notifications that a dbusNotifier can remove
	// again.
	maxShown = 256
)

var (
	errNoBus    = errors.New("the daemon found no D-Bus session bus. Log in to a desktop, or start the desktop app of Sandpit")
	errNoServer = errors.New("no program on the D-Bus session bus shows notifications. Start a notification server, or the desktop app of Sandpit")
)

func newNotifier() Notifier { return &dbusNotifier{address: sessionBusAddress} }

// dbusNotifier uses the notification server on the session bus. It keeps
// its connection, because some servers remove the notifications of a
// program that disconnects.
type dbusNotifier struct {
	// address returns the address of the session bus, or "".
	address func() string

	mu   sync.Mutex
	conn *dbus.Conn
	// owner is the unique name of the server that gave the numbers in
	// shown. A server that starts again can use a number again, for a
	// notification of another program.
	owner  string
	markup bool
	shown  map[string]uint32
	order  []string
	closed bool
}

// sessionBusAddress finds the session bus with no autolaunch. The daemon
// accepts only a Unix socket: another address can start a program or can
// go to another host.
func sessionBusAddress() string {
	if a := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); strings.HasPrefix(a, "unix:") {
		return a
	}
	var dirs []string
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		dirs = append(dirs, d)
	}
	dirs = append(dirs, fmt.Sprintf("/run/user/%d", os.Getuid()))
	for _, d := range dirs {
		p := filepath.Join(d, "bus")
		if fi, err := os.Stat(p); err == nil && fi.Mode()&os.ModeSocket != 0 {
			return "unix:path=" + dbus.EscapeBusAddressValue(p)
		}
	}
	return ""
}

// connect returns the connection to the bus. n.mu must be held.
func (n *dbusNotifier) connect(ctx context.Context) (*dbus.Conn, error) {
	if n.closed {
		return nil, errors.New("the notifier is closed")
	}
	if n.conn != nil && n.conn.Connected() {
		return n.conn, nil
	}
	n.forget()
	addr := n.address()
	if addr == "" {
		return nil, errNoBus
	}
	// The context of a connection ends the connection, so the time limit
	// of this call is not in it.
	type result struct {
		conn *dbus.Conn
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		c, err := dbus.Connect(addr)
		ch <- result{c, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, fmt.Errorf("%w (%v)", errNoBus, r.err)
		}
		n.conn = r.conn
		return r.conn, nil
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.conn != nil {
				_ = r.conn.Close()
			}
		}()
		return nil, fmt.Errorf("the D-Bus session bus did not answer: %w", ctx.Err())
	}
}

// forget drops the connection and the numbers of the server.
func (n *dbusNotifier) forget() {
	if n.conn != nil {
		_ = n.conn.Close()
		n.conn = nil
	}
	n.owner, n.shown, n.order = "", nil, nil
}

// server returns the notification server. It starts the server when the bus
// can. n.mu must be held.
func (n *dbusNotifier) server(ctx context.Context) (dbus.BusObject, error) {
	conn, err := n.connect(ctx)
	if err != nil {
		return nil, err
	}
	obj := conn.Object(serverName, serverPath)
	owner := nameOwner(ctx, conn)
	if owner != "" && owner == n.owner {
		return obj, nil
	}
	var caps []string
	if err := obj.CallWithContext(ctx, serverName+".GetCapabilities", 0).Store(&caps); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("the notification server did not answer: %w", ctx.Err())
		}
		return nil, errNoServer
	}
	n.markup = slices.Contains(caps, "body-markup")
	n.owner, n.shown, n.order = nameOwner(ctx, conn), map[string]uint32{}, nil
	return obj, nil
}

func nameOwner(ctx context.Context, conn *dbus.Conn) string {
	var owner string
	if err := conn.BusObject().CallWithContext(ctx, busName+".GetNameOwner", 0, serverName).Store(&owner); err != nil {
		return ""
	}
	return owner
}

// Some servers read the body as simple markup.
var escapeMarkup = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func (n *dbusNotifier) Show(ctx context.Context, m Notification) error {
	if m.Title == "" {
		return errNoTitle
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	n.mu.Lock()
	defer n.mu.Unlock()
	obj, err := n.server(ctx)
	if err != nil {
		return err
	}
	// A server can replace a notification silently. The user must see each
	// one, so close the old one first.
	n.remove(ctx, obj, m.ID)
	body := m.Body
	if n.markup {
		body = escapeMarkup.Replace(body)
	}
	hints := map[string]dbus.Variant{"urgency": dbus.MakeVariant(byte(1))}
	var id uint32
	err = obj.CallWithContext(ctx, serverName+".Notify", 0,
		appName, uint32(0), "", m.Title, body, []string{}, hints, int32(-1)).Store(&id)
	if err != nil {
		return fmt.Errorf("the notification server refused the notification: %w", err)
	}
	n.shown[m.ID] = id
	n.order = append(n.order, m.ID)
	if len(n.order) > maxShown {
		delete(n.shown, n.order[0])
		n.order = n.order[1:]
	}
	return nil
}

func (n *dbusNotifier) Remove(ctx context.Context, id string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.shown[id]; !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	obj, err := n.server(ctx)
	if err != nil {
		return err
	}
	n.remove(ctx, obj, id)
	return nil
}

// remove closes the notification with the ID. The user can have closed it
// before, so an error is normal. n.mu must be held.
func (n *dbusNotifier) remove(ctx context.Context, obj dbus.BusObject, id string) {
	num, ok := n.shown[id]
	if !ok {
		return
	}
	delete(n.shown, id)
	n.order = slices.DeleteFunc(n.order, func(s string) bool { return s == id })
	_ = obj.CallWithContext(ctx, serverName+".CloseNotification", 0, num).Err
}

func (n *dbusNotifier) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	n.mu.Lock()
	defer n.mu.Unlock()
	conn, err := n.connect(ctx)
	if err != nil {
		return err
	}
	if nameOwner(ctx, conn) != "" {
		return nil
	}
	// The bus can start a server at the first notification.
	var names []string
	if err := conn.BusObject().CallWithContext(ctx, busName+".ListActivatableNames", 0).Store(&names); err != nil {
		return fmt.Errorf("the D-Bus session bus did not answer: %w", err)
	}
	if !slices.Contains(names, serverName) {
		return errNoServer
	}
	return nil
}

func (n *dbusNotifier) Close() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.closed = true
	n.forget()
	return nil
}
