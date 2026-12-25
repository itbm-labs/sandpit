package sandbox

import (
	"context"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/portfwd"
)

// fakePorts is the port list of a fake guest. It serves the OpPortWatch
// calls as the guest agent does: it writes the list, and writes it again
// after each change.
type fakePorts struct {
	mu    sync.Mutex
	list  []guestproto.ListenPort
	raw   []byte // written in place of the next list, when it is not nil
	kick  chan struct{}
	calls int
}

// setPortsGuest makes the guest of the sandbox id report its ports.
func (te *testEnv) setPortsGuest(id string) *fakePorts {
	te.t.Helper()
	g := te.drv.guest(id)
	fp := &fakePorts{kick: make(chan struct{}, 1)}
	quit := make(chan struct{})
	te.t.Cleanup(func() { close(quit) })
	g.mu.Lock()
	defer g.mu.Unlock()
	g.features = append(slices.Clone(g.features), guestproto.FeaturePortWatch)
	g.portWatch = func(st net.Conn) {
		if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
			return
		}
		// The daemon writes nothing, so a read waits for the end.
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			_, _ = st.Read(make([]byte, 1))
		}()
		fp.mu.Lock()
		fp.calls++
		fp.mu.Unlock()
		for {
			fp.mu.Lock()
			list, raw := guestproto.PortList{Ports: slices.Clone(fp.list)}, fp.raw
			fp.raw = nil
			fp.mu.Unlock()
			if raw != nil {
				_, _ = st.Write(raw)
				return
			}
			if err := guestproto.WritePortList(st, list); err != nil {
				return
			}
			select {
			case <-fp.kick:
			case <-ended:
				return
			case <-quit:
				return
			}
		}
	}
	return fp
}

// set changes the list.
func (fp *fakePorts) set(ports ...guestproto.ListenPort) {
	fp.mu.Lock()
	fp.list = ports
	fp.mu.Unlock()
	fp.wake()
}

// setRaw makes the guest write b in place of the next list, and end the
// stream.
func (fp *fakePorts) setRaw(b []byte) {
	fp.mu.Lock()
	fp.raw = b
	fp.mu.Unlock()
	fp.wake()
}

func (fp *fakePorts) wake() {
	select {
	case fp.kick <- struct{}{}:
	default:
	}
}

// streams returns the number of the calls.
func (fp *fakePorts) streams() int {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	return fp.calls
}

// lp returns a listening port of the program node.
func lp(port uint16) guestproto.ListenPort {
	return guestproto.ListenPort{Port: port, Process: "node"}
}

// portsBox makes a running sandbox whose guest reports its ports.
func (te *testEnv) portsBox(name string) (*Sandbox, *fakePorts) {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(te.t, name)})
	fp := te.setPortsGuest(sb.ID)
	te.mustOp(te.m.Start(bg, sb.Name))
	return te.get(sb.Name), fp
}

// waitListening waits until the sandbox shows the listening ports.
func (te *testEnv) waitListening(name string, want ...ListeningPort) {
	te.t.Helper()
	var got []ListeningPort
	defer func() {
		if te.t.Failed() {
			te.t.Logf("the last listening ports: %+v", got)
		}
	}()
	eventually(te.t, "the listening ports", func() bool {
		got = te.get(name).Listening
		return slices.Equal(got, want)
	})
}

// autoPublish sets ports.auto_publish.
func (te *testEnv) autoPublish(mode string) {
	te.setSettings(func(s *config.Settings) { s.Ports.AutoPublish = mode })
}

// freePair returns two different free ports of the host, sorted. The auto
// ports need a guest port that is free on the host.
func freePair(t *testing.T) (uint16, uint16) {
	t.Helper()
	a := freeHostPort(t)
	for {
		b := freeHostPort(t)
		switch {
		case a < b:
			return a, b
		case b < a:
			return b, a
		}
	}
}

func loopback(port uint16) netip.AddrPort { return netip.AddrPortFrom(portfwd.DefaultHostIP(), port) }

func TestListeningPorts(t *testing.T) {
	te := newTestEnv(t)
	ch, stop := te.bus.Subscribe(events.Filter{Types: []string{events.TypePortListen}})
	defer stop()
	next := func() events.PortListenEvent {
		t.Helper()
		select {
		case ev := <-ch:
			d, ok := ev.Data.(events.PortListenEvent)
			if !ok || ev.Sandbox != d.Sandbox {
				t.Fatalf("event %+v", ev)
			}
			return d
		case <-time.After(10 * time.Second):
			t.Fatal("no port.listen event")
			return events.PortListenEvent{}
		}
	}
	sb, fp := te.portsBox("web")
	if sb.Listening != nil {
		t.Fatalf("listening ports before a program listens: %+v", sb.Listening)
	}

	fp.set(lp(3000), guestproto.ListenPort{Port: 54545, Process: "claude", Agent: true})
	te.waitListening(sb.Name, ListeningPort{GuestPort: 3000, Process: "node"}, ListeningPort{GuestPort: 54545, Process: "claude", Agent: true})
	if got, want := next(), (events.PortListenEvent{Sandbox: sb.Name, GuestPort: 3000, State: "open", Process: "node"}); got != want {
		t.Errorf("event %+v, want %+v", got, want)
	}
	if got := next(); got.GuestPort != 54545 || !got.Agent {
		t.Errorf("event %+v", got)
	}

	// Nothing publishes a port with the default settings.
	if got := te.get(sb.Name); len(got.Ports) != 0 {
		t.Fatalf("ports %+v", got.Ports)
	}
	// A published port shows as published, on each host port.
	st := te.publishFree(sb.Name, 3000)
	te.waitListening(sb.Name, ListeningPort{GuestPort: 3000, Process: "node", Published: true}, ListeningPort{GuestPort: 54545, Process: "claude", Agent: true})
	if st.Auto {
		t.Errorf("a published port of the user is an auto port: %+v", st)
	}
	// List has the ports too.
	if l := te.m.List(bg, ListFilter{}); len(l) != 1 || len(l[0].Listening) != 2 {
		t.Errorf("list %+v", l)
	}

	fp.set(guestproto.ListenPort{Port: 54545, Process: "claude", Agent: true})
	if got, want := next(), (events.PortListenEvent{Sandbox: sb.Name, GuestPort: 3000, State: "closed", Process: "node"}); got != want {
		t.Errorf("event %+v, want %+v", got, want)
	}
	// The published port stays, because the user published it.
	te.waitListening(sb.Name, ListeningPort{GuestPort: 54545, Process: "claude", Agent: true})
	if got := te.get(sb.Name); len(got.Ports) != 1 {
		t.Errorf("ports %+v", got.Ports)
	}

	// A stop closes the ports of the guest.
	te.mustOp(te.m.Stop(bg, sb.Name, 0))
	if got := next(); got.GuestPort != 54545 || got.State != "closed" {
		t.Errorf("event %+v", got)
	}
	if got := te.get(sb.Name); got.Listening != nil {
		t.Errorf("listening ports of a stopped sandbox: %+v", got.Listening)
	}
	// The next start reports them again.
	te.mustOp(te.m.Start(bg, sb.Name))
	te.waitListening(sb.Name, ListeningPort{GuestPort: 54545, Process: "claude", Agent: true})
}

// An older guest agent gets no OpPortWatch call.
func TestListeningPortsOldGuest(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "old"), Start: true})
	time.Sleep(200 * time.Millisecond)
	if n := len(te.drv.guest(sb.ID).ops(guestproto.OpPortWatch)); n != 0 {
		t.Errorf("%d port watch calls to an old guest", n)
	}
	if got := te.get(sb.Name); got.Listening != nil {
		t.Errorf("listening ports %+v", got.Listening)
	}
}

// A bad frame ends the stream, changes nothing, and the daemon opens a new
// stream.
func TestListeningPortsBadFrame(t *testing.T) {
	te := newTestEnv(t)
	sb, fp := te.portsBox("bad")
	fp.set(lp(3000))
	te.waitListening(sb.Name, ListeningPort{GuestPort: 3000, Process: "node"})
	frames := map[string][]byte{
		"control character": []byte(`{"ports":[{"port":80,"process":"a\u001b[2Jb"}]}`),
		"port 0":            []byte(`{"ports":[{"port":0}]}`),
		"not JSON":          []byte(`xx`),
	}
	for name, body := range frames {
		before := fp.streams()
		n := len(body)
		fp.setRaw(append([]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}, body...))
		eventually(t, "a new stream after: "+name, func() bool { return fp.streams() > before })
		te.waitListening(sb.Name, ListeningPort{GuestPort: 3000, Process: "node"})
	}
}

func TestAutoPublish(t *testing.T) {
	te := newTestEnv(t)
	te.autoPublish(config.AutoPublishOn)
	pe := collectPortEvents(t, te.bus)
	sb, fp := te.portsBox("web")
	a, b := freePair(t)

	// A port of the agent itself is never published.
	fp.set(lp(a), guestproto.ListenPort{Port: b, Process: "claude", Agent: true})
	te.waitListening(sb.Name, ListeningPort{GuestPort: a, Process: "node", Published: true}, ListeningPort{GuestPort: b, Process: "claude", Agent: true})
	got := te.get(sb.Name)
	if len(got.PortStatus) != 1 || !got.PortStatus[0].Auto || got.PortStatus[0].HostAddr() != loopback(a) || got.PortStatus[0].State != portfwd.StateListening {
		t.Fatalf("ports %+v", got.PortStatus)
	}
	echoThrough(t, loopback(a), []byte("a port that nobody published"))
	pe.waitState(t, a, string(portfwd.StateListening))

	// The end of the program removes the port.
	fp.set()
	pe.waitState(t, a, portRemoved)
	wantRefused(t, loopback(a))
	if got := te.get(sb.Name); len(got.Ports) != 0 || got.Listening != nil {
		t.Fatalf("after the end of the program: %+v %+v", got.Ports, got.Listening)
	}

	// The program listens again, and the daemon publishes again.
	fp.set(lp(a))
	te.waitListening(sb.Name, ListeningPort{GuestPort: a, Process: "node", Published: true})
	pe.waitState(t, a, string(portfwd.StateListening))

	// A stop removes the port, and frees the host address.
	te.mustOp(te.m.Stop(bg, sb.Name, 0))
	pe.waitState(t, a, portRemoved)
	if got := te.get(sb.Name); len(got.Ports) != 0 {
		t.Fatalf("ports after the stop: %+v", got.Ports)
	}
	if _, ok := te.m.PortRegistry().Lookup(portfwd.DefaultHostIP(), a); ok {
		t.Error("the registry keeps the auto port after the stop")
	}
	saved, _, err := readState(te.paths.SandboxDataDir(sb.ID), sb.ID)
	if err != nil || len(saved.Ports) != 0 {
		t.Fatalf("state file: %+v, %v", saved, err)
	}
	// The next start publishes it again.
	te.mustOp(te.m.Start(bg, sb.Name))
	te.waitListening(sb.Name, ListeningPort{GuestPort: a, Process: "node", Published: true})
}

// The settings off and ask publish nothing.
func TestAutoPublishOff(t *testing.T) {
	for _, mode := range []string{"", config.AutoPublishOff, config.AutoPublishAsk} {
		te := newTestEnv(t)
		te.autoPublish(mode)
		sb, fp := te.portsBox("web")
		port := freeHostPort(t)
		fp.set(lp(port))
		te.waitListening(sb.Name, ListeningPort{GuestPort: port, Process: "node"})
		time.Sleep(50 * time.Millisecond)
		if got := te.get(sb.Name); len(got.Ports) != 0 {
			t.Errorf("auto_publish %q published %+v", mode, got.Ports)
		}
	}
}

// A host port that another program uses stays with that program, and the
// guest port stays not published.
func TestAutoPublishTaken(t *testing.T) {
	te := newTestEnv(t)
	te.autoPublish(config.AutoPublishOn)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	taken := uint16(ln.Addr().(*net.TCPAddr).Port)
	free := freeHostPort(t)
	sb, fp := te.portsBox("web")
	list := []guestproto.ListenPort{lp(taken), lp(free)}
	want := []ListeningPort{{GuestPort: taken, Process: "node"}, {GuestPort: free, Process: "node", Published: true}}
	if free < taken {
		slices.Reverse(list)
		slices.Reverse(want)
	}
	fp.set(list...)
	te.waitListening(sb.Name, want...)
	if got := te.get(sb.Name); len(got.Ports) != 1 || got.Ports[0].HostPort != free {
		t.Errorf("ports %+v", got.Ports)
	}
	if owner, ok := te.m.PortRegistry().Lookup(portfwd.DefaultHostIP(), taken); ok {
		t.Errorf("the registry has the port that is in use: %s", owner)
	}
}

// A port below 1024 is a system port of the host, so it stays not published.
func TestAutoPublishLowPort(t *testing.T) {
	te := newTestEnv(t)
	te.autoPublish(config.AutoPublishOn)
	te.mi.portListen = func(_ context.Context, network, address string) (net.Listener, error) {
		// A daemon of root can open each port.
		host, _, _ := net.SplitHostPort(address)
		return net.Listen(network, net.JoinHostPort(host, "0"))
	}
	sb, fp := te.portsBox("mail")
	fp.set(lp(25), lp(portfwd.MinFreePort))
	te.waitListening(sb.Name, ListeningPort{GuestPort: 25, Process: "node"},
		ListeningPort{GuestPort: portfwd.MinFreePort, Process: "node", Published: true})
	if got := te.get(sb.Name); len(got.Ports) != 1 || got.Ports[0].HostPort != portfwd.MinFreePort {
		t.Errorf("ports %+v", got.Ports)
	}
}

// A guest that listens on many ports gets maxAutoPorts ports only.
func TestAutoPublishLimit(t *testing.T) {
	te := newTestEnv(t)
	te.autoPublish(config.AutoPublishOn)
	sb, fp := te.portsBox("many")
	// The host ports must be free, so open a listener on each one first.
	var list []guestproto.ListenPort
	var lns []net.Listener
	for len(list) < maxAutoPorts+4 {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		lns = append(lns, ln)
		list = append(list, lp(uint16(ln.Addr().(*net.TCPAddr).Port)))
	}
	for _, ln := range lns {
		ln.Close()
	}
	slices.SortFunc(list, func(a, b guestproto.ListenPort) int { return int(a.Port) - int(b.Port) })
	fp.set(list...)
	eventually(t, "the auto ports", func() bool { return len(te.get(sb.Name).Ports) >= maxAutoPorts })
	time.Sleep(50 * time.Millisecond)
	got := te.get(sb.Name)
	if len(got.Ports) != maxAutoPorts || len(got.Listening) != len(list) {
		t.Errorf("%d auto ports and %d listening ports", len(got.Ports), len(got.Listening))
	}
}

// The user has the last word: a removed auto port does not come back, and
// a published one stays.
func TestAutoPublishUser(t *testing.T) {
	te := newTestEnv(t)
	te.autoPublish(config.AutoPublishOn)
	sb, fp := te.portsBox("web")
	a, b := freePair(t)
	fp.set(lp(a), lp(b))
	both := func(pa, pb bool) {
		t.Helper()
		te.waitListening(sb.Name, ListeningPort{GuestPort: a, Process: "node", Published: pa}, ListeningPort{GuestPort: b, Process: "node", Published: pb})
	}
	both(true, true)

	if n, err := te.m.UnpublishPort(bg, sb.Name, nil, a); err != nil || n != 1 {
		t.Fatalf("unpublish: %d, %v", n, err)
	}
	both(false, true)
	// The program starts again.
	fp.set(lp(b))
	te.waitListening(sb.Name, ListeningPort{GuestPort: b, Process: "node", Published: true})
	fp.set(lp(a), lp(b))
	both(false, true)
	time.Sleep(50 * time.Millisecond)
	both(false, true)

	// A publish with no host port keeps the port of the daemon.
	st, err := te.m.PublishPort(bg, sb.Name, portfwd.Mapping{GuestPort: b})
	if err != nil || st.Auto || st.HostPort != b || st.State != portfwd.StateListening {
		t.Fatalf("publish: %+v, %v", st, err)
	}
	fp.set()
	te.waitListening(sb.Name)
	if got := te.get(sb.Name); len(got.Ports) != 1 || got.Ports[0].Auto || got.Ports[0].HostPort != b {
		t.Errorf("ports after the end of the program: %+v", got.Ports)
	}
	te.mustOp(te.m.Stop(bg, sb.Name, 0))
	saved, _, err := readState(te.paths.SandboxDataDir(sb.ID), sb.ID)
	if err != nil || len(saved.Ports) != 1 || saved.Ports[0].Auto {
		t.Errorf("state file: %+v, %v", saved, err)
	}
}

// A daemon that starts drops the auto ports of the state file. The guest
// reports the ports again.
func TestAutoPublishRestart(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "web")})
	auto, user := freePair(t)
	if _, err := te.m.PublishPort(bg, sb.Name, portfwd.Mapping{HostPort: auto, GuestPort: auto}); err != nil {
		t.Fatal(err)
	}
	if _, err := te.m.PublishPort(bg, sb.Name, portfwd.Mapping{HostPort: user, GuestPort: user}); err != nil {
		t.Fatal(err)
	}
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	// A daemon that ends without a stop leaves the auto port in the file.
	path := filepath.Join(te.paths.SandboxDataDir(sb.ID), stateFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(string(raw), `"ports"`)
	if i < 0 {
		t.Fatalf("the state file has no ports: %s", raw)
	}
	text := string(raw[:i]) + strings.Replace(string(raw[i:]), `"host_port"`, `"auto": true, "host_port"`, 1)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	te.open(te.options())
	if got := te.get(sb.Name); len(got.Ports) != 1 || got.Ports[0].HostPort != user {
		t.Errorf("ports %+v", got.Ports)
	}
	if _, ok := te.m.PortRegistry().Lookup(portfwd.DefaultHostIP(), auto); ok {
		t.Error("the registry has the auto port of the state file")
	}
}

// The redirect forward of a login takes the place of an auto port.
func TestAutoPublishRedirect(t *testing.T) {
	te := newTestEnv(t, withBrowserHooks(newBrowserHooks()))
	te.autoPublish(config.AutoPublishOn)
	sb, fp := te.portsBox("login")
	port := freeHostPort(t)
	fp.set(lp(port))
	te.waitListening(sb.Name, ListeningPort{GuestPort: port, Process: "node", Published: true})
	release, err := te.m.OpenRedirect(bg, sb.Name, port, false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	echoThrough(t, loopback(port), []byte("the redirect of the login"))
	if got := te.get(sb.Name); len(got.Ports) != 0 {
		t.Errorf("ports %+v", got.Ports)
	}
}
