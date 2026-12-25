package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/portfwd"
)

// Published ports.
//
// Sandbox.Ports holds the published ports of a sandbox (portfwd.Mapping),
// sorted by host address and port. The manager keeps them in the state
// file, so a port stays published when the sandbox stops and when the
// daemon restarts. The portfwd.Registry of the manager holds the host
// addresses of the ports of all sandboxes. Thus a host address belongs to
// one sandbox only, and the gateway can refuse a guest connection to a
// published listener.
//
// A publish with the host port 0 selects a free host port
// (portfwd.Registry.ReserveFree). Sandbox.Ports holds the port that it
// selected, so the port stays the same over a restart. The ports of a
// create request are in the registry before the create pulls the template
// (reserveCreatePorts).
//
// A running sandbox has a portfwd.Forwarder in its runtime. The start opens
// the listener of each port. A bind failure does not stop the start: the
// port gets the state failed. The end of the runtime (stop, a guest exit,
// the disk limit, Manager.Close) closes all listeners. A recover after a
// daemon restart opens them again. Remove releases the host addresses.
//
// The redirect forward of an OAuth login in a sandbox (OpenRedirect,
// browser.go) uses the same registry and Forwarder with transient
// mappings. The daemon does not save them, and they are not in
// Sandbox.Ports or in the port events. A transient mapping does not take
// portsMu: the registry gives its host address to one mapping only.
//
// With ports.auto_publish on, the runtime publishes the ports that
// programs of the guest listen on itself (portwatch.go). Such an auto port
// is in Sandbox.Ports with Mapping.Auto until the program or the sandbox
// stops.
//
// Each connection to a host port gets its own guest stream: an
// OpPortForward call on the forward session of the runtime. The forward
// session is a second guestproto.Client with a smaller stream window, so
// that bulk data and its failures stay away from the calls of the main
// session. The runtime makes it at the first use. The daemon forwards
// ports only when the hello answer of the guest agent lists
// guestproto.FeaturePortForward. The ports of a sandbox whose guest agent
// is older get the state failed, with the hint to restart the sandbox.
// Each SSH connection to the guest agent (sshserver.go) also gets its own
// stream on the forward session (DialGuestSSH).
//
// portsMu of the entry serialises the changes of the ports and of the
// listeners. It is not the operation lock, because a start can hold the
// operation lock for minutes. Lock order: portsMu, then manager.mu. The
// manager never calls a method of the Forwarder with manager.mu held.

const (
	// forwardStreamWindow is the receive window of each stream of the
	// forward session. It limits the guest data that the daemon keeps
	// for one connection.
	forwardStreamWindow = 256 << 10
	// portErrText limits the length of a guest error text in a port
	// error.
	portErrText = 256
	// oldGuestHint is the hint for a guest agent that cannot forward
	// ports. The text is the same for all features (merged plan 2.6).
	oldGuestHint = "Restart the sandbox to use port forwarding."
)

// PortStatus is a published port of a sandbox and its live state.
type PortStatus struct {
	portfwd.Mapping
	// Sandbox is the name of the sandbox.
	Sandbox string `json:"sandbox"`
	// State is portfwd.StateListening when the host port is open,
	// portfwd.StateStopped when the sandbox does not run, and
	// portfwd.StateFailed when the daemon cannot open the host port or
	// the guest agent cannot forward the port.
	State portfwd.State `json:"state"`
	// Error tells why the state is portfwd.StateFailed. Hint tells the
	// user what to do. Both are empty in the other states.
	Error string `json:"error,omitempty"`
	Hint  string `json:"hint,omitempty"`
	// Connections is the number of open connections through the port.
	Connections int `json:"connections"`
}

// portEvent is the data of a port.state event (events.TypePortState).
type portEvent struct {
	Sandbox   string `json:"sandbox"`
	HostIP    string `json:"host_ip"`
	HostPort  uint16 `json:"host_port"`
	GuestPort uint16 `json:"guest_port"`
	Protocol  string `json:"protocol"`
	State     string `json:"state"`
	Error     string `json:"error"`
}

// portRemoved is the state in the last event of a removed port.
const portRemoved = "removed"

// publishPort sends a port.state event. msg must hold no data of a
// connection.
func (m *manager) publishPort(name string, p portfwd.Mapping, state, msg string) {
	if m.bus == nil {
		return
	}
	proto := p.Protocol
	if proto == "" {
		proto = portfwd.ProtocolTCP
	}
	m.bus.Publish(events.Event{
		Type:    events.TypePortState,
		Sandbox: name,
		Data: portEvent{
			Sandbox: name, HostIP: p.HostAddr().Addr().String(), HostPort: p.HostPort, GuestPort: p.GuestPort,
			Protocol: proto, State: state, Error: msg,
		},
	})
}

// checkPorts checks the published ports of a state file, and returns them
// in their normal form (portfwd.Mapping.Validate), sorted by host address
// and port. It refuses more than portfwd.MaxMappings ports, a port that is
// not correct and two ports that overlap.
func checkPorts(ports []portfwd.Mapping) ([]portfwd.Mapping, error) {
	if len(ports) == 0 {
		return nil, nil
	}
	if len(ports) > portfwd.MaxMappings {
		return nil, fmt.Errorf("the sandbox has %d published ports, more than %d", len(ports), portfwd.MaxMappings)
	}
	out := make([]portfwd.Mapping, 0, len(ports))
	for _, p := range ports {
		v, err := p.Validate()
		if err != nil {
			return nil, fmt.Errorf("a published port is not correct: %s", cleanText(err.Error(), maxErrText))
		}
		for _, o := range out {
			if o.Overlaps(v) {
				return nil, fmt.Errorf("the published ports %s and %s overlap", o.HostAddr(), v.HostAddr())
			}
		}
		out = append(out, v)
	}
	sortPorts(out)
	return out, nil
}

// sortPorts sorts ports by host address and port.
func sortPorts(ports []portfwd.Mapping) {
	slices.SortFunc(ports, func(a, b portfwd.Mapping) int { return a.HostAddr().Compare(b.HostAddr()) })
}

// errOldGuest is the error for a guest agent that cannot forward ports.
func errOldGuest(name string) *Error {
	return newError(CodeConflict, oldGuestHint, "the guest agent of sandbox %s does not support port forwarding", name)
}

// oldGuestText reports whether the error text of a guest answer tells that
// the guest agent does not know OpPortForward. The text is untrusted, but
// a guest can only turn off its own ports with it.
func oldGuestText(s string) bool {
	return strings.Contains(s, "unknown operation") || strings.Contains(s, "is not supported by this guest agent")
}

// portError converts an error of package portfwd to an *Error. The
// messages of portfwd have addresses and ports only.
func portError(err error) *Error {
	if err == nil {
		return nil
	}
	var xerr *Error
	if errors.As(err, &xerr) {
		return xerr
	}
	code := CodeInternal
	switch {
	case errors.Is(err, portfwd.ErrInvalid):
		code = CodeInvalid
	case errors.Is(err, portfwd.ErrConflict):
		code = CodeConflict
	case errors.Is(err, portfwd.ErrForbidden):
		code = CodeForbidden
	}
	var pe *portfwd.Error
	if errors.As(err, &pe) {
		return &Error{Code: code, Message: cleanText(pe.Message, maxErrText), Hint: pe.Hint}
	}
	return &Error{Code: code, Message: cleanText(err.Error(), maxErrText)}
}

// portErrMessage returns the message and the hint of the error of a port,
// for a status or an event.
func portErrMessage(err error) (msg, hint string) {
	if err == nil {
		return "", ""
	}
	xerr := portError(err)
	return xerr.Message, xerr.Hint
}

// reservePorts reserves the published ports of a sandbox that the manager
// loads. A port that overlaps a port of a sandbox that the manager loaded
// first is dropped with a warning: only an edit by hand of a state file
// gives this.
func (m *manager) reservePorts(sb *Sandbox) {
	owner := portfwd.Owner{ID: sb.ID, Name: sb.Name}
	kept := sb.Ports[:0]
	for _, p := range sb.Ports {
		if p.Auto {
			// The guest reports the port again (portwatch.go).
			continue
		}
		rec, _, err := m.portReg.Reserve(owner, p)
		if err != nil {
			m.log.Warn("a published port of the state file overlaps the port of another sandbox; the manager drops it",
				"sandbox", sb.Name, "port", p.String(), "err", cleanText(err.Error(), maxErrText))
			continue
		}
		kept = append(kept, rec)
	}
	if len(kept) == 0 {
		kept = nil
	}
	sb.Ports = kept
}

// ports returns the published ports of a sandbox with their live state.
func (m *manager) ports(_ context.Context, key string) ([]PortStatus, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	out := m.portStatus(e)
	if out == nil {
		out = []PortStatus{}
	}
	return out, nil
}

// portStatus returns the published ports of e with their live state, in
// the order of Sandbox.Ports. It returns nil when the sandbox has no
// published port.
func (m *manager) portStatus(e *entry) []PortStatus {
	m.mu.Lock()
	ports := slices.Clone(e.sb.Ports)
	name := e.sb.Name
	rt := e.rt
	m.mu.Unlock()
	if len(ports) == 0 {
		return nil
	}
	var (
		live   map[netip.AddrPort]portfwd.Status
		oldErr *Error
	)
	if rt != nil && rt.ctx.Err() == nil {
		oldErr = rt.forwardErr()
		live = map[netip.AddrPort]portfwd.Status{}
		for _, s := range rt.fwd.Status() {
			live[s.HostAddr()] = s
		}
	}
	out := make([]PortStatus, 0, len(ports))
	for _, p := range ports {
		out = append(out, portStatusOf(name, p, live, oldErr))
	}
	return out
}

// portStatusOf returns the status of the port p of sandbox name. live has
// the states of the Forwarder by host address, or is nil when the sandbox
// does not run. oldErr is not nil when the guest agent cannot forward
// ports.
func portStatusOf(name string, p portfwd.Mapping, live map[netip.AddrPort]portfwd.Status, oldErr *Error) PortStatus {
	ps := PortStatus{Mapping: p, Sandbox: name, State: portfwd.StateStopped}
	if oldErr != nil {
		ps.State, ps.Error, ps.Hint = portfwd.StateFailed, oldErr.Message, oldErr.Hint
		return ps
	}
	s, ok := live[p.HostAddr()]
	if !ok || !s.SameAs(p) {
		return ps
	}
	ps.State, ps.Connections = s.State, s.Connections
	if s.State == portfwd.StateFailed {
		ps.Error, ps.Hint = portErrMessage(s.Err)
	}
	return ps
}

// freePortTries is the number of host ports that a publish tries when
// another program takes a port that the daemon selected before the daemon
// opens its listener.
const freePortTries = 5

// publishOptions change a publish.
type publishOptions struct {
	// check binds the host port of a stopped sandbox one time, so that a
	// port that another program uses fails now and not at the next start.
	check bool
	// auto, when it is not nil, is the runtime that publishes the port
	// itself, because a program in the guest listens on it (portwatch.go).
	// The publish sets portfwd.Mapping.Auto, and fails when the runtime
	// stops.
	auto *runtime
}

// publishPortMapping publishes the port p of a sandbox. With the host port
// 0, it selects a free host port, unless the guest port has a host port on
// the same host address already. The caller does not hold a lock.
func (m *manager) publishPortMapping(ctx context.Context, key string, p portfwd.Mapping, o publishOptions) (PortStatus, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return PortStatus{}, xerr
	}
	p, err := validatePublish(p)
	if err != nil {
		return PortStatus{}, portError(err)
	}
	p.Auto = o.auto != nil

	// Ask the guest agent for its features before the lock, because the
	// call can wait for the guest. The runtime keeps the answer.
	m.mu.Lock()
	rt := e.rt
	m.mu.Unlock()
	if rt != nil {
		rt.probeForward(ctx, guestDialTimeout)
	}

	e.portsMu.Lock()
	defer e.portsMu.Unlock()
	m.mu.Lock()
	if e.gone {
		m.mu.Unlock()
		return PortStatus{}, errNotFound(key)
	}
	id, name, state := e.sb.ID, e.sb.Name, e.sb.State
	if p.HostPort == 0 {
		if i := slices.IndexFunc(e.sb.Ports, p.SameGuest); i >= 0 {
			p = e.sb.Ports[i]
			p.Auto = false
		}
	}
	old := e.sb.Ports
	at := slices.IndexFunc(old, p.SameAs)
	known := at >= 0
	// A publish of the user keeps a port that the daemon published itself.
	kept := known && old[at].Auto && !p.Auto
	if kept {
		e.sb.Ports = slices.Clone(old)
		e.sb.Ports[at].Auto = false
	}
	if known {
		p.Auto = e.sb.Ports[at].Auto
	}
	rt = e.rt
	m.mu.Unlock()
	if kept {
		if err := m.save(e); err != nil {
			m.mu.Lock()
			e.sb.Ports = old
			m.mu.Unlock()
			return PortStatus{}, newError(CodeInternal, "Try again.", "cannot save the published port of sandbox %s: %s", name, cleanText(err.Error(), maxErrText))
		}
	}
	// A publish during a create is accepted: the rollback of a create
	// that fails releases the address (releasePorts).
	if state == StateRemoving {
		return PortStatus{}, newError(CodeConflict, "", "sandbox %s is being removed", name)
	}
	if rt != nil && rt.ctx.Err() != nil {
		// The sessions stop. The port opens at the next start.
		rt = nil
	}
	if o.auto != nil && rt != o.auto {
		return PortStatus{}, errNotRunning(name)
	}
	owner := portfwd.Owner{ID: id, Name: name}
	if known {
		return m.reopenPort(ctx, rt, owner, p)
	}

	st := PortStatus{Sandbox: name, State: portfwd.StateStopped}
	for try := 1; ; try++ {
		if st.Mapping, err = m.reservePort(ctx, owner, p, o.check && rt == nil || o.auto != nil); err != nil {
			return PortStatus{}, portError(err)
		}
		if rt == nil {
			break
		}
		oldErr := rt.forwardErr()
		err := m.openPort(ctx, rt, st.Mapping, oldErr)
		if err == nil {
			st = portStatusOf(name, st.Mapping, rt.liveStatus(), oldErr)
			break
		}
		if errors.Is(err, portfwd.ErrClosed) && o.auto == nil {
			// The sessions stop. The port opens at the next start.
			break
		}
		// Nothing is stored. The Forwarder keeps a failed bind, so remove
		// it. Keep a mapping of the Forwarder that Open refused, for
		// example a transient one.
		if s, ok := rt.liveStatus()[st.HostAddr()]; ok && s.SameAs(st.Mapping) {
			rt.fwd.Close(st.HostIP, st.HostPort)
		}
		m.portReg.Release(id, st.HostIP, st.HostPort)
		if p.HostPort == 0 && portfwd.InUse(err) && try < freePortTries {
			// Another program was faster. Select another port.
			continue
		}
		return PortStatus{}, portError(err)
	}
	rec := st.Mapping
	m.mu.Lock()
	old = e.sb.Ports
	ports := append(slices.Clone(old), rec)
	sortPorts(ports)
	e.sb.Ports = ports
	m.mu.Unlock()
	if err := m.save(e); err != nil {
		m.mu.Lock()
		e.sb.Ports = old
		m.mu.Unlock()
		if rt != nil {
			rt.fwd.Close(rec.HostIP, rec.HostPort)
		}
		m.portReg.Release(id, rec.HostIP, rec.HostPort)
		return PortStatus{}, newError(CodeInternal, "Try again.", "cannot save the published port of sandbox %s: %s", name, cleanText(err.Error(), maxErrText))
	}
	m.log.Info("port published", "sandbox", name, "port", rec.String(), "state", string(st.State))
	m.publishPort(name, rec, string(st.State), st.Error)
	return st, nil
}

// reopenPort returns the status of the port p, which the sandbox owner
// publishes already. When rt is not nil, it tries the bind of a failed port
// again. The caller holds portsMu of the entry.
func (m *manager) reopenPort(ctx context.Context, rt *runtime, owner portfwd.Owner, p portfwd.Mapping) (PortStatus, error) {
	rec, _, err := m.portReg.Reserve(owner, p)
	if err != nil {
		return PortStatus{}, portError(err)
	}
	rec.Auto = p.Auto
	st := PortStatus{Mapping: rec, Sandbox: owner.Name, State: portfwd.StateStopped}
	if rt == nil {
		return st, nil
	}
	oldErr := rt.forwardErr()
	before := portStatusOf(owner.Name, rec, rt.liveStatus(), oldErr).State
	switch err := m.openPort(ctx, rt, rec, oldErr); {
	case errors.Is(err, portfwd.ErrClosed):
		// The sessions stop. The port opens at the next start.
	case err != nil:
		// The record stays, in the failed state.
		msg, _ := portErrMessage(err)
		m.publishPort(owner.Name, rec, string(portfwd.StateFailed), msg)
		return PortStatus{}, portError(err)
	default:
		st = portStatusOf(owner.Name, rec, rt.liveStatus(), oldErr)
	}
	if st.State != before {
		m.publishPort(owner.Name, rec, string(st.State), st.Error)
	}
	return st, nil
}

// validatePublish checks a port of a publish or of a create, and returns it
// in its normal form (portfwd.Mapping.Validate). The host port 0 stays 0.
// The registry sets the time of the publish.
func validatePublish(p portfwd.Mapping) (portfwd.Mapping, error) {
	free := p.HostPort == 0
	if free {
		p.HostPort = 1 // for the check of the other fields
	}
	p, err := p.Validate()
	if err != nil {
		return portfwd.Mapping{}, err
	}
	if free {
		p.HostPort = 0
	}
	p.CreatedAt = time.Time{}
	return p, nil
}

// reservePort records the port p for the sandbox owner in the registry.
// With the host port 0, it selects a free host port. With check, it also
// makes sure that no other program uses the host port. On an error, the
// registry does not have the port.
func (m *manager) reservePort(ctx context.Context, owner portfwd.Owner, p portfwd.Mapping, check bool) (portfwd.Mapping, error) {
	if p.HostPort == 0 {
		return m.portReg.ReserveFree(ctx, owner, p, m.portListen)
	}
	rec, known, err := m.portReg.Reserve(owner, p)
	if err != nil || known || !check {
		return rec, err
	}
	if err := portfwd.CheckFree(ctx, rec, m.portListen); err != nil {
		m.portReg.Release(owner.ID, rec.HostIP, rec.HostPort)
		return portfwd.Mapping{}, err
	}
	return rec, nil
}

// checkCreatePorts checks the ports of a create request, and returns them
// in their normal form. The ports with a host port come first, so that a
// free host port never takes the host port of another port.
func checkCreatePorts(ports []portfwd.Mapping) ([]portfwd.Mapping, *Error) {
	if len(ports) > portfwd.MaxMappings {
		return nil, errInvalid("", "too many ports: %d (the limit is %d)", len(ports), portfwd.MaxMappings)
	}
	var fixed, free []portfwd.Mapping
	for _, p := range ports {
		v, err := validatePublish(p)
		switch {
		case err != nil:
			return nil, portError(err)
		case v.HostPort == 0:
			free = append(free, v)
		default:
			fixed = append(fixed, v)
		}
	}
	return append(fixed, free...), nil
}

// reserveCreatePorts records the ports of a new sandbox in the registry and
// in the entry e, before the create pulls the template. So a host port that
// is in use fails the create at once. ports come from checkCreatePorts.
// With check, no other program can use a host port. On an error, the
// registry has no port of the sandbox. Nobody else changes the ports of e.
func (m *manager) reserveCreatePorts(ctx context.Context, e *entry, ports []portfwd.Mapping, check bool) *Error {
	if len(ports) == 0 {
		return nil
	}
	e.portsMu.Lock()
	defer e.portsMu.Unlock()
	m.mu.Lock()
	owner := portfwd.Owner{ID: e.sb.ID, Name: e.sb.Name}
	m.mu.Unlock()
	var out []portfwd.Mapping
	for _, p := range ports {
		same := p.SameAs
		if p.HostPort == 0 {
			same = p.SameGuest
		}
		if slices.ContainsFunc(out, same) {
			continue
		}
		rec, err := m.reservePort(ctx, owner, p, check)
		if err != nil {
			m.portReg.ReleaseAll(owner.ID)
			return portError(err)
		}
		out = append(out, rec)
	}
	sortPorts(out)
	m.mu.Lock()
	e.sb.Ports = out
	m.mu.Unlock()
	return nil
}

// publishMissing publishes the ports of a create request that found the
// sandbox e. The ports that e has already stay. ports come from
// checkCreatePorts. With check, no other program can use the host port of a
// stopped sandbox.
func (m *manager) publishMissing(ctx context.Context, e *entry, ports []portfwd.Mapping, check bool) error {
	m.mu.Lock()
	id := e.sb.ID
	m.mu.Unlock()
	for _, p := range ports {
		if _, err := m.publishPortMapping(ctx, id, p, publishOptions{check: check}); err != nil {
			return err
		}
	}
	return nil
}

// openPort opens the listener of the port p in the runtime rt, unless the
// guest agent cannot forward ports (oldErr is not nil). The caller holds
// portsMu of the entry.
func (m *manager) openPort(ctx context.Context, rt *runtime, p portfwd.Mapping, oldErr *Error) error {
	if oldErr != nil {
		return nil
	}
	return rt.fwd.Open(ctx, p)
}

// unpublishPortMapping removes the published ports of a sandbox on
// hostPort and, when hostIP is not nil, on that host address only. It
// returns the number of ports that it removed.
func (m *manager) unpublishPortMapping(_ context.Context, key string, hostIP *netip.Addr, hostPort uint16) (int, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return 0, xerr
	}
	if hostPort == 0 {
		return 0, errInvalid("Give a host port from 1 to 65535.", "host port 0 is not correct")
	}
	var want netip.Addr
	if hostIP != nil {
		v, err := portfwd.Mapping{HostIP: *hostIP, HostPort: hostPort, GuestPort: 1}.Validate()
		if err != nil {
			return 0, portError(err)
		}
		want = v.HostIP
	}

	n, err := m.removePorts(e, matchHost(want, hostPort), func(name string) *Error {
		what := fmt.Sprintf("host port %d", hostPort)
		if hostIP != nil {
			what = netip.AddrPortFrom(want, hostPort).String()
		}
		return newError(CodeNotFound, "List the published ports with: sandpit port ls "+name,
			"sandbox %s has no published port on %s", name, what)
	})
	return n, err
}

// removePorts removes the published ports of e that match, and returns
// their number. When no port matches, it returns the error of none. A nil
// none is the call of the daemon itself: then no match is not an error, and
// ports.auto_publish can publish the guest port again.
func (m *manager) removePorts(e *entry, match func(portfwd.Mapping) bool, none func(name string) *Error) (int, error) {
	e.portsMu.Lock()
	defer e.portsMu.Unlock()
	m.mu.Lock()
	id, name, rt := e.sb.ID, e.sb.Name, e.rt
	if e.gone {
		m.mu.Unlock()
		if none == nil {
			return 0, nil
		}
		return 0, errNotFound(name)
	}
	old := e.sb.Ports
	var keep, removed []portfwd.Mapping
	for _, p := range old {
		if match(p) {
			removed = append(removed, p)
		} else {
			keep = append(keep, p)
		}
	}
	if len(removed) > 0 {
		e.sb.Ports = keep
	}
	m.mu.Unlock()
	if len(removed) == 0 {
		if none == nil {
			return 0, nil
		}
		return 0, none(name)
	}
	if err := m.save(e); err != nil {
		m.mu.Lock()
		if !e.gone {
			e.sb.Ports = old
		}
		m.mu.Unlock()
		return 0, newError(CodeInternal, "Try again.", "cannot save the published ports of sandbox %s: %s", name, cleanText(err.Error(), maxErrText))
	}
	for _, p := range removed {
		if rt != nil {
			rt.fwd.Close(p.HostIP, p.HostPort)
			if p.Auto && none != nil {
				rt.setAutoPortOff(p.GuestPort)
			}
		}
		m.portReg.Release(id, p.HostIP, p.HostPort)
		m.log.Info("port removed", "sandbox", name, "port", p.String())
		m.publishPort(name, p, portRemoved, "")
	}
	return len(removed), nil
}

// releasePorts releases the host addresses of a removed sandbox and sends
// a removed event for each port.
func (m *manager) releasePorts(e *entry, id, name string) {
	e.portsMu.Lock()
	released := m.portReg.ReleaseAll(id)
	e.portsMu.Unlock()
	for _, p := range released {
		m.publishPort(name, p, portRemoved, "")
	}
}

// newForwarder makes the Forwarder of a runtime.
func (rt *runtime) newForwarder() *portfwd.Forwarder {
	m, name := rt.m, rt.name
	return portfwd.NewForwarder(rt, portfwd.Options{
		Listen: m.portListen,
		Logger: m.log.With("sandbox", name),
		// OnFailure runs on the accept goroutine of the listener. It
		// takes no lock that a caller of Close can hold.
		OnFailure: func(s portfwd.Status) {
			if s.Transient {
				return
			}
			msg, _ := portErrMessage(s.Err)
			m.publishPort(name, s.Mapping, string(portfwd.StateFailed), msg)
		},
	})
}

// liveStatus returns the states of the Forwarder by host address.
func (rt *runtime) liveStatus() map[netip.AddrPort]portfwd.Status {
	live := map[netip.AddrPort]portfwd.Status{}
	for _, s := range rt.fwd.Status() {
		live[s.HostAddr()] = s
	}
	return live
}

// openPorts opens the listeners of the published ports of a sandbox that
// starts. It first asks the guest agent for its features. A bind failure
// gives the state failed and an event, and does not stop the start.
func (rt *runtime) openPorts() {
	m, e := rt.m, rt.e
	// Read the ports under portsMu. A publish that holds portsMu can have
	// read the entry before the start set e.rt. It then stores the port
	// with no listener, and this function must see that port.
	e.portsMu.Lock()
	m.mu.Lock()
	has := len(e.sb.Ports) > 0
	m.mu.Unlock()
	e.portsMu.Unlock()
	if !has {
		return
	}
	rt.probeForward(rt.ctx, guestLimitedTimeout)

	e.portsMu.Lock()
	defer e.portsMu.Unlock()
	m.mu.Lock()
	current := e.rt == rt && !e.gone
	ports := slices.Clone(e.sb.Ports)
	name := e.sb.Name
	m.mu.Unlock()
	if !current || rt.ctx.Err() != nil {
		return
	}
	oldErr := rt.forwardErr()
	for _, p := range ports {
		err := m.openPort(rt.ctx, rt, p, oldErr)
		switch {
		case oldErr != nil:
			m.publishPort(name, p, string(portfwd.StateFailed), oldErr.Message)
		case errors.Is(err, portfwd.ErrClosed):
			return
		case err != nil:
			msg, _ := portErrMessage(err)
			m.log.Warn("cannot open a published port", "sandbox", name, "port", p.String(), "err", msg)
			m.publishPort(name, p, string(portfwd.StateFailed), msg)
		default:
			m.publishPort(name, p, string(portfwd.StateListening), "")
		}
	}
}

// closePorts closes all listeners and connections of the runtime, removes
// the auto ports (portwatch.go), and sends a stopped event for each other
// published port. The sessions of the runtime stop.
func (rt *runtime) closePorts() {
	m, e := rt.m, rt.e
	e.portsMu.Lock()
	defer e.portsMu.Unlock()
	rt.fwd.CloseAll()
	auto := m.dropAutoPorts(e)
	m.mu.Lock()
	ports := slices.Clone(e.sb.Ports)
	name, gone := e.sb.Name, e.gone
	m.mu.Unlock()
	if gone {
		return
	}
	for _, p := range auto {
		m.publishPort(name, p, portRemoved, "")
	}
	for _, p := range ports {
		m.publishPort(name, p, string(portfwd.StateStopped), "")
	}
}

// disablePorts closes the listeners of a runtime whose guest agent cannot
// forward ports, and sends a failed event for each one.
func (rt *runtime) disablePorts() {
	m, e := rt.m, rt.e
	oldErr := rt.forwardErr()
	if oldErr == nil {
		return
	}
	m.log.Warn("the guest agent does not support port forwarding; restart the sandbox to use port forwarding", "sandbox", rt.name)
	e.portsMu.Lock()
	defer e.portsMu.Unlock()
	if rt.ctx.Err() != nil {
		return
	}
	for _, s := range rt.fwd.Status() {
		rt.fwd.Close(s.HostIP, s.HostPort)
		if !s.Transient {
			m.publishPort(rt.name, s.Mapping, string(portfwd.StateFailed), oldErr.Message)
		}
	}
}

// forwardErr returns errOldGuest when the guest agent cannot forward
// ports, or nil.
func (rt *runtime) forwardErr() *Error {
	rt.fmu.Lock()
	defer rt.fmu.Unlock()
	return rt.fwdErr
}

// markNoForward records that the guest agent cannot forward ports. The
// first call closes the open listeners in the background.
func (rt *runtime) markNoForward() *Error {
	rt.fmu.Lock()
	first := rt.fwdErr == nil
	if first {
		rt.fwdErr = errOldGuest(rt.name)
	}
	xerr := rt.fwdErr
	rt.fmu.Unlock()
	if first {
		rt.m.goBackground(rt.disablePorts)
	}
	return xerr
}

// probeForward makes the forward session, so that the runtime knows the
// features of the guest agent. It waits up to timeout. An error other than
// an old guest agent changes nothing: a later connection tries again.
func (rt *runtime) probeForward(ctx context.Context, timeout time.Duration) {
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if _, err := rt.forwardClient(pctx); err != nil && rt.forwardErr() == nil && rt.ctx.Err() == nil {
		rt.m.log.Debug("cannot open the forward session of the guest agent", "sandbox", rt.name, "err", cleanText(err.Error(), maxErrText))
	}
}

// forwardClient returns the client of the forward session, and makes a new
// one when the old one is done. It returns when ctx ends. It returns
// errOldGuest when the hello answer of the guest agent does not list
// guestproto.FeaturePortForward.
func (rt *runtime) forwardClient(ctx context.Context) (*guestproto.Client, error) {
	select {
	case rt.fdial <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-rt.ctx.Done():
		return nil, backend.ErrNotRunning
	}
	defer func() { <-rt.fdial }()
	rt.fmu.Lock()
	switch {
	case rt.ctx.Err() != nil:
		rt.fmu.Unlock()
		return nil, backend.ErrNotRunning
	case rt.fwdErr != nil:
		xerr := rt.fwdErr
		rt.fmu.Unlock()
		return nil, xerr
	case rt.fc != nil:
		select {
		case <-rt.fc.Done():
			rt.fc.Close()
			rt.fc = nil
		default:
			c := rt.fc
			rt.fmu.Unlock()
			return c, nil
		}
	}
	rt.fmu.Unlock()

	// The dial stops when ctx ends and when the sessions stop.
	dctx, cancel := context.WithTimeout(ctx, guestDialTimeout)
	defer cancel()
	stop := context.AfterFunc(rt.ctx, cancel)
	defer stop()
	conn, err := rt.drv.DialGuest(dctx, rt.id)
	if err != nil {
		if rt.ctx.Err() != nil {
			return nil, backend.ErrNotRunning
		}
		return nil, err
	}
	type result struct {
		c     *guestproto.Client
		hello guestproto.Response
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		c, hello, err := guestproto.NewClientWithConfig(conn, guestproto.ClientConfig{MaxStreamWindow: forwardStreamWindow})
		ch <- result{c, hello, err}
	}()
	var r result
	select {
	case r = <-ch:
	case <-dctx.Done():
		conn.Close()
		if r := <-ch; r.c != nil {
			r.c.Close()
		}
		if rt.ctx.Err() != nil {
			return nil, backend.ErrNotRunning
		}
		return nil, dctx.Err()
	}
	if r.err != nil {
		// The error can have the error text of the guest answer.
		return nil, fmt.Errorf("cannot open the forward session: %s", cleanText(r.err.Error(), portErrText))
	}
	if !slices.Contains(r.hello.Features, guestproto.FeaturePortForward) {
		r.c.Close()
		return nil, rt.markNoForward()
	}
	rt.fmu.Lock()
	defer rt.fmu.Unlock()
	if rt.ctx.Err() != nil {
		r.c.Close()
		return nil, backend.ErrNotRunning
	}
	rt.fc = r.c
	return r.c, nil
}

// DialGuestPort opens a forward stream to TCP port port of the guest. It
// implements portfwd.Dialer for the Forwarder of the runtime. It returns
// when ctx ends. The error text can come from the guest; it goes through
// cleanText.
func (rt *runtime) DialGuestPort(ctx context.Context, port uint16) (portfwd.GuestConn, error) {
	c, err := rt.forwardClient(ctx)
	if err != nil {
		return nil, err
	}
	type result struct {
		st  net.Conn
		err error
	}
	ch := make(chan result, 1)
	go func() {
		// Client.Stream has no context. The deadline of the call and
		// the end of the session limit it.
		st, _, err := c.Stream(guestproto.Request{Op: guestproto.OpPortForward, GuestPort: port})
		ch <- result{st, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			if oldGuestText(r.err.Error()) {
				return nil, rt.markNoForward()
			}
			return nil, fmt.Errorf("guest port %d: %s", port, cleanText(r.err.Error(), portErrText))
		}
		return guestproto.NewForwardConn(r.st), nil
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.st != nil {
				r.st.Close()
			}
		}()
		return nil, ctx.Err()
	}
}

// errNoSSHServer tells that the guest agent has no SSH server: its hello
// answer does not list guestproto.FeatureSSHServer, or it does not know
// guestproto.OpSSHServe.
var errNoSSHServer = errors.New("the guest agent has no SSH server")

// DialGuestSSH opens a guest stream for one SSH connection
// (guestproto.OpSSHServe) on the forward session. After the OK answer of
// the guest agent, the stream carries the raw bytes of the SSH connection.
// It returns errNoSSHServer when the guest agent has no SSH server. It
// returns when ctx ends. The error text can come from the guest; it goes
// through cleanText. s holds the private host key: no error quotes it.
func (rt *runtime) DialGuestSSH(ctx context.Context, s guestproto.SSHServe) (net.Conn, error) {
	// The main session and the forward session talk to the same guest
	// agent, so the features of the main session tell if the guest agent
	// has an SSH server. A changed client gives one more try.
	features, err := rt.guestFeatures(ctx)
	if errors.Is(err, errGuestChanged) {
		features, err = rt.guestFeatures(ctx)
	}
	if err != nil {
		return nil, err
	}
	if !slices.Contains(features, guestproto.FeatureSSHServer) {
		return nil, errNoSSHServer
	}
	c, err := rt.forwardClient(ctx)
	if err != nil {
		return nil, err
	}
	type result struct {
		st  net.Conn
		err error
	}
	ch := make(chan result, 1)
	go func() {
		// Client.Stream has no context. The deadline of the call and
		// the end of the session limit it.
		st, _, err := c.Stream(guestproto.Request{Op: guestproto.OpSSHServe, SSH: &s})
		ch <- result{st, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			if oldGuestText(r.err.Error()) {
				return nil, errNoSSHServer
			}
			if rt.ctx.Err() != nil {
				return nil, backend.ErrNotRunning
			}
			return nil, fmt.Errorf("the SSH server of the guest agent refused the connection: %s", cleanText(r.err.Error(), portErrText))
		}
		return r.st, nil
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.st != nil {
				r.st.Close()
			}
		}()
		return nil, ctx.Err()
	}
}
