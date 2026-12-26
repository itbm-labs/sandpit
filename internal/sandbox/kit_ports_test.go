package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/portfwd"
)

// portCap returns a port@1 request with the config p.
func portCap(t *testing.T, p spec.Port, optional bool) spec.Capability {
	t.Helper()
	c, err := spec.CapabilityWithConfig(kitCap(t, "port@1", optional), p)
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// hostPortCap returns a host-port@1 request with the config p.
func hostPortCap(t *testing.T, p spec.HostPort) spec.Capability {
	t.Helper()
	c, err := spec.CapabilityWithConfig(kitCap(t, "host-port@1", false), p)
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// hostPortAudit is one call of AuditHostPort.
type hostPortAudit struct {
	id     string
	r      audit.Record
	failed bool
}

// auditGateway is the fake gateway with AuditHostPort.
type auditGateway struct {
	*fakeGateway
	mu   sync.Mutex
	recs []hostPortAudit
	ch   chan hostPortAudit
}

func newAuditGateway(g *fakeGateway) *auditGateway {
	return &auditGateway{fakeGateway: g, ch: make(chan hostPortAudit, 64)}
}

func (g *auditGateway) AuditHostPort(id string, r audit.Record, failed bool) {
	a := hostPortAudit{id, r, failed}
	g.mu.Lock()
	g.recs = append(g.recs, a)
	g.mu.Unlock()
	g.ch <- a
}

// next waits for the next audit record.
func (g *auditGateway) next(t *testing.T) hostPortAudit {
	t.Helper()
	select {
	case a := <-g.ch:
		return a
	case <-time.After(10 * time.Second):
		t.Fatal("no audit record")
		return hostPortAudit{}
	}
}

// reverseCall is one OpPortReverse call that the fake guest answered with
// the first OK Response.
type reverseCall struct {
	req  guestproto.PortReverse
	st   net.Conn
	done chan struct{}
}

// setReverseGuest makes the guest of the sandbox id serve OpPortReverse.
// refuse, when it is not nil, gives the error of a call. The test gets the
// open calls from the channel. The cleanup ends them.
func (te *testEnv) setReverseGuest(id string, refuse func(guestproto.PortReverse) string) <-chan *reverseCall {
	te.t.Helper()
	g := te.setKitGuest(id, nil)
	calls := make(chan *reverseCall, 64)
	quit := make(chan struct{})
	te.t.Cleanup(func() { close(quit) })
	g.mu.Lock()
	for _, f := range []string{guestproto.FeaturePortReverse, guestproto.FeaturePortForward} {
		if !slices.Contains(g.features, f) {
			g.features = append(g.features, f)
		}
	}
	g.reverse = func(req guestproto.Request, st net.Conn) {
		if refuse != nil {
			if msg := refuse(*req.Reverse); msg != "" {
				_ = guestproto.WriteJSON(st, guestproto.Response{Error: msg})
				return
			}
		}
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
		c := &reverseCall{req: *req.Reverse, st: st, done: make(chan struct{})}
		calls <- c
		// The fake guest closes the stream when Serve returns.
		select {
		case <-c.done:
		case <-quit:
		}
	}
	g.mu.Unlock()
	return calls
}

// nextReverse waits for the next call.
func nextReverse(t *testing.T, calls <-chan *reverseCall) *reverseCall {
	t.Helper()
	select {
	case c := <-calls:
		t.Cleanup(func() {
			select {
			case <-c.done:
			default:
				close(c.done)
			}
		})
		return c
	case <-time.After(10 * time.Second):
		t.Fatal("no OpPortReverse call")
		return nil
	}
}

// hostEcho starts a TCP echo server on 127.0.0.1 and returns its port.
func hostEcho(t *testing.T) uint16 {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

// TestKitPortsTypesClaimed checks that the daemon claims port@1 and
// host-port@1.
func TestKitPortsTypesClaimed(t *testing.T) {
	for _, typ := range []string{"port@1", "host-port@1"} {
		full, err := kits.FullType(typ)
		if err != nil {
			t.Fatal(err)
		}
		if hs := kitHandlersFor(map[string]bool{full: true}); len(hs) != 1 {
			t.Errorf("%d handlers claim %s, want 1", len(hs), typ)
		}
	}
}

func TestKitReverseMappings(t *testing.T) {
	if m, err := kitReverseMappings(nil, "box"); m != nil || err != nil {
		t.Fatalf("nil translation: %v, %v", m, err)
	}
	tr := &kits.Translation{HostPorts: []kits.HostPortRequest{
		{Host: 5432, Container: 15432, Transport: "tcp", Family: "ipv4"},
		{Host: 5432, Container: 15432, Transport: "tcp", Family: "ipv4"},
		{Host: 5432, Container: 15433, Transport: "tcp", Family: "dual"},
		{Host: 53, Container: 15432, Transport: "udp", Family: "ipv6"},
	}}
	got, err := kitReverseMappings(tr, "box")
	if err != nil {
		t.Fatal(err)
	}
	want := []portfwd.ReverseMapping{
		{Proto: "tcp", GuestPort: 15432, HostPort: 5432, Family: "ipv4"},
		{Proto: "tcp", GuestPort: 15433, HostPort: 5432, Family: "dual"},
		{Proto: "udp", GuestPort: 15432, HostPort: 53, Family: "ipv6"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("mappings %v, want %v", got, want)
	}
	// The form of the mappings is the form of the permission surface.
	surface := spec.SurfaceOf(&spec.Descriptor{Capabilities: []spec.Capability{
		hostPortCap(t, spec.HostPort{Host: 5432, Container: 15432}),
		hostPortCap(t, spec.HostPort{Host: 5432, Container: 15433, Family: "dual"}),
		hostPortCap(t, spec.HostPort{Host: 53, Container: 15432, Transport: "udp", Family: "ipv6"}),
	}})
	for _, m := range got {
		if !slices.Contains(surface.HostPorts, m.String()) {
			t.Errorf("%s is not in the surface %q", m, surface.HostPorts)
		}
	}

	for _, tc := range []struct {
		name   string
		tr     *kits.Translation
		reason string
		text   string
	}{
		{"conflict", &kits.Translation{HostPorts: []kits.HostPortRequest{
			{Host: 1, Container: 80, Transport: "tcp", Family: "ipv4"},
			{Host: 2, Container: 80, Transport: "tcp", Family: "ipv4"},
		}}, ReasonKitInvalid, "two host ports"},
		{"family conflict", &kits.Translation{HostPorts: []kits.HostPortRequest{
			{Host: 1, Container: 80, Transport: "tcp", Family: "ipv4"},
			{Host: 1, Container: 80, Transport: "tcp", Family: "ipv6"},
		}}, ReasonKitInvalid, "two host ports"},
		{"published", &kits.Translation{
			HostPorts: []kits.HostPortRequest{{Host: 1, Container: 80, Transport: "tcp", Family: "ipv4"}},
			Ports:     []kits.PortRequest{{Container: 80, Transport: "tcp"}},
		}, ReasonKitInvalid, "also use it"},
		{"port 0", &kits.Translation{HostPorts: []kits.HostPortRequest{{Host: 0, Container: 80, Transport: "tcp"}}}, ReasonKitInvalid, "1 to 65535"},
		{"port too large", &kits.Translation{HostPorts: []kits.HostPortRequest{{Host: 1, Container: 70000, Transport: "tcp"}}}, ReasonKitInvalid, "1 to 65535"},
		{"transport", &kits.Translation{HostPorts: []kits.HostPortRequest{{Host: 1, Container: 1, Transport: "sctp"}}}, ReasonKitInvalid, "tcp or udp"},
		{"family", &kits.Translation{HostPorts: []kits.HostPortRequest{{Host: 1, Container: 1, Transport: "tcp", Family: "ipx"}}}, ReasonKitInvalid, "ipv4, ipv6 or dual"},
	} {
		_, err := kitReverseMappings(tc.tr, "box")
		var e *Error
		if !errors.As(err, &e) || e.Code != CodeInvalid || e.Reason != tc.reason || !strings.Contains(e.Message, tc.text) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	many := &kits.Translation{}
	for i := range portfwd.MaxReverseMappings + 1 {
		many.HostPorts = append(many.HostPorts, kits.HostPortRequest{Host: 1, Container: 1000 + i, Transport: "tcp", Family: "ipv4"})
	}
	_, err = kitReverseMappings(many, "box")
	var e *Error
	if !errors.As(err, &e) || e.Reason != ReasonKitTooLarge {
		t.Fatalf("too many host ports: %v", err)
	}
}

func TestHostPortRecord(t *testing.T) {
	m := portfwd.ReverseMapping{Proto: "tcp", GuestPort: 15432, HostPort: 5432, Family: "ipv4"}
	addr := netip.MustParseAddrPort("127.0.0.1:5432")
	start := time.Now()

	r, failed := hostPortRecord("box", portfwd.ReverseResult{Mapping: m, Addr: addr, End: "closed",
		BytesToHost: 10, BytesToGuest: 20, Start: start, Duration: 1500 * time.Millisecond})
	if failed || r.Sandbox != "box" || r.Host != "127.0.0.1" || r.IP != "127.0.0.1" || r.Port != 5432 ||
		r.PathType != audit.PathHostPort || r.Decision != string(policy.Allow) || r.RuleID != ruleKitHostPort ||
		r.BytesSent != 10 || r.BytesReceived != 20 || r.DurationMS != 1500 || !strings.Contains(r.Reason, "5432->15432/tcp/ipv4") {
		t.Errorf("allowed record %+v, failed %v", r, failed)
	}

	r, failed = hostPortRecord("box", portfwd.ReverseResult{Mapping: m, Addr: addr,
		Denied: &hostPortDenied{rule: policy.RulePublishedPort, reason: "published"}})
	if failed || r.Decision != string(policy.Deny) || r.RuleID != policy.RulePublishedPort || r.Reason != "published" {
		t.Errorf("denied record %+v", r)
	}
	r, _ = hostPortRecord("box", portfwd.ReverseResult{Mapping: m, Addr: addr, Denied: errors.New("other\x1b[31m")})
	if r.Decision != string(policy.Deny) || r.RuleID != ruleKitHostPortRemoved || strings.ContainsRune(r.Reason, 0x1b) {
		t.Errorf("record of another denial %+v", r)
	}

	r, failed = hostPortRecord("box", portfwd.ReverseResult{Mapping: m, Addr: addr, Failed: "nothing listens on 127.0.0.1:5432"})
	if !failed || r.Decision != string(policy.Allow) || !strings.Contains(r.Reason, "could not start: nothing listens") {
		t.Errorf("failed record %+v, failed %v", r, failed)
	}

	// With no address, the record has the loopback address of the family.
	m6 := m
	m6.Family = portfwd.FamilyIPv6
	if r, _ := hostPortRecord("box", portfwd.ReverseResult{Mapping: m6, Failed: "x"}); r.IP != "::1" {
		t.Errorf("IPv6 record without an address %+v", r)
	}
	if r, _ := hostPortRecord("box", portfwd.ReverseResult{Mapping: m, Failed: "x"}); r.IP != "127.0.0.1" {
		t.Errorf("IPv4 record without an address %+v", r)
	}
}

func TestAuditHostPort(t *testing.T) {
	g := newAuditGateway(newFakeGateway())
	m := &manager{gw: g}
	res := portfwd.ReverseResult{Mapping: portfwd.ReverseMapping{Proto: "tcp", GuestPort: 1, HostPort: 2}, Failed: "x"}
	m.auditHostPort("id1", "box", res)
	if len(g.recs) != 1 || g.recs[0].id != "id1" || !g.recs[0].failed || g.recs[0].r.Sandbox != "box" {
		t.Fatalf("records %+v", g.recs)
	}
	// A gateway without AuditHostPort gets no record.
	(&manager{gw: newFakeGateway()}).auditHostPort("id1", "box", res)
}

// TestCheckKitHostPort checks the decision on one guest connection.
func TestCheckKitHostPort(t *testing.T) {
	m := &manager{portReg: portfwd.NewRegistry()}
	rm := portfwd.ReverseMapping{Proto: "tcp", GuestPort: 15432, HostPort: 5432, Family: "ipv4"}
	e := &entry{}
	kr := &kitRun{e: e, state: &kits.KitState{Surface: spec.Surface{HostPorts: []string{rm.String()}}}}
	e.kitRun = kr
	kv := &kitReverse{kr: kr}
	addr := netip.MustParseAddrPort("127.0.0.1:5432")
	if err := m.checkKitHostPort(kv, rm, addr); err != nil {
		t.Fatalf("an approved mapping: %v", err)
	}

	// A mapping that the surface does not have.
	other := rm
	other.HostPort = 22
	var d *hostPortDenied
	if err := m.checkKitHostPort(kv, other, netip.MustParseAddrPort("127.0.0.1:22")); !errors.As(err, &d) || d.rule != ruleKitHostPortRemoved {
		t.Fatalf("a mapping outside the surface: %v", err)
	}

	// The host address is a published port of a sandbox.
	if _, _, err := m.portReg.Reserve(portfwd.Owner{ID: "other-id", Name: "other\x1b[31m"},
		portfwd.Mapping{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: 5432, GuestPort: 80, Protocol: portfwd.ProtocolTCP}); err != nil {
		t.Fatal(err)
	}
	err := m.checkKitHostPort(kv, rm, addr)
	if !errors.As(err, &d) || d.rule != policy.RulePublishedPort || strings.ContainsRune(d.reason, 0x1b) || !strings.Contains(d.reason, "other") {
		t.Fatalf("a published port: %v", err)
	}
	// UDP is not a published port.
	udp := rm
	udp.Proto = "udp"
	kr.state.Surface.HostPorts = append(kr.state.Surface.HostPorts, udp.String())
	if err := m.checkKitHostPort(kv, udp, addr); err != nil {
		t.Fatalf("UDP: %v", err)
	}

	// The host address is the TLS listener of the daemon. UDP is not.
	m.reservedPort = func(ip netip.Addr, port uint16) bool { return ip.IsLoopback() && port == 5432 }
	m.portReg = portfwd.NewRegistry()
	err = m.checkKitHostPort(kv, rm, addr)
	if !errors.As(err, &d) || d.rule != policy.RuleDaemonAPI || !strings.Contains(d.reason, "is an address of the Sandpit daemon") {
		t.Fatalf("the TLS listener of the daemon: %v", err)
	}
	if err := m.checkKitHostPort(kv, udp, addr); err != nil {
		t.Fatalf("UDP to the port of the TLS listener: %v", err)
	}
	if err := m.checkKitHostPort(kv, rm, netip.MustParseAddrPort("[::1]:5433")); err != nil {
		t.Fatalf("an address that is not the TLS listener: %v", err)
	}
	m.reservedPort = nil

	// A kit run that is not active any more.
	e.kitRun = &kitRun{}
	if err := m.checkKitHostPort(kv, udp, addr); !errors.As(err, &d) || d.rule != ruleKitHostPortRemoved {
		t.Fatalf("an old kit run: %v", err)
	}
}

// TestCheckKitHostPortOrg checks that the organisation policy applies to
// each guest connection of a running sandbox: a policy that is not valid
// or expired denies it with org:invalid, and a policy that denies
// host-port@1 denies it too.
func TestCheckKitHostPortOrg(t *testing.T) {
	var org orgLimits
	m := &manager{portReg: portfwd.NewRegistry(), org: org.get}
	rm := portfwd.ReverseMapping{Proto: "tcp", GuestPort: 15432, HostPort: 5432, Family: "ipv4"}
	udp := rm
	udp.Proto = "udp"
	e := &entry{}
	kr := &kitRun{e: e, state: &kits.KitState{Surface: spec.Surface{HostPorts: []string{rm.String(), udp.String()}}}}
	e.kitRun = kr
	kv := &kitReverse{kr: kr}
	addr := netip.MustParseAddrPort("127.0.0.1:5432")

	// No organisation policy, and a policy that allows host-port@1.
	if err := m.checkKitHostPort(kv, rm, addr); err != nil {
		t.Fatalf("no organisation policy: %v", err)
	}
	org.set(&orgpolicy.Constraints{DeniedKitCapabilities: []string{"port@1"}})
	if err := m.checkKitHostPort(kv, rm, addr); err != nil {
		t.Fatalf("a policy that allows host-port@1: %v", err)
	}

	// The policy fails closed while the sandbox runs.
	org.set(&orgpolicy.Constraints{Closed: "the bundle expired"})
	var d *hostPortDenied
	for _, m2 := range []portfwd.ReverseMapping{rm, udp} {
		err := m.checkKitHostPort(kv, m2, addr)
		if !errors.As(err, &d) || d.rule != policy.RuleOrgInvalid || !strings.Contains(d.reason, m2.String()) {
			t.Fatalf("%s with a policy that is not valid: %v", m2, err)
		}
	}
	// org:invalid also wins over a mapping that the kits do not have.
	other := rm
	other.HostPort = 22
	if err := m.checkKitHostPort(kv, other, netip.MustParseAddrPort("127.0.0.1:22")); !errors.As(err, &d) || d.rule != policy.RuleOrgInvalid {
		t.Fatalf("a mapping outside the surface with a policy that is not valid: %v", err)
	}

	// A valid policy that denies host-port@1.
	org.set(&orgpolicy.Constraints{DeniedKitCapabilities: []string{"host-port"}})
	err := m.checkKitHostPort(kv, rm, addr)
	if !errors.As(err, &d) || d.rule != ruleKitHostPortRemoved || !strings.Contains(d.reason, "host-port@1") {
		t.Fatalf("a policy that denies host-port@1: %v", err)
	}

	// A valid policy again.
	org.set(nil)
	if err := m.checkKitHostPort(kv, rm, addr); err != nil {
		t.Fatalf("after the policy is valid again: %v", err)
	}
}

// TestKitPortPublish checks that port@1 publishes the TCP ports of the
// kits, and that a recreate keeps them.
func TestKitPortPublish(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, portCap(t, spec.Port{Container: 8080}, false), portCap(t, spec.Port{Container: 9090, Transport: "tcp"}, false))
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "web", Kits: []kits.RefArgs{{Ref: ref}}})
	var guestPorts []uint16
	hostPorts := map[uint16]uint16{}
	for _, p := range sb.Ports {
		if p.HostIP != portfwd.DefaultHostIP() || p.Protocol != portfwd.ProtocolTCP || p.HostPort == 0 {
			t.Errorf("mapping %+v", p)
		}
		guestPorts = append(guestPorts, p.GuestPort)
		hostPorts[p.GuestPort] = p.HostPort
	}
	slices.Sort(guestPorts)
	if !slices.Equal(guestPorts, []uint16{8080, 9090}) {
		t.Fatalf("published guest ports %v, want 8080 and 9090", guestPorts)
	}
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "web"))
	st, err := te.m.Ports(bg, "web")
	if err != nil || len(st) != 2 {
		t.Fatalf("ports %+v, %v", st, err)
	}
	te.mustOp(te.m.Stop(bg, "web", time.Second))

	// A recreate keeps the host ports.
	te.mustOp(te.m.Recreate(bg, "web", RecreateRequest{}))
	got := te.get("web")
	if len(got.Ports) != 2 {
		t.Fatalf("ports after the recreate %+v", got.Ports)
	}
	for _, p := range got.Ports {
		if hostPorts[p.GuestPort] != p.HostPort {
			t.Errorf("guest port %d: host port %d after the recreate, want %d", p.GuestPort, p.HostPort, hostPorts[p.GuestPort])
		}
	}
}

// TestKitPortUDP checks that a UDP port@1 request fails, or gives a
// warning when it is optional.
func TestKitPortUDP(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, portCap(t, spec.Port{Container: 53, Transport: "udp"}, false))
	grantKit(te, ref)
	e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "dns", Kits: []kits.RefArgs{{Ref: ref}}})),
		CodeUnavailable, ReasonKitCapabilityUnsupported)
	if !strings.Contains(e.Message, "53/udp") || !strings.Contains(e.Hint, "--reject-capability port@1") {
		t.Errorf("error %+v", e)
	}

	ref = writeRuntimeKitLayout(t, nil, portCap(t, spec.Port{Container: 53, Transport: "udp"}, true), portCap(t, spec.Port{Container: 80}, true))
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "dns2", Kits: []kits.RefArgs{{Ref: ref}}})
	if len(sb.Ports) != 1 || sb.Ports[0].GuestPort != 80 {
		t.Errorf("ports %+v, want only 80", sb.Ports)
	}
	if !slices.ContainsFunc(sb.Warnings, func(w string) bool { return strings.Contains(w, "53/udp") }) {
		t.Errorf("warnings %q", sb.Warnings)
	}
}

// TestKitHostPort runs a kit sandbox with host ports: the start opens them
// before the install hooks, each guest connection reaches the host
// service with an audit record, and the stop closes them.
func TestKitHostPort(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ag := newAuditGateway(te.gw)
	te.mi.gw = ag
	echoPort := hostEcho(t)
	ref := writeRuntimeKitLayout(t, nil,
		hostPortCap(t, spec.HostPort{Host: int(echoPort), Container: 15432}),
		hostPortCap(t, spec.HostPort{Host: 5353, Container: 53, Transport: "udp"}))
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "hp", Kits: []kits.RefArgs{{Ref: ref}}})
	calls := te.setReverseGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "hp"))

	// The start opened both ports before the install hooks.
	g := te.drv.guest(sb.ID)
	g.mu.Lock()
	var ops []string
	for _, r := range g.reqs {
		if r.Op == guestproto.OpPortReverse || r.Op == guestproto.OpKitInstall {
			ops = append(ops, r.Op)
		}
	}
	g.mu.Unlock()
	if !slices.Equal(ops, []string{guestproto.OpPortReverse, guestproto.OpPortReverse, guestproto.OpKitInstall}) {
		t.Fatalf("guest calls %q, want two port.reverse calls before kit.install", ops)
	}
	e, xerr := te.mi.lookup("hp")
	if xerr != nil {
		t.Fatal(xerr)
	}
	r := kitReverserOf(e)
	if r == nil {
		t.Fatal("no Reverser after the start")
	}
	if got := r.Mappings(); len(got) != 2 {
		t.Fatalf("mappings %v", got)
	}

	// A guest connection to 127.0.0.1:15432 reaches the host service.
	byProto := map[string]*reverseCall{}
	for range 2 {
		c := nextReverse(t, calls)
		byProto[c.req.Proto] = c
	}
	c := byProto[guestproto.ReverseTCP]
	if c == nil || c.req.GuestPort != 15432 {
		t.Fatalf("TCP call %+v", c)
	}
	if err := guestproto.WriteJSON(c.st, guestproto.Response{OK: true}); err != nil {
		t.Fatal(err)
	}
	fc := guestproto.NewForwardConn(c.st)
	if _, err := fc.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 4)
	if _, err := io.ReadFull(fc, got); err != nil || string(got) != "ping" {
		t.Fatalf("echo %q, %v", got, err)
	}
	_ = fc.CloseWrite()
	_ = fc.Close()
	close(c.done)
	a := ag.next(t)
	if a.id != sb.ID || a.failed || a.r.Decision != string(policy.Allow) || a.r.RuleID != ruleKitHostPort ||
		a.r.Port != echoPort || a.r.IP != "127.0.0.1" || a.r.BytesSent != 4 || a.r.Sandbox != "hp" {
		t.Fatalf("audit record %+v", a)
	}
	// The Reverser opens the next call.
	next := nextReverse(t, calls)
	if next.req.Proto != guestproto.ReverseTCP {
		t.Fatalf("next call %+v", next.req)
	}

	// The stop closes the host ports.
	te.mustOp(te.m.Stop(bg, "hp", time.Second))
	if kitReverserOf(e) != nil {
		t.Fatal("a Reverser after the stop")
	}
	if err := r.Open(context.Background(), portfwd.ReverseMapping{Proto: "tcp", GuestPort: 1, HostPort: 1}); !errors.Is(err, portfwd.ErrClosed) {
		t.Fatalf("Open after the stop: %v", err)
	}
}

// TestKitHostPortRefused checks that a start fails when the guest cannot
// listen on a host port, and when the guest agent has no host ports.
func TestKitHostPortRefused(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, hostPortCap(t, spec.HostPort{Host: 5432}))
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "busy", Kits: []kits.RefArgs{{Ref: ref}}})
	te.setReverseGuest(sb.ID, func(guestproto.PortReverse) string {
		return "listen on 127.0.0.1:5432/tcp in the guest: another guest program uses the port"
	})
	e := te.wantOpFailed(opOf(te.m.Start(bg, "busy")).op, nil, CodeConflict, ReasonKitCapabilityUnsupported)
	if !strings.Contains(e.Message, "5432->5432/tcp/ipv4") || !strings.Contains(e.Message, "another guest program uses the port") ||
		!strings.Contains(e.Hint, "sandpit start busy") {
		t.Errorf("error %+v", e)
	}
	g := te.drv.guest(sb.ID)
	g.mu.Lock()
	installed := slices.ContainsFunc(g.reqs, func(r guestproto.Request) bool { return r.Op == guestproto.OpKitInstall })
	g.mu.Unlock()
	if installed {
		t.Error("the install hooks ran after the host port failed")
	}
	if got := te.get("busy"); got.State != StateError {
		t.Errorf("state %s, want error", got.State)
	}
	if e, _ := te.mi.lookup("busy"); kitReverserOf(e) != nil {
		t.Error("a Reverser after the failed start")
	}

	// A guest agent without host ports.
	sb2 := te.create(CreateRequest{Agent: "shell", Name: "old", Kits: []kits.RefArgs{{Ref: ref}}})
	te.setKitGuest(sb2.ID, nil)
	e = te.wantOpFailed(opOf(te.m.Start(bg, "old")).op, nil, CodeUnavailable, ReasonKitCapabilityUnsupported)
	if !strings.Contains(e.Message, "host-port@1") || !strings.Contains(e.Hint, "sandpit recreate old") {
		t.Errorf("error %+v", e)
	}
}

// TestKitHostPortDenied checks that a connection of a mapping that the
// kit run does not have any more is denied and audited.
func TestKitHostPortDenied(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ag := newAuditGateway(te.gw)
	te.mi.gw = ag
	echoPort := hostEcho(t)
	ref := writeRuntimeKitLayout(t, nil, hostPortCap(t, spec.HostPort{Host: int(echoPort), Container: 15432}))
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "deny", Kits: []kits.RefArgs{{Ref: ref}}})
	calls := te.setReverseGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "deny"))
	e, _ := te.mi.lookup("deny")
	// Remove the mapping from the approved surface.
	te.mi.mu.Lock()
	kr := e.kitRun
	te.mi.mu.Unlock()
	st := *kr.state
	st.Surface = spec.Surface{}
	kr.state = &st

	c := nextReverse(t, calls)
	if err := guestproto.WriteJSON(c.st, guestproto.Response{OK: true}); err != nil {
		t.Fatal(err)
	}
	_ = c.st.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadAll(guestproto.NewForwardConn(c.st)); !errors.Is(err, guestproto.ErrForwardAborted) {
		t.Fatalf("read a denied connection: %v", err)
	}
	a := ag.next(t)
	if a.r.Decision != string(policy.Deny) || a.r.RuleID != ruleKitHostPortRemoved || a.failed ||
		!strings.Contains(a.r.Reason, fmt.Sprintf("%d->15432/tcp/ipv4", echoPort)) {
		t.Fatalf("audit record %+v", a)
	}
}

// TestKitHostPortOrgFailClosed checks that a running sandbox cannot use
// its host ports while the organisation policy is not valid or expired,
// and that it can use them again when the policy is valid again.
func TestKitHostPortOrgFailClosed(t *testing.T) {
	var org orgLimits
	org.set(&orgpolicy.Constraints{})
	te := newTestEnv(t, withKitGrants, withOrg(&org))
	ag := newAuditGateway(te.gw)
	te.mi.gw = ag
	echoPort := hostEcho(t)
	ref := writeRuntimeKitLayout(t, nil, hostPortCap(t, spec.HostPort{Host: int(echoPort), Container: 15432}))
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "closed", Kits: []kits.RefArgs{{Ref: ref}}})
	calls := te.setReverseGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "closed"))

	// echo sends one guest connection, and checks that it reaches the
	// host service.
	echo := func(when string) {
		t.Helper()
		c := nextReverse(t, calls)
		defer close(c.done)
		if err := guestproto.WriteJSON(c.st, guestproto.Response{OK: true}); err != nil {
			t.Fatal(err)
		}
		_ = c.st.SetDeadline(time.Now().Add(10 * time.Second))
		fc := guestproto.NewForwardConn(c.st)
		if _, err := fc.Write([]byte("ping")); err != nil {
			t.Fatalf("%s: write: %v", when, err)
		}
		got := make([]byte, 4)
		if _, err := io.ReadFull(fc, got); err != nil || string(got) != "ping" {
			t.Fatalf("%s: echo %q, %v", when, got, err)
		}
		_ = fc.CloseWrite()
		_ = fc.Close()
	}

	echo("with a valid policy")
	if a := ag.next(t); a.r.Decision != string(policy.Allow) || a.r.RuleID != ruleKitHostPort {
		t.Fatalf("audit record with a valid policy %+v", a)
	}

	// The bundle expires while the sandbox runs. The next guest
	// connection is aborted, and the host service gets nothing.
	org.set(&orgpolicy.Constraints{Closed: "the organisation policy expired"})
	c := nextReverse(t, calls)
	if err := guestproto.WriteJSON(c.st, guestproto.Response{OK: true}); err != nil {
		t.Fatal(err)
	}
	_ = c.st.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadAll(guestproto.NewForwardConn(c.st)); !errors.Is(err, guestproto.ErrForwardAborted) {
		t.Fatalf("read a connection while the policy is not valid: %v", err)
	}
	close(c.done)
	a := ag.next(t)
	if a.r.Decision != string(policy.Deny) || a.r.RuleID != policy.RuleOrgInvalid || a.failed || a.id != sb.ID ||
		!strings.Contains(a.r.Reason, fmt.Sprintf("%d->15432/tcp/ipv4", echoPort)) {
		t.Fatalf("audit record with a policy that is not valid %+v", a)
	}

	// A valid bundle again.
	org.set(&orgpolicy.Constraints{})
	echo("after the policy is valid again")
	if a := ag.next(t); a.r.Decision != string(policy.Allow) || a.r.RuleID != ruleKitHostPort {
		t.Fatalf("audit record after the policy is valid again %+v", a)
	}
}

// TestKitHostPortRecovered checks that a new daemon opens the host ports
// of a running kit sandbox again.
func TestKitHostPortRecovered(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, hostPortCap(t, spec.HostPort{Host: 5432, Container: 15432}))
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "rec", Kits: []kits.RefArgs{{Ref: ref}}})
	calls := te.setReverseGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "rec"))
	nextReverse(t, calls)

	te.reopen()
	c := nextReverse(t, calls)
	if c.req.GuestPort != 15432 {
		t.Fatalf("call after the restart %+v", c.req)
	}
	e, xerr := te.mi.lookup("rec")
	if xerr != nil {
		t.Fatal(xerr)
	}
	eventually(t, "the Reverser of the new daemon", func() bool { return kitReverserOf(e) != nil })
}
