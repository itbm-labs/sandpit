package sandbox

import (
	"context"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/itbm-labs/sandpit/internal/portfwd"
)

// listenHost opens a listener of another program on a port of 127.0.0.1.
func listenHost(t *testing.T) (net.Listener, netip.AddrPort) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln, ln.Addr().(*net.TCPAddr).AddrPort()
}

func TestPublishFreePort(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "free"), Start: true})

	// The number of the guest port, when it is free.
	guest := freeHostPort(t)
	st, err := te.m.PublishPort(ctx, sb.Name, portfwd.Mapping{GuestPort: guest})
	if err != nil {
		t.Fatal(err)
	}
	if st.HostPort != guest || st.GuestPort != guest || st.State != portfwd.StateListening || st.HostIP != portfwd.DefaultHostIP() {
		t.Fatalf("the port is %+v, want the host port %d", st, guest)
	}
	echoThrough(t, st.HostAddr(), []byte("free"))

	// The same publish gives the same port.
	again, err := te.m.PublishPort(ctx, sb.Name, portfwd.Mapping{GuestPort: guest})
	if err != nil || !again.SameAs(st.Mapping) || again.State != portfwd.StateListening {
		t.Fatalf("the second publish: %+v, %v", again, err)
	}

	// Another program has the number of the guest port.
	_, busy := listenHost(t)
	other, err := te.m.PublishPort(ctx, sb.Name, portfwd.Mapping{GuestPort: busy.Port()})
	if err != nil {
		t.Fatal(err)
	}
	if other.HostPort == busy.Port() || other.HostPort == 0 || other.State != portfwd.StateListening {
		t.Fatalf("the port of a guest port in use on the host: %+v", other)
	}
	echoThrough(t, other.HostAddr(), []byte("other"))

	// The daemon keeps the ports that it selected.
	te.mustOp(te.m.Stop(ctx, sb.Name, 0))
	te.reopen()
	ports, err := te.m.Ports(ctx, sb.Name)
	if err != nil || len(ports) != 2 {
		t.Fatalf("the ports after a restart: %+v, %v", ports, err)
	}
	te.mustOp(te.m.Start(ctx, sb.Name))
	eventually(t, "the selected port is open again", func() bool {
		return te.portOf(sb.Name, other.HostAddr()).State == portfwd.StateListening
	})
}

// TestPublishFreePortRace checks that a publish selects another port when
// another program takes the selected port first.
func TestPublishFreePortRace(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "race"), Start: true})
	var calls atomic.Int32
	te.mi.portListen = func(ctx context.Context, network, address string) (net.Listener, error) {
		// The first call is the check of the registry. The second call is
		// the listener.
		if calls.Add(1) == 2 {
			return nil, &net.OpError{Op: "listen", Net: network, Err: syscall.EADDRINUSE}
		}
		var lc net.ListenConfig
		return lc.Listen(ctx, network, address)
	}
	// The Forwarder of the runtime has the old listen function.
	te.mustOp(te.m.Stop(context.Background(), sb.Name, 0))
	te.mustOp(te.m.Start(context.Background(), sb.Name))
	st, err := te.m.PublishPort(context.Background(), sb.Name, portfwd.Mapping{GuestPort: 80})
	if err != nil || st.State != portfwd.StateListening || calls.Load() != 4 {
		t.Fatalf("publish: %+v, %v after %d listen calls", st, err, calls.Load())
	}
	if ports, _ := te.m.Ports(context.Background(), sb.Name); len(ports) != 1 {
		t.Fatalf("the ports: %+v", ports)
	}
}

func TestCreatePorts(t *testing.T) {
	te := newTestEnv(t)
	fixed, guest := freeHostPort(t), freeHostPort(t)
	pe := collectPortEvents(t, te.bus)
	// The answer of the operation has the host ports that the daemon
	// selected, with their state.
	sb := te.mustOp(te.m.Create(context.Background(), CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "ports"), Start: true, Ports: []portfwd.Mapping{
		{GuestPort: fixed}, // the host port of the next port, so it is not free
		{HostPort: fixed, GuestPort: 80},
		{GuestPort: guest},
		{GuestPort: guest},
	}})).Sandbox
	if len(sb.PortStatus) != 3 || sb.PortStatus[0].State != portfwd.StateListening {
		t.Errorf("the port states of the answer: %+v", sb.PortStatus)
	}
	if len(sb.Ports) != 3 {
		t.Fatalf("the ports: %+v", sb.Ports)
	}
	byGuest := map[uint16]uint16{}
	for _, p := range sb.Ports {
		byGuest[p.GuestPort] = p.HostPort
	}
	if byGuest[80] != fixed || byGuest[guest] != guest || byGuest[fixed] == fixed || byGuest[fixed] == 0 {
		t.Fatalf("the host ports by guest port: %v (fixed %d, guest %d)", byGuest, fixed, guest)
	}
	pe.waitState(t, fixed, string(portfwd.StateListening))
	echoThrough(t, netip.AddrPortFrom(portfwd.DefaultHostIP(), fixed), []byte("create"))
	if got := pe.states(fixed); len(got) != 2 || got[0] != string(portfwd.StateStopped) {
		t.Errorf("the events of the port: %v", got)
	}
}

func TestCreatePortsConflict(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	_, busy := listenHost(t)
	free := freeHostPort(t)

	// Another program: the create fails before the operation starts, and
	// the other port is free again.
	req := CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "busy"), Start: true,
		Ports: []portfwd.Mapping{{HostPort: free, GuestPort: 81}, {HostPort: busy.Port(), GuestPort: 80}}}
	_, err := te.m.Create(ctx, req)
	if xerr := wantCode(t, err, CodeConflict); !strings.Contains(xerr.Message, "in use by another program") || xerr.Hint == "" {
		t.Fatalf("the error: %+v", xerr)
	}
	if list := te.m.List(ctx, ListFilter{}); len(list) != 0 {
		t.Fatalf("the sandboxes after a failed create: %+v", list)
	}
	if _, ok := te.mi.portReg.Lookup(portfwd.DefaultHostIP(), free); ok {
		t.Fatal("the registry has a port of the failed create")
	}

	// A create that does not start the sandbox does not need the port
	// now, as a publish of a stopped sandbox.
	req.Start = false
	req.Workspace = workspaceDir(t, "later")
	sb := te.create(req)
	if len(sb.Ports) != 2 {
		t.Fatalf("the ports: %+v", sb.Ports)
	}

	// Another sandbox.
	_, err = te.m.Create(ctx, CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "second"), Ports: []portfwd.Mapping{{HostPort: free, GuestPort: 80}}})
	if xerr := wantCode(t, err, CodeConflict); !strings.Contains(xerr.Message, "is published by sandbox "+sb.Name) {
		t.Fatalf("the error: %+v", xerr)
	}

	// A port that is not correct, and too many ports.
	_, err = te.m.Create(ctx, CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "bad"), Ports: []portfwd.Mapping{{HostPort: free}}})
	wantCode(t, err, CodeInvalid)
	_, err = te.m.Create(ctx, CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "many"), Ports: make([]portfwd.Mapping, portfwd.MaxMappings+1)})
	wantCode(t, err, CodeInvalid)
}

// TestCreatePortsRollback checks that a create that fails later releases
// its ports.
func TestCreatePortsRollback(t *testing.T) {
	te := newTestEnv(t)
	port := freeHostPort(t)
	op := te.wait(te.started(te.m.Create(context.Background(), CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "rollback"),
		Template: "oci-layout:" + filepath.Join(realTempDir(t), "missing") + ":x", Ports: []portfwd.Mapping{{HostPort: port, GuestPort: 80}}})))
	if op.State != OpFailed {
		t.Fatalf("the create: %+v", op)
	}
	if _, ok := te.mi.portReg.Lookup(portfwd.DefaultHostIP(), port); ok {
		t.Fatal("the registry has a port of the failed create")
	}
}

// TestCreatePortsReuse checks that a create that finds a sandbox publishes
// the ports that are missing.
func TestCreatePortsReuse(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	req := CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "reuse"), Start: true, Ports: []portfwd.Mapping{{GuestPort: 80}}}
	sb := te.create(req)
	first := sb.Ports[0]
	second := freeHostPort(t)
	req.Ports = append(req.Ports, portfwd.Mapping{HostPort: second, GuestPort: 81})
	sb = te.mustOp(te.m.Create(ctx, req)).Sandbox
	if len(sb.PortStatus) != 2 {
		t.Errorf("the port states of the answer: %+v", sb.PortStatus)
	}
	if len(sb.Ports) != 2 {
		t.Fatalf("the ports: %+v", sb.Ports)
	}
	if st := te.portOf(sb.Name, first.HostAddr()); st.GuestPort != 80 || st.State != portfwd.StateListening {
		t.Fatalf("the first port: %+v", st)
	}
	if st := te.portOf(sb.Name, netip.AddrPortFrom(portfwd.DefaultHostIP(), second)); st.State != portfwd.StateListening {
		t.Fatalf("the second port: %+v", st)
	}

	// A stopped sandbox: a host port that another program uses fails the
	// create, and the sandbox does not start.
	te.mustOp(te.m.Stop(ctx, sb.Name, 0))
	_, busy := listenHost(t)
	req.Ports = append(req.Ports, portfwd.Mapping{HostPort: busy.Port(), GuestPort: 82})
	op := te.wait(te.started(te.m.Create(ctx, req)))
	if op.State != OpFailed || op.Err == nil || op.Err.Code != CodeConflict {
		t.Fatalf("the create with a port in use: %+v", op)
	}
	if got := te.get(sb.Name); got.State != StateStopped || len(got.Ports) != 2 {
		t.Fatalf("the sandbox: %s %+v", got.State, got.Ports)
	}
}
