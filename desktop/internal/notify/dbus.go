package notify

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// Names of the notification server on the session bus (Desktop
// Notifications Specification 1.2).
const (
	// ServerName is the bus name and the interface of the server.
	ServerName = "org.freedesktop.Notifications"
	// ServerPath is the object path of the server.
	ServerPath dbus.ObjectPath = "/org/freedesktop/Notifications"
)

// callTimeout is the longest time that one call to the server waits.
const callTimeout = 5 * time.Second

// maxTracked is the most notifications that DBus remembers. A server
// that never reports a close cannot make the maps grow without a limit.
const maxTracked = 256

// DBus is the Notifier of Linux. It talks to the notification server of
// the desktop on the session bus. It accepts the signals ActionInvoked and
// NotificationClosed only from the current owner of ServerName, so that
// another program on the bus cannot answer an approval.
type DBus struct {
	conn    *dbus.Conn
	appName string
	actions bool
	markup  bool

	mu       sync.Mutex
	ids      map[string]uint32 // app ID to server ID
	byServer map[uint32]string // server ID to app ID
	order    []string          // app IDs, oldest first
	onAction func(id, action string)
	owner    string

	sigs   chan *dbus.Signal
	done   chan struct{}
	closed bool
}

// ConnectDBus connects to the session bus with a new private connection,
// and returns a DBus with the application name appName. It fails when the
// session bus or the notification server is not there.
func ConnectDBus(appName string) (*DBus, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("cannot connect to the session bus: %w", err)
	}
	d, err := NewDBus(conn, appName)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return d, nil
}

// NewDBus returns a DBus that uses conn. The DBus owns conn: Close closes
// it. NewDBus reads the capabilities of the server, so it fails when no
// server owns ServerName.
func NewDBus(conn *dbus.Conn, appName string) (*DBus, error) {
	d := &DBus{
		conn:     conn,
		appName:  Text(appName, MaxName, false),
		ids:      map[string]uint32{},
		byServer: map[uint32]string{},
		sigs:     make(chan *dbus.Signal, 32),
		done:     make(chan struct{}),
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	var caps []string
	if err := conn.Object(ServerName, ServerPath).CallWithContext(ctx, ServerName+".GetCapabilities", 0).Store(&caps); err != nil {
		return nil, fmt.Errorf("the desktop has no notification server: %w", err)
	}
	d.actions = slices.Contains(caps, "actions")
	d.markup = slices.Contains(caps, "body-markup")
	d.owner = d.serverOwner(ctx)
	for _, member := range []string{"ActionInvoked", "NotificationClosed"} {
		if err := conn.AddMatchSignalContext(ctx,
			dbus.WithMatchSender(ServerName),
			dbus.WithMatchObjectPath(ServerPath),
			dbus.WithMatchInterface(ServerName),
			dbus.WithMatchMember(member),
		); err != nil {
			return nil, fmt.Errorf("cannot watch the notification server: %w", err)
		}
	}
	conn.Signal(d.sigs)
	go d.loop()
	return d, nil
}

// Actions tells that the server shows actions.
func (d *DBus) Actions() bool { return d.actions }

// Markup tells that the server reads the body as markup.
func (d *DBus) Markup() bool { return d.markup }

// OnAction sets the function that gets the actions of the user.
func (d *DBus) OnAction(fn func(id, action string)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.onAction = fn
}

// Send shows n, or replaces the notification with the same ID.
func (d *DBus) Send(n Notification) error {
	if !checkID(n.ID) {
		return errors.New("the notification ID is not valid")
	}
	title := Text(n.Title, MaxTitle, false)
	if title == "" {
		return errors.New("the notification has no title")
	}
	body := capBody(n.Body, MaxBody)
	var actions []string
	if d.actions {
		// The default action is a click on the body. Its label is not
		// shown by most servers.
		actions = append(actions, ActionDefault, "Open")
		for _, a := range cleanActions(n.Actions) {
			if a.ID == ActionDefault {
				continue
			}
			actions = append(actions, a.ID, a.Label)
		}
	}
	urgency := byte(1)
	timeout := int32(-1)
	if n.Urgent {
		urgency = 2
		timeout = 0
	}
	hints := map[string]dbus.Variant{
		"urgency":  dbus.MakeVariant(urgency),
		"category": dbus.MakeVariant("network"),
	}
	d.mu.Lock()
	replaces := d.ids[n.ID]
	d.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	var serverID uint32
	err := d.conn.Object(ServerName, ServerPath).CallWithContext(ctx, ServerName+".Notify", 0,
		d.appName, replaces, "", title, body, actions, hints, timeout).Store(&serverID)
	if err != nil {
		return fmt.Errorf("the notification server refused the notification: %w", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if old, ok := d.ids[n.ID]; ok {
		delete(d.byServer, old)
		d.order = slices.DeleteFunc(d.order, func(s string) bool { return s == n.ID })
	}
	d.ids[n.ID] = serverID
	d.byServer[serverID] = n.ID
	d.order = append(d.order, n.ID)
	for len(d.order) > maxTracked {
		oldest := d.order[0]
		d.order = d.order[1:]
		delete(d.byServer, d.ids[oldest])
		delete(d.ids, oldest)
	}
	return nil
}

// Remove closes the notification with the ID, if it shows.
func (d *DBus) Remove(id string) error {
	d.mu.Lock()
	serverID, ok := d.ids[id]
	if ok {
		d.forgetLocked(id, serverID)
	}
	d.mu.Unlock()
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	if err := d.conn.Object(ServerName, ServerPath).CallWithContext(ctx, ServerName+".CloseNotification", 0, serverID).Err; err != nil {
		return fmt.Errorf("the notification server did not close the notification: %w", err)
	}
	return nil
}

// Close stops the DBus and closes its connection.
func (d *DBus) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	d.mu.Unlock()
	d.conn.RemoveSignal(d.sigs)
	close(d.done)
	return d.conn.Close()
}

func (d *DBus) forgetLocked(id string, serverID uint32) {
	delete(d.ids, id)
	delete(d.byServer, serverID)
	d.order = slices.DeleteFunc(d.order, func(s string) bool { return s == id })
}

// serverOwner returns the unique bus name of the owner of ServerName, or
// "".
func (d *DBus) serverOwner(ctx context.Context) string {
	var owner string
	if err := d.conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetNameOwner", 0, ServerName).Store(&owner); err != nil {
		return ""
	}
	return owner
}

// fromServer tells if a signal comes from the owner of ServerName. When
// the sender is not the known owner, it asks the bus again, because the
// server can restart with a new unique name.
func (d *DBus) fromServer(sig *dbus.Signal) bool {
	if sig.Path != ServerPath || sig.Sender == "" {
		return false
	}
	d.mu.Lock()
	owner := d.owner
	d.mu.Unlock()
	if sig.Sender == owner {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	owner = d.serverOwner(ctx)
	d.mu.Lock()
	d.owner = owner
	d.mu.Unlock()
	return owner != "" && sig.Sender == owner
}

// loop reads the signals of the server until Close.
func (d *DBus) loop() {
	for {
		select {
		case <-d.done:
			return
		case sig, ok := <-d.sigs:
			if !ok {
				return
			}
			d.handle(sig)
		}
	}
}

func (d *DBus) handle(sig *dbus.Signal) {
	if sig == nil || len(sig.Body) < 2 {
		return
	}
	switch sig.Name {
	case ServerName + ".ActionInvoked", ServerName + ".NotificationClosed":
	default:
		return
	}
	serverID, ok := sig.Body[0].(uint32)
	if !ok || !d.fromServer(sig) {
		return
	}
	d.mu.Lock()
	id, known := d.byServer[serverID]
	fn := d.onAction
	if known && sig.Name == ServerName+".NotificationClosed" {
		d.forgetLocked(id, serverID)
	}
	d.mu.Unlock()
	if !known || sig.Name != ServerName+".ActionInvoked" {
		return
	}
	action, ok := sig.Body[1].(string)
	if !ok || !checkID(action) || fn == nil {
		return
	}
	fn(id, action)
}
