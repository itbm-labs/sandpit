package sandbox

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/portfwd"
)

// Listening ports.
//
// The runtime of a sandbox keeps one guestproto.OpPortWatch stream open on
// the guest session. The guest agent sends the TCP ports that programs of
// the guest listen on, and sends the full list again when it changes. The
// runtime keeps the last list for Get and List (Sandbox.Listening), and
// sends an events.TypePortListen event for each port that opens or closes.
// The list is empty when the sandbox does not run, and when the guest agent
// does not list guestproto.FeaturePortWatch.
//
// The lists are untrusted guest data. guestproto.ReadPortList limits the
// size and refuses control characters, and the runtime reads at most one
// list in portWatchPace, so a guest cannot flood the event bus.
//
// Nothing publishes a port because of a list, unless the user sets
// ports.auto_publish to on. Then the runtime publishes each new port on
// 127.0.0.1 with the same number, when that host port is free, and removes
// it when the program stops to listen. Such a mapping has
// portfwd.Mapping.Auto:
//
//   - At most maxAutoPorts ports of a sandbox are auto ports, so that a
//     guest cannot use up the ports of the user (portfwd.MaxMappings).
//   - The port of the agent itself (ListeningPort.Agent) and a guest port
//     that is published already get no auto port.
//   - The end of the runtime removes the auto ports, and a daemon that
//     starts drops the ones of the state file. The first list of the next
//     runtime publishes them again.
//   - A publish of the user for the same addresses turns an auto port into
//     a normal port, which stays.
//   - After the user removes an auto port, the runtime does not publish
//     its guest port again.
//   - The redirect forward of a login takes the place of an auto port with
//     the same number (openRedirect).

const (
	// portWatchPace is the shortest time between two lists of the guest,
	// and the first wait before a new stream after a failed one. The waits
	// grow up to portWatchBackoffMax.
	portWatchPace       = time.Second
	portWatchBackoffMax = time.Minute
	// maxAutoPorts is the largest number of auto ports of a sandbox.
	maxAutoPorts = 16
)

// errNoPortWatch tells that the guest agent cannot report its ports.
var errNoPortWatch = errors.New("the guest agent does not report listening ports")

// ListeningPort is a TCP port that a program in a running sandbox listens
// on. The data comes from the guest and is untrusted.
type ListeningPort struct {
	GuestPort uint16 `json:"guest_port"`
	// Process is the name of the program, with no control character, or
	// empty.
	Process string `json:"process,omitempty"`
	// Agent tells that the coding agent itself listens on the port, for
	// example for its login.
	Agent bool `json:"agent,omitempty"`
	// Published tells that the sandbox publishes the guest port.
	Published bool `json:"published"`
}

// listening returns the listening ports of e, sorted by port. It returns
// nil when the sandbox does not run.
func (m *manager) listening(e *entry) []ListeningPort {
	m.mu.Lock()
	rt := e.rt
	published := make(map[uint16]bool, len(e.sb.Ports))
	for _, p := range e.sb.Ports {
		published[p.GuestPort] = true
	}
	m.mu.Unlock()
	if rt == nil || rt.ctx.Err() != nil {
		return nil
	}
	rt.lmu.Lock()
	defer rt.lmu.Unlock()
	if len(rt.listen) == 0 {
		return nil
	}
	out := make([]ListeningPort, 0, len(rt.listen))
	for _, p := range rt.listen {
		out = append(out, ListeningPort{GuestPort: p.Port, Process: p.Process, Agent: p.Agent, Published: published[p.Port]})
	}
	return out
}

// fillPorts sets the live port fields of the snapshot sb of e.
func (m *manager) fillPorts(e *entry, sb *Sandbox) {
	sb.PortStatus, sb.Listening = m.portStatus(e), m.listening(e)
}

// portWatchLoop keeps the port watch stream open while the sandbox runs.
// It stops when the sessions stop, or when the guest agent cannot report
// its ports.
func (rt *runtime) portWatchLoop() {
	defer rt.setListening(nil)
	backoff := rt.m.portPace
	for {
		n, err := rt.watchPorts()
		if rt.ctx.Err() != nil {
			return
		}
		if errors.Is(err, errNoPortWatch) {
			rt.m.log.Debug("the daemon does not know the listening ports of the sandbox", "sandbox", rt.name, "reason", err.Error())
			return
		}
		rt.m.log.Debug("the port watch of the guest agent ended", "sandbox", rt.name, "err", cleanText(err.Error(), maxErrText))
		if n > 0 {
			backoff = rt.m.portPace
		}
		select {
		case <-rt.ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, portWatchBackoffMax)
	}
}

// watchPorts opens one port watch stream and handles its lists until the
// stream ends. It returns the number of the lists and the error.
func (rt *runtime) watchPorts() (int, error) {
	features, err := rt.guestFeatures(rt.ctx)
	if err != nil {
		return 0, err
	}
	if !slices.Contains(features, guestproto.FeaturePortWatch) {
		return 0, errNoPortWatch
	}
	st, resp, err := rt.stream(rt.ctx, guestproto.Request{Op: guestproto.OpPortWatch})
	if err != nil {
		if resp.Error != "" {
			// The error has the error text of the guest answer.
			err = errors.New(cleanText(resp.Error, maxErrText))
		}
		return 0, err
	}
	defer st.Close()
	stop := context.AfterFunc(rt.ctx, func() { _ = st.Close() })
	defer stop()
	for n := 0; ; n++ {
		list, err := guestproto.ReadPortList(st)
		if err != nil {
			return n, err
		}
		rt.setListening(list.Ports)
		rt.syncAutoPorts(list.Ports)
		select {
		case <-rt.ctx.Done():
			return n, rt.ctx.Err()
		case <-time.After(rt.m.portPace):
		}
	}
}

// setListening keeps a list of the guest, and sends an event for each port
// that opened or closed.
func (rt *runtime) setListening(ports []guestproto.ListenPort) {
	rt.lmu.Lock()
	old := rt.listen
	rt.listen = slices.Clone(ports)
	rt.lmu.Unlock()
	bus := rt.m.bus
	if bus == nil {
		return
	}
	send := func(p guestproto.ListenPort, state string) {
		bus.Publish(events.Event{Type: events.TypePortListen, Sandbox: rt.name, Data: events.PortListenEvent{
			Sandbox: rt.name, GuestPort: p.Port, State: state, Process: p.Process, Agent: p.Agent,
		}})
	}
	for _, p := range old {
		if !hasListenPort(ports, p.Port) {
			send(p, events.PortListenClosed)
		}
	}
	for _, p := range ports {
		if !hasListenPort(old, p.Port) {
			send(p, events.PortListenOpen)
		}
	}
}

// hasListenPort tells if a list has the port.
func hasListenPort(list []guestproto.ListenPort, port uint16) bool {
	return slices.ContainsFunc(list, func(p guestproto.ListenPort) bool { return p.Port == port })
}

// syncAutoPorts removes the auto ports of programs that do not listen any
// more, and, with ports.auto_publish on, publishes the ports of the list
// that are not published.
func (rt *runtime) syncAutoPorts(list []guestproto.ListenPort) {
	m, e := rt.m, rt.e
	m.mu.Lock()
	current := e.rt == rt && !e.gone
	ports := slices.Clone(e.sb.Ports)
	m.mu.Unlock()
	if !current {
		return
	}
	published := map[uint16]bool{}
	auto := 0
	for _, p := range ports {
		if p.Auto && !hasListenPort(list, p.GuestPort) {
			if err := m.removeAutoPort(e, p); err != nil {
				m.log.Debug("cannot remove a port that the daemon published itself", "sandbox", rt.name, "port", p.String(), "err", err)
			}
			continue
		}
		published[p.GuestPort] = true
		if p.Auto {
			auto++
		}
	}
	if m.settings().AutoPublishPorts() != config.AutoPublishOn {
		return
	}
	for _, p := range list {
		if auto >= maxAutoPorts || rt.ctx.Err() != nil {
			return
		}
		// A program in the sandbox must not get a system port of the host,
		// for example 25. A daemon of root could open it.
		if p.Agent || p.Port < portfwd.MinFreePort || published[p.Port] || rt.autoPortOff(p.Port) {
			continue
		}
		mp := portfwd.Mapping{HostIP: portfwd.DefaultHostIP(), HostPort: p.Port, GuestPort: p.Port}
		if _, err := m.publishPortMapping(rt.ctx, rt.id, mp, publishOptions{auto: rt}); err != nil {
			// Another program or another sandbox has the host port, or the
			// host does not let the daemon use it. The port stays in the
			// list as a port that is not published.
			m.log.Debug("cannot publish a listening port with the same number", "sandbox", rt.name, "port", int(p.Port), "err", err)
			continue
		}
		auto++
	}
}

// autoPortOff tells if the user removed the auto port of a guest port.
func (rt *runtime) autoPortOff(port uint16) bool {
	rt.lmu.Lock()
	defer rt.lmu.Unlock()
	return rt.autoOff[port]
}

// setAutoPortOff records that the user removed the auto port of a guest
// port.
func (rt *runtime) setAutoPortOff(port uint16) {
	rt.lmu.Lock()
	defer rt.lmu.Unlock()
	if rt.autoOff == nil {
		rt.autoOff = map[uint16]bool{}
	}
	rt.autoOff[port] = true
}

// removeAutoPort removes the auto port p of e. It keeps a port that the
// user published since.
func (m *manager) removeAutoPort(e *entry, p portfwd.Mapping) error {
	_, err := m.removePorts(e, func(o portfwd.Mapping) bool { return o.Auto && o.SameAs(p) }, nil)
	return err
}

// dropAutoPorts removes the auto ports of a runtime that ends from the
// entry and from the registry. It returns them. It does not save the
// state: a daemon that starts drops the auto ports of the state file. The
// caller holds portsMu of the entry.
func (m *manager) dropAutoPorts(e *entry) []portfwd.Mapping {
	m.mu.Lock()
	id := e.sb.ID
	var keep, auto []portfwd.Mapping
	for _, p := range e.sb.Ports {
		if p.Auto {
			auto = append(auto, p)
		} else {
			keep = append(keep, p)
		}
	}
	if len(auto) > 0 {
		e.sb.Ports = keep
	}
	m.mu.Unlock()
	for _, p := range auto {
		m.portReg.Release(id, p.HostIP, p.HostPort)
	}
	return auto
}

// matchHost returns a function that matches the ports on hostPort and,
// when hostIP is valid, on that host address only.
func matchHost(hostIP netip.Addr, hostPort uint16) func(portfwd.Mapping) bool {
	return func(p portfwd.Mapping) bool {
		return p.HostPort == hostPort && (!hostIP.IsValid() || p.HostAddr().Addr() == hostIP)
	}
}
