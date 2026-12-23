package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/portfwd"
)

// The handler of port@1 and host-port@1.
//
// port@1 publishes a port of the sandbox on the host. Prepare and Recreate
// publish each TCP port of the kits with Manager.PublishPort, on 127.0.0.1
// with a free host port that the daemon selects. A guest port that the
// sandbox already publishes keeps its mapping. The mapping is a normal
// published port: "sandpit port ls" shows it, each start opens it, and
// "sandpit port rm" removes it. Sandpit publishes only TCP ports. A UDP
// port gives an error, or a warning when each port@1 request is optional.
//
// host-port@1 makes a service on the loopback address of the host
// available on 127.0.0.1 in the sandbox (portfwd.Reverser). It needs no
// network rule: the connections do not go through the gateway. At each
// start, after the guest agent answers and before the install hooks and
// the startup hooks run (GuestReady), the daemon asks the guest agent to
// listen on each port. A guest port that another guest program uses
// stops the start. The host service does not have to run: a guest
// connection then fails, and a later one reaches the service when it
// runs. The host ports close when the sandbox stops.
//
// The daemon checks each guest connection before it connects to the
// host:
//
//   - the organisation policy must be valid and allow host-port@1
//     (policy.RuleOrgInvalid when it fails closed, ruleKitHostPortRemoved
//     when it denies the capability),
//   - the mapping must be in the approved permission surface of the kit
//     run that is active (KitState.Surface.HostPorts),
//   - the host address must not be a published port of a sandbox, so that
//     no route goes between sandboxes (policy.RulePublishedPort).
//
// Each connection and each UDP flow gives one audit record with the path
// type audit.PathHostPort: the decision, the host address and port, the
// byte counts and the duration. A record of a denied connection or of a
// connection that could not start has the rate limit of the gateway.

func init() { registerKitHandler(kitPortsHandler{}) }

// Rule IDs of the audit records of host ports.
const (
	// ruleKitHostPort allows a connection that the approved host-port@1
	// requests of the kits cover.
	ruleKitHostPort = "kit:host-port"
	// ruleKitHostPortRemoved denies a connection of a mapping that the
	// active kit run of the sandbox does not have.
	ruleKitHostPortRemoved = "kit:host-port-removed"
)

// kitPortTries is the number of free host ports that a port@1 publish
// tries before it fails.
const kitPortTries = 8

// kitReverseOpenTimeout limits the time to open one host port in the
// guest.
const kitReverseOpenTimeout = 30 * time.Second

// kitPortsHandler is the kit handler of port@1 and host-port@1.
type kitPortsHandler struct{}

func (kitPortsHandler) Types() []string {
	return []string{spec.CapabilityPort, spec.CapabilityHostPort}
}

func (kitPortsHandler) Prepare(ctx context.Context, kc *kitCreate) error {
	if _, err := kitReverseMappings(kc.tr, kc.sb.Name); err != nil {
		return err
	}
	return kc.m.publishKitPorts(ctx, kc)
}

// Recreate checks the host ports of the new kits, and publishes the new
// TCP ports. A port that the old kits published stays published.
func (kitPortsHandler) Recreate(ctx context.Context, kc *kitCreate, _ *kits.KitState) error {
	if _, err := kitReverseMappings(kc.tr, kc.sb.Name); err != nil {
		return err
	}
	return kc.m.publishKitPorts(ctx, kc)
}

// GuestReady opens the host ports in the guest (see kitGuestReady).
func (kitPortsHandler) GuestReady(ctx context.Context, kr *kitRun, rt *runtime) error {
	return kr.m.openKitHostPorts(ctx, kr, rt)
}

func (kitPortsHandler) Started(context.Context, *entry) error { return nil }

func (kitPortsHandler) Stopped(e *entry) { closeKitReverser(e, nil) }

func (kitPortsHandler) Removed(e *entry) { closeKitReverser(e, nil) }

// Recovered opens the host ports of a running sandbox again when a new
// daemon loads it. The runtime of the sandbox starts after the handlers
// (kitRecovered), so a goroutine waits for it.
func (kitPortsHandler) Recovered(_ context.Context, e *entry) error {
	// kitRecovered sets e.kitRun before it calls the handlers, in the same
	// goroutine.
	kr := e.kitRun
	if kr == nil || len(kr.tr.HostPorts) == 0 {
		return nil
	}
	m := kr.m
	m.goBackground(func() { m.recoverKitHostPorts(e, kr) })
	return nil
}

// kitGuestReadyHandler is an optional interface of a kitHandler.
// GuestReady runs at each start of a kit sandbox, after the guest agent
// answers and before the install hooks and the startup hooks. An error
// stops the start.
type kitGuestReadyHandler interface {
	GuestReady(ctx context.Context, kr *kitRun, rt *runtime) error
}

// kitGuestReady calls GuestReady of each handler of the kit run that has
// one.
func (m *manager) kitGuestReady(ctx context.Context, kr *kitRun, rt *runtime) error {
	for _, h := range kitHandlersFor(selectedTypes(kr.comp)) {
		gh, ok := h.(kitGuestReadyHandler)
		if !ok {
			continue
		}
		if err := gh.GuestReady(ctx, kr, rt); err != nil {
			return asError(err, CodeInternal)
		}
	}
	return nil
}

// kitReverseMappings converts the host-port@1 requests of tr, and checks
// them.
func kitReverseMappings(tr *kits.Translation, name string) ([]portfwd.ReverseMapping, error) {
	if tr == nil || len(tr.HostPorts) == 0 {
		return nil, nil
	}
	if len(tr.HostPorts) > portfwd.MaxReverseMappings {
		return nil, &Error{Code: CodeInvalid, Reason: ReasonKitTooLarge,
			Message: fmt.Sprintf("the kits of sandbox %s ask for %d host ports; the maximum is %d", name, len(tr.HostPorts), portfwd.MaxReverseMappings)}
	}
	out := make([]portfwd.ReverseMapping, 0, len(tr.HostPorts))
	for _, hp := range tr.HostPorts {
		if hp.Host < 1 || hp.Host > 65535 || hp.Container < 1 || hp.Container > 65535 {
			return nil, &Error{Code: CodeInvalid, Reason: ReasonKitInvalid,
				Message: fmt.Sprintf("the kits of sandbox %s ask for a host port that is not 1 to 65535", name)}
		}
		rm, err := portfwd.ReverseMapping{Proto: hp.Transport, GuestPort: uint16(hp.Container), HostPort: uint16(hp.Host), Family: hp.Family}.Validate()
		if err != nil {
			xerr := portError(err)
			return nil, &Error{Code: CodeInvalid, Reason: ReasonKitInvalid, Message: "the kits of sandbox " + name + ": " + xerr.Message, Hint: xerr.Hint}
		}
		for _, o := range out {
			if o.Proto == rm.Proto && o.GuestPort == rm.GuestPort && o != rm {
				return nil, &Error{Code: CodeInvalid, Reason: ReasonKitInvalid,
					Message: fmt.Sprintf("the kits of sandbox %s map the sandbox port %d/%s to two host ports", name, rm.GuestPort, rm.Proto)}
			}
		}
		// The kit library refuses this. The check stays, because the guest
		// listener of a host port takes the port that port@1 publishes.
		for _, p := range tr.Ports {
			if p.Container == int(rm.GuestPort) && p.Transport == rm.Proto {
				return nil, &Error{Code: CodeInvalid, Reason: ReasonKitInvalid,
					Message: fmt.Sprintf("the kits of sandbox %s publish the sandbox port %d/%s and also use it for a host port", name, rm.GuestPort, rm.Proto)}
			}
		}
		if !slices.Contains(out, rm) {
			out = append(out, rm)
		}
	}
	return out, nil
}

// publishKitPorts publishes the TCP ports of the port@1 requests of kc on
// 127.0.0.1, each with a free host port. A guest port that the sandbox
// already publishes keeps its mapping.
func (m *manager) publishKitPorts(ctx context.Context, kc *kitCreate) error {
	if kc.tr == nil || len(kc.tr.Ports) == 0 {
		return nil
	}
	name := kc.sb.Name
	var tcp []uint16
	var udp []string
	for _, p := range kc.tr.Ports {
		if p.Container < 1 || p.Container > 65535 {
			return &Error{Code: CodeInvalid, Reason: ReasonKitInvalid,
				Message: fmt.Sprintf("the kits of sandbox %s publish a port that is not 1 to 65535", name)}
		}
		if p.Transport == "udp" {
			udp = append(udp, fmt.Sprintf("%d/udp", p.Container))
			continue
		}
		if !slices.Contains(tcp, uint16(p.Container)) {
			tcp = append(tcp, uint16(p.Container))
		}
	}
	if len(udp) > 0 {
		what := fmt.Sprintf("the kits of sandbox %s publish the UDP port %s, but Sandpit publishes only TCP ports", name, udp[0])
		if !kitTypeOptional(kc.plan, kits.ShortType(spec.CapabilityPort)) {
			return &Error{Code: CodeUnavailable, Reason: ReasonKitCapabilityUnsupported, Message: what,
				Hint: "Use a kit that publishes TCP ports, or turn the capability off: --reject-capability port@1"}
		}
		m.addWarning(kc.e, "The "+what+". The request is optional, so the sandbox does not publish the UDP ports.")
	}
	for _, gp := range tcp {
		m.mu.Lock()
		known := slices.ContainsFunc(kc.e.sb.Ports, func(p portfwd.Mapping) bool { return p.GuestPort == gp })
		m.mu.Unlock()
		if known {
			continue
		}
		if err := m.publishKitPort(ctx, kc.sb.ID, gp); err != nil {
			xerr := asError(err, CodeInternal)
			return &Error{Code: xerr.Code, Reason: xerr.Reason, Hint: xerr.Hint,
				Message: fmt.Sprintf("cannot publish port %d of the kits of sandbox %s: %s", gp, name, xerr.Message)}
		}
	}
	return nil
}

// addWarning adds a warning to the sandbox of e once.
func (m *manager) addWarning(e *entry, w string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !slices.Contains(e.sb.Warnings, w) {
		e.sb.Warnings = append(e.sb.Warnings, w)
	}
}

// publishKitPort publishes guest port gp of the sandbox id on 127.0.0.1
// with a free host port. Another program can take the port between the
// check and the publish, so it tries other ports.
func (m *manager) publishKitPort(ctx context.Context, id string, gp uint16) error {
	var last error
	for range kitPortTries {
		hp, err := freeLoopbackPort()
		if err != nil {
			return newError(CodeUnavailable, "", "cannot find a free host port: %s", cleanText(err.Error(), maxErrText))
		}
		_, err = m.publishPortMapping(ctx, id, portfwd.Mapping{HostIP: portfwd.DefaultHostIP(), HostPort: hp, GuestPort: gp, Protocol: portfwd.ProtocolTCP})
		if err == nil {
			return nil
		}
		if asError(err, CodeInternal).Code != CodeConflict {
			return err
		}
		last = err
	}
	return last
}

// freeLoopbackPort returns a TCP port on 127.0.0.1 that no program uses
// now.
func freeLoopbackPort() (uint16, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	ap, err := netip.ParseAddrPort(ln.Addr().String())
	if err != nil {
		return 0, err
	}
	return ap.Port(), nil
}

// kitReverse is the Reverser of one start of a kit sandbox.
type kitReverse struct {
	kr *kitRun
	r  *portfwd.Reverser
	// stop removes the function that closes r when the manager stops.
	stop func() bool
}

// close closes the Reverser.
func (kv *kitReverse) close() {
	if kv.stop != nil {
		kv.stop()
	}
	kv.r.CloseAll()
}

// kitReversers holds the Reverser of each running kit sandbox with host
// ports.
var kitReversers = struct {
	mu sync.Mutex
	m  map[*entry]*kitReverse
}{m: make(map[*entry]*kitReverse)}

// setKitReverser records kv as the Reverser of e, and closes the old one.
func setKitReverser(e *entry, kv *kitReverse) {
	kitReversers.mu.Lock()
	old := kitReversers.m[e]
	kitReversers.m[e] = kv
	kitReversers.mu.Unlock()
	if old != nil {
		old.close()
	}
}

// closeKitReverser closes the Reverser of e. When kv is not nil, it closes
// the Reverser only when it is kv.
func closeKitReverser(e *entry, kv *kitReverse) {
	kitReversers.mu.Lock()
	cur := kitReversers.m[e]
	if cur == nil || (kv != nil && cur != kv) {
		kitReversers.mu.Unlock()
		return
	}
	delete(kitReversers.m, e)
	kitReversers.mu.Unlock()
	cur.close()
}

// kitReverserOf returns the Reverser of e, or nil.
func kitReverserOf(e *entry) *portfwd.Reverser {
	kitReversers.mu.Lock()
	defer kitReversers.mu.Unlock()
	if kv := kitReversers.m[e]; kv != nil {
		return kv.r
	}
	return nil
}

// kitReverseDialer opens the OpPortReverse calls of a sandbox on the
// runtime that runs it. A new runtime of the same start (the sessions
// start again) takes over the calls.
type kitReverseDialer struct {
	m *manager
	e *entry
}

func (d kitReverseDialer) ListenReverse(ctx context.Context, req guestproto.PortReverse) (net.Conn, error) {
	d.m.mu.Lock()
	rt := d.e.rt
	d.m.mu.Unlock()
	if rt == nil {
		return nil, backend.ErrNotRunning
	}
	return rt.listenReverse(ctx, req)
}

// listenReverse opens one OpPortReverse call on the forward session. It
// returns the stream after the first answer of the guest, which tells
// that the guest listens on the port. It returns when ctx ends. The error
// text can come from the guest; it goes through cleanText.
func (rt *runtime) listenReverse(ctx context.Context, req guestproto.PortReverse) (net.Conn, error) {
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
		// Client.Stream has no context. The deadline of the call and the
		// end of the session limit it.
		st, _, err := c.Stream(guestproto.Request{Op: guestproto.OpPortReverse, Reverse: &req})
		ch <- result{st, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			if rt.ctx.Err() != nil {
				return nil, backend.ErrNotRunning
			}
			return nil, errors.New(cleanText(r.err.Error(), portErrText))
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

// openKitHostPorts opens the host ports of the kit run kr in the guest of
// rt, and waits until the guest listens on each one. It replaces the
// Reverser of an earlier start.
func (m *manager) openKitHostPorts(ctx context.Context, kr *kitRun, rt *runtime) error {
	maps, err := kitReverseMappings(kr.tr, kr.sb.Name)
	if err != nil || len(maps) == 0 {
		return err
	}
	if err := checkGuestReverse(ctx, rt, kr.sb); err != nil {
		return err
	}
	kv := m.newKitReverser(kr)
	// The host ports close when the sandbox stops (Stopped) or the manager
	// stops.
	kv.stop = context.AfterFunc(m.ctx, func() { closeKitReverser(kr.e, kv) })
	setKitReverser(kr.e, kv)
	for _, rm := range maps {
		octx, cancel := context.WithTimeout(ctx, kitReverseOpenTimeout)
		err := kv.r.Open(octx, rm)
		timedOut := octx.Err() != nil
		cancel()
		if err != nil {
			closeKitReverser(kr.e, kv)
			if ctx.Err() != nil {
				return asError(ctx.Err(), CodeUnavailable)
			}
			if timedOut || errors.Is(err, portfwd.ErrClosed) {
				// The guest did not answer, or the sandbox stopped. This
				// is not a conflict on the port.
				return newError(CodeUnavailable, "Start the sandbox again: sandpit start "+kr.sb.Name,
					"sandbox %s cannot get the host port %s: the guest agent did not answer", kr.sb.Name, rm)
			}
			return &Error{Code: CodeConflict, Reason: ReasonKitCapabilityUnsupported,
				Message: fmt.Sprintf("sandbox %s cannot get the host port %s: %s", kr.sb.Name, rm, cleanText(err.Error(), maxErrText)),
				Hint:    "Stop the program in the sandbox that uses the port, or change the kit arguments, then start the sandbox again: sandpit start " + kr.sb.Name}
		}
	}
	m.log.Info("host ports open", "sandbox", kr.sb.Name, "ports", len(maps))
	return nil
}

// checkGuestReverse checks that the guest agent of rt serves
// guestproto.OpPortReverse.
func checkGuestReverse(ctx context.Context, rt *runtime, sb *Sandbox) error {
	cctx, cancel := context.WithTimeout(ctx, guestDialTimeout*3)
	defer cancel()
	for {
		features, err := rt.guestFeatures(cctx)
		if err == nil {
			if slices.Contains(features, guestproto.FeaturePortReverse) && slices.Contains(features, guestproto.FeaturePortForward) {
				return nil
			}
			return &Error{
				Code:    CodeUnavailable,
				Reason:  ReasonKitCapabilityUnsupported,
				Message: "the guest agent of sandbox " + sb.Name + " cannot give host ports to the sandbox (host-port@1)",
				Hint:    "Update Sandpit and its guest artefacts, then make the sandbox again: sandpit recreate " + sb.Name,
			}
		}
		if !errors.Is(err, errGuestChanged) || cctx.Err() != nil {
			return newError(CodeUnavailable, "", "cannot reach the guest agent of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
		}
	}
}

// newKitReverser makes the Reverser of the kit run kr.
func (m *manager) newKitReverser(kr *kitRun) *kitReverse {
	e, name, id := kr.e, kr.sb.Name, kr.sb.ID
	kv := &kitReverse{kr: kr}
	kv.r = portfwd.NewReverser(kitReverseDialer{m: m, e: e}, portfwd.ReverseOptions{
		Check:  func(rm portfwd.ReverseMapping, addr netip.AddrPort) error { return m.checkKitHostPort(kv, rm, addr) },
		Done:   func(res portfwd.ReverseResult) { m.auditHostPort(id, name, res) },
		Logger: m.log.With("sandbox", name),
	})
	return kv
}

// hostPortDenied is the error of a denied host port connection, with the
// rule ID of its audit record.
type hostPortDenied struct {
	rule   string
	reason string
}

func (d *hostPortDenied) Error() string { return d.reason }

// checkKitHostPort decides on one guest connection of the mapping rm to
// the host address addr (portfwd.ReverseOptions.Check).
func (m *manager) checkKitHostPort(kv *kitReverse, rm portfwd.ReverseMapping, addr netip.AddrPort) error {
	// A host port does not go through the gateway, so the organisation
	// policy applies here, to each connection. As in the gateway, a policy
	// that is not valid or expired denies all traffic of a running
	// sandbox. A policy that denies host-port@1 now also denies it.
	if oc := m.orgConstraints(); !oc.KitCapabilityAllowed(spec.CapabilityHostPort) {
		if oc.FailClosed() {
			return &hostPortDenied{rule: policy.RuleOrgInvalid,
				reason: "The organisation policy is not valid or expired, so Sandpit denies all network traffic, also to the host port " + rm.String() + ". Ask your administrator."}
		}
		return &hostPortDenied{rule: ruleKitHostPortRemoved,
			reason: "The organisation policy does not allow host-port@1, so Sandpit denies the host port " + rm.String() + ". Ask your administrator."}
	}
	m.mu.Lock()
	active := kv.kr.e.kitRun == kv.kr
	m.mu.Unlock()
	if !active || kv.kr.state == nil || !slices.Contains(kv.kr.state.Surface.HostPorts, rm.String()) {
		return &hostPortDenied{rule: ruleKitHostPortRemoved,
			reason: "The approved permissions of the kits of the sandbox do not have the host port " + rm.String() + "."}
	}
	if rm.Proto == guestproto.ReverseTCP && m.portReg != nil {
		if owner, ok := m.portReg.Lookup(addr.Addr(), addr.Port()); ok {
			return &hostPortDenied{rule: policy.RulePublishedPort,
				reason: fmt.Sprintf("The host address %s is a published port of sandbox %s. A host port cannot connect two sandboxes.", addr, cleanText(owner, 64))}
		}
	}
	// The TLS listener of the daemon is TCP. As in the gateway, no
	// approval opens it to a sandbox.
	if rm.Proto == guestproto.ReverseTCP && m.reservedPort != nil && m.reservedPort(addr.Addr(), addr.Port()) {
		return &hostPortDenied{rule: policy.RuleDaemonAPI,
			reason: fmt.Sprintf("%s is the TLS listener of the Sandpit daemon. A sandbox cannot connect to the API of the Sandpit daemon.", addr)}
	}
	return nil
}

// hostPortAuditor writes the audit record of a host port connection. The
// gateway implements it.
type hostPortAuditor interface {
	AuditHostPort(sandboxID string, r audit.Record, failed bool)
}

// auditHostPort writes the audit record of one host port connection or
// UDP flow of the sandbox with the ID id and the name name.
func (m *manager) auditHostPort(id, name string, res portfwd.ReverseResult) {
	a, ok := m.gw.(hostPortAuditor)
	if !ok {
		return
	}
	r, failed := hostPortRecord(name, res)
	a.AuditHostPort(id, r, failed)
}

// hostPortRecord returns the audit record of res, and tells if the
// connection could not start. The record has no data of the connection.
func hostPortRecord(name string, res portfwd.ReverseResult) (audit.Record, bool) {
	r := audit.Record{
		Sandbox:       name,
		Port:          res.Mapping.HostPort,
		PathType:      audit.PathHostPort,
		Decision:      string(policy.Allow),
		RuleID:        ruleKitHostPort,
		BytesSent:     res.BytesToHost,
		BytesReceived: res.BytesToGuest,
		DurationMS:    res.Duration.Milliseconds(),
	}
	ip := res.Addr.Addr()
	if !ip.IsValid() {
		ip = netip.AddrFrom4([4]byte{127, 0, 0, 1})
		if res.Mapping.Family == portfwd.FamilyIPv6 {
			ip = netip.IPv6Loopback()
		}
	}
	r.Host, r.IP = ip.String(), ip.String()
	var denied *hostPortDenied
	switch {
	case errors.As(res.Denied, &denied):
		r.Decision, r.RuleID, r.Reason = string(policy.Deny), denied.rule, denied.reason
		return r, false
	case res.Denied != nil:
		r.Decision, r.RuleID = string(policy.Deny), ruleKitHostPortRemoved
		r.Reason = cleanText(res.Denied.Error(), 500)
		return r, false
	case res.Failed != "":
		r.Reason = cleanText(fmt.Sprintf("The host port %s is allowed, but the connection could not start: %s.", res.Mapping, res.Failed), 500)
		return r, true
	}
	r.Reason = cleanText(fmt.Sprintf("The kits of the sandbox have the host port %s.", res.Mapping), 500)
	return r, false
}

// recoverKitHostPorts opens the host ports of the kit run kr again after a
// restart of the daemon. It waits until the runtime of the sandbox starts,
// and stops when the sandbox stops or the manager closes.
func (m *manager) recoverKitHostPorts(e *entry, kr *kitRun) {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		m.mu.Lock()
		rt, cur, gone := e.rt, e.kitRun, e.gone
		m.mu.Unlock()
		if gone || cur != kr || m.ctx.Err() != nil {
			return
		}
		if rt != nil {
			m.reopenKitHostPorts(e, kr)
			return
		}
		if time.Now().After(deadline) {
			m.log.Warn("the host ports of a running sandbox did not open again: the guest sessions did not start", "sandbox", kr.sb.Name)
			return
		}
		select {
		case <-m.ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// reopenKitHostPorts is the part of recoverKitHostPorts that opens the
// host ports. It holds the operation lock of e, so that a stop and a new
// start of the sandbox cannot run at the same time. When the sandbox
// stopped, or a start already opened the host ports of kr, it does
// nothing.
func (m *manager) reopenKitHostPorts(e *entry, kr *kitRun) {
	if err := lockEntry(m.ctx, e); err != nil {
		return
	}
	defer unlockEntry(e)
	m.mu.Lock()
	rt, cur, gone := e.rt, e.kitRun, e.gone
	m.mu.Unlock()
	if gone || cur != kr || rt == nil {
		return
	}
	kitReversers.mu.Lock()
	kv := kitReversers.m[e]
	kitReversers.mu.Unlock()
	if kv != nil && kv.kr == kr {
		return
	}
	if err := m.openKitHostPorts(m.ctx, kr, rt); err != nil {
		m.log.Warn("cannot open the host ports of a running sandbox again", "sandbox", kr.sb.Name, "err", asError(err, CodeInternal).Message)
	}
}
