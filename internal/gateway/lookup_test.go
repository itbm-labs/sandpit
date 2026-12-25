package gateway

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miekg/dns"

	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// lookupFunc is a Resolver that gives the number of the call, from 1.
type lookupFunc struct {
	calls int
	f     func(ctx context.Context, call int) ([]netip.Addr, error)
}

func (l *lookupFunc) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	l.calls++
	return l.f(ctx, l.calls)
}

// waitAnswer gives an answer after d, or the timeout error of net.Resolver
// when ctx ends first.
func waitAnswer(ctx context.Context, d time.Duration) ([]netip.Addr, error) {
	select {
	case <-time.After(d):
		return []netip.Addr{netip.MustParseAddr("192.0.2.1")}, nil
	case <-ctx.Done():
		return nil, &net.DNSError{Err: "i/o timeout", Name: "example.com", IsTimeout: true}
	}
}

// Two lost DNS packets do not fail a lookup, a slow DNS server still gets
// five seconds for a connection, and an answer is never asked for again. A
// DNS query of the guest has less time (dnsAnswerTimeout).
func TestLookupHostRetry(t *testing.T) {
	const never = time.Hour
	notFound := &net.DNSError{Err: "no such host", Name: "example.com", IsNotFound: true}
	for _, c := range []struct {
		name string
		f    func(ctx context.Context, call int) ([]netip.Addr, error)
		// cancel is the time at which the caller gives up, or zero.
		cancel time.Duration
		// limit is the time that the caller gives, or zero.
		limit time.Duration
		calls int
		took  time.Duration
		ok    bool
	}{
		{name: "answer", calls: 1, took: 900 * time.Millisecond, ok: true,
			f: func(ctx context.Context, _ int) ([]netip.Addr, error) { return waitAnswer(ctx, 900*time.Millisecond) }},
		{name: "lost packet", calls: 2, took: time.Second + 10*time.Millisecond, ok: true, limit: dnsAnswerTimeout,
			f: func(ctx context.Context, call int) ([]netip.Addr, error) {
				if call == 1 {
					return waitAnswer(ctx, never)
				}
				return waitAnswer(ctx, 10*time.Millisecond)
			}},
		{name: "two lost packets", calls: 3, took: 2*time.Second + 10*time.Millisecond, ok: true, limit: dnsAnswerTimeout,
			f: func(ctx context.Context, call int) ([]netip.Addr, error) {
				if call <= 2 {
					return waitAnswer(ctx, never)
				}
				return waitAnswer(ctx, 10*time.Millisecond)
			}},
		{name: "slow server", calls: 3, took: 6900 * time.Millisecond, ok: true,
			f: func(ctx context.Context, _ int) ([]netip.Addr, error) { return waitAnswer(ctx, 4900*time.Millisecond) }},
		{name: "no server", calls: 3, took: 7 * time.Second,
			f: func(ctx context.Context, _ int) ([]netip.Addr, error) { return waitAnswer(ctx, never) }},
		{name: "no server for a DNS query", calls: 3, took: 4 * time.Second, limit: dnsAnswerTimeout,
			f: func(ctx context.Context, _ int) ([]netip.Addr, error) { return waitAnswer(ctx, never) }},
		{name: "little time", calls: 1, took: 1900 * time.Millisecond, ok: true, limit: 2 * time.Second,
			f: func(ctx context.Context, _ int) ([]netip.Addr, error) { return waitAnswer(ctx, 1900*time.Millisecond) }},
		{name: "no such host", calls: 1,
			f: func(context.Context, int) ([]netip.Addr, error) { return nil, notFound }},
		{name: "caller gives up", calls: 1, took: 500 * time.Millisecond, cancel: 500 * time.Millisecond,
			f: func(ctx context.Context, _ int) ([]netip.Addr, error) { return waitAnswer(ctx, never) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				res := &lookupFunc{f: c.f}
				g := &gw{res: res}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if c.limit > 0 {
					ctx, cancel = context.WithTimeout(ctx, c.limit)
					defer cancel()
				}
				if c.cancel > 0 {
					time.AfterFunc(c.cancel, cancel)
				}
				start := time.Now()
				addrs, err := g.lookupHost(ctx, "ip", "example.com")
				if took := time.Since(start); took != c.took {
					t.Errorf("the lookup took %v, want %v", took, c.took)
				}
				if res.calls != c.calls {
					t.Errorf("%d lookups, want %d", res.calls, c.calls)
				}
				if (err == nil) != c.ok || (len(addrs) == 1) != c.ok {
					t.Errorf("addresses %v, error %v", addrs, err)
				}
				var de *net.DNSError
				if err != nil && !errors.As(err, &de) {
					t.Errorf("error %v is not a DNS error", err)
				}
			})
		})
	}
}

// slowHook is a decision hook that allows each name after a time.
type slowHook time.Duration

func (h slowHook) Name() string { return "slow" }

func (h slowHook) Decide(ctx context.Context, _ policy.Request) (policy.Action, error) {
	select {
	case <-time.After(time.Duration(h)):
		return policy.Allow, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// The resolver of the guest gives up after 5 seconds. So the gateway answers
// before, also when the packets of the host get lost, or when no DNS server
// answers. A decision hook uses a part of the same time.
func TestDNSAnswerTime(t *testing.T) {
	const guestTimeout = 5 * time.Second
	h := newHarness(t, "default: deny-all\nrules:\n  - allow: network\n    id: main\n    hosts: [\"allowed.example\"]\n", withHooks(slowHook(1500*time.Millisecond)))
	st := h.gw.impl.state(h.sb.ID)
	for _, c := range []struct {
		name, host string
		qtype      uint16
		lost       int // the number of lookups with no answer
		rcode      int
		most       time.Duration
	}{
		{"two lost packets", "allowed.example", dns.TypeA, 2, dns.RcodeSuccess, 2100 * time.Millisecond},
		{"no server", "allowed.example", dns.TypeA, 100, dns.RcodeServerFailure, 4 * time.Second},
		{"no server, TXT", "allowed.example", dns.TypeTXT, 100, dns.RcodeServerFailure, 4 * time.Second},
		{"hook and a lost packet", "hooked.example", dns.TypeA, 1, dns.RcodeSuccess, 2600 * time.Millisecond},
		{"hook and no server", "hooked.example", dns.TypeA, 100, dns.RcodeServerFailure, 4 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h.gw.impl.res = &lostResolver{lookupFunc{f: func(ctx context.Context, call int) ([]netip.Addr, error) {
					if call <= c.lost {
						return waitAnswer(ctx, time.Hour)
					}
					return []netip.Addr{netipMust(ipAllowed)}, nil
				}}}
				guest, conn := net.Pipe()
				defer guest.Close()
				start := time.Now()
				go func() {
					defer conn.Close()
					h.gw.impl.handleDNS(t.Context(), h.sb, st, helperproto.StreamHeader{Transport: "udp"}, conn)
				}()
				q, err := question(c.host, c.qtype).Pack()
				if err != nil {
					t.Fatal(err)
				}
				if err := helperproto.WriteFrame(guest, q); err != nil {
					t.Fatal(err)
				}
				var ans dns.Msg
				b, err := helperproto.ReadFrame(guest)
				if err != nil || ans.Unpack(b) != nil {
					t.Fatalf("no answer after %v: %v", time.Since(start), err)
				}
				took := time.Since(start)
				if ans.Rcode != c.rcode || (len(ans.Answer) == 1) != (c.rcode == dns.RcodeSuccess) {
					t.Errorf("answer %v", &ans)
				}
				if took > c.most || took > guestTimeout-500*time.Millisecond {
					t.Errorf("the answer took %v, want at most %v", took, c.most)
				}
			})
		})
	}
}

// lostResolver is a RecordResolver whose DNS packets get lost.
type lostResolver struct{ lookupFunc }

func (l *lostResolver) LookupTXT(ctx context.Context, _ string) ([]string, error) {
	_, err := l.LookupNetIP(ctx, "", "")
	return nil, err
}

func (l *lostResolver) LookupCNAME(ctx context.Context, _ string) (string, error) {
	_, err := l.LookupNetIP(ctx, "", "")
	return "", err
}

func (l *lostResolver) LookupMX(ctx context.Context, _ string) ([]*net.MX, error) {
	_, err := l.LookupNetIP(ctx, "", "")
	return nil, err
}

func (l *lostResolver) LookupSRV(ctx context.Context, _, _, _ string) (string, []*net.SRV, error) {
	_, err := l.LookupNetIP(ctx, "", "")
	return "", nil, err
}

// Each try sends a new query, also with the resolver of Go, which joins
// lookups of the same name that run at the same time. The DNS server of the
// test loses each query that comes before the third try.
func TestLookupHostNetResolver(t *testing.T) {
	old := lookupRetry
	lookupRetry = 200 * time.Millisecond
	defer func() { lookupRetry = old }()

	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	var tries atomic.Int32
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if tries.Load() < 3 {
				continue
			}
			var req, resp dns.Msg
			if req.Unpack(buf[:n]) != nil {
				continue
			}
			resp.SetReply(&req)
			resp.Answer = []dns.RR{&dns.A{
				Hdr: dns.RR_Header{Name: req.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.IPv4(192, 0, 2, 1),
			}}
			if b, err := resp.Pack(); err == nil {
				_, _ = pc.WriteTo(b, from)
			}
		}
	}()
	res := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
	g := &gw{res: &lookupFunc{f: func(ctx context.Context, call int) ([]netip.Addr, error) {
		tries.Store(int32(call))
		return res.LookupNetIP(ctx, "ip4", "example.com.")
	}}}
	start := time.Now()
	addrs, err := g.lookupHost(t.Context(), "ip4", "example.com.")
	if err != nil || len(addrs) != 1 || addrs[0].Unmap() != netip.MustParseAddr("192.0.2.1") {
		t.Fatalf("addresses %v, error %v", addrs, err)
	}
	// The DNS client of Go asks again only after 5 seconds.
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("the lookup took %v: there was no new query", took)
	}
}
