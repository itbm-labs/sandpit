package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/neterr"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// freeHostPort returns a TCP port of 127.0.0.1 that is free now.
func freeHostPort(t *testing.T) uint16 {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

// publishFree publishes guestPort on a free port of 127.0.0.1. Other
// programs can take a free port, so it tries again on a conflict.
func (te *testEnv) publishFree(key string, guestPort uint16) PortStatus {
	te.t.Helper()
	var err error
	for range 10 {
		var st PortStatus
		st, err = te.m.PublishPort(context.Background(), key, portfwd.Mapping{HostPort: freeHostPort(te.t), GuestPort: guestPort})
		if err == nil {
			return st
		}
		var xerr *Error
		if !errors.As(err, &xerr) || xerr.Code != CodeConflict {
			break
		}
	}
	te.t.Fatalf("publish a free port: %v", err)
	return PortStatus{}
}

// portOf returns the status of the port on addr of a sandbox.
func (te *testEnv) portOf(key string, addr netip.AddrPort) PortStatus {
	te.t.Helper()
	ports, err := te.m.Ports(context.Background(), key)
	if err != nil {
		te.t.Fatal(err)
	}
	for _, p := range ports {
		if p.HostAddr() == addr {
			return p
		}
	}
	te.t.Fatalf("sandbox %s has no port %s: %+v", key, addr, ports)
	return PortStatus{}
}

// dialHost connects to a host address.
func dialHost(t *testing.T, addr netip.AddrPort) *net.TCPConn {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr.String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	return c.(*net.TCPConn)
}

// echoThrough sends data through the port on addr and checks that the
// fake guest sends it back.
func echoThrough(t *testing.T, addr netip.AddrPort, data []byte) {
	t.Helper()
	c := dialHost(t, addr)
	if _, err := c.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(c)
	if err != nil {
		t.Fatalf("read the echo: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("echo %q, want %q", got, data)
	}
}

// wantRefused checks that nothing listens on addr.
func wantRefused(t *testing.T, addr netip.AddrPort) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr.String(), 5*time.Second)
	if err == nil {
		c.Close()
		t.Fatalf("dial %s: a listener accepted the connection", addr)
	}
	if !neterr.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("dial %s: %v, want connection refused", addr, err)
	}
}

// wantReset reads c until an error, and checks that the error is a TCP
// reset.
func wantReset(t *testing.T, c net.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	buf := make([]byte, 4096)
	for {
		_, err := c.Read(buf)
		if err == nil {
			continue
		}
		if !neterr.Is(err, syscall.ECONNRESET) {
			t.Fatalf("read: %v, want a connection reset", err)
		}
		return
	}
}

// wantResetDial connects to addr and checks that the daemon resets the
// connection. The reset can come before connect returns, because the
// Forwarder can accept and reset a connection before the client reads the
// result of the handshake.
func wantResetDial(t *testing.T, addr netip.AddrPort) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr.String(), 5*time.Second)
	if neterr.Is(err, syscall.ECONNRESET) {
		return
	}
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer c.Close()
	wantReset(t, c)
}

// portEvents collects the port.state events of a bus.
type portEvents struct {
	mu   sync.Mutex
	evs  []portEvent
	stop func()
	done chan struct{}
}

func collectPortEvents(t *testing.T, bus *events.Bus) *portEvents {
	t.Helper()
	ch, stop := bus.Subscribe(events.Filter{Types: []string{events.TypePortState}})
	pe := &portEvents{stop: stop, done: make(chan struct{})}
	go func() {
		defer close(pe.done)
		for ev := range ch {
			d, ok := ev.Data.(portEvent)
			if !ok || ev.Sandbox != d.Sandbox {
				t.Errorf("a port.state event has the data %#v (sandbox %q)", ev.Data, ev.Sandbox)
				continue
			}
			pe.mu.Lock()
			pe.evs = append(pe.evs, d)
			pe.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		stop()
		<-pe.done
	})
	return pe
}

// states returns the states of the events for host port.
func (pe *portEvents) states(port uint16) []string {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	var out []string
	for _, ev := range pe.evs {
		if ev.HostPort == port {
			out = append(out, ev.State)
		}
	}
	return out
}

// last returns the last event for host port.
func (pe *portEvents) last(port uint16) (portEvent, bool) {
	pe.mu.Lock()
	defer pe.mu.Unlock()
	for i := len(pe.evs) - 1; i >= 0; i-- {
		if pe.evs[i].HostPort == port {
			return pe.evs[i], true
		}
	}
	return portEvent{}, false
}

// waitState waits until the last event for host port has state.
func (pe *portEvents) waitState(t *testing.T, port uint16, state string) portEvent {
	t.Helper()
	var ev portEvent
	eventually(t, "a "+state+" event for port", func() bool {
		var ok bool
		ev, ok = pe.last(port)
		return ok && ev.State == state
	})
	return ev
}

func TestPortPublishRunning(t *testing.T) {
	te := newTestEnv(t)
	pe := collectPortEvents(t, te.bus)
	ctx := context.Background()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "web"), Start: true})

	st := te.publishFree(sb.Name, 3000)
	addr := st.HostAddr()
	if st.State != portfwd.StateListening || st.Sandbox != sb.Name || st.GuestPort != 3000 ||
		st.HostIP != portfwd.DefaultHostIP() || st.Protocol != portfwd.ProtocolTCP || st.CreatedAt.IsZero() {
		t.Fatalf("publish: %+v", st)
	}
	echoThrough(t, addr, []byte("hello through the port"))
	pe.waitState(t, addr.Port(), string(portfwd.StateListening))

	// The forward session is separate from the main session.
	reqs := te.drv.guest(sb.ID).ops(guestproto.OpPortForward)
	if len(reqs) != 1 || reqs[0].GuestPort != 3000 {
		t.Fatalf("forward requests: %+v", reqs)
	}

	// Get and List show the live state, and the state file has the port.
	got := te.get(sb.Name)
	if len(got.Ports) != 1 || len(got.PortStatus) != 1 || got.PortStatus[0].State != portfwd.StateListening {
		t.Fatalf("get: ports %+v, status %+v", got.Ports, got.PortStatus)
	}
	if l := te.m.List(ctx, ListFilter{}); len(l) != 1 || len(l[0].PortStatus) != 1 {
		t.Fatalf("list: %+v", l)
	}
	saved, _, err := readState(te.paths.SandboxDataDir(sb.ID), sb.ID)
	if err != nil || len(saved.Ports) != 1 || !saved.Ports[0].SameAs(st.Mapping) || !saved.Ports[0].CreatedAt.Equal(st.CreatedAt) {
		t.Fatalf("state file: %+v, %v", saved, err)
	}

	// An open connection counts.
	c := dialHost(t, addr)
	if _, err := c.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 1)
	if _, err := io.ReadFull(c, b); err != nil {
		t.Fatal(err)
	}
	// The forwarder removes the connection of echoThrough a short time
	// after the echo ends, so the count can be 2 for a short time.
	eventually(t, "one open connection", func() bool { return te.portOf(sb.Name, addr).Connections == 1 })

	// The same publish again is not an error, and changes nothing.
	n := len(pe.states(addr.Port()))
	again, err := te.m.PublishPort(ctx, sb.ID, portfwd.Mapping{HostIP: netip.MustParseAddr("::ffff:127.0.0.1"), HostPort: addr.Port(), GuestPort: 3000, Protocol: "TCP"})
	if err != nil || !again.SameAs(st.Mapping) || !again.CreatedAt.Equal(st.CreatedAt) || again.State != portfwd.StateListening {
		t.Fatalf("publish again: %+v, %v", again, err)
	}
	if got := len(pe.states(addr.Port())); got != n {
		t.Fatalf("the same publish sent an event: %v", pe.states(addr.Port()))
	}

	// The host address forwards to one guest port only.
	_, err = te.m.PublishPort(ctx, sb.Name, portfwd.Mapping{HostPort: addr.Port(), GuestPort: 3001})
	if xerr := wantCode(t, err, CodeConflict); !strings.Contains(xerr.Hint, "sandpit port rm "+sb.Name+" ") {
		t.Fatalf("conflict hint: %+v", xerr)
	}

	// Remove closes the listener and the open connection.
	n2, err := te.m.UnpublishPort(ctx, sb.Name, nil, addr.Port())
	if err != nil || n2 != 1 {
		t.Fatalf("unpublish: %d, %v", n2, err)
	}
	wantReset(t, c)
	wantRefused(t, addr)
	pe.waitState(t, addr.Port(), portRemoved)
	if got := te.get(sb.Name); len(got.Ports) != 0 || got.PortStatus != nil {
		t.Fatalf("after unpublish: %+v %+v", got.Ports, got.PortStatus)
	}
	_, err = te.m.UnpublishPort(ctx, sb.Name, nil, addr.Port())
	wantCode(t, err, CodeNotFound)
	// The address is free again for another sandbox.
	other := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "other")})
	if _, err := te.m.PublishPort(ctx, other.Name, portfwd.Mapping{HostPort: addr.Port(), GuestPort: 80}); err != nil {
		t.Fatal(err)
	}
}

func TestPortPublishStopped(t *testing.T) {
	te := newTestEnv(t)
	pe := collectPortEvents(t, te.bus)
	ctx := context.Background()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app")})

	st := te.publishFree(sb.Name, 8000)
	addr := st.HostAddr()
	if st.State != portfwd.StateStopped || st.Connections != 0 {
		t.Fatalf("publish while stopped: %+v", st)
	}
	wantRefused(t, addr)
	pe.waitState(t, addr.Port(), string(portfwd.StateStopped))
	// Nothing dials the guest while the sandbox is stopped.
	if n := te.drv.guestDials.Load(); n != 0 {
		t.Fatalf("%d guest dials", n)
	}

	// The start opens the port, and the answer shows it.
	o := te.mustOp(te.m.Start(ctx, sb.Name))
	if len(o.Sandbox.PortStatus) != 1 || o.Sandbox.PortStatus[0].State != portfwd.StateListening {
		t.Fatalf("start answer: %+v", o.Sandbox.PortStatus)
	}
	echoThrough(t, addr, []byte("after start"))

	// Stop closes the port; the record stays.
	c := dialHost(t, addr)
	o = te.mustOp(te.m.Stop(ctx, sb.Name, 0))
	if len(o.Sandbox.PortStatus) != 1 || o.Sandbox.PortStatus[0].State != portfwd.StateStopped {
		t.Fatalf("stop answer: %+v", o.Sandbox.PortStatus)
	}
	wantReset(t, c)
	wantRefused(t, addr)
	if p := te.portOf(sb.Name, addr); p.State != portfwd.StateStopped {
		t.Fatalf("after stop: %+v", p)
	}

	// Start again.
	te.mustOp(te.m.Start(ctx, sb.Name))
	echoThrough(t, addr, []byte("after the second start"))
	want := []string{"stopped", "listening", "stopped", "listening"}
	eventually(t, "the events", func() bool { return slices.Equal(pe.states(addr.Port()), want) })

	// Remove releases the address and sends a removed event.
	te.mustOp(te.m.Remove(ctx, sb.Name, true))
	wantRefused(t, addr)
	pe.waitState(t, addr.Port(), portRemoved)
	if _, ok := te.m.PortRegistry().Lookup(addr.Addr(), addr.Port()); ok {
		t.Fatal("the registry keeps the address of a removed sandbox")
	}
}

// TestPortPublishDuringStart checks a publish that reads no runtime, and
// stores the port after the start made the runtime. The start must then
// open the port. The test holds portsMu of the entry in place of the
// publish.
func TestPortPublishDuringStart(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "race")})
	e, xerr := te.mi.lookup(sb.Name)
	if xerr != nil {
		t.Fatal(xerr)
	}

	// The publish holds portsMu and found no runtime.
	e.portsMu.Lock()
	locked := true
	defer func() {
		if locked {
			e.portsMu.Unlock()
		}
	}()
	te.mustOp(te.m.Start(ctx, sb.Name))

	// The publish stores the port with no runtime.
	port := freeHostPort(t)
	rec, _, err := te.mi.portReg.Reserve(portfwd.Owner{ID: sb.ID, Name: sb.Name}, portfwd.Mapping{HostPort: port, GuestPort: 3000})
	if err != nil {
		t.Fatal(err)
	}
	te.mi.mu.Lock()
	e.sb.Ports = append(e.sb.Ports, rec)
	te.mi.mu.Unlock()
	locked = false
	e.portsMu.Unlock()

	eventually(t, "the start opens the port", func() bool {
		return te.portOf(sb.Name, rec.HostAddr()).State == portfwd.StateListening
	})
	echoThrough(t, rec.HostAddr(), []byte("published during the start"))
}

func TestPortRestart(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	running := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "run"), Start: true})
	stopped := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "stop")})
	a := te.publishFree(running.Name, 3000).HostAddr()
	b := te.publishFree(stopped.Name, 4000).HostAddr()
	echoThrough(t, a, []byte("before the restart"))

	// Close stops the listeners, and does not stop the sandboxes.
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, a)

	pe := collectPortEvents(t, te.bus)
	te.open(te.options())
	if p := te.portOf(running.Name, a); p.State != portfwd.StateListening {
		t.Fatalf("after the restart: %+v", p)
	}
	echoThrough(t, a, []byte("after the restart"))
	if p := te.portOf(stopped.Name, b); p.State != portfwd.StateStopped {
		t.Fatalf("stopped sandbox after the restart: %+v", p)
	}
	// The new manager knows the addresses of both sandboxes.
	for _, tc := range []struct {
		key  string
		addr netip.AddrPort
	}{{stopped.Name, a}, {running.Name, b}} {
		_, err := te.m.PublishPort(ctx, tc.key, portfwd.Mapping{HostPort: tc.addr.Port(), GuestPort: 9})
		wantCode(t, err, CodeConflict)
	}
	if name, ok := te.m.PortRegistry().Lookup(netip.MustParseAddr("127.0.0.1"), b.Port()); !ok || name != stopped.Name {
		t.Fatalf("registry lookup: %q %v", name, ok)
	}
	pe.waitState(t, a.Port(), string(portfwd.StateListening))
}

func TestPortRegistryOption(t *testing.T) {
	reg := portfwd.NewRegistry()
	te := newTestEnv(t, func(_ *testEnv, o *Options) { o.PortRegistry = reg })
	if te.m.PortRegistry() != reg {
		t.Fatal("the manager does not use the registry of the options")
	}
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "reg")})
	st := te.publishFree(sb.Name, 22)
	if name, ok := reg.Lookup(st.HostIP, st.HostPort); !ok || name != sb.Name {
		t.Fatalf("lookup: %q %v", name, ok)
	}
}

func TestPortConflicts(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	one := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "one"), Start: true})
	two := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "two"), Start: true})
	a := te.publishFree(one.Name, 3000).HostAddr()

	// The same address, and an address that overlaps it.
	for _, ip := range []string{"127.0.0.1", "0.0.0.0", "::"} {
		_, err := te.m.PublishPort(ctx, two.Name, portfwd.Mapping{HostIP: netip.MustParseAddr(ip), HostPort: a.Port(), GuestPort: 3000})
		xerr := wantCode(t, err, CodeConflict)
		if !strings.Contains(xerr.Message, one.Name) || !strings.Contains(xerr.Hint, "sandpit port rm "+one.Name+" ") {
			t.Fatalf("%s: %+v", ip, xerr)
		}
	}
	if got := te.get(two.Name); len(got.Ports) != 0 {
		t.Fatalf("the conflict stored a port: %+v", got.Ports)
	}

	// Another program uses the address: a running sandbox stores nothing.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	busy := netip.MustParseAddrPort(ln.Addr().String())
	_, err = te.m.PublishPort(ctx, two.Name, portfwd.Mapping{HostPort: busy.Port(), GuestPort: 80})
	if xerr := wantCode(t, err, CodeConflict); xerr.Hint == "" {
		t.Fatalf("no hint: %+v", xerr)
	}
	if got := te.get(two.Name); len(got.Ports) != 0 {
		t.Fatalf("a failed bind stored a port: %+v", got.Ports)
	}
	if _, ok := te.m.PortRegistry().Lookup(busy.Addr(), busy.Port()); ok {
		t.Fatal("a failed bind kept the address in the registry")
	}
	if ports, _ := te.m.Ports(ctx, two.Name); len(ports) != 0 {
		t.Fatalf("ports: %+v", ports)
	}

	// The sandbox has a limit of ports.
	three := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "three")})
	for i := range portfwd.MaxMappings {
		if _, err := te.m.PublishPort(ctx, three.Name, portfwd.Mapping{HostIP: netip.MustParseAddr("127.0.0.3"), HostPort: uint16(20000 + i), GuestPort: 80}); err != nil {
			t.Fatal(err)
		}
	}
	_, err = te.m.PublishPort(ctx, three.Name, portfwd.Mapping{HostIP: netip.MustParseAddr("127.0.0.3"), HostPort: 21000, GuestPort: 80})
	wantCode(t, err, CodeConflict)

	// Input errors.
	for _, p := range []portfwd.Mapping{
		{HostPort: 0, GuestPort: 0},
		{HostPort: 8080, GuestPort: 0},
		{HostPort: 8080, GuestPort: 80, Protocol: "udp"},
		{HostIP: netip.MustParseAddr("fe80::1%eth0"), HostPort: 8080, GuestPort: 80},
		{HostIP: netip.MustParseAddr("224.0.0.1"), HostPort: 8080, GuestPort: 80},
	} {
		_, err := te.m.PublishPort(ctx, two.Name, p)
		wantCode(t, err, CodeInvalid)
	}
	_, err = te.m.PublishPort(ctx, "nosuch", portfwd.Mapping{HostPort: 8080, GuestPort: 80})
	wantCode(t, err, CodeNotFound)
	_, err = te.m.UnpublishPort(ctx, two.Name, nil, 0)
	wantCode(t, err, CodeInvalid)
	zone := netip.MustParseAddr("fe80::1%eth0")
	_, err = te.m.UnpublishPort(ctx, two.Name, &zone, 8080)
	wantCode(t, err, CodeInvalid)
	_, err = te.m.Ports(ctx, "nosuch")
	wantCode(t, err, CodeNotFound)

	// Remove releases the addresses for the other sandbox.
	te.mustOp(te.m.Remove(ctx, one.Name, true))
	st, err := te.m.PublishPort(ctx, two.Name, portfwd.Mapping{HostPort: a.Port(), GuestPort: 3000})
	if err != nil || st.State != portfwd.StateListening {
		t.Fatalf("publish after remove: %+v, %v", st, err)
	}
	echoThrough(t, a, []byte("two"))
}

func TestPortBindFailureAtStart(t *testing.T) {
	te := newTestEnv(t)
	pe := collectPortEvents(t, te.bus)
	ctx := context.Background()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "busy")})
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	busy := netip.MustParseAddrPort(ln.Addr().String())
	good := te.publishFree(sb.Name, 81).HostAddr()
	st, err := te.m.PublishPort(ctx, sb.Name, portfwd.Mapping{HostPort: busy.Port(), GuestPort: 80})
	if err != nil || st.State != portfwd.StateStopped {
		t.Fatalf("publish while stopped: %+v, %v", st, err)
	}

	// The start succeeds; the port is failed with the cause.
	o := te.mustOp(te.m.Start(ctx, sb.Name))
	var failed PortStatus
	for _, p := range o.Sandbox.PortStatus {
		if p.HostPort == busy.Port() {
			failed = p
		}
	}
	if failed.State != portfwd.StateFailed || !strings.Contains(failed.Error, "in use") || failed.Hint == "" {
		t.Fatalf("start answer: %+v", o.Sandbox.PortStatus)
	}
	if ev := pe.waitState(t, busy.Port(), string(portfwd.StateFailed)); !strings.Contains(ev.Error, "in use") {
		t.Fatalf("event: %+v", ev)
	}
	echoThrough(t, good, []byte("the other port works"))

	// The same publish fails again while the address is in use, and the
	// port stays.
	_, err = te.m.PublishPort(ctx, sb.Name, portfwd.Mapping{HostPort: busy.Port(), GuestPort: 80})
	wantCode(t, err, CodeConflict)
	if p := te.portOf(sb.Name, busy); p.State != portfwd.StateFailed {
		t.Fatalf("after the retry: %+v", p)
	}

	// The same publish opens the port when the address is free.
	ln.Close()
	st, err = te.m.PublishPort(ctx, sb.Name, portfwd.Mapping{HostPort: busy.Port(), GuestPort: 80})
	if err != nil || st.State != portfwd.StateListening {
		t.Fatalf("retry: %+v, %v", st, err)
	}
	pe.waitState(t, busy.Port(), string(portfwd.StateListening))
	echoThrough(t, busy, []byte("now it works"))
}

func TestPortForbidden(t *testing.T) {
	te := newTestEnv(t)
	te.mi.portListen = func(context.Context, string, string) (net.Listener, error) {
		return nil, &net.OpError{Op: "listen", Net: "tcp4", Err: os.NewSyscallError("bind", syscall.EACCES)}
	}
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "low"), Start: true})
	_, err := te.m.PublishPort(context.Background(), sb.Name, portfwd.Mapping{HostPort: 80, GuestPort: 80})
	// Windows has no privileged ports.
	hint := "1024"
	if hostOS == "windows" {
		hint = "security policy of the host"
	}
	if xerr := wantCode(t, err, CodeForbidden); !strings.Contains(xerr.Hint, hint) {
		t.Fatalf("hint: %+v", xerr)
	}
	if got := te.get(sb.Name); len(got.Ports) != 0 {
		t.Fatalf("stored: %+v", got.Ports)
	}
}

func TestPortUnpublishAddress(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "two-ips")})
	port := freeHostPort(t)
	for _, ip := range []string{"127.0.0.1", "127.0.0.2"} {
		if _, err := te.m.PublishPort(ctx, sb.Name, portfwd.Mapping{HostIP: netip.MustParseAddr(ip), HostPort: port, GuestPort: 80}); err != nil {
			t.Fatal(err)
		}
	}
	other := netip.MustParseAddr("127.0.0.9")
	_, err := te.m.UnpublishPort(ctx, sb.Name, &other, port)
	if xerr := wantCode(t, err, CodeNotFound); !strings.Contains(xerr.Hint, "sandpit port ls "+sb.Name) {
		t.Fatalf("hint: %+v", xerr)
	}
	mapped := netip.MustParseAddr("::ffff:127.0.0.2")
	if n, err := te.m.UnpublishPort(ctx, sb.Name, &mapped, port); err != nil || n != 1 {
		t.Fatalf("unpublish one: %d, %v", n, err)
	}
	ports, _ := te.m.Ports(ctx, sb.Name)
	if len(ports) != 1 || ports[0].HostIP != portfwd.DefaultHostIP() {
		t.Fatalf("ports: %+v", ports)
	}
	if _, err := te.m.PublishPort(ctx, sb.Name, portfwd.Mapping{HostIP: netip.MustParseAddr("127.0.0.2"), HostPort: port, GuestPort: 80}); err != nil {
		t.Fatal(err)
	}
	if n, err := te.m.UnpublishPort(ctx, sb.Name, nil, port); err != nil || n != 2 {
		t.Fatalf("unpublish all: %d, %v", n, err)
	}
	if ports, _ := te.m.Ports(ctx, sb.Name); ports == nil || len(ports) != 0 {
		t.Fatalf("ports: %#v", ports)
	}
}

func TestPortStates(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "states")})
	e, _ := te.mi.lookup(sb.Name)
	te.mi.mu.Lock()
	e.sb.State = StateRemoving
	te.mi.mu.Unlock()
	_, err := te.m.PublishPort(ctx, sb.Name, portfwd.Mapping{HostPort: 8080, GuestPort: 80})
	wantCode(t, err, CodeConflict)
	te.mi.mu.Lock()
	e.sb.State = StateError
	te.mi.mu.Unlock()
	if st, err := te.m.PublishPort(ctx, sb.Name, portfwd.Mapping{HostPort: 8080, GuestPort: 80}); err != nil || st.State != portfwd.StateStopped {
		t.Fatalf("publish in the error state: %+v, %v", st, err)
	}
}

// A publish while the sandbox is created works. The port is in the new
// sandbox, and the rollback of a create that fails releases the address.
func TestPortPublishDuringCreate(t *testing.T) {
	te := newTestEnv(t)
	hold := make(chan struct{})
	te.mi.opHook = func(kind, _, _ string) {
		if kind == OpCreate {
			select {
			case <-hold:
			case <-time.After(10 * time.Second):
			}
		}
	}
	for _, fail := range []bool{false, true} {
		name := "good"
		req := CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "during-"+name), Name: name}
		if fail {
			name = "bad"
			req = CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "during-"+name), Name: name,
				Template: "oci-layout:" + filepath.Join(t.TempDir(), "missing") + ":x"}
		}
		op, err := te.m.Create(bg, req)
		if err != nil {
			t.Fatal(err)
		}
		if sb := te.get(name); sb.State != StateCreating {
			t.Fatalf("%s: state %s", name, sb.State)
		}
		st := te.publishFree(name, 3000)
		if st.State != portfwd.StateStopped {
			t.Errorf("%s: publish during the create: %+v", name, st)
		}
		hold <- struct{}{}
		o := te.wait(op)
		_, reserved := te.mi.portReg.Lookup(st.HostIP, st.HostPort)
		if fail {
			if o.State != OpFailed {
				t.Fatalf("%s: create %+v", name, o)
			}
			if reserved {
				t.Errorf("%s: the address of a create that failed stays in the registry", name)
			}
			continue
		}
		if o.State != OpSucceeded || !reserved {
			t.Fatalf("%s: create %+v, reserved %v", name, o.Err, reserved)
		}
		if sb := te.get(name); len(sb.Ports) != 1 || !sb.Ports[0].SameAs(st.Mapping) {
			t.Errorf("%s: ports %+v", name, sb.Ports)
		}
	}
}

func TestPortOldGuest(t *testing.T) {
	te := newTestEnv(t)
	pe := collectPortEvents(t, te.bus)
	ctx := context.Background()

	// A port of a stopped sandbox, then a start with an old guest agent.
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "old")})
	te.drv.guest(sb.ID).setForward(nil, nil)
	a := te.publishFree(sb.Name, 3000).HostAddr()
	o := te.mustOp(te.m.Start(ctx, sb.Name))
	if ps := o.Sandbox.PortStatus; len(ps) != 1 || ps[0].State != portfwd.StateFailed || ps[0].Hint != oldGuestHint ||
		!strings.Contains(ps[0].Error, "does not support port forwarding") {
		t.Fatalf("start answer: %+v", ps)
	}
	wantRefused(t, a)
	if ev := pe.waitState(t, a.Port(), string(portfwd.StateFailed)); !strings.Contains(ev.Error, "does not support") {
		t.Fatalf("event: %+v", ev)
	}

	// A publish while it runs keeps the port, in the failed state.
	st := te.publishFree(sb.Name, 3001)
	if st.State != portfwd.StateFailed || st.Hint != oldGuestHint {
		t.Fatalf("publish: %+v", st)
	}
	wantRefused(t, st.HostAddr())
	if got := te.get(sb.Name); len(got.Ports) != 2 {
		t.Fatalf("ports: %+v", got.Ports)
	}
	if n := len(te.drv.guest(sb.ID).ops(guestproto.OpPortForward)); n != 0 {
		t.Fatalf("%d forward calls to an old guest agent", n)
	}

	// A restart with a new guest agent opens the ports.
	te.mustOp(te.m.Stop(ctx, sb.Name, 0))
	te.drv.guest(sb.ID).setForward([]string{guestproto.FeaturePortForward}, nil)
	te.mustOp(te.m.Start(ctx, sb.Name))
	echoThrough(t, a, []byte("new guest"))
	echoThrough(t, st.HostAddr(), []byte("new guest"))
}

func TestPortGuestRefusesOperation(t *testing.T) {
	te := newTestEnv(t)
	pe := collectPortEvents(t, te.bus)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "stub"), Start: true})
	a := te.publishFree(sb.Name, 3000).HostAddr()
	// The hello lists the feature, but the forward call fails as in the
	// stub of an old guest agent. The daemon treats the guest agent as old
	// and closes the ports.
	g := te.drv.guest(sb.ID)
	g.mu.Lock()
	g.forwardFail = "port.forward is not supported by this guest agent"
	g.mu.Unlock()

	wantResetDial(t, a)
	ev := pe.waitState(t, a.Port(), string(portfwd.StateFailed))
	if !strings.Contains(ev.Error, "does not support port forwarding") {
		t.Fatalf("event: %+v", ev)
	}
	eventually(t, "the listener closes", func() bool {
		c, err := net.DialTimeout("tcp", a.String(), time.Second)
		if err == nil {
			c.Close()
		}
		return neterr.Is(err, syscall.ECONNREFUSED)
	})
	if p := te.portOf(sb.Name, a); p.State != portfwd.StateFailed || p.Hint != oldGuestHint {
		t.Fatalf("status: %+v", p)
	}
}

func TestPortGuestDialFailure(t *testing.T) {
	var logs lockedBuffer
	te := newTestEnv(t, func(_ *testEnv, o *Options) {
		o.Logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "refused"), Start: true})
	st := te.publishFree(sb.Name, refusedGuestPort)
	// The guest has no listener: the client gets a reset, and the port
	// stays open.
	for range 2 {
		wantResetDial(t, st.HostAddr())
	}
	if p := te.portOf(sb.Name, st.HostAddr()); p.State != portfwd.StateListening {
		t.Fatalf("after a refused guest port: %+v", p)
	}
	eventually(t, "two connection log lines", func() bool {
		return bytes.Count(logs.Bytes(), []byte(`"msg":"port connection"`)) >= 2
	})
	for line := range bytes.SplitSeq(logs.Bytes(), []byte("\n")) {
		if !bytes.Contains(line, []byte(`"msg":"port connection"`)) {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatal(err)
		}
		if rec["sandbox"] != sb.Name || rec["level"] != "DEBUG" || !strings.Contains(rec["end"].(string), "connection refused") {
			t.Fatalf("log line: %s", line)
		}
		if bytes.Contains(line, []byte("\\u001b")) {
			t.Fatalf("the log line has a control character of the guest: %s", line)
		}
	}
}

// TestPortNoDataInLogsOrEvents sends a secret value through a port, and
// checks that no log line and no event has it.
func TestPortNoDataInLogsOrEvents(t *testing.T) {
	var logs lockedBuffer
	te := newTestEnv(t, func(_ *testEnv, o *Options) {
		o.Logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	ch, stop := te.bus.Subscribe(events.Filter{})
	var evs [][]byte
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ev := range ch {
			b, _ := json.Marshal(ev)
			evs = append(evs, b)
		}
	}()
	ctx := context.Background()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "secret"), Start: true})
	st := te.publishFree(sb.Name, 3000)
	const secret = "Authorization: Bearer sk-port-secret-4715"
	echoThrough(t, st.HostAddr(), []byte(secret))
	eventually(t, "the connection log line", func() bool {
		return bytes.Contains(logs.Bytes(), []byte(`"msg":"port connection"`))
	})
	te.mustOp(te.m.Remove(ctx, sb.Name, true))
	time.Sleep(50 * time.Millisecond)
	stop()
	<-done
	if !bytes.Contains(logs.Bytes(), []byte(`"bytes_to_guest":`+itoa(len(secret)))) {
		t.Fatalf("the log has no byte count: %s", logs.Bytes())
	}
	for _, b := range append(evs, logs.Bytes()) {
		if bytes.Contains(b, []byte("sk-port-secret-4715")) {
			t.Fatalf("a record has the data of a connection: %s", b)
		}
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// TestPortAbortAfterCloseWrite checks a guest stream that ends with an
// abort after the close-write frame of the guest. Read on the guest stream
// cannot show that abort, so the host connection ends at the next write of
// the client, at the end of the client, or when the port closes. No
// goroutine stays.
func TestPortAbortAfterCloseWrite(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	release := make(chan struct{})
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "abort"), Start: true})
	te.drv.guest(sb.ID).setForward([]string{guestproto.FeaturePortForward}, func(_ uint16, fc *guestproto.ForwardConn) {
		_, _ = fc.Write([]byte("bye"))
		_ = fc.CloseWrite()
		<-release
		// The deferred Close aborts the stream: the daemon did not send
		// its close-write frame.
	})
	st := te.publishFree(sb.Name, 3000)
	addr := st.HostAddr()

	read := func(c net.Conn) {
		t.Helper()
		got, err := io.ReadAll(c)
		if err != nil || string(got) != "bye" {
			t.Fatalf("read: %q, %v", got, err)
		}
	}
	conns := func() int { return te.portOf(sb.Name, addr).Connections }

	// The client writes after the abort: the daemon resets it. A write
	// can come before the daemon sees the abort, so write again.
	c1 := dialHost(t, addr)
	read(c1)
	release <- struct{}{}
	eventually(t, "the guest stream ends", func() bool { return te.drv.guest(sb.ID).forwards.Load() == 0 })
	eventually(t, "the connection ends", func() bool {
		_, _ = c1.Write([]byte("more"))
		return conns() == 0
	})

	// The client closes after the abort.
	c2 := dialHost(t, addr)
	read(c2)
	release <- struct{}{}
	eventually(t, "the guest stream ends", func() bool { return te.drv.guest(sb.ID).forwards.Load() == 0 })
	c2.Close()
	eventually(t, "the connection ends", func() bool { return conns() == 0 })

	// The client does nothing: the connection stays until the stop.
	c3 := dialHost(t, addr)
	read(c3)
	release <- struct{}{}
	eventually(t, "the guest stream ends", func() bool { return te.drv.guest(sb.ID).forwards.Load() == 0 })
	if n := conns(); n != 1 {
		t.Fatalf("%d connections", n)
	}
	te.mustOp(te.m.Stop(ctx, sb.Name, 0))
	eventually(t, "the stop resets the connection", func() bool {
		_, err := c3.Write([]byte("x"))
		return err != nil
	})
	checkPortGoroutines(t)
}

// TestDialGuestPortContext checks that DialGuestPort returns when its
// context ends, also when the guest does not answer.
func TestDialGuestPortContext(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "slow"), Start: true})
	g := te.drv.guest(sb.ID)
	hold := make(chan struct{})
	g.mu.Lock()
	g.forwardHold = hold
	g.mu.Unlock()
	te.mi.mu.Lock()
	rt := te.mi.byID[sb.ID].rt
	te.mi.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dialed := make(chan error, 1)
	go func() {
		_, err := rt.DialGuestPort(ctx, 3000)
		dialed <- err
	}()
	eventually(t, "the guest has the request", func() bool { return len(g.ops(guestproto.OpPortForward)) == 1 })
	cancel()
	select {
	case err := <-dialed:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("dial: %v", err)
		}
	case <-time.After(waittest.Limit):
		t.Fatal("the dial goes on after the end of its context")
	}
	close(hold)
	// The late stream is closed, and the guest sees the abort.
	eventually(t, "the late stream ends", func() bool { return g.forwards.Load() == 0 && len(g.ops(guestproto.OpPortForward)) == 1 })

	// A dial on a stopped runtime fails at once.
	te.mustOp(te.m.Stop(context.Background(), sb.Name, 0))
	if _, err := rt.DialGuestPort(context.Background(), 3000); err == nil {
		t.Fatal("dial after the stop")
	}
	checkPortGoroutines(t)
}

// TestPortNoLeak runs the life cycle of ports, and checks that no
// goroutine of the ports stays after Close.
func TestPortNoLeak(t *testing.T) {
	t.Run("work", func(t *testing.T) {
		te := newTestEnv(t)
		ctx := context.Background()
		sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "leak"), Start: true})
		a := te.publishFree(sb.Name, 3000).HostAddr()
		refused := te.publishFree(sb.Name, refusedGuestPort).HostAddr()
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				c, err := net.DialTimeout("tcp", a.String(), 5*time.Second)
				if err != nil {
					t.Error(err)
					return
				}
				defer c.Close()
				_, _ = c.Write([]byte("hello"))
				_ = c.(*net.TCPConn).CloseWrite()
				_, _ = io.ReadAll(c)
			})
		}
		wg.Wait()
		wantResetDial(t, refused)
		held := dialHost(t, a)
		if _, err := held.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 1)
		if _, err := io.ReadFull(held, b); err != nil {
			t.Fatal(err)
		}
		// The check finds the goroutines of an open connection.
		if !strings.Contains(portGoroutines(), "portfwd.(*Forwarder).serve") {
			t.Fatal("portGoroutines does not find the goroutines of an open connection")
		}
		te.mustOp(te.m.Stop(ctx, sb.Name, 0))
		wantReset(t, held)
		te.mustOp(te.m.Start(ctx, sb.Name))
		echoThrough(t, a, []byte("again"))
		te.reopen()
		echoThrough(t, a, []byte("after reopen"))
		te.mustOp(te.m.Remove(ctx, sb.Name, true))
		if err := te.m.Close(); err != nil {
			t.Fatal(err)
		}
	})
	checkPortGoroutines(t)
}

// checkPortGoroutines fails the test when a goroutine of the published
// ports stays for more than a few seconds.
func checkPortGoroutines(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		left := portGoroutines()
		if left == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutines of the published ports stay:\n%s", left)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// portGoroutines returns the stacks of the goroutines of the published
// ports.
func portGoroutines() string {
	buf := make([]byte, 4<<20)
	n := goruntime.Stack(buf, true)
	var out []string
	for g := range strings.SplitSeq(string(buf[:n]), "\n\n") {
		for _, s := range []string{"internal/portfwd.", "sandbox.(*runtime).DialGuestPort", "sandbox.(*runtime).forwardClient",
			"guestproto.(*ForwardConn)", "sandbox.echoForward"} {
			if strings.Contains(g, s) {
				out = append(out, g)
				break
			}
		}
	}
	return strings.Join(out, "\n\n")
}

func TestParseStatePorts(t *testing.T) {
	ag := agentState{Command: []string{"claude"}}
	mp := func(ip string, host, guest uint16, proto string) portfwd.Mapping {
		var a netip.Addr
		if ip != "" {
			a = netip.MustParseAddr(ip)
		}
		return portfwd.Mapping{HostIP: a, HostPort: host, GuestPort: guest, Protocol: proto}
	}
	s := validStateSandbox()
	s.Ports = []portfwd.Mapping{mp("127.0.0.2", 80, 8080, "TCP"), mp("::ffff:127.0.0.1", 90, 9090, ""), mp("", 70, 7070, "tcp")}
	data, err := encodeState(s, ag)
	if err != nil {
		t.Fatal(err)
	}
	sb, _, err := parseState(data, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []portfwd.Mapping{mp("127.0.0.1", 70, 7070, "tcp"), mp("127.0.0.1", 90, 9090, "tcp"), mp("127.0.0.2", 80, 8080, "tcp")}
	if !slices.Equal(sb.Ports, want) {
		t.Fatalf("ports: %+v, want %+v", sb.Ports, want)
	}

	many := make([]portfwd.Mapping, portfwd.MaxMappings+1)
	for i := range many {
		many[i] = mp("127.0.0.1", uint16(1000+i), 80, "tcp")
	}
	for name, ports := range map[string][]portfwd.Mapping{
		"host port 0":  {mp("127.0.0.1", 0, 80, "tcp")},
		"guest port 0": {mp("127.0.0.1", 80, 0, "tcp")},
		"udp":          {mp("127.0.0.1", 80, 80, "udp")},
		"zone":         {mp("fe80::1%eth0", 80, 80, "tcp")},
		"multicast":    {mp("224.0.0.1", 80, 80, "tcp")},
		"duplicate":    {mp("127.0.0.1", 80, 80, "tcp"), mp("127.0.0.1", 80, 80, "tcp")},
		"overlap":      {mp("127.0.0.1", 80, 80, "tcp"), mp("0.0.0.0", 80, 81, "tcp")},
		"overlap v6":   {mp("::", 80, 80, "tcp"), mp("127.0.0.5", 80, 81, "tcp")},
		"too many":     many,
	} {
		s := validStateSandbox()
		s.Ports = ports
		data, err := encodeState(s, ag)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := parseState(data, s.ID); err == nil {
			t.Errorf("%s: parseState accepted the ports", name)
		}
	}
	for name, raw := range map[string]string{
		"host name":  `[{"host_ip":"localhost","host_port":80,"guest_port":80}]`,
		"big port":   `[{"host_ip":"127.0.0.1","host_port":65536,"guest_port":80}]`,
		"not a list": `{"host_port":80}`,
	} {
		data := []byte(`{"version":1,"sandbox":{"id":"0123456789ab","name":"ab","state":"stopped","mode":"mountless","ports":` + raw + `}}`)
		if _, _, err := parseState(data, "0123456789ab"); err == nil {
			t.Errorf("%s: parseState accepted the ports", name)
		}
	}
}

// TestLoadDropsOverlappingPorts checks that the manager loads a sandbox
// whose port overlaps a port of another sandbox, without that port.
func TestLoadDropsOverlappingPorts(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	one := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "first")})
	two := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "second")})
	if _, err := te.m.PublishPort(ctx, one.Name, portfwd.Mapping{HostPort: 8080, GuestPort: 80}); err != nil {
		t.Fatal(err)
	}
	if _, err := te.m.PublishPort(ctx, two.Name, portfwd.Mapping{HostPort: 9090, GuestPort: 80}); err != nil {
		t.Fatal(err)
	}
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	// An edit by hand gives both sandboxes the address 127.0.0.1:8080.
	for _, id := range []string{one.ID, two.ID} {
		dir := te.paths.SandboxDataDir(id)
		sb, ag, err := readState(dir, id)
		if err != nil {
			t.Fatal(err)
		}
		sb.Ports = append(sb.Ports, portfwd.Mapping{HostIP: netip.MustParseAddr("0.0.0.0"), HostPort: 8080, GuestPort: 81, Protocol: "tcp"})
		if id == one.ID {
			sb.Ports = sb.Ports[1:]
		}
		data, err := encodeState(sb, ag)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeFileAtomic(filepath.Join(dir, stateFileName), data); err != nil {
			t.Fatal(err)
		}
	}
	te.open(te.options())
	first, second := one, two
	if second.ID < first.ID {
		first, second = second, first
	}
	if got := te.get(first.Name); len(got.Ports) == 0 {
		t.Fatalf("the first sandbox lost its port: %+v", got.Ports)
	}
	for _, p := range te.get(second.Name).Ports {
		if p.HostPort == 8080 {
			t.Fatalf("the second sandbox kept the overlapping port: %+v", p)
		}
	}
}

// TestPortOfDaemon checks that a sandbox does not get a host address of the
// daemon: not with a publish, not with a port that the daemon publishes
// itself, and not from the state file at a restart. Else a program in the
// sandbox could take the address before the daemon listens there, and get
// the API tokens of the clients.
func TestPortOfDaemon(t *testing.T) {
	var daemonPort atomic.Uint32
	reg := func() *portfwd.Registry {
		r := portfwd.NewRegistry()
		r.SetReserved(func(ip netip.Addr, port uint16) bool {
			return ip.IsLoopback() && uint32(port) == daemonPort.Load()
		})
		return r
	}
	te := newTestEnv(t, func(_ *testEnv, o *Options) { o.PortRegistry = reg() })
	te.autoPublish(config.AutoPublishOn)
	mine, other := freePair(t)
	sb, fp := te.portsBox("web")
	if _, err := te.m.PublishPort(bg, sb.Name, portfwd.Mapping{HostPort: mine, GuestPort: 80}); err != nil {
		t.Fatal(err)
	}
	if _, err := te.m.UnpublishPort(bg, sb.Name, nil, mine); err != nil {
		t.Fatal(err)
	}

	daemonPort.Store(uint32(mine))
	_, err := te.m.PublishPort(bg, sb.Name, portfwd.Mapping{HostPort: mine, GuestPort: 80})
	if xerr := wantCode(t, err, CodeConflict); !strings.Contains(xerr.Message, "the Sandpit daemon uses the host address") {
		t.Errorf("publish of the port of the daemon: %+v", xerr)
	}
	fp.set(lp(mine), lp(other))
	te.waitListening(sb.Name, ListeningPort{GuestPort: mine, Process: "node"},
		ListeningPort{GuestPort: other, Process: "node", Published: true})

	// The user sets remote.http.listen to a port that a sandbox publishes.
	// The daemon has the port after the restart.
	daemonPort.Store(0)
	fp.set()
	te.waitListening(sb.Name)
	if _, err := te.m.PublishPort(bg, sb.Name, portfwd.Mapping{HostPort: mine, GuestPort: 80}); err != nil {
		t.Fatal(err)
	}
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	daemonPort.Store(uint32(mine))
	o := te.options()
	o.PortRegistry = reg()
	te.open(o)
	if got := te.get(sb.Name); len(got.Ports) != 0 {
		t.Errorf("the sandbox kept the port of the daemon: %+v", got.Ports)
	}
}

// FuzzParseStatePorts checks that parseState accepts only published ports
// in their normal form, with no overlap.
func FuzzParseStatePorts(f *testing.F) {
	f.Add(`[{"host_ip":"127.0.0.1","host_port":8080,"guest_port":3000,"protocol":"tcp"}]`)
	f.Add(`[{"host_ip":"::ffff:127.0.0.1","host_port":1,"guest_port":65535}]`)
	f.Add(`[{"host_ip":"","host_port":80,"guest_port":80},{"host_ip":"0.0.0.0","host_port":80,"guest_port":80}]`)
	f.Add(`[{"host_ip":"fe80::1%eth0","host_port":80,"guest_port":80,"protocol":"udp"}]`)
	f.Add(`[{"host_ip":"::","host_port":443,"guest_port":8443,"created_at":"2026-01-02T03:04:05Z"}]`)
	f.Fuzz(func(t *testing.T, ports string) {
		data := []byte(`{"version":1,"sandbox":{"id":"0123456789ab","name":"ab","state":"stopped","mode":"mountless","ports":` + ports + `}}`)
		sb, ag, err := parseState(data, "0123456789ab")
		if err != nil {
			return
		}
		if len(sb.Ports) > portfwd.MaxMappings {
			t.Fatalf("%d ports", len(sb.Ports))
		}
		for i, p := range sb.Ports {
			v, err := p.Validate()
			if err != nil || !v.SameAs(p) || v.HostIP != p.HostIP || v.Protocol != p.Protocol {
				t.Fatalf("port %+v is not in its normal form (%+v, %v)", p, v, err)
			}
			for _, o := range sb.Ports[:i] {
				if o.Overlaps(p) || o.HostAddr().Compare(p.HostAddr()) >= 0 {
					t.Fatalf("ports %+v and %+v overlap or are not sorted", o, p)
				}
			}
		}
		again, err := encodeState(sb, ag)
		if err != nil {
			t.Fatal(err)
		}
		sb2, _, err := parseState(again, "0123456789ab")
		if err != nil || !slices.EqualFunc(sb2.Ports, sb.Ports, func(a, b portfwd.Mapping) bool {
			return a.SameAs(b) && a.HostIP == b.HostIP && a.Protocol == b.Protocol && a.CreatedAt.Equal(b.CreatedAt)
		}) {
			t.Fatalf("the ports change after a round trip: %+v %+v %v", sb.Ports, sb2.Ports, err)
		}
	})
}

// FuzzForwardErrorText checks that the error of a guest forward call is
// short and has no control characters.
func FuzzForwardErrorText(f *testing.F) {
	f.Add("connect to port 3000 in the guest: connection refused")
	f.Add("unknown operation \"port.forward\"")
	f.Add("\x1b[2J\u202e" + strings.Repeat("x", 1000))
	f.Fuzz(func(t *testing.T, text string) {
		if text == "" {
			// An empty forwardFail means no error in the fake guest.
			return
		}
		g := newFakeGuest()
		g.forwardFail = text
		rt, stop := fakeForwardRuntime(t, g)
		defer stop()
		_, err := rt.DialGuestPort(context.Background(), 3000)
		if err == nil {
			t.Fatal("no error")
		}
		msg := err.Error()
		if len(msg) > portErrText+64 {
			t.Fatalf("the error has %d bytes", len(msg))
		}
		for _, r := range msg {
			if r < 0x20 || r == 0x7f || r == '‮' {
				t.Fatalf("the error has the control character %U: %q", r, msg)
			}
		}
	})
}

// fakeForwardRuntime returns a runtime with only a forward session to the
// fake guest g.
func fakeForwardRuntime(t testing.TB, g *fakeGuest) (*runtime, func()) {
	t.Helper()
	drv := newFakeDriver()
	drv.boxes["0123456789ab"] = &fakeBox{running: true, guest: g}
	m := &manager{log: slog.New(slog.DiscardHandler)}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	rt := &runtime{m: m, e: newEntry(&Sandbox{ID: "0123456789ab", Name: "fuzz"}, agentState{}), id: "0123456789ab", name: "fuzz",
		drv: drv, fdial: make(chan struct{}, 1)}
	rt.ctx, rt.cancel = context.WithCancel(m.ctx)
	rt.fwd = rt.newForwarder()
	return rt, func() {
		rt.stopSessions()
		m.cancel()
		m.wg.Wait()
		drv.crash("0123456789ab")
	}
}
